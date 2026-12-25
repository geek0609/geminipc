package main

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

var errPathBlocked = errors.New("geminipc blocks this path, because it can hold passwords, keys or settings. Don't look for a way around it. " +
	"The user can allow most of these paths with allowPaths in ~/.geminipc.json")

// errUnusualPath is errPathBlocked for a path that is refused because of its form, whatever it leads to.
var errUnusualPath error = unusualPathError{}

type unusualPathError struct{}

func (unusualPathError) Is(target error) bool { return target == errPathBlocked }

func (unusualPathError) Error() string {
	if runtime.GOOS == "windows" {
		return `geminipc can't use this path. Use a normal one, such as C:\Users\me\file.txt. A file name can't have : in it, and a folder name can't end in a space or dot`
	}
	return "geminipc can't use this path. Use the normal path of the file"
}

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
	// other \\?\ paths, such as \\?\Volume{...}, stay as they are and unusualWindowsPath refuses them
	if rest, ok := strings.CutPrefix(p, `\\?\`); ok && len(rest) > 1 && rest[1] == ':' {
		return rest
	}
	return p
}

var (
	driveShare   = regexp.MustCompile(`(?i)^\\\\[^\\]+\\([a-z]|admin)\$(\\|$)`)
	trailingDots = regexp.MustCompile(`[ .](\\|$)`)
)

// unusualWindowsPath finds other names for a local file that would not match the deny list:
// device paths, a drive's administrative share, NTFS streams such as file::$DATA, and folders such as
// ".ssh ", which Windows takes for .ssh when it creates them.
func unusualWindowsPath(clean string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	for _, prefix := range []string{`\\.\`, `\\?\`, `\??\`} {
		if strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	path := clean[len(filepath.VolumeName(clean)):]
	return driveShare.MatchString(clean) || strings.Contains(path, ":") || trailingDots.MatchString(path)
}

func normalizeCaseForFS(p string) string {
	switch runtime.GOOS {
	case "windows":
		return strings.ToLower(p)
	case "darwin":
		return plainMacPath(strings.ToLower(p))
	case "linux":
		return lowerOnWindowsDrive(p, mounts())
	}
	return p
}

var inWSL = sync.OnceValue(func() bool {
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.Contains(strings.ToLower(string(kernel)), "microsoft")
})

type mount struct {
	folder  string
	windows bool // a Windows drive
}

var lastMounts struct {
	sync.Mutex
	list []mount
	at   time.Time
}

// mounts lists what is mounted in WSL. Drives come and go, but a search asks thousands of times a second.
func mounts() []mount {
	if !inWSL() {
		return nil
	}
	lastMounts.Lock()
	defer lastMounts.Unlock()
	if lastMounts.at.IsZero() || time.Since(lastMounts.at) > time.Second {
		info, _ := os.ReadFile("/proc/self/mountinfo")
		lastMounts.list, lastMounts.at = readMounts(string(info)), time.Now()
	}
	return lastMounts.list
}

// readMounts reads the format of /proc/self/mountinfo.
func readMounts(info string) (list []mount) {
	for line := range strings.Lines(info) {
		place, system, _ := strings.Cut(line, " - ")
		fields, kind := strings.Fields(place), strings.Fields(system)
		if len(fields) < 5 || len(kind) < 3 {
			continue
		}
		windows := kind[0] == "drvfs" || kind[0] == "virtiofs" || kind[0] == "9p" && strings.Contains(kind[2], "aname=drvfs")
		list = append(list, mount{mountName.Replace(fields[4]), windows})
	}
	return list
}

// lowerOnWindowsDrive makes the part of a path that is on a Windows drive in WSL lowercase, because capital
// letters don't matter there.
func lowerOnWindowsDrive(p string, mounts []mount) string {
	var drive mount
	for _, m := range mounts {
		if len(m.folder) >= len(drive.folder) && within(p, []string{m.folder}) { // the last one at the same place counts
			drive = m
		}
	}
	if drive.windows {
		return drive.folder + strings.ToLower(p[len(drive.folder):])
	}
	return p
}

var (
	mountName = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	aliasName = regexp.MustCompile(`~[0-9]+(\.[^/]*)?(/|$)`)
)

// longNames replaces names such as PROGRA~1, which Windows drives in WSL accept for other names.
func longNames(p string) (string, error) {
	if runtime.GOOS != "linux" || !aliasName.MatchString(p) || lowerOnWindowsDrive(p+"/A", mounts()) == p+"/A" {
		return p, nil
	}
	dir, err := longNames(filepath.Dir(p))
	name := filepath.Base(p)
	p = filepath.Join(dir, name)
	if err != nil || !aliasName.MatchString(name) {
		return p, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return p, nil // a new file
	}
	entries, err := os.ReadDir(dir)
	if err != nil || slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return strings.EqualFold(e.Name(), name) }) {
		return p, err
	}
	for _, e := range entries {
		if other, err := e.Info(); err == nil && os.SameFile(info, other) {
			return filepath.Join(dir, e.Name()), nil
		}
	}
	return "", errPathBlocked
}

// plainMacPath turns /system/volumes/data/users into /users. Both are the same folder on every
// recent Mac, but not through a symlink.
func plainMacPath(lower string) string {
	if rest, ok := strings.CutPrefix(lower, "/system/volumes/data"); ok && (rest == "" || rest[0] == '/') {
		return "/" + strings.TrimPrefix(rest, "/")
	}
	return lower
}

// unusualMacPath finds paths such as /.vol/16777232/2/Users, which open any file by number.
func unusualMacPath(clean string) bool {
	return within(strings.ToLower(clean), []string{"/.vol", "/.nofollow", "/.resolve"})
}

// unusualPath reports whether a path has a form that cannot be compared with the deny list.
func unusualPath(clean string) bool {
	return unusualWindowsPath(clean) || runtime.GOOS == "darwin" && unusualMacPath(clean)
}

// resolveSymlinks resolves symlinks even when the target path (or trailing directories)
// do not exist yet, including dangling symlinks pointing into a denied location.
func resolveSymlinks(clean string) string {
	cur := clean
	var tail []string
	hops := 0
	for {
		resolved, err := evalLinks(cur)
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
						// .. in the target starts from the real folder, but Windows does not count junctions as links here
						dir, err := filepath.EvalSymlinks(filepath.Dir(cur))
						if err != nil { // such as a symlink that leads through a junction
							if dir, err = evalLinks(filepath.Dir(cur)); err != nil {
								dir = filepath.Dir(cur)
							}
							dir = stripWindowsLongPrefix(dir)
						}
						if target != "" && os.IsPathSeparator(target[0]) { // Windows: from the root of the same drive
							dir = filepath.VolumeName(dir) + `\`
						}
						target = filepath.Join(dir, target)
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

// resolveJunctions follows Windows junctions, which filepath.EvalSymlinks leaves as they are.
// Every Windows has some, such as C:\Documents and Settings, which is another name for C:\Users.
func resolveJunctions(path string) (string, error) {
	for range maxSymlinkHops {
		next := path
		for link := path; ; link = filepath.Dir(link) {
			if info, err := os.Lstat(link); err == nil && info.Mode()&os.ModeIrregular != 0 {
				target, err := os.Readlink(link)
				if err == nil {
					next = resolveSymlinks(filepath.Join(target, strings.TrimPrefix(path, link)))
				} else if !errors.Is(err, fs.ErrNotExist) { // which means it is something else, such as a cloud file
					return "", err
				}
				if next != path {
					break
				}
			}
			if filepath.Dir(link) == link {
				return path, nil
			}
		}
		path = next
	}
	return "", errors.New("too many links in the path")
}

// canonicalPath expands ~, resolves relative paths, symlinks and junctions (even for non-existent
// targets), strips Windows extended-length prefixes, and lowercases on case-insensitive OSes.
func canonicalPath(p string) (string, error) {
	real, err := realPath(p)
	return normalizeCaseForFS(real), err
}

// realPath is canonicalPath with upper and lower case as they are, so it can name a file to write.
func realPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	p = stripWindowsLongPrefix(expandHome(p))
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(stripWindowsLongPrefix(abs))
	if unusualPath(clean) {
		return "", errUnusualPath
	}
	resolved := resolveSymlinks(clean)
	if runtime.GOOS == "windows" {
		if resolved, err = resolveJunctions(resolved); err != nil {
			return "", err
		}
	}
	if resolved, err = longNames(resolved); err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// pathPolicy enforces hard-denied sensitive paths and user-configured denyPaths.
// Hard-denied home paths are resolved dynamically so test overrides of HOME/USERPROFILE work.
type pathPolicy struct {
	extraRaw []string
	allowRaw []string // lifts sensitivePaths only, never geminipc's own files or denyPaths
}

func newPathPolicy(extra, allow []string) *pathPolicy {
	clean := func(paths []string) (out []string) {
		for _, p := range paths {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	return &pathPolicy{extraRaw: clean(extra), allowRaw: clean(allow)}
}

// sensitivePaths are places in the home folder that hold keys, tokens and browser sessions.
// They are blocked unless allowPaths in the settings says otherwise.
var sensitivePaths = append([]string{
	".ssh", ".gnupg", ".password-store", ".aws", ".azure", ".kube", ".config/gcloud", ".config/gh",
	".docker/config.json", ".git-credentials", ".config/git/credentials", ".netrc", "_netrc", ".npmrc", ".pypirc",
	".cargo/credentials", ".cargo/credentials.toml", ".terraform.d/credentials.tfrc.json", ".vault-token",
}, map[string][]string{
	"windows": {
		"AppData/Local/Google/Chrome/User Data", "AppData/Local/Microsoft/Edge/User Data",
		"AppData/Local/BraveSoftware/Brave-Browser/User Data", "AppData/Local/Chromium/User Data",
		"AppData/Local/Vivaldi/User Data", "AppData/Roaming/Opera Software", "AppData/Roaming/Mozilla/Firefox",
		"AppData/Local/Microsoft/Credentials", "AppData/Roaming/Microsoft/Credentials", "AppData/Roaming/Microsoft/Protect",
		"AppData/Roaming/gcloud", "AppData/Roaming/GitHub CLI", "AppData/Roaming/gnupg",
	},
	"darwin": {
		"Library/Keychains", "Library/Cookies", "Library/Safari",
		"Library/Application Support/Google/Chrome", "Library/Application Support/Microsoft Edge",
		"Library/Application Support/BraveSoftware", "Library/Application Support/Chromium",
		"Library/Application Support/Vivaldi", "Library/Application Support/com.operasoftware.Opera",
		"Library/Application Support/Firefox",
	},
	"linux": {
		".config/google-chrome", ".config/microsoft-edge", ".config/BraveSoftware", ".config/chromium",
		".config/vivaldi", ".config/opera", ".mozilla", ".local/share/keyrings",
		"snap/firefox", "snap/chromium",
	},
}[runtime.GOOS]...)

type pathMatcher struct {
	denied         []string
	deniedPrefixes []string // e.g. <home>/.geminipc.json.
	sensitive      []string
	allowed        []string
}

// normalizeReal is canonicalPath for a path that is known to be the real one, such as from openedPath.
func normalizeReal(real string) string {
	return normalizeCaseForFS(filepath.Clean(stripWindowsLongPrefix(real)))
}

func (p *pathPolicy) matcher() pathMatcher {
	var m pathMatcher
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if cfg, err := canonicalPath(filepath.Join(home, ".geminipc.json")); err == nil {
			m.denied = append(m.denied, cfg)
			m.deniedPrefixes = append(m.deniedPrefixes, cfg+".")
		}
		// the record of what Gemini did is not for Gemini to change
		if log, err := canonicalPath(filepath.Join(home, activityLogName)); err == nil {
			m.denied = append(m.denied, log, log+".1")
		}
		if cf, err := canonicalPath(filepath.Join(home, ".cloudflared")); err == nil {
			m.denied = append(m.denied, cf)
		}
		for _, name := range sensitivePaths {
			if c, err := canonicalPath(filepath.Join(home, filepath.FromSlash(name))); err == nil {
				m.sensitive = append(m.sensitive, c)
			}
		}
	}
	if p != nil {
		for _, raw := range p.extraRaw {
			if c, err := canonicalPath(raw); err == nil {
				m.denied = append(m.denied, c)
			}
		}
		for _, raw := range p.allowRaw {
			if c, err := canonicalPath(raw); err == nil {
				m.allowed = append(m.allowed, c)
			}
		}
	}
	return m
}

// within reports whether target is one of the folders or files, or inside one.
func within(target string, folders []string) bool {
	return slices.ContainsFunc(folders, func(d string) bool {
		if target == d {
			return true
		}
		rest, ok := strings.CutPrefix(target, strings.TrimSuffix(d, string(filepath.Separator)))
		return ok && rest != "" && rest[0] == filepath.Separator
	})
}

func (m pathMatcher) matches(target string) bool {
	if within(target, m.denied) || within(target, m.sensitive) && !within(target, m.allowed) {
		return true
	}
	for _, pre := range m.deniedPrefixes {
		if strings.HasPrefix(target, pre) {
			return true
		}
	}
	return false
}

func (m pathMatcher) check(path string) error {
	_, err := m.resolve(path)
	return err
}

// resolve is realPath for a path that is not blocked.
func (m pathMatcher) resolve(path string) (string, error) {
	real, err := realPath(path)
	if err == errUnusualPath {
		return "", err
	}
	if target := normalizeCaseForFS(real); err != nil || unusualPath(target) || m.matches(target) { // a link can lead to an unusual path
		return "", errPathBlocked // also when it can't be told
	}
	return real, nil
}

func (m pathMatcher) isDenied(path string) bool {
	target, err := canonicalPath(path)
	if err != nil || unusualPath(target) { // a link can lead to an unusual path
		return true // fail closed
	}
	return m.matches(target)
}

var lstat = os.Lstat

// holdsDenied reports whether a folder has a blocked file or folder somewhere inside it.
func (m pathMatcher) holdsDenied(folder string) bool {
	target, err := canonicalPath(folder)
	if err != nil {
		return true
	}
	for _, d := range slices.Concat(m.denied, m.sensitive) {
		if within(d, []string{target}) && m.matches(d) {
			// only a clear "not there" counts, not a file that cannot be checked
			if _, err := lstat(d); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return true
			}
		}
	}
	return false
}

func (p *pathPolicy) isDenied(path string) bool {
	return p.matcher().isDenied(path)
}

func (p *pathPolicy) checkPath(path string) error {
	return p.matcher().check(path)
}

var (
	errNotOrdinary = errors.New("this is not an ordinary file, but something like a pipe or a device")
	errMoved       = errors.New("it was moved or replaced while it was opened")
)

// ordinaryFile refuses pipes and devices, which may never end. Windows has irregular files that are fine, such as OneDrive's.
func ordinaryFile(info os.FileInfo) bool { return info.Mode()&os.ModeType&^os.ModeIrregular == 0 }

// openChecked opens a file for reading if check allows the path, and also where the opened file really is.
func openChecked(path string, check func(path string) error) (*os.File, os.FileInfo, error) {
	if err := check(path); err != nil {
		return nil, nil, err
	}
	// opening a device can already do something
	if info, err := os.Stat(path); err != nil {
		return nil, nil, err
	} else if info.IsDir() {
		return nil, nil, errors.New("this is a folder, not a file")
	} else if !ordinaryFile(info) {
		return nil, nil, errNotOrdinary
	}
	file, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := checkOpened(file, path, check)
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// checkOpened checks the file that was really opened, because the path may have led elsewhere for just that moment.
func checkOpened(file *os.File, path string, check func(path string) error) (os.FileInfo, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !ordinaryFile(info) {
		return nil, errNotOrdinary
	}
	if real, err := openedPath(file); err == nil { // not every drive can tell. Then only the path that was opened can be checked again
		path = real
	}
	if err := check(path); err != nil {
		return nil, err
	}
	if now, err := os.Stat(path); err != nil || !os.SameFile(now, info) {
		return nil, errMoved
	}
	return info, nil
}

// writeTarget checks path and returns the file to write: the real one when path is a symlink,
// so that the link stays. Writing to path itself would replace the link, and following it only then
// could lead somewhere that was not checked. The writer has to refuse links, in case the real file became one.
func (p *pathPolicy) writeTarget(path string) (string, error) {
	if err := p.checkPath(path); err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path, nil // an error, such as for a new file, is for the writer
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", errors.New("this is a link to a file that doesn't exist. To create that file, use its own path")
	case err != nil:
		return "", err
	case info.IsDir():
		return "", errors.New("this is a link to a folder, not to a file")
	}
	target, err := realPath(path)
	if err != nil {
		return "", err
	}
	return target, p.checkPath(target) // again, because the link may have changed since the first check
}

// secretScrubber redacts known static and ephemeral secrets from tool outputs.
type secretScrubber struct {
	mu      sync.RWMutex
	static  []string
	dynamic []string // kept for session so late output from running jobs stays redacted
	known   secretSet
}

// secretSet is what the scrubber hid at one moment. It never changes, so it needs no lock.
type secretSet struct {
	values   []string // longest first
	replacer *strings.Replacer
}

func (set secretSet) redact(s string) string {
	if set.replacer == nil || s == "" {
		return s
	}
	return set.replacer.Replace(s)
}

func (set secretSet) longest() int {
	if len(set.values) == 0 {
		return 0
	}
	return len(set.values[0])
}

// unfinished says how many bytes at the end of s may be the start of a secret.
func (set secretSet) unfinished(s string) int {
	found := 0
	for _, v := range set.values {
		for n := min(len(v)-1, len(s)); n > found; n-- {
			if strings.HasSuffix(s, v[:n]) {
				found = n
				break
			}
		}
	}
	return found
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
		sc.known = secretSet{}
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
	sc.known = secretSet{all, strings.NewReplacer(pairs...)}
}

func (sc *secretScrubber) snapshot() secretSet {
	if sc == nil {
		return secretSet{}
	}
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return sc.known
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
	return sc.snapshot().redact(s)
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
	if set.Own != nil && len(set.Own.TunnelToken) >= 8 {
		secrets = append(secrets, set.Own.TunnelToken)
	}
	for _, c := range set.Computers {
		if len(c.Token) >= 8 {
			secrets = append(secrets, c.Token)
		}
	}
	if set.Phone != nil && len(set.Phone.Push) >= 8 {
		secrets = append(secrets, set.Phone.Push)
	}
	for _, srv := range set.MCPServers {
		for k, v := range srv.Env {
			secrets = append(secrets, secretsIn(k, os.ExpandEnv(v))...)
		}
		for k, v := range srv.Headers {
			secrets = append(secrets, secretsIn(k, os.ExpandEnv(v))...)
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
	if set.Own != nil {
		s.scrubber.addDynamic(set.Own.TunnelToken) // still works after logout, until the tunnel is deleted in Cloudflare
	}
}

func (s *server) configureProtection(set settings) {
	pol := newPathPolicy(set.DenyPaths, set.AllowPaths)
	s.cfgMu.Lock()
	s.policy = pol
	s.askInWindow = onByDefault(set.AskInWindow)
	s.phone = set.Phone
	s.connection = set.connectionID()
	s.cfgMu.Unlock()
	s.secretPending.Store(set.SecretPending)
	s.syncSecrets(set)
}
