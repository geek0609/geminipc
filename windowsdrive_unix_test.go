//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const someMounts = `85 69 8:48 / / rw,relatime - ext4 /dev/sdd rw
134 85 0:69 / /mnt/c rw,noatime - 9p C:\134 rw,aname=drvfs;path=C:\;uid=1000;symlinkroot=/mnt/,cache=0x5
135 85 0:70 / /mnt/My\040Disk rw shared:3 master:1 - drvfs D: rw,noatime
136 134 8:49 / /mnt/c/linux rw - ext4 /dev/sde rw
82 85 0:36 / /usr/lib/wsl/drivers ro - 9p drivers ro,aname=drivers;fmask=222
`

func TestLowerOnWindowsDrives(t *testing.T) {
	for path, want := range map[string]string{
		"/home/Me/A.txt": "/home/Me/A.txt", "/mnt/c/Users/Me/A.txt": "/mnt/c/users/me/a.txt", "/mnt/c": "/mnt/c", "/mnt/cD/A": "/mnt/cD/A",
		"/mnt/My Disk/Secret": "/mnt/My Disk/secret", "/mnt/c/linux/Secret": "/mnt/c/linux/Secret", "/usr/lib/wsl/drivers/A": "/usr/lib/wsl/drivers/A",
	} {
		if got := lowerOnWindowsDrive(path, readMounts(someMounts)); got != want {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
	}
}

func TestDenyPathsOnWindowsDrive(t *testing.T) {
	tempHome(t)
	folder, _ := os.Getwd()
	if lowerOnWindowsDrive(folder+"/A", mounts()) == folder+"/A" {
		t.Skip("needs WSL and this folder on a Windows drive")
	}
	dir, err := os.MkdirTemp(folder, "Test Drive")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	secret := filepath.Join(dir, "Secret Folder", "Key.txt")
	put(t, secret, "hidden")
	put(t, filepath.Join(dir, "Other~1.txt"), "fine")
	s := startServer(t)
	s.configureProtection(settings{Key: "test key", DenyPaths: []string{filepath.Join(dir, "Secret Folder"), filepath.Join(dir, "Not There Yet")}})
	blocked := "Error: " + errPathBlocked.Error()
	paths := []string{secret, filepath.Join(dir, "secret folder", "key.txt"), filepath.Join(filepath.Dir(dir), strings.ToUpper(filepath.Base(dir)), "SECRET FOLDER", "KEY.TXT"), filepath.Join(dir, "not there YET", "x")}
	if short := filepath.Join(dir, "SECRET~1", "Key.txt"); there(short) { // the drive has short names
		paths = append(paths, short)
		put(t, filepath.Join(dir, "Long Folder Name", "a.txt"), "fine")
		if got := callTool(t, s, "read_file", object{"path": filepath.Join(dir, "LONGFO~1", "a.txt")}); got != "fine" {
			t.Error(got)
		}
		if got := callTool(t, s, "grep_files", object{"path": filepath.Join(dir, "LONGFO~1"), "query": "fine"}); got != "a.txt:1: fine" {
			t.Error(got)
		}
		if got := callTool(t, s, "grep_files", object{"path": filepath.Join(dir, "SECRET~1"), "query": "hidden"}); got != blocked {
			t.Error(got)
		}
		os.RemoveAll(filepath.Join(dir, "Long Folder Name"))
	} else {
		t.Log("no short names here")
	}
	for _, path := range paths {
		for _, tool := range []string{"read_file", "write_file", "download_link", "trash_file"} {
			if got := callTool(t, s, tool, object{"path": path, "content": "x"}); got != blocked {
				t.Errorf("%s %s: %s", tool, path, got)
			}
		}
	}
	for _, path := range paths {
		for _, pair := range [][]string{{path, filepath.Join(dir, "x")}, {filepath.Join(dir, "Other~1.txt"), path}} {
			if got := callTool(t, s, "move_file", object{"moves": moves(pair...)}); got != "Error: nothing was moved: "+errPathBlocked.Error() {
				t.Errorf("move %v: %s", pair, got)
			}
		}
	}
	put(t, filepath.Join(dir, "Letters", "Photo.JPG"), "p")
	letters := func(want string) {
		t.Helper()
		if got := tree(t, filepath.Join(dir, "Letters")); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if got := callTool(t, s, "move_file", object{"path": filepath.Join(dir, "Letters"), "moves": moves("Photo.JPG", "photo.jpg")}); !strings.HasPrefix(got, "Moved") {
		t.Error(got)
	}
	letters("photo.jpg=p")
	if got := undoLast(t, s); !strings.HasPrefix(got, "moved back") {
		t.Error(got)
	}
	letters("Photo.JPG=p")
	os.RemoveAll(filepath.Join(dir, "Letters"))
	if err := os.Symlink(filepath.Join(dir, "secret folder"), filepath.Join(dir, "link")); err != nil {
		t.Log(err)
	}
	for _, start := range []string{dir, strings.ToLower(dir)} {
		for _, tool := range []string{"search_files", "grep_files"} {
			if got := callTool(t, s, tool, object{"path": start, "query": "e"}); !strings.HasPrefix(got, "Other~1.txt") || strings.Contains(strings.ToLower(got), "key") || strings.Contains(got, "link") {
				t.Errorf("%s %s: %s", tool, start, got)
			}
		}
	}
	if got := callTool(t, s, "trash_file", object{"path": strings.ToLower(dir)}); !strings.HasPrefix(got, "Error: ") {
		t.Error(got)
	}
	if got := callTool(t, s, "read_file", object{"path": filepath.Join(dir, "other~1.TXT")}); got != "fine" {
		t.Error(got)
	}
	if got := callTool(t, s, "write_file", object{"path": filepath.Join(dir, "New~1.txt"), "content": "x"}); got != "Saved" {
		t.Error(got)
	}
}
