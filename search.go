package main

import (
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
	maxGrepLineBytes  = 5 << 20 // only the start of a longer line is searched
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

// startFolder follows a link that is searched by name, because WalkDir doesn't. Links inside stay unfollowed.
func startFolder(root string) string {
	if info, err := os.Lstat(root); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		if real, err := realPath(root); err == nil {
			return real // and WalkDir's function checks it
		}
	}
	return root
}

type fileMatch struct {
	rel     string
	size    int64
	modTime time.Time
}

func searchFiles(root string, a arguments, pol *pathPolicy) (string, error) {
	m := pol.matcher()
	if err := m.check(root); err != nil {
		return "", err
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
	root = startFolder(root)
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

var errGrepTime = errors.New("reached 20-second grep limit")

// timedReader stops a search in a big file or on a slow drive.
type timedReader struct {
	io.Reader
	deadline time.Time
}

func (r timedReader) Read(p []byte) (int, error) {
	if time.Now().After(r.deadline) {
		return 0, errGrepTime
	}
	return r.Reader.Read(p)
}

// grepSkips counts what a search left out, so that "no matches" isn't taken for more than it is.
type grepSkips struct {
	big                                             []string
	binary, unreadable, notRegular, links, cutLines int
}

func (k grepSkips) String() string {
	var parts []string
	add := func(n int, one, many string) {
		if n > 0 {
			parts = append(parts, count(n, one, many))
		}
	}
	if n := len(k.big); n > 0 {
		names := strings.Join(k.big[:min(n, 3)], ", ")
		if n > 3 {
			names += ", ..."
		}
		parts = append(parts, fmt.Sprintf("%d over %d MB (%s; give the full path of one to search it)", n, maxGrepFileBytes>>20, names))
	}
	add(k.binary, "binary", "binary")
	add(k.unreadable, "that could not be read", "that could not be read")
	add(k.notRegular, "pipe or device", "pipes or devices")
	add(k.links, "link to a folder", "links to folders")
	add(k.cutLines, "line after its first 5 MB", "lines after their first 5 MB")
	return strings.Join(parts, ", ")
}

func grepFiles(root string, a arguments, pol *pathPolicy) (string, error) {
	if a.Query == "" {
		return "", errors.New("query is missing")
	}
	m := pol.matcher()
	if err := m.check(root); err != nil {
		return "", err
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
	var skipped grepSkips
	var out strings.Builder

	named := !info.IsDir() // a file that is asked for by name is searched whatever its size
	scanFile := func(path, rel string) error {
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
		f, info, err := openChecked(path, m.check)
		if errors.Is(err, errPathBlocked) {
			return nil
		} else if errors.Is(err, errNotOrdinary) {
			skipped.notRegular++
			return nil
		} else if err != nil {
			skipped.unreadable++
			return nil
		}
		defer f.Close()
		if !named && info.Size() > maxGrepFileBytes {
			skipped.big = append(skipped.big, rel)
			return nil
		}
		// line by line, so a file of any size fits in memory
		text, binaryFile, err := textReader(timedReader{f, deadline})
		if binaryFile {
			skipped.binary++
			return nil
		}
		type numbered struct {
			n    int
			line string
		}
		var before []numbered // the last lines that were not printed, for context
		lastPrinted, after := 0, 0
		show := func(sep byte, l numbered) {
			if lastPrinted > 0 && l.n > lastPrinted+1 && ctxLines > 0 {
				out.WriteString("--\n")
			}
			fmt.Fprintf(&out, "%s%c%d%c %s\n", rel, sep, l.n, sep, truncateRunes(l.line, maxGrepLineRunes))
			lastPrinted = l.n
		}
		full := false
		for n := 1; err == nil && (!full || after > 0); n++ {
			var line string
			var cut bool
			if line, cut, err = readLine(text, maxGrepLineBytes); err != nil {
				break
			}
			if cut {
				skipped.cutLines++
			}
			l := numbered{n, line}
			switch {
			case !full && matchLine(line):
				for _, b := range before {
					show('-', b)
				}
				before = before[:0]
				show(':', l)
				after = ctxLines
				matchCount++
				full = matchCount >= maxResults
			case after > 0:
				show('-', l)
				after--
			case ctxLines > 0:
				if len(before) == ctxLines {
					before = before[1:]
				}
				before = append(before, l)
			}
		}
		switch {
		case full:
			reason = fmt.Sprintf("reached max_results limit of %d", maxResults)
			return filepath.SkipAll
		case errors.Is(err, errGrepTime):
			reason = err.Error()
			return filepath.SkipAll
		case err != nil && err != io.EOF:
			skipped.unreadable++
		}
		return nil
	}

	logf("GREP   %s %q", root, a.Query)
	if named {
		err = scanFile(root, filepath.Base(root))
	} else {
		root = startFolder(root)
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			// scanFile checks ordinary files, and checking takes most of the time on Windows
			if (werr != nil || d.Type() != 0) && m.isDenied(path) {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if werr != nil {
				skipped.unreadable++
				return nil
			}
			if !d.IsDir() && d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 { // folders in OneDrive are irregular too, but no links
				if to, err := os.Stat(path); err == nil && to.IsDir() {
					skipped.links++
					return nil
				}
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
	notSearched := ""
	if list := skipped.String(); list != "" {
		notSearched = "[not searched: " + list + "]"
	}
	if matchCount == 0 {
		result := "No matches found."
		if reason != "" {
			result = "No matches found (" + reason + "; narrow path or glob)."
		}
		return strings.TrimSpace(result + "\n" + notSearched), nil
	}
	if reason != "" {
		fmt.Fprintf(&out, "[stopped: %s — narrow path, query, or glob]\n", reason)
	}
	out.WriteString(notSearched)
	return strings.TrimRight(out.String(), "\n"), nil
}
