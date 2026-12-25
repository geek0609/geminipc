package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows' disk cleanup and systemd delete old temporary folders while geminipc runs.
func TestTempFolderCleaned(t *testing.T) {
	s := startServer(t)
	path := filepath.Join(t.TempDir(), "a.txt")
	put(t, path, "one")
	long := strings.Repeat("x", shortenLimit+1)
	first, saved := shortenWithSpillover(long, s.spillover)
	if got := callTool(t, s, "write_file", object{"path": path, "content": "two"}); got != "Saved" || !there(saved) {
		t.Fatal(got, first)
	}
	old := []string{s.undo.dir, s.spillover.dir}
	for _, dir := range old {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, content := range []string{"three", "four"} {
		if got := callTool(t, s, "write_file", object{"path": path, "content": content}); got != "Saved" {
			t.Fatal(got)
		}
	}
	if _, saved = shortenWithSpillover(long, s.spillover); saved == "" || !there(saved) {
		t.Errorf("the long result was not saved: %q", saved)
	}
	for _, want := range []string{"three", "two"} {
		if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(path); string(data) != want {
			t.Errorf("undo gave %q, want %q", data, want)
		}
	}
	if msg, err := s.undo.revert(1); err == nil { // its copy is gone
		t.Error(msg)
	}
	now := []string{s.undo.dir, s.spillover.dir}
	s.undo.cleanup()
	s.spillover.cleanup()
	for _, dir := range append(old, now...) {
		if there(dir) {
			t.Errorf("%s is still there", dir)
		}
	}
}
