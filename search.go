package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	searchTimeout     = 20 * time.Second
	maxSearchVisited  = 100_000
	maxGrepScanned    = 50_000
	maxGrepFileBytes  = 5 << 20
	maxGrepLineRunes  = 500
	defaultMaxResults = 100
	hardMaxResults    = 500
)

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"target":       true,
	".next":        true,
	"vendor":       true,
}

// parseModifiedWithin parses Go durations (e.g. "24h", "30m") plus a day suffix (e.g. "7d").
func parseModifiedWithin(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if rest, ok := strings.CutSuffix(strings.ToLower(s), "d"); ok && rest != "" {
		days, err := strconv.ParseFloat(rest, 64)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("invalid modified_within %q (use e.g. 30m, 24h, 7d)", s)
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid modified_within %q (use e.g. 30m, 24h, 7d)", s)
	}
	return d, nil
}

func clampMaxResults(v float64) int {
	n := int(v)
	if n <= 0 {
		return defaultMaxResults
	}
	return min(n, hardMaxResults)
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteString("...")
	return b.String()
}

type fileMatch struct {
	rel     string
	size    int64
	modTime time.Time
}

func searchFiles(root string, a arguments, pol *pathPolicy) (string, error) {
	m := pol.matcher()
	if m.isDenied(root) {
		return "", errPathBlocked
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("path must be a folder")
	}

	var cutoff time.Time
	if a.ModifiedWithin != "" {
		d, err := parseModifiedWithin(a.ModifiedWithin)
		if err != nil {
			return "", err
		}
		cutoff = time.Now().Add(-d)
	}

	ext := strings.ToLower(strings.TrimSpace(a.Ext))
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}

	pat := strings.ToLower(strings.TrimSpace(a.Pattern))
	isGlob := strings.ContainsAny(pat, "*?[")
	if isGlob {
		if _, err := filepath.Match(pat, "test"); err != nil {
			return "", fmt.Errorf("invalid pattern %q: %w", a.Pattern, err)
		}
	}

	maxResults := clampMaxResults(a.MaxResults)
	deadline := time.Now().Add(searchTimeout)
	visited := 0
	var reason string
	var matches []fileMatch

	logf("SEARCH %s %s", root, strings.TrimSpace(a.Pattern+" "+ext))
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if m.isDenied(path) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != root && d.IsDir() && !a.IncludeIgnored && defaultIgnoredDirs[d.Name()] {
			return filepath.SkipDir
		}
		if time.Now().After(deadline) {
			reason = "reached 20-second search limit"
			return filepath.SkipAll
		}
		visited++
		if visited > maxSearchVisited {
			reason = fmt.Sprintf("reached %d visited entries limit", maxSearchVisited)
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		nameLow := strings.ToLower(d.Name())
		relLow := strings.ToLower(relSlash)
		if ext != "" && strings.ToLower(filepath.Ext(nameLow)) != ext {
			return nil
		}
		if pat != "" {
			if isGlob {
				okName, _ := filepath.Match(pat, nameLow)
				okRel, _ := filepath.Match(pat, relLow)
				if !okName && !okRel {
					return nil
				}
			} else if !strings.Contains(nameLow, pat) && !strings.Contains(relLow, pat) {
				return nil
			}
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if !cutoff.IsZero() && fi.ModTime().Before(cutoff) {
			return nil
		}
		matches = append(matches, fileMatch{rel: relSlash, size: fi.Size(), modTime: fi.ModTime()})
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return "", err
	}
	if len(matches) == 0 {
		if reason != "" {
			return "No matching files found (" + reason + "; narrow path or pattern).", nil
		}
		return "No matching files found.", nil
	}

	// Sort newest first, tie-break alphabetically by relative path.
	slices.SortFunc(matches, func(x, y fileMatch) int {
		if !x.modTime.Equal(y.modTime) {
			if x.modTime.After(y.modTime) {
				return -1
			}
			return 1
		}
		return strings.Compare(x.rel, y.rel)
	})

	total := len(matches)
	truncated := total > maxResults
	if truncated {
		matches = matches[:maxResults]
	}

	var out strings.Builder
	for _, fm := range matches {
		fmt.Fprintf(&out, "%s\t%d B\t%s\n", fm.rel, fm.size, fm.modTime.Format("2006-01-02 15:04"))
	}
	if truncated && reason != "" {
		fmt.Fprintf(&out, "[showing newest %d of %d matches; %s — narrow path, pattern, or ext]", len(matches), total, reason)
	} else if truncated {
		fmt.Fprintf(&out, "[showing newest %d of %d matches — narrow path, pattern, or increase max_results up to %d]", len(matches), total, hardMaxResults)
	} else if reason != "" {
		fmt.Fprintf(&out, "[partial results: %s — narrow path, pattern, or ext]", reason)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func grepFiles(root string, a arguments, pol *pathPolicy) (string, error) {
	if a.Query == "" {
		return "", errors.New("query is missing")
	}
	m := pol.matcher()
	if m.isDenied(root) {
		return "", errPathBlocked
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}

	ignoreCase := true
	if a.IgnoreCase != nil {
		ignoreCase = *a.IgnoreCase
	}
	var matchLine func(line string) bool
	if a.Regex {
		pattern := a.Query
		if ignoreCase {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return "", fmt.Errorf("invalid regex %q: %w", a.Query, err)
		}
		matchLine = re.MatchString
	} else {
		needle := a.Query
		if ignoreCase {
			needle = strings.ToLower(needle)
			matchLine = func(line string) bool { return strings.Contains(strings.ToLower(line), needle) }
		} else {
			matchLine = func(line string) bool { return strings.Contains(line, needle) }
		}
	}

	globPat := strings.ToLower(strings.TrimSpace(a.Glob))
	if globPat != "" {
		if _, err := filepath.Match(globPat, "test"); err != nil {
			return "", fmt.Errorf("invalid glob %q: %w", a.Glob, err)
		}
	}

	ctxLines := min(max(int(a.Context), 0), 5)
	maxResults := clampMaxResults(a.MaxResults)
	deadline := time.Now().Add(searchTimeout)
	scanned := 0
	matchCount := 0
	var reason string
	var out strings.Builder

	scanFile := func(path, rel string) error {
		if m.isDenied(path) {
			return nil
		}
		if globPat != "" {
			ok, _ := filepath.Match(globPat, strings.ToLower(filepath.Base(path)))
			if !ok {
				return nil
			}
		}
		if time.Now().After(deadline) {
			reason = "reached 20-second grep limit"
			return filepath.SkipAll
		}
		scanned++
		if scanned > maxGrepScanned {
			reason = fmt.Sprintf("reached %d files scanned limit", maxGrepScanned)
			return filepath.SkipAll
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || fi.Size() > maxGrepFileBytes {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, maxGrepFileBytes+1))
		if err != nil || len(data) > maxGrepFileBytes {
			return nil
		}
		if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		var hitIdx []int
		hitSet := map[int]bool{}
		for i, line := range lines {
			if matchLine(strings.TrimSuffix(line, "\r")) {
				hitIdx = append(hitIdx, i)
				hitSet[i] = true
				matchCount++
				if matchCount >= maxResults {
					reason = fmt.Sprintf("reached max_results limit of %d", maxResults)
					break
				}
			}
		}
		if len(hitIdx) == 0 {
			return nil
		}
		lastPrinted := -2
		for _, idx := range hitIdx {
			start := max(idx-ctxLines, 0)
			end := min(idx+ctxLines, len(lines)-1)
			if lastPrinted >= 0 && start > lastPrinted+1 && ctxLines > 0 {
				out.WriteString("--\n")
			}
			for j := max(start, lastPrinted+1); j <= end; j++ {
				sep := '-'
				if hitSet[j] {
					sep = ':'
				}
				line := truncateRunes(strings.TrimSuffix(lines[j], "\r"), maxGrepLineRunes)
				fmt.Fprintf(&out, "%s%c%d%c %s\n", rel, sep, j+1, sep, line)
				lastPrinted = j
			}
		}
		if matchCount >= maxResults {
			return filepath.SkipAll
		}
		return nil
	}

	logf("GREP   %s %q", root, a.Query)
	if !info.IsDir() {
		err = scanFile(root, filepath.Base(root))
	} else {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			if m.isDenied(path) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != root && !a.IncludeIgnored && defaultIgnoredDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return nil
			}
			return scanFile(path, filepath.ToSlash(rel))
		})
	}
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return "", err
	}
	if matchCount == 0 {
		if reason != "" {
			return "No matches found (" + reason + "; narrow path or glob).", nil
		}
		return "No matches found.", nil
	}
	if reason != "" {
		fmt.Fprintf(&out, "[stopped: %s — narrow path, query, or glob]", reason)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}
