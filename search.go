package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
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
	maxGrepFileBytes  = 5 << 20
	maxGrepLineBytes  = 5 << 20 // only the start of a longer line is searched
	maxGrepLineRunes  = 500
	defaultMaxResults = 100
	hardMaxResults    = 500
)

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
	total := 0
	var matches []fileMatch
	newest := func() { // newest first
		slices.SortFunc(matches, func(x, y fileMatch) int {
			return cmp.Or(y.modTime.Compare(x.modTime), strings.Compare(x.rel, y.rel))
		})
		matches = matches[:min(len(matches), maxResults)]
	}

	logf("SEARCH %s %s", root, strings.TrimSpace(a.Pattern+" "+ext))
	w := walk{policy: m, all: a.IncludeIgnored, deadline: time.Now().Add(searchTimeout)}
	err = w.files(root, func(f foundFile) func() bool {
		nameLow := strings.ToLower(f.Name())
		relLow := strings.ToLower(f.rel)
		if ext != "" && filepath.Ext(nameLow) != ext {
			return nil
		}
		if pat != "" {
			if isGlob {
				okName, _ := filepath.Match(pat, nameLow)
				okRel, _ := filepath.Match(pat, relLow)
				if !okName && !okRel {
					return nil
				}
			} else if !strings.Contains(relLow, pat) {
				return nil
			}
		}
		if _, blocked := m.entry(f.in, f); blocked {
			return nil
		}
		fi, err := f.Info()
		if err != nil || !cutoff.IsZero() && fi.ModTime().Before(cutoff) {
			return nil
		}
		return func() bool {
			matches = append(matches, fileMatch{rel: f.rel, size: fi.Size(), modTime: fi.ModTime()})
			if total++; len(matches) >= 10_000 { // so that they fit in memory
				newest()
			}
			return true
		}
	})
	if err != nil {
		return "", err
	}
	unfinished := w.unfinished(root)
	if total == 0 {
		var skipped []string
		if n := len(w.unreadable); n > 0 {
			skipped = append(skipped, fmt.Sprintf("%s (%s)", count(n, "folder that could not be read", "folders that could not be read"), firstNames(w.unreadable, 3)))
		}
		if w.ignored > 0 {
			skipped = append(skipped, ignoredNote(w.ignored))
		}
		result := "No matching files found."
		if unfinished != "" {
			result = "No match so far. " + unfinished
		}
		if len(skipped) > 0 {
			result += "\n[not searched: " + strings.Join(skipped, ", ") + "]"
		}
		return result, nil
	}

	newest()
	var out strings.Builder
	for _, fm := range matches {
		fmt.Fprintf(&out, "%s\t%d B\t%s\n", fm.rel, fm.size, fm.modTime.Format("2006-01-02 15:04"))
	}
	if total > len(matches) {
		fmt.Fprintf(&out, "[showing newest %d of %d matches — narrow path, pattern, or increase max_results up to %d]\n", len(matches), total, hardMaxResults)
	}
	if unfinished != "" {
		fmt.Fprintf(&out, "[there may be more matches. %s]", unfinished)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func linkToFolder(f foundFile) bool {
	if f.Type()&(os.ModeSymlink|os.ModeIrregular) == 0 {
		return false
	}
	to, err := os.Stat(f.path)
	return err == nil && to.IsDir()
}

func ignoredNote(n int) string {
	return count(n, "folder", "folders") + " of dependencies or build files, such as node_modules (set include_ignored to search them too)"
}

var errGrepTime = errors.New("the time is up")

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
	ignored                                         int // folders
}

func (k *grepSkips) add(o grepSkips) {
	k.big = append(k.big, o.big...)
	k.binary += o.binary
	k.unreadable += o.unreadable
	k.notRegular += o.notRegular
	k.links += o.links
	k.cutLines += o.cutLines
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
	if k.ignored > 0 {
		parts = append(parts, ignoredNote(k.ignored))
	}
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
	w := walk{policy: m, all: a.IncludeIgnored, deadline: time.Now().Add(searchTimeout)}
	matchCount := 0
	var skipped grepSkips
	var out strings.Builder

	named := !info.IsDir() // a file that is asked for by name is searched whatever its size
	type result struct {
		out     strings.Builder
		matches int
		skipped grepSkips
		timeUp  bool
	}
	// scanFile stops after limit matches. place is from entry, or "".
	scanFile := func(path, rel, place string, limit int) *result {
		var r result
		if globPat != "" {
			ok, _ := filepath.Match(globPat, strings.ToLower(filepath.Base(path)))
			if !ok {
				return &r
			}
		}
		f, info, err := m.openFound(path, place, m.check)
		if errors.Is(err, errPathBlocked) {
			return &r
		} else if errors.Is(err, errNotOrdinary) {
			r.skipped.notRegular++
			return &r
		} else if err != nil {
			r.skipped.unreadable++
			return &r
		}
		defer f.Close()
		if !named && info.Size() > maxGrepFileBytes {
			r.skipped.big = append(r.skipped.big, rel)
			return &r
		}
		// line by line, so a file of any size fits in memory
		text, binaryFile, err := textReader(timedReader{f, w.deadline})
		if binaryFile {
			r.skipped.binary++
			return &r
		}
		type numbered struct {
			n    int
			line string
		}
		var before []numbered // the last lines that were not printed, for context
		lastPrinted, after := 0, 0
		show := func(sep byte, l numbered) {
			if lastPrinted > 0 && l.n > lastPrinted+1 && ctxLines > 0 {
				r.out.WriteString("--\n")
			}
			fmt.Fprintf(&r.out, "%s%c%d%c %s\n", rel, sep, l.n, sep, truncateRunes(l.line, maxGrepLineRunes))
			lastPrinted = l.n
		}
		for n := 1; err == nil && (r.matches < limit || after > 0); n++ {
			var line string
			var cut bool
			if line, cut, err = readLine(text, maxGrepLineBytes); err != nil {
				break
			}
			if cut {
				r.skipped.cutLines++
			}
			l := numbered{n, line}
			switch {
			case r.matches < limit && matchLine(line):
				for _, b := range before {
					show('-', b)
				}
				before = before[:0]
				show(':', l)
				after = ctxLines
				r.matches++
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
		if r.timeUp = errors.Is(err, errGrepTime); !r.timeUp && err != nil && err != io.EOF {
			r.skipped.unreadable++
		}
		return &r
	}
	// use adds the result of a file and reports whether to go on.
	use := func(r *result) bool {
		skipped.add(r.skipped)
		matchCount += r.matches
		out.WriteString(r.out.String())
		return matchCount < maxResults && !(r.timeUp && w.timeUp())
	}

	logf("GREP   %s %q", root, a.Query)
	if named {
		use(scanFile(root, filepath.Base(root), "", maxResults))
	} else {
		err = w.files(root, func(f foundFile) func() bool {
			place, blocked := m.entry(f.in, f)
			if blocked {
				return nil
			}
			if f.Type()&^os.ModeIrregular != 0 {
				place = "" // so that openChecked looks first, because opening a device can already do something
			}
			var r *result
			if linkToFolder(f) {
				r = &result{skipped: grepSkips{links: 1}}
			} else {
				r = scanFile(f.path, f.rel, place, maxResults)
			}
			return func() bool {
				if left := maxResults - matchCount; r.matches > left {
					r = scanFile(f.path, f.rel, place, left)
				}
				return use(r)
			}
		})
	}
	if err != nil {
		return "", err
	}
	skipped.unreadable += len(w.unreadable)
	unfinished := w.unfinished(root)
	if named && w.stopped != "" {
		unfinished = "The search stopped " + w.stopped + ", before the end of this file, so search it with a command instead."
	}
	if matchCount == 0 {
		skipped.ignored = w.ignored
	}
	notSearched := ""
	if list := skipped.String(); list != "" {
		notSearched = "[not searched: " + list + "]"
	}
	if matchCount == 0 {
		result := "No matches found."
		if unfinished != "" {
			result = "No match so far. " + unfinished
		}
		return strings.TrimSpace(result + "\n" + notSearched), nil
	}
	if matchCount >= maxResults {
		fmt.Fprintf(&out, "[stopped: reached max_results limit of %d — narrow path, query, or glob]\n", maxResults)
	} else if unfinished != "" {
		fmt.Fprintf(&out, "[there may be more matches. %s]\n", unfinished)
	}
	out.WriteString(notSearched)
	return strings.TrimRight(out.String(), "\n"), nil
}
