package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// names gives the file names in a result, without sizes and dates.
func names(result string) string {
	var out []string
	for line := range strings.Lines(result) {
		name, _, _ := strings.Cut(strings.TrimSpace(line), "\t")
		out = append(out, strings.TrimSuffix(name, ":1: needle"))
	}
	return strings.Join(out, " ")
}

func TestSearchKeepsPathRules(t *testing.T) {
	home := tempHome(t)
	for _, name := range []string{
		".ssh/id", ".ssh/open/yes.txt", ".geminipc.json", ".geminipc.json.old", ".cloudflared/cert.pem", ".aws/key", ".aws/deep/no.txt",
		"Private Things/deep/no.txt", "Private Things 2/yes.txt", "work/yes.txt",
	} {
		put(t, filepath.Join(home, filepath.FromSlash(name)), "needle")
	}
	deny := filepath.Join(home, "Private Things")
	if normalizeCaseForFS("A") == "a" {
		deny = filepath.Join(home, "PRIVATE things")
	}
	s := startServer(t)
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{deny, filepath.Join(home, ".aws", "deep")}, AllowPaths: []string{filepath.Join(home, ".ssh", "open"), filepath.Join(home, ".aws")}})
	// links inside links, to a blocked folder and to one that holds blocked files
	links := filepath.Join(home, "work", "links")
	put(t, filepath.Join(links, "yes.txt"), "needle")
	linkFolder(t, filepath.Join(home, ".ssh"), filepath.Join(links, "ssh"))
	linkFolder(t, home, filepath.Join(links, "home"))
	linkFolder(t, links, filepath.Join(home, "around"))

	all := "Private Things 2/yes.txt work/yes.txt work/links/yes.txt .aws/key"
	search := func(folder string) (string, string) {
		found := names(callTool(t, s, "search_files", object{"path": folder, "include_ignored": true}))
		grep, _, _ := strings.Cut(callTool(t, s, "grep_files", object{"path": folder, "query": "needle", "include_ignored": true}), "\n[")
		return found, names(grep)
	}
	starts := []string{home, filepath.Join(links, "home"), filepath.Join(home, "around", "home")}
	if normalizeCaseForFS("A") == "a" {
		starts = append(starts, strings.ToUpper(home), strings.ToLower(home))
	}
	for _, start := range starts {
		found, grep := search(start)
		if grep != all {
			t.Errorf("grep_files in %s: %s", start, grep)
		}
		// of the links, only those to places that aren't blocked are shown
		for _, name := range []string{"Private Things 2/yes.txt", "work/links/yes.txt", ".aws/key", "around", "work/links/home"} {
			if !strings.Contains(found, name) {
				t.Errorf("search_files in %s misses %s: %s", start, name, found)
			}
		}
		for _, name := range []string{"links/ssh", "no.txt", "geminipc", ".ssh", "cert"} {
			if strings.Contains(found, name) {
				t.Errorf("search_files in %s shows %s: %s", start, name, found)
			}
		}
		list := callTool(t, s, "list_files", object{"path": start})
		if strings.Contains(list, "geminipc") || strings.Contains(list, ".ssh") || strings.Contains(list, "Private Things/") || !strings.Contains(list, "Private Things 2/\n") {
			t.Errorf("list_files in %s: %s", start, list)
		}
	}
	// allowPaths in a blocked folder works from there, and denyPaths in an allowed one still count
	if found, grep := search(filepath.Join(home, ".ssh", "open")); found != "yes.txt" || grep != "yes.txt" {
		t.Error(found, grep)
	}
	if found, grep := search(filepath.Join(home, ".aws")); found != "key" || grep != "key" {
		t.Error(found, grep)
	}
	if got := callTool(t, s, "search_files", object{"path": filepath.Join(links, "ssh")}); got != "Error: "+errPathBlocked.Error() {
		t.Error(got)
	}
}

// Between finding a folder and reading it, it or its parent can be replaced by a link.
func TestFolderBecomesLink(t *testing.T) {
	home, dir := tempHome(t), t.TempDir()
	put(t, filepath.Join(home, ".ssh", "x.txt"), "hidden")
	put(t, filepath.Join(home, "ok.txt"), "fine")
	put(t, filepath.Join(dir, "a", ".ssh", "x.txt"), "fine")
	put(t, filepath.Join(dir, "a", "x.txt"), "fine")
	m := newPathPolicy(nil, nil).matcher()
	a := filepath.Join(dir, "a")
	place, err := canonicalPath(a)
	if err != nil {
		t.Fatal(err)
	}
	before, err := m.list(a, place)
	if err != nil || before.place != place || len(before.entries) != 2 {
		t.Fatal(before, err)
	}
	sub, blocked := m.entry(before, before.entries[0])
	if blocked || sub == "" {
		t.Fatal(sub, blocked)
	}
	file := filepath.Join(a, ".ssh", "x.txt")
	if f, _, err := m.openFound(file, sub+string(filepath.Separator)+"x.txt", m.check); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}

	os.RemoveAll(a)
	linkFolder(t, home, a)
	if in, err := m.list(filepath.Join(a, ".ssh"), sub); err != errPathBlocked {
		t.Error(in, err)
	}
	if _, _, err := m.openFound(file, sub+string(filepath.Separator)+"x.txt", m.check); err != errPathBlocked {
		t.Error(err)
	}
	// without a place that is certain, everything is resolved
	for _, place := range []string{place, ""} {
		in, err := m.list(a, place)
		if err != nil || in.place != "" {
			t.Fatal(in, err)
		}
		for _, d := range in.entries {
			if _, blocked := m.entry(in, d); blocked != (d.Name() == ".ssh") {
				t.Errorf("%s: %v", d.Name(), blocked)
			}
		}
	}
	// also when the link is gone again by the time the entries are checked
	in, _ := m.list(a, place)
	os.Remove(a)
	put(t, filepath.Join(a, ".ssh", "x.txt"), "fine")
	for _, d := range in.entries {
		if _, blocked := m.entry(in, d); blocked != (d.Name() == ".ssh") {
			t.Errorf("%s: %v", d.Name(), blocked)
		}
	}
}

func TestSearchOrderAndEarlyStop(t *testing.T) {
	defer func(d time.Duration, n int) { searchTimeout, maxSearchEntries = d, n }(searchTimeout, maxSearchEntries)
	tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	for i := range 100 {
		put(t, filepath.Join(dir, "AppData", "Local", fmt.Sprint(i), "a.txt"), "needle")
		put(t, filepath.Join(dir, "node_modules", fmt.Sprint(i), "a.txt"), "needle")
	}
	put(t, filepath.Join(dir, "Zoo", "deep", "a.txt"), "needle")
	put(t, filepath.Join(dir, "Zoo", ".cache", "a.txt"), "needle")

	grep := object{"path": dir, "query": "needle", "max_results": 2}
	if got := callTool(t, s, "grep_files", grep); !strings.HasPrefix(got, "Zoo/deep/a.txt:1: needle\nZoo/.cache/a.txt:1: needle\n[stopped: reached max_results limit of 2") {
		t.Error(got)
	}
	if got := callTool(t, s, "search_files", object{"path": dir, "ext": "pdf"}); got != "No matching files found.\n[not searched: 1 folder of dependencies or build files, such as node_modules (set include_ignored to search them too)]" {
		t.Error(got)
	}
	if got := callTool(t, s, "grep_files", object{"path": dir, "query": "needle", "max_results": 500, "include_ignored": true}); strings.Count(got, "needle") != 202 || strings.Contains(got, "[") {
		t.Error(got)
	}

	maxSearchEntries = 20
	stopped := "The search stopped after 20 files and folders, before it finished these folders in " + dir + ": AppData. Search again with path set to the most likely one."
	if got := callTool(t, s, "search_files", object{"path": dir, "pattern": "a.txt"}); names(got) != "Zoo/.cache/a.txt Zoo/deep/a.txt [there may be more matches. "+stopped+"]" &&
		names(got) != "Zoo/deep/a.txt Zoo/.cache/a.txt [there may be more matches. "+stopped+"]" {
		t.Error(got)
	}
	if got := callTool(t, s, "search_files", object{"path": dir, "pattern": "nothing"}); !strings.HasPrefix(got, "No match so far. "+stopped) {
		t.Error(got)
	}
	searchTimeout = -time.Second
	for _, tool := range []string{"search_files", "grep_files"} {
		if got := callTool(t, s, tool, object{"path": dir, "pattern": "a.txt", "query": "needle"}); !strings.HasPrefix(got, "No match so far. The search stopped after -1s, before ") {
			t.Error(got)
		}
	}
}

func TestSearchUnreadableFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder that this user can't read")
	}
	tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	put(t, filepath.Join(dir, "Downloads", "a.pdf"), "")
	os.Chmod(filepath.Join(dir, "Downloads"), 0)
	defer os.Chmod(filepath.Join(dir, "Downloads"), 0o755)
	if got := callTool(t, s, "search_files", object{"path": dir}); got != "No matching files found.\n[not searched: 1 folder that could not be read (Downloads)]" {
		t.Error(got)
	}
	if got := callTool(t, s, "search_files", object{"path": filepath.Join(dir, "Downloads")}); !strings.HasPrefix(got, "Error: ") {
		t.Error(got)
	}
}

func TestSearchLast(t *testing.T) {
	top := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	project := filepath.Join(top, "home", "me", "project")
	for _, name := range []string{"bin", "dev", "go", "lib", "run", "system", "windows", "pkg", "Documents"} {
		if searchLast(project, name) {
			t.Error("a user's own folder is searched last:", name)
		}
	}
	for _, name := range []string{".cache", "AppData", "node_modules", "Program Files"} {
		if !searchLast(project, name) {
			t.Error(name)
		}
	}
	if !searchLast(top, "Windows") || !searchLast(top, "usr") || !searchLast(filepath.Join(project, "go"), "pkg") {
		t.Error("program folders are searched first")
	}
	if searchLast(project, "Library") != (runtime.GOOS == "darwin") {
		t.Error("Library")
	}
}

// On a slow drive, 64 files can take much longer than the time that is left.
func TestSearchStopsOnSlowDrive(t *testing.T) {
	dir := t.TempDir()
	for i := range 64 {
		put(t, filepath.Join(dir, "Downloads", fmt.Sprint(i)), "")
	}
	w := walk{deadline: time.Now().Add(500 * time.Millisecond)}
	var looked, used atomic.Int32
	err := w.files(dir, func(foundFile) func() bool {
		looked.Add(1)
		time.Sleep(200 * time.Millisecond)
		return func() bool { used.Add(1); return true }
	})
	if err != nil || looked.Load() == 64 || used.Load() == 0 || w.stopped == "" || len(w.left) != 1 || w.left[0] != "Downloads" {
		t.Error(err, looked.Load(), used.Load(), w.stopped, w.left)
	}
}
