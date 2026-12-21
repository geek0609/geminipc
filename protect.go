package main

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var errPathBlocked = errors.New("access to this path is blocked by geminipc security policy")

const (
	redactPlaceholder = "[REDACTED]"
	maxSymlinkHops    = 40
)

// expandHome replaces a leading ~ (or ~/ or ~\) with the current user's home directory.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || os.IsPathSeparator(rest[0])) {
		if home, err := os.UserHomeDir(); err == nil {
			return home + rest
		}
	}
	return p
}

// stripWindowsLongPrefix removes \\?\ and \\?\UNC\ prefixes on Windows so extended-length
// paths cannot bypass canonical path deny-list checks.
func stripWindowsLongPrefix(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	if rest, ok := strings.CutPrefix(p, `\\?\unc\`); ok {
		return `\\` + rest
	}
	if rest, ok := strings.CutPrefix(p, `\\?\`); ok {
		return rest
	}
	return p
}

func normalizeCaseForFS(p string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

// resolveSymlinks resolves symlinks even when the target path (or trailing directories)
// do not exist yet, including dangling symlinks pointing into a denied location.
func resolveSymlinks(clean string) string {
	cur := clean
	var tail []string
	hops := 0
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			out := filepath.Clean(stripWindowsLongPrefix(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return filepath.Clean(out)
		}
		if !errors.Is(err, fs.ErrNotExist) && !os.IsNotExist(err) {
			// Non-ENOENT error (e.g. permission denied): fail conservatively with cleaned path.
			out := cur
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return filepath.Clean(out)
		}
		// Check if cur itself is a dangling symlink before walking to its parent.
		if hops < maxSymlinkHops {
			if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
				if target, rerr := os.Readlink(cur); rerr == nil {
					hops++
					if !filepath.IsAbs(target) {
						target = filepath.Join(filepath.Dir(cur), target)
					}
					cur = filepath.Clean(stripWindowsLongPrefix(target))
					continue
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			out := cur
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return filepath.Clean(out)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// canonicalPath expands ~, resolves relative paths and symlinks (even for non-existent
// targets), strips Windows extended-length prefixes, and lowercases on case-insensitive OSes.
func canonicalPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	p = stripWindowsLongPrefix(expandHome(p))
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(stripWindowsLongPrefix(abs))
	resolved := resolveSymlinks(clean)
	return normalizeCaseForFS(filepath.Clean(resolved)), nil
}

// pathPolicy enforces hard-denied sensitive paths and user-configured denyPaths.
// Hard-denied home paths are resolved dynamically so test overrides of HOME/USERPROFILE work.
type pathPolicy struct {
	extraRaw []string
}

func newPathPolicy(extra []string) *pathPolicy {
	var cleaned []string
	for _, p := range extra {
		p = strings.TrimSpace(p)
		if p != "" {
			cleaned = append(cleaned, p)
		}
	}
	return &pathPolicy{extraRaw: cleaned}
}

type pathMatcher struct {
	denied         []string
	deniedPrefixes []string // e.g. <home>/.geminipc.json.
}

func (p *pathPolicy) matcher() pathMatcher {
	var m pathMatcher
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if cfg, err := canonicalPath(filepath.Join(home, ".geminipc.json")); err == nil {
			m.denied = append(m.denied, cfg)
			m.deniedPrefixes = append(m.deniedPrefixes, cfg+".")
		}
		if cf, err := canonicalPath(filepath.Join(home, ".cloudflared")); err == nil {
			m.denied = append(m.denied, cf)
		}
	}
	if p != nil {
		for _, raw := range p.extraRaw {
			if c, err := canonicalPath(raw); err == nil {
				m.denied = append(m.denied, c)
			}
		}
	}
	return m
}

func (m pathMatcher) matches(target string) bool {
	sep := string(filepath.Separator)
	for _, d := range m.denied {
		if target == d {
			return true
		}
		prefix := d
		if !strings.HasSuffix(prefix, sep) {
			prefix += sep
		}
		if strings.HasPrefix(target, prefix) {
			return true
		}
	}
	for _, pre := range m.deniedPrefixes {
		if strings.HasPrefix(target, pre) {
			return true
		}
	}
	return false
}

func (m pathMatcher) isDenied(path string) bool {
	target, err := canonicalPath(path)
	if err != nil {
		return true // fail closed
	}
	return m.matches(target)
}

func (p *pathPolicy) isDenied(path string) bool {
	return p.matcher().isDenied(path)
}

func (p *pathPolicy) checkPath(path string) error {
	if p.isDenied(path) {
		return errPathBlocked
	}
	return nil
}

// secretScrubber redacts known static and ephemeral secrets from tool outputs.
type secretScrubber struct {
	mu       sync.RWMutex
	static   []string
	dynamic  []string // kept for session so late output from running jobs stays redacted
	replacer *strings.Replacer
}

func newSecretScrubber() *secretScrubber {
	return &secretScrubber{}
}

func (sc *secretScrubber) setStatic(secrets []string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.static = expandSecretVariants(secrets, 8)
	sc.rebuildLocked()
}

func (sc *secretScrubber) addDynamic(value string) {
	if len(value) < minSecretValueBytes {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.dynamic = append(sc.dynamic, expandSecretVariants([]string{value}, minSecretValueBytes)...)
	sc.rebuildLocked()
}

func (sc *secretScrubber) rebuildLocked() {
	seen := map[string]struct{}{}
	var all []string
	add := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		all = append(all, v)
	}
	for _, v := range sc.static {
		add(v)
	}
	for _, v := range sc.dynamic {
		add(v)
	}
	if len(all) == 0 {
		sc.replacer = nil
		return
	}
	// Longest-first so a longer secret containing a shorter substring redacts cleanly once.
	slices.SortFunc(all, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, len(all)*2)
	for _, v := range all {
		pairs = append(pairs, v, redactPlaceholder)
	}
	sc.replacer = strings.NewReplacer(pairs...)
}

func expandSecretVariants(values []string, minLen int) []string {
	var out []string
	for _, v := range values {
		if len(v) < minLen {
			continue
		}
		out = append(out, v)
		if esc := url.QueryEscape(v); esc != v && len(esc) >= minLen {
			out = append(out, esc)
		}
	}
	return out
}

func (sc *secretScrubber) redact(s string) string {
	if sc == nil || s == "" {
		return s
	}
	sc.mu.RLock()
	r := sc.replacer
	sc.mu.RUnlock()
	if r == nil {
		return s
	}
	return r.Replace(s)
}

var secretKeySubstrings = []string{
	"TOKEN", "SECRET", "KEY", "PASS", "PWD", "AUTH", "CRED",
	"COOKIE", "PRIVATE", "BEARER", "PAT", "JWT", "API_KEY", "APIKEY",
}

func isSecretKeyName(k string) bool {
	up := strings.ToUpper(k)
	for _, sub := range secretKeySubstrings {
		if strings.Contains(up, sub) {
			return true
		}
	}
	return false
}

func isLikelySecretEnv(k, expanded string) bool {
	if len(expanded) < 8 {
		return false
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && expanded == home {
		return false
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" && expanded == cwd {
		return false
	}
	if pathEnv := os.Getenv("PATH"); pathEnv != "" && expanded == pathEnv {
		return false
	}
	if isSecretKeyName(k) {
		return true
	}
	return len(expanded) >= 20 && !strings.ContainsAny(expanded, " \t\r\n/\\")
}

// collectSettingsSecrets extracts every secret worth redacting from settings and derived HMAC values.
func collectSettingsSecrets(set settings, clientSecret, refreshToken string) []string {
	var secrets []string
	if len(set.Key) >= 8 {
		secrets = append(secrets, set.Key)
	}
	if set.Key != "" {
		secrets = append(secrets, clientSecret, refreshToken)
	}
	if len(set.RelayToken) >= 8 {
		secrets = append(secrets, set.RelayToken)
	}
	if len(set.TunnelToken) >= 8 {
		secrets = append(secrets, set.TunnelToken)
	}
	for _, c := range set.Computers {
		if len(c.Token) >= 8 {
			secrets = append(secrets, c.Token)
		}
	}
	addAuthValue := func(k, v string) {
		expanded := os.ExpandEnv(v)
		if isLikelySecretEnv(k, expanded) {
			secrets = append(secrets, expanded)
		}
		// Headers like "Authorization: Bearer <token>" must also redact the bare <token>.
		if scheme, rest, ok := strings.Cut(strings.TrimSpace(expanded), " "); ok {
			switch strings.ToLower(scheme) {
			case "bearer", "basic", "token":
				tok := strings.TrimSpace(rest)
				if len(tok) >= 8 {
					secrets = append(secrets, tok)
				}
			}
		}
	}
	for _, srv := range set.MCPServers {
		for k, v := range srv.Env {
			addAuthValue(k, v)
		}
		for k, v := range srv.Headers {
			addAuthValue(k, v)
		}
	}
	return secrets
}

func (s *server) syncSecrets(set settings) {
	if s.scrubber == nil {
		s.scrubber = newSecretScrubber()
	}
	var clientSecret, refresh string
	if set.Key != "" {
		clientSecret = hmacSign(set.Key, "client secret")
		refresh = hmacSign(set.Key, "refresh")
	}
	s.scrubber.setStatic(collectSettingsSecrets(set, clientSecret, refresh))
}

func (s *server) configureProtection(set settings) {
	pol := newPathPolicy(set.DenyPaths)
	s.cfgMu.Lock()
	s.policy = pol
	s.cfgMu.Unlock()
	s.syncSecrets(set)
}
