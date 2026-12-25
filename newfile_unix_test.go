//go:build !windows

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestModeOfNewFiles(t *testing.T) {
	tempHome(t)
	dir := t.TempDir()
	usual := filepath.Join(dir, "usual") // what any other program would create
	file, err := os.Create(usual)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	want := modeOf(t, usual)

	s := startServer(t)
	written, uploaded, private := filepath.Join(dir, "written"), filepath.Join(dir, "uploaded"), filepath.Join(dir, "private")
	if got := callTool(t, s, "write_file", object{"path": written, "content": "x"}); got != "Saved" {
		t.Fatal(got)
	}
	send(t, "PUT", callTool(t, s, "upload_link", object{"path": uploaded}), "x")
	for _, path := range []string{written, uploaded} {
		if got := modeOf(t, path); got != want {
			t.Errorf("%s: %v, want %v", filepath.Base(path), got, want)
		}
	}
	// while it is written, and one that is replaced, stay private
	put(t, private, "x")
	for _, path := range []string{private, filepath.Join(dir, "new")} {
		first := true
		if _, err := s.undo.write("write", path, readerFunc(func(p []byte) (int, error) {
			if temp, _ := filepath.Glob(path + ".*.part"); len(temp) != 1 || modeOf(t, temp[0]) != 0o600 {
				t.Errorf("temporary file: %v", temp)
			}
			if !first {
				return 0, io.EOF
			}
			first = false
			return copy(p, "y"), nil
		}), true, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := modeOf(t, private); got != 0o600 {
		t.Errorf("a private file became %v", got)
	}
	if err := os.Chmod(written, 0o640); err != nil {
		t.Fatal(err)
	}
	if got := callTool(t, s, "edit_file", object{"path": written, "old_text": "x", "new_text": "y"}); got != "Saved" || modeOf(t, written) != 0o640 {
		t.Errorf("%s, now %v", strings.TrimSpace(got), modeOf(t, written))
	}
	// made private after the edit: undo must not open it again
	if err := os.Chmod(written, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil || modeOf(t, written) != 0o600 {
		t.Errorf("undo: %v, now %v", err, modeOf(t, written))
	}
}

// A folder that nobody may change has to be filled before it gets that mode.
func TestReadOnlyFolderToOtherDrive(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	home := tempHome(t)
	otherDrive(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	locked := filepath.Join(folder, "locked")
	put(t, filepath.Join(locked, "a.txt"), "a")
	put(t, filepath.Join(folder, "z.txt"), "z")
	unlock := func(dirs ...string) {
		for _, dir := range dirs {
			os.Chmod(dir, 0o755)
		}
	}
	os.Chmod(locked, 0o555)
	t.Cleanup(func() { unlock(locked) })

	// a copy that fails leaves nothing behind
	pipe := filepath.Join(folder, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.Contains(got, "Nothing was changed") {
		t.Error(got)
	}
	trash := filepath.Join(home, ".geminipc-trash")
	if left, _ := os.ReadDir(trash); len(left) != 0 {
		t.Errorf("left over: %v", left)
	}
	os.Remove(pipe)

	got := callTool(t, s, "trash_file", object{"path": folder})
	if !strings.Contains(got, "(#u1)") { // the original is as protected as before, so its file stays
		t.Fatal(got)
	}
	kept := s.undo.list()[0].Snapshot
	t.Cleanup(func() { unlock(filepath.Join(kept, "locked")) })
	if data, _ := os.ReadFile(filepath.Join(kept, "locked", "a.txt")); string(data) != "a" || modeOf(t, filepath.Join(kept, "locked")) != 0o555 {
		t.Errorf("the copy is not complete: %q", data)
	}
	// and back, with the folder gone and with only a part of it gone
	for _, gone := range []string{folder, locked} {
		unlock(locked)
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
		if _, err := restoreMissing(kept, folder); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(filepath.Join(locked, "a.txt")); string(data) != "a" || modeOf(t, locked) != 0o555 {
			t.Errorf("restored %q", data)
		}
	}
}
