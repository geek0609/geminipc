package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
