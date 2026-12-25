package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// moves makes the argument from pairs of from and to.
func moves(paths ...string) (list []object) {
	for i := 0; i < len(paths); i += 2 {
		list = append(list, object{"from": paths[i], "to": paths[i+1]})
	}
	return list
}

// tree gives everything in a folder, with the contents of files.
func tree(t *testing.T, root string) string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			out = append(out, rel+"/")
		} else if data, err := os.ReadFile(path); err == nil {
			out = append(out, rel+"="+string(data))
		} else {
			out = append(out, rel+"?")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, " ")
}

func undoLast(t *testing.T, s *server) string {
	t.Helper()
	entries := s.undo.list()
	if len(entries) == 0 {
		t.Fatal("nothing to undo")
	}
	msg, err := s.undo.revert(entries[0].ID)
	if err != nil {
		return "Error: " + err.Error()
	}
	return msg
}

// apart makes a folder another drive.
func apart(t *testing.T, dir string) {
	t.Helper()
	dir, err := canonicalPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(from, to string) error {
		if within(normalizeCaseForFS(from), []string{dir}) != within(normalizeCaseForFS(to), []string{dir}) {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: errOtherDrive}
		}
		return old(from, to)
	}
}

func TestMoveThousandPhotos(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "Pictures")
	var list []object
	for i := range 1000 {
		name := fmt.Sprintf("IMG_%04d.jpg", i)
		put(t, filepath.Join(dir, name), name)
		list = append(list, object{"from": name, "to": fmt.Sprintf("%d/", 2015+i%10)})
	}
	before := tree(t, dir)
	log := logged(t)
	began := time.Now()
	got := callTool(t, s, "move_file", object{"path": "~/Pictures", "moves": list})
	took := time.Since(began)
	t.Logf("1000 moves: %v", took)
	if want := "Moved all 1000 (#u1). New folders: 2015, 2016, 2017, 2018, 2019, 2020, 2021, 2022, 2023, 2024"; got != want {
		t.Error(got)
	}
	if took > 30*time.Second {
		t.Errorf("took %v", took)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "2016", "IMG_0021.jpg")); string(data) != "IMG_0021.jpg" {
		t.Errorf("got %q", data)
	}
	if text := log(); strings.Count(text, " -> ") != 1000 {
		t.Errorf("%d moves in the log", strings.Count(text, " -> "))
	}
	if len(s.undo.list()) != 1 {
		t.Error("not one step")
	}
	began = time.Now()
	if got := undoLast(t, s); !strings.HasPrefix(got, "moved back 1000 files") {
		t.Error(got)
	}
	t.Logf("undo: %v", time.Since(began))
	if tree(t, dir) != before {
		t.Error("not as before")
	}
}

func TestMoveTargets(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	reset := func() string {
		os.RemoveAll(dir)
		put(t, filepath.Join(dir, "a.txt"), "a")
		put(t, filepath.Join(dir, "b.txt"), "b")
		put(t, filepath.Join(dir, "sub", "c.txt"), "c")
		return tree(t, dir)
	}
	for name, x := range map[string]struct {
		moves []object
		want  string
	}{
		"rename":              {moves("a.txt", "x.txt"), "b.txt=b sub/ sub/c.txt=c x.txt=a"},
		"new folder":          {moves("a.txt", "new/deep/"), "b.txt=b new/ new/deep/ new/deep/a.txt=a sub/ sub/c.txt=c"},
		"new folder and name": {moves("a.txt", "new/x.txt"), "b.txt=b new/ new/x.txt=a sub/ sub/c.txt=c"},
		"existing folder":     {moves("a.txt", "sub"), "b.txt=b sub/ sub/a.txt=a sub/c.txt=c"},
		"folder":              {moves("sub", "other"), "a.txt=a b.txt=b other/ other/c.txt=c"},
		"folder with slash":   {moves("sub/", "new/"), "a.txt=a b.txt=b new/ new/sub/ new/sub/c.txt=c"},
		"up":                  {moves("sub/c.txt", "."), "a.txt=a b.txt=b c.txt=c sub/"},
		"full and home":       {moves(filepath.Join(dir, "a.txt"), "~/work/sub/"), "b.txt=b sub/ sub/a.txt=a sub/c.txt=c"},
		"swap":                {moves("a.txt", "tmp", "b.txt", "a.txt", "tmp", "b.txt"), "a.txt=b b.txt=a sub/ sub/c.txt=c"},
		"file, then folder":   {moves("a.txt", "sub/", "sub", "done/"), "b.txt=b done/ done/sub/ done/sub/a.txt=a done/sub/c.txt=c"},
	} {
		before := reset()
		got := callTool(t, s, "move_file", object{"path": dir, "moves": x.moves})
		if now := tree(t, dir); now != x.want || !strings.HasPrefix(got, "Moved ") {
			t.Errorf("%s: %s\ngot  %s\nwant %s", name, got, now, x.want)
			continue
		}
		if msg := undoLast(t, s); tree(t, dir) != before {
			t.Errorf("%s: after undo (%s): %s", name, msg, tree(t, dir))
		}
	}
}

func TestMoveFailures(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	for _, name := range []string{"a.txt", "b.txt", "x/same.txt", "y/same.txt", "taken/b.txt", "folder/f.txt", "taken/folder/g.txt"} {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), name)
	}
	if err := os.Link(filepath.Join(dir, "a.txt"), filepath.Join(dir, "hard.txt")); err != nil {
		t.Log(err)
		put(t, filepath.Join(dir, "hard.txt"), "a.txt")
	}
	before := tree(t, dir)
	got := callTool(t, s, "move_file", object{"path": dir, "moves": moves(
		"missing.txt", "new1/", "b.txt", "taken/", "x/same.txt", "all/", "y/same.txt", "all/", "folder", "taken/", "folder", "folder/in/", "a.txt", "hard.txt", "a.txt", "a.txt", "a.txt", "last.txt")})
	for _, want := range []string{
		"Error: moved 2 of 9 (#u1). Only these were not moved:\n#1 missing.txt: there is no such file or folder: ", "#2 b.txt: there is already a file ", "#4 y/same.txt: this call already moved another file to ",
		"#5 folder: there is already a folder ", "#6 folder: a folder can't be moved into itself", "#7 a.txt: there is already a file ", "#8 a.txt: it is already there",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if there(filepath.Join(dir, "new1")) || there(filepath.Join(dir, "folder", "in")) || !there(filepath.Join(dir, "last.txt")) || !there(filepath.Join(dir, "all", "same.txt")) {
		t.Error(tree(t, dir))
	}

	// undo leaves what is in the way alone, and can be used again
	put(t, filepath.Join(dir, "a.txt"), "recreated")
	if got := undoLast(t, s); !strings.HasPrefix(got, "Error: moved back 1 of 2 (#u1).") || !strings.Contains(got, "something else is at ") {
		t.Error(got)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(data) != "recreated" {
		t.Error("undo replaced a file")
	}
	os.Remove(filepath.Join(dir, "a.txt"))
	if got := undoLast(t, s); !strings.HasPrefix(got, "moved back 1 ") || tree(t, dir) != before {
		t.Errorf("%s\n%s", got, tree(t, dir))
	}
	if len(s.undo.list()) != 0 {
		t.Error("still in the list")
	}

	for want, args := range map[string]object{
		"moves is missing":               {"path": dir},
		"moves is empty":                 {"moves": []object{}},
		"#2 in moves has no from":        {"path": dir, "moves": []object{{"from": "a.txt", "to": "z.txt"}, {"to": "b"}}},
		"moves has to be a list":         {"moves": "a.txt"},
		"nothing was moved: there is no": {"path": dir, "moves": moves("nope", "z")},
		"it can't be moved as a whole":   {"moves": moves(home, "z")},
	} {
		put(t, filepath.Join(home, ".geminipc.json"), "{}")
		if got := callTool(t, s, "move_file", args); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, want) {
			t.Errorf("%v: %s", args, got)
		}
	}
	if tree(t, dir) != before || len(s.undo.list()) != 0 {
		t.Error("something changed")
	}
}

func TestMoveOverwrite(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "x/a.txt", "x/dir/z.txt", "dir/y.txt"} {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), "old "+name)
	}
	before := tree(t, dir)
	got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a.txt", "x/")})
	if data, _ := os.ReadFile(filepath.Join(dir, "x", "a.txt")); string(data) != "old a.txt" || !strings.Contains(got, "The file that was there is now "+s.undo.list()[0].moves[0].old) {
		t.Errorf("%s: %q", got, data)
	}
	if msg := undoLast(t, s); tree(t, dir) != before {
		t.Errorf("%s\n%s", msg, tree(t, dir))
	}
	// what this call moved or could not move away is never replaced, and neither is a folder
	got = callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a.txt", "new.txt", "b.txt", "new.txt", "b.txt", "missing/../dir/y.txt/no", "c.txt", "b.txt", "dir", "x")})
	for _, want := range []string{"moved 1 of 5", "#2 b.txt: this call already moved another", "#3 b.txt: ", "#4 c.txt: ", "should have been moved away first", "#5 dir: there is already a folder"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if msg := undoLast(t, s); tree(t, dir) != before {
		t.Errorf("%s\n%s", msg, tree(t, dir))
	}

	// when the move itself fails, the old file comes back
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(from, to string) error {
		if filepath.Base(from) == "a.txt" && filepath.Base(to) == "a.txt" {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: os.ErrPermission}
		}
		return old(from, to)
	}
	if got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a.txt", "x/")}); !strings.Contains(got, "nothing was moved: no permission") || tree(t, dir) != before {
		t.Errorf("%s\n%s", got, tree(t, dir))
	}
	if left, _ := os.ReadDir(filepath.Join(home, ".geminipc-trash")); len(left) != 0 {
		t.Errorf("left in the trash: %v", left)
	}
}

func TestMoveRespectsBlockedPaths(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	in := func(names ...string) string { return filepath.Join(append([]string{home}, names...)...) }
	put(t, in(".ssh", "id_rsa"), "key")
	put(t, in(".geminipc.json"), "{}")
	put(t, in("ok.txt"), "ok")
	put(t, in("private", "p.txt"), "p")
	put(t, in("holds", "inner", "private", "p.txt"), "p")
	put(t, in("other", "gh", "hosts.yml"), "token")
	linkFolder(t, in(".ssh"), in("link"))
	linkFolder(t, in("holds"), in("link to holds"))
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{in("private"), in("holds", "inner", "private")}})
	before := tree(t, home)
	pairs := []string{
		in(".ssh", "id_rsa"), in("x"), in(".ssh"), in("x"), in(".geminipc.json"), in("x"), in("link", "id_rsa"), in("x"), in("link"), in("x"), in("private", "p.txt"), in("x"),
		in("ok.txt"), in(".ssh") + "/", in("ok.txt"), in(".ssh"), in("ok.txt"), in("link") + "/", in("ok.txt"), in("link", "new", "x"), in("ok.txt"), in("private", "new.txt"),
		in("ok.txt"), in(".geminipc.json"), in("ok.txt"), in(".geminipc.json.tmp"), in("ok.txt"), in(".geminipc.log"),
		in("holds"), in("x"), in("holds", "inner"), in("x"), in("link to holds"), in("x"), // gh would become ~/.config/gh
		in("other"), in(".config"),
	}
	if runtime.GOOS != "linux" {
		pairs = append(pairs, in("ok.txt"), in(".SSH", "x"), in("PRIVATE", "P.TXT"), in("x"))
	}
	if runtime.GOOS == "windows" {
		pairs = append(pairs, in("ok.txt"), in("ok.txt:stream"), in("ok.txt"), in(".ssh ", "x"), in("ok.txt"), `\\localhost\`+home[:1]+`$`+in(".ssh", "x")[2:], `\\?\`+in(".ssh", "id_rsa"), in("x"))
	}
	for i := 0; i < len(pairs); i += 2 {
		for _, overwrite := range []bool{false, true} {
			got := callTool(t, s, "move_file", object{"moves": moves(pairs[i], pairs[i+1]), "overwrite": overwrite})
			if !strings.HasPrefix(got, "Error: nothing was moved: ") || !strings.Contains(got, "geminipc blocks") && !strings.Contains(got, "geminipc can't use this path") {
				t.Errorf("%s -> %s: %s", pairs[i], pairs[i+1], got)
			}
		}
	}
	if now := tree(t, home); now != before || len(s.undo.list()) != 0 {
		t.Errorf("something changed:\n%s\n%s", before, now)
	}
}

func TestMoveLinks(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	in := func(names ...string) string { return filepath.Join(append([]string{home}, names...)...) }
	put(t, in("real", "a.txt"), "a")
	put(t, in("b.txt"), "b")
	linkFolder(t, in("real"), in("link"))
	// through the link, and then the link itself
	if got := callTool(t, s, "move_file", object{"moves": moves(in("b.txt"), in("link")+"/", in("link"), in("new", "link2"))}); !strings.HasPrefix(got, "Moved all 2") {
		t.Fatal(got)
	}
	if target, err := os.Readlink(in("new", "link2")); err != nil || !there(in("real", "b.txt")) || !there(in("real", "a.txt")) {
		t.Error(target, err)
	}
	if got := undoLast(t, s); !there(in("b.txt")) || there(in("new")) || !there(in("link", "a.txt")) {
		t.Error(got)
	}
	// undo doesn't follow a link that was put there later
	callTool(t, s, "move_file", object{"moves": moves(in("real", "a.txt"), in("dir", "a.txt"))})
	os.Rename(in("real"), in("moved away"))
	put(t, in("elsewhere", "x"), "")
	linkFolder(t, in("elsewhere"), in("real"))
	if got := undoLast(t, s); !strings.Contains(got, "has become a link") || there(in("elsewhere", "a.txt")) || !there(in("dir", "a.txt")) {
		t.Error(got)
	}
}

// On Windows and Mac a.txt and A.txt are the same file.
func TestMoveChangesCapitalLetters(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	put(t, filepath.Join(dir, "Photo.JPG"), "p")
	put(t, filepath.Join(dir, "album", "x.txt"), "x")
	before := tree(t, dir)
	from := "Photo.JPG"
	if runtime.GOOS == "windows" {
		from = "photo.jpg" // undo brings the real name back
	}
	if got := callTool(t, s, "move_file", object{"path": dir, "moves": moves(from, "photo.jpg", "album", "Album")}); runtime.GOOS != "linux" && !strings.HasPrefix(got, "Moved all 2") {
		t.Error(got)
	}
	if now := tree(t, dir); now != "Album/ Album/x.txt=x photo.jpg=p" {
		t.Error(now)
	}
	if got := undoLast(t, s); tree(t, dir) != before {
		t.Errorf("%s: %s", got, tree(t, dir))
	}
}

func TestMoveToOtherDrive(t *testing.T) {
	home := tempHome(t)
	other := filepath.Join(home, "drive")
	if real := os.Getenv("GEMINIPC_TEST_OTHER_DRIVE"); real != "" {
		var err error
		if other, err = os.MkdirTemp(real, "geminipc-test-*"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(other) })
	} else {
		put(t, filepath.Join(other, "x"), "")
		os.Remove(filepath.Join(other, "x"))
		apart(t, other)
	}
	s := startServer(t)
	dir := filepath.Join(home, "work")
	put(t, filepath.Join(dir, "a.txt"), "a")
	put(t, filepath.Join(dir, "sub", "deep", "b.txt"), "b")
	put(t, filepath.Join(other, "in", "a.txt"), "old")
	when := time.Now().Add(-1000 * time.Hour).Truncate(time.Second)
	os.Chtimes(filepath.Join(dir, "sub", "deep", "b.txt"), when, when)
	before, beforeOther := tree(t, dir), tree(t, other)
	got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a.txt", filepath.Join(other, "in"), "sub", filepath.Join(other, "new")+"/")})
	if now := tree(t, other); now != "in/ in/a.txt=a new/ new/sub/ new/sub/deep/ new/sub/deep/b.txt=b" || tree(t, dir) != "" {
		t.Fatalf("%s\n%s\n%s", got, now, tree(t, dir))
	}
	if info, err := os.Stat(filepath.Join(other, "new", "sub", "deep", "b.txt")); err != nil || !info.ModTime().Equal(when) {
		t.Error("the time changed", err)
	}
	if msg := undoLast(t, s); tree(t, dir) != before || tree(t, other) != beforeOther {
		t.Errorf("%s\n%s\n%s", msg, tree(t, dir), tree(t, other))
	}
}

// A program may change files while they are copied. No version of them may be lost.
func TestMoveKeepsWhatChangedWhileCopying(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir, other := filepath.Join(home, "work"), filepath.Join(home, "drive")
	put(t, filepath.Join(dir, "single.txt"), "old")
	put(t, filepath.Join(dir, "sub", "a.txt"), "old")
	put(t, filepath.Join(dir, "sub", "b.txt"), "old")
	put(t, filepath.Join(other, "single.txt"), "there before")
	apart(t, other)
	apartOnly := rename
	rename = func(from, to string) error {
		if strings.HasSuffix(from, ".part") {
			name := "single.txt"
			if strings.HasPrefix(filepath.Base(from), "sub") {
				name = filepath.Join("sub", "a.txt")
			}
			put(t, filepath.Join(dir, name), "changed")
		}
		return apartOnly(from, to)
	}
	got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("single.txt", other, "sub", other)})
	if !strings.Contains(got, "moved 1 of 2 (#u1)") || !strings.Contains(got, "could not be deleted from its old place") || !strings.Contains(got, "not all of the old folder could be deleted") {
		t.Error(got)
	}
	if now := tree(t, other); now != "single.txt=there before sub/ sub/a.txt=old sub/b.txt=old" {
		t.Error(now)
	}
	if now := tree(t, dir); now != "single.txt=changed sub/ sub/a.txt=changed" {
		t.Error(now)
	}
	rename = apartOnly
	if msg := undoLast(t, s); !strings.Contains(msg, "The copy stays in ") || tree(t, dir) != "single.txt=changed sub/ sub/a.txt=changed sub/b.txt=old" {
		t.Errorf("%s\n%s", msg, tree(t, dir))
	}
}

func TestMoveInReadOnlyModeOrPaused(t *testing.T) {
	home := tempHome(t)
	s := askingServer(t)
	for i := range 3 {
		put(t, filepath.Join(home, fmt.Sprint(i)), "x")
	}
	args := object{"path": home, "moves": moves("0", "new/", "1", "new/", "2", "new/")}
	s.cockpit.readOnly.Store(true)
	if got := callTool(t, s, "move_file", args); got != "Error: "+errReadOnlyMsg || there(filepath.Join(home, "new")) {
		t.Error(got)
	}
	s.cockpit.readOnly.Store(false)
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(from, to string) error { s.cockpit.paused.Store(true); return old(from, to) }
	if got := callTool(t, s, "move_file", args); !strings.Contains(got, "moved 1 of 3 (#u1).\nThe user paused geminipc or made it read-only, so nothing from #2 on was moved.") || !there(filepath.Join(home, "1")) {
		t.Error(got)
	}
	s.cockpit.paused.Store(false)
	rename = old
	if got := undoLast(t, s); !there(filepath.Join(home, "0")) || there(filepath.Join(home, "new")) {
		t.Error(got)
	}
}

func TestSlowMoveGoesOn(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	defer func(wait time.Duration) { maxWait = wait }(maxWait)
	maxWait = time.Second // enough for the first move on a slow computer
	put(t, filepath.Join(home, "0"), "x")
	put(t, filepath.Join(home, "1"), "x")
	old, goOn := rename, make(chan bool)
	t.Cleanup(func() { rename = old })
	rename = func(from, to string) error {
		if filepath.Base(from) == "1" {
			<-goOn
		}
		return old(from, to)
	}
	if got := callTool(t, s, "move_file", object{"path": home, "moves": moves("0", "new/", "1", "new/")}); !strings.HasPrefix(got, "[still moving, 1 of 2 done.") {
		t.Error(got)
	}
	if got := callTool(t, s, "recent_activity", object{}); !strings.Contains(got, "(still moving)") || strings.Contains(got, "done now") {
		t.Error(got)
	}
	close(goOn)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got := callTool(t, s, "recent_activity", object{})
		if strings.Contains(got, "move_file  0 -> new/ and 1 more  (done now: Moved all 2 (#u1). New folders: new)  #u1") {
			break
		}
		if time.Now().After(end) {
			t.Fatal(got)
		}
	}
	if got := undoLast(t, s); !there(filepath.Join(home, "1")) {
		t.Error(got)
	}
}

// Another file can be created right before the rename.
func TestRenameReplacesNothing(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	put(t, a, "a")
	put(t, b, "b")
	for _, f := range []func(string, string) error{renameNew, renameChecked} {
		if err := f(a, b); !errors.Is(err, os.ErrExist) {
			t.Error(err)
		}
	}
	if tree(t, dir) != "a=a b=b" {
		t.Error(tree(t, dir))
	}
	if err := renameNew(filepath.Join(dir, "no"), filepath.Join(dir, "c")); !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	if os.Getenv("GEMINIPC_TEST_OTHER_DRIVE") != "" {
		if err := renameNew(a, filepath.Join(os.Getenv("GEMINIPC_TEST_OTHER_DRIVE"), "geminipc-test-never")); !errors.Is(err, errOtherDrive) {
			t.Error(err)
		}
	}
}

func TestMoveFileIsListed(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	i := slices.IndexFunc(s.tools(), func(t tool) bool { return t.name == "move_file" })
	if i < 0 || s.tools()[i].readOnly {
		t.Fatal("move_file is missing or read-only")
	}
	if got := rpc(t, s, "initialize", object{}); !strings.Contains(got, "use move_file") {
		t.Error(got)
	}
}

// The result must not have a file under the name of another one, or lose one of them to the trash.
func TestMoveInWrongOrder(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	for name, x := range map[string]struct {
		moves  []object
		errors string
		want   string
	}{
		"chain":         {moves("a", "b", "b", "c"), `#1 a: #2 moves `, "a=a c=b p/ p/x=p q/ q/x=q"},
		"swap":          {moves("a", "b", "b", "a"), `#2 b: `, "a=a b=b p/ p/x=p q/ q/x=q"},
		"folders":       {moves("p", "q", "q", "r"), `#1 p: #2 moves `, "a=a b=b p/ p/x=p r/ r/x=q"},
		"into":          {moves("a", "q", "q", "r"), "", "b=b p/ p/x=p r/ r/a=a r/x=q"},
		"moved folder":  {moves("p", "all", "q/x", "all/x"), "#2 q/x: this call already moved another", "a=a all/ all/x=p b=b q/ q/x=q"},
		"stuck folder":  {moves("p", "q/x/no", "q/x", "p/x"), "should have been moved away first", "a=a b=b p/ p/x=p q/ q/x=q"},
		"without slash": {moves("a", "2015", "b", "2015"), "If that should be a folder, end to with /", "2015=a b=b p/ p/x=p q/ q/x=q"},
	} {
		os.RemoveAll(dir)
		for _, f := range []string{"a", "b", "p/x", "q/x"} {
			put(t, filepath.Join(dir, filepath.FromSlash(f)), f[:1])
		}
		before := tree(t, dir)
		got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": x.moves})
		if now := tree(t, dir); now != x.want || !strings.Contains(got, x.errors) {
			t.Errorf("%s: %s\n%s", name, got, now)
		}
		for len(s.undo.list()) > 0 {
			if got := undoLast(t, s); tree(t, dir) != before {
				t.Fatalf("%s: undo: %s\n%s", name, got, tree(t, dir))
			}
		}
	}
	if runtime.GOOS == "windows" { // b. is another name for b
		got := callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a", "new", "b", "new.")})
		if !strings.Contains(got, "moved 1 of 2") || !there(filepath.Join(dir, "b")) {
			t.Error(got)
		}
	}
}

// When a later move can't be undone, an earlier one must not take what is in its place now.
func TestUndoMovesInOrder(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := filepath.Join(home, "work")
	in := func(names ...string) string { return filepath.Join(append([]string{dir}, names...)...) }
	put(t, in("a"), "a")
	put(t, in("d", "x"), "x")
	put(t, in("d", "y"), "y")
	before := tree(t, dir)
	for _, blocks := range []string{in("b"), in("e", "x")} {
		if got := callTool(t, s, "move_file", object{"path": dir, "moves": moves("a", "b", "b", "c", "d", "e", "e/x", "f")}); !strings.HasPrefix(got, "Moved all 4") {
			t.Fatal(got)
		}
		put(t, blocks, "the user's")
		if got := undoLast(t, s); !strings.Contains(got, "moved back 2 of 4") || !strings.Contains(got, "has to go back first") {
			t.Error(got)
		}
		if data, _ := os.ReadFile(blocks); string(data) != "the user's" {
			t.Error("undo moved it: ", tree(t, dir))
		}
		os.Remove(blocks)
		if got := undoLast(t, s); tree(t, dir) != before {
			t.Fatalf("%s\n%s", got, tree(t, dir))
		}
	}
	// a file that is gone doesn't keep its folder from going back
	callTool(t, s, "move_file", object{"path": dir, "moves": moves("d", "e", "e/x", "f")})
	os.Remove(in("f"))
	if got := undoLast(t, s); tree(t, dir) != "a=a d/ d/y=y" {
		t.Errorf("%s\n%s", got, tree(t, dir))
	}
	// and undo says where the file is that it replaced
	put(t, in("b"), "b")
	callTool(t, s, "move_file", object{"path": dir, "overwrite": true, "moves": moves("a", "b")})
	os.Remove(in("b"))
	if got := undoLast(t, s); !strings.Contains(got, "The file that was there before is in ") || !strings.Contains(got, ".geminipc-trash") {
		t.Error(got)
	}
}

func TestMoveFolderLinks(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	in := func(names ...string) string { return filepath.Join(append([]string{home}, names...)...) }
	put(t, in("real", "gh", "hosts.yml"), "token")
	linkFolder(t, in("real"), in("link"))
	// ~/.config/gh would be the folder that the link leads to
	if got := callTool(t, s, "move_file", object{"path": home, "moves": moves("link", ".config")}); !strings.Contains(got, "geminipc blocks") || there(in(".config")) {
		t.Error(got)
	}
	// where capital letters don't matter, the new name must not count as the folder that the link leads to
	if got := callTool(t, s, "move_file", object{"path": home, "moves": moves("link", "Link")}); !strings.HasPrefix(got, "Moved") || there(in("real", "link")) {
		t.Error(got)
	}
	if entries, _ := os.ReadDir(home); !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == "Link" }) {
		t.Error(entries)
	}
	// new folders are listed as paths in path, also when that is a link
	put(t, in("a"), "a")
	if got := callTool(t, s, "move_file", object{"path": in("Link"), "moves": moves(in("a"), "2015/")}); !strings.HasSuffix(got, "New folders: 2015") {
		t.Error(got)
	}
}

func TestManyFailedMovesStayShort(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	put(t, filepath.Join(home, "0"), "")
	var list []object
	for i := range 1000 {
		list = append(list, object{"from": fmt.Sprint(i % 500), "to": "new/"})
	}
	got := callTool(t, s, "move_file", object{"path": home, "moves": list})
	if len(got) > 6000 || !strings.HasPrefix(got, "Error: moved 1 of 1000 (#u1). Only these were not moved:\n#2 1: ") || !strings.HasSuffix(got, "\nand 969 more: #32-1000. To see why, send those again") {
		t.Errorf("%d bytes: %s", len(got), got)
	}
	if got := numberRanges([]int{0, 2, 3, 4, 9}); got != "#1, #3-5, #10" {
		t.Error(got)
	}
}
