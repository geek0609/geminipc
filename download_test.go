package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// A path can lead to a blocked file for just the moment it is opened, and look fine before and after.
func TestOpenedFileIsChecked(t *testing.T) {
	home, dir, outside := tempHome(t), t.TempDir(), t.TempDir()
	blocked, elsewhere, path := filepath.Join(home, ".ssh", "x.txt"), filepath.Join(outside, "x.txt"), filepath.Join(dir, "x.txt")
	put(t, blocked, "hidden")
	put(t, elsewhere, "elsewhere")
	put(t, path, "fine")
	root, err := canonicalPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	policy := newPathPolicy(nil, nil).matcher()
	inZip := (&folderZip{root: root, policy: policy}).check
	for _, x := range []struct {
		opened string
		check  func(string) error
		want   error
	}{
		{path, policy.check, nil}, {blocked, policy.check, errPathBlocked}, {elsewhere, policy.check, nil}, // a link to another folder is fine for one file
		{path, inZip, nil}, {blocked, inZip, errPathBlocked}, {elsewhere, inZip, errLeadsOut},
	} {
		file, err := os.Open(x.opened)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := checkOpened(file, path, x.check); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, not %v", x.opened, err, x.want)
		}
		file.Close()
	}
}

func TestDownloadParts(t *testing.T) {
	tempHome(t)
	dir, outside := t.TempDir(), t.TempDir()
	put(t, filepath.Join(outside, "real.txt"), "0123456789")
	linkFolder(t, outside, filepath.Join(dir, "link"))
	down := callTool(t, startServer(t), "download_link", object{"path": filepath.Join(dir, "link", "real.txt")})
	for asked, want := range map[string]struct {
		status      int
		body, shown string
	}{
		"":          {200, "0123456789", ""},
		"bytes=2-4": {206, "234", "bytes 2-4/10"},
		"bytes=7-":  {206, "789", "bytes 7-9/10"},
		"bytes=-2":  {206, "89", "bytes 8-9/10"},
		"bytes=20-": {416, "", "bytes */10"},
	} {
		resp, body := send(t, "GET", down, "", "Range", asked)
		if resp.StatusCode != want.status || resp.StatusCode != 416 && body != want.body || resp.Header.Get("Content-Range") != want.shown {
			t.Errorf("%q: %d %q %q", asked, resp.StatusCode, body, resp.Header.Get("Content-Range"))
		}
	}
}

// What a link leads to may change after it was made.
func TestDownloadChecksAgain(t *testing.T) {
	home, dir := tempHome(t), t.TempDir()
	put(t, filepath.Join(home, ".ssh", "x.txt"), "hidden")
	s := startServer(t)
	path := filepath.Join(dir, "sub", "x.txt")
	put(t, path, "fine")
	down := callTool(t, s, "download_link", object{"path": path})
	clear := func() {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
			t.Fatal(err)
		}
	}
	get := func(want int) {
		t.Helper()
		if resp, body := send(t, "GET", down, ""); resp.StatusCode != want {
			t.Errorf("%d %q, not %d", resp.StatusCode, body, want)
		}
	}
	get(200)
	clear()
	get(404)
	linkFolder(t, filepath.Join(home, ".ssh"), filepath.Join(dir, "sub"))
	get(403)
	clear()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	get(404)
	if runtime.GOOS == "windows" {
		return // it has no pipes in folders
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	get(404) // and doesn't wait for a program at the other end
	if text := callTool(t, s, "download_link", object{"path": path}); text != "Error: "+errNotOrdinary.Error() {
		t.Errorf("a link to a pipe: %s", text)
	}
	if text := callTool(t, s, "download_link", object{"path": "/dev/zero"}); text != "Error: "+errNotOrdinary.Error() {
		t.Errorf("a link to a device: %s", text)
	}
	// a pipe that appears after the first look
	pipe, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	if _, err := checkOpened(pipe, path, func(string) error { return nil }); !errors.Is(err, errNotOrdinary) {
		t.Error(err)
	}
}
