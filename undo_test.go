package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// otherDrive makes every move to or from the trash fail the way it does between two drives.
func otherDrive(t *testing.T) {
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(from, to string) error {
		inTrash := func(path string) bool { return strings.Contains(path, ".geminipc-trash") }
		if inTrash(from) != inTrash(to) {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: errOtherDrive}
		}
		return old(from, to)
	}
}

func TestTrashFromOtherDrive(t *testing.T) {
	home := tempHome(t)
	otherDrive(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	put(t, filepath.Join(folder, "sub", "a.txt"), "a")
	if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.HasPrefix(got, "Moved to trash") || there(folder) {
		t.Fatal(got)
	}
	if msg, err := s.undo.revert(1); err != nil {
		t.Fatal(msg, err)
	}
	if data, _ := os.ReadFile(filepath.Join(folder, "sub", "a.txt")); string(data) != "a" {
		t.Errorf("not restored: %q", data)
	}
	for _, dir := range []string{filepath.Join(home, ".geminipc-trash"), filepath.Dir(folder)} {
		left, _ := os.ReadDir(dir)
		for _, e := range left {
			if e.Name() != "project" {
				t.Errorf("left over: %s", filepath.Join(dir, e.Name()))
			}
		}
	}
}

// Any other error than "another drive" changes nothing, and so does a copy that fails.
func TestTrashFailureChangesNothing(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	put(t, filepath.Join(folder, "a.txt"), "a")
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(string, string) error { return fs.ErrPermission }
	check := func() {
		t.Helper()
		if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, "Nothing was changed") {
			t.Error(got)
		}
		if left, _ := os.ReadDir(filepath.Join(home, ".geminipc-trash")); !there(filepath.Join(folder, "a.txt")) || len(left) != 0 || len(s.undo.list()) != 0 {
			t.Errorf("something changed: %v %v", left, s.undo.list())
		}
	}
	check()

	otherDrive(t)
	if runtime.GOOS == "windows" {
		linkFolder(t, home, filepath.Join(folder, "z")) // a junction is not copied
	} else {
		if os.Getuid() == 0 {
			t.Skip("root can read everything")
		}
		put(t, filepath.Join(folder, "z"), "")
		if err := os.Chmod(filepath.Join(folder, "z"), 0); err != nil {
			t.Fatal(err)
		}
	}
	check()
}

func TestUndoOfHalfTrashedFolder(t *testing.T) {
	dir := t.TempDir()
	kept, folder, elsewhere := filepath.Join(dir, "copy"), filepath.Join(dir, "folder"), filepath.Join(dir, "elsewhere")
	for _, name := range []string{"gone.txt", "left.txt", filepath.Join("sub", "x.txt"), filepath.Join("linked", "y.txt"), filepath.Join("file", "z.txt")} {
		put(t, filepath.Join(kept, name), "old")
	}
	put(t, filepath.Join(folder, "left.txt"), "newer")
	put(t, filepath.Join(folder, "file"), "a file now")
	put(t, filepath.Join(elsewhere, "keep"), "")
	linkFolder(t, elsewhere, filepath.Join(folder, "linked"))

	u := newUndoTape()
	id := u.recordTrash(folder, kept, 0, true)
	msg, err := u.revert(id)
	if err != nil || !strings.Contains(msg, kept) {
		t.Fatal(msg, err)
	}
	for name, want := range map[string]string{"gone.txt": "old", "left.txt": "newer", filepath.Join("sub", "x.txt"): "old", "file": "a file now"} {
		if data, err := os.ReadFile(filepath.Join(folder, name)); string(data) != want {
			t.Errorf("%s: %q %v", name, data, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(elsewhere, "y.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("undo followed a link out of the folder")
	}
	if !there(filepath.Join(kept, "left.txt")) {
		t.Error("the copy is gone")
	}
}

// Copying to another drive takes time, and a program may go on writing in the folder.
func TestTrashKeepsWhatChangedWhileCopying(t *testing.T) {
	tempHome(t)
	otherDrive(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	for _, name := range []string{"a.txt", "b.txt", filepath.Join("sub", "c.txt")} {
		put(t, filepath.Join(folder, name), "old")
	}
	before := rename
	rename = func(from, to string) error {
		if strings.HasSuffix(from, ".part") { // everything was copied
			put(t, filepath.Join(folder, "a.txt"), "changed")
			put(t, filepath.Join(folder, "sub", "new.txt"), "new")
		}
		return before(from, to)
	}
	got := callTool(t, s, "trash_file", object{"path": folder})
	if !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, "(#u1)") {
		t.Error(got)
	}
	if there(filepath.Join(folder, "b.txt")) || there(filepath.Join(folder, "sub", "c.txt")) {
		t.Error("the rest was not deleted")
	}
	rename = before
	if msg, err := s.undo.revert(1); err != nil {
		t.Fatal(msg, err)
	}
	for name, want := range map[string]string{"a.txt": "changed", "b.txt": "old", filepath.Join("sub", "c.txt"): "old", filepath.Join("sub", "new.txt"): "new"} {
		if data, err := os.ReadFile(filepath.Join(folder, name)); string(data) != want {
			t.Errorf("%s: %q %v", name, data, err)
		}
	}
	if _, err := s.undo.revert(1); err == nil {
		t.Error("undone twice")
	}
}

func TestUndoTrashReplacesNothing(t *testing.T) {
	tempHome(t)
	otherDrive(t)
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "a.txt")
	put(t, file, "old")
	callTool(t, s, "trash_file", object{"path": file})
	before := rename
	rename = func(from, to string) error {
		err := before(from, to)
		if errors.Is(err, errOtherDrive) { // from here on it is being copied
			put(t, file, "recreated")
		}
		return err
	}
	if msg, err := s.undo.revert(1); err == nil {
		t.Error(msg)
	}
	if data, _ := os.ReadFile(file); string(data) != "recreated" {
		t.Errorf("now %q", data)
	}
	// nothing was lost, so it works after making room
	rename = before
	os.Remove(file)
	if msg, err := s.undo.revert(1); err != nil {
		t.Fatal(msg, err)
	}
	if data, _ := os.ReadFile(file); string(data) != "old" {
		t.Errorf("restored %q", data)
	}
	if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
		t.Errorf("left over: %v", left)
	}
}

// There and back, a folder on another drive keeps links, times and permissions.
func TestTrashFromOtherDriveKeepsDetails(t *testing.T) {
	tempHome(t)
	folder := filepath.Join(t.TempDir(), "project")
	if other := os.Getenv("GEMINIPC_TEST_OTHER_DRIVE"); other != "" { // a real one, such as /dev/shm
		dir, err := os.MkdirTemp(other, "geminipc-test-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		folder = filepath.Join(dir, "project")
	} else {
		otherDrive(t)
	}
	s := startServer(t)
	old := time.Now().Add(-1000 * time.Hour).Truncate(time.Second)
	file, readOnly := filepath.Join(folder, "z", "x.txt"), filepath.Join(folder, "locked.txt")
	put(t, file, "x")
	put(t, readOnly, "locked")
	if err := errors.Join(os.Chtimes(file, old, old), os.Chmod(readOnly, 0o444)); err != nil {
		t.Fatal(err)
	}
	linkFile(t, "z", filepath.Join(folder, "a")) // copied before the folder it leads to
	was, err := os.Lstat(filepath.Join(folder, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.HasPrefix(got, "Moved to trash") || there(folder) {
		t.Fatal(got)
	}
	if msg, err := s.undo.revert(1); err != nil {
		t.Fatal(msg, err)
	}
	if info, err := os.Stat(file); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("time: %v %v", info, err)
	}
	if info, err := os.Stat(readOnly); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("read-only: %v %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(folder, "a", "x.txt")); string(data) != "x" {
		t.Error(err)
	}
	if now, err := os.Lstat(filepath.Join(folder, "a")); err != nil || !sameKind(was, now) {
		t.Errorf("the link is of another kind now: %v", err)
	}
}

func TestTrashFolderAroundTheTrash(t *testing.T) {
	home := tempHome(t)
	put(t, filepath.Join(home, ".geminipc-trash", "x"), "")
	if got := callTool(t, startServer(t), "trash_file", object{"path": home}); !strings.Contains(got, "trash folder inside") {
		t.Error(got)
	}
}

// limited is a file on a drive with room for size bytes, which fails after some writes.
type limited struct {
	data         []byte
	size, writes int
}

func (l *limited) WriteAt(p []byte, at int64) (int, error) {
	if l.writes--; l.writes < 0 || int(at)+len(p) > l.size {
		return 0, errors.New("no more")
	}
	l.data = append(l.data, make([]byte, max(0, int(at)+len(p)-len(l.data)))...)
	return copy(l.data[at:], p), nil
}

func (l *limited) Truncate(size int64) error {
	l.data = l.data[:size]
	return nil
}

func TestOverwrite(t *testing.T) {
	for _, c := range []struct {
		old, new     string
		size, writes int
		want         string
		began, fails bool
	}{
		{"one", "longer", 10, 9, "longer", true, false}, {"longer", "one", 10, 9, "one", true, false}, {"", "one", 10, 9, "one", true, false}, {"one", "", 10, 9, "", true, false},
		{"one", "longer", 5, 9, "one", false, true}, {"one", "longer", 10, 1, "oneger", true, true},
	} {
		file := &limited{[]byte(c.old), c.size, c.writes}
		began, err := overwrite(file, int64(len(c.old)), strings.NewReader(c.new), int64(len(c.new)))
		if string(file.data) != c.want || began != c.began || (err != nil) != c.fails {
			t.Errorf("%+v: %q %v %v", c, file.data, began, err)
		}
	}
}
