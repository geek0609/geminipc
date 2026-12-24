//go:build !windows

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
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
