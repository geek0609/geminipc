//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opening a pipe that nobody writes to waits forever.
func TestPipesAreNotOpened(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "z.txt"), "needle\n")
	calls := map[string]object{
		"grep_files": {"path": dir, "query": "needle"},
		"read_file":  {"path": pipe},
		"edit_file":  {"path": pipe, "old_text": "a", "new_text": "b"},
	}
	want := map[string]string{"grep_files": "z.txt:1: needle\n[not searched: 1 pipe or device]", "read_file": "not an ordinary file", "edit_file": "not an ordinary file"}
	for tool, args := range calls {
		done := make(chan string, 1)
		go func() { done <- callTool(t, s, tool, args) }()
		select {
		case got := <-done:
			if !strings.Contains(got, want[tool]) {
				t.Errorf("%s: %q", tool, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s hangs", tool)
		}
	}
	if got := callTool(t, s, "grep_files", object{"path": pipe, "query": "needle"}); !strings.Contains(got, "1 pipe or device") {
		t.Error(got)
	}

	// and copying one to another drive
	otherDrive(t)
	if got := callTool(t, s, "trash_file", object{"path": dir}); !strings.Contains(got, "Nothing was changed") || !there(filepath.Join(dir, "z.txt")) {
		t.Errorf("%s (home %s)", got, home)
	}
}

func sameKind(a, b os.FileInfo) bool { return a.Mode() == b.Mode() }
