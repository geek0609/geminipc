package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlainWindowsPaths(t *testing.T) {
	home := useHome(t)
	t.Chdir(t.TempDir())
	s := startServer(t)
	drive := ""
	for letter := 'D'; letter < 'Z' && drive == ""; letter++ {
		if _, err := os.Stat(string(letter) + `:\`); errors.Is(err, os.ErrNotExist) {
			drive = string(letter) + ":"
		}
	}
	for path, want := range map[string]string{
		drive + `\a\b.txt`:                    "can't be reached: " + drive,
		`\\127.0.0.1\no-such-share\a\b.txt`:   "can't be reached: ",
		filepath.Join(home, "a?.txt"):         badName,
		filepath.Join(home, "Notes: May.txt"): "can't have : in it",
		`\\.\` + home + `\a.txt`:              "can't use this path",
	} {
		for _, tool := range []string{"read_file", "list_files", "write_file", "search_files", "trash_file", "download_link"} {
			if tool != "read_file" && strings.HasPrefix(path, drive) { // another test may use the letter by now
				continue
			}
			got := callTool(t, s, tool, object{"path": path, "content": "x"})
			if !strings.Contains(got, want) || strings.Contains(got, "passwords") {
				t.Errorf("%s %s: %s", tool, path, got)
			}
		}
	}
	if !errors.Is(errUnusualPath, errPathBlocked) {
		t.Error("an unusual path does not count as blocked")
	}
}
