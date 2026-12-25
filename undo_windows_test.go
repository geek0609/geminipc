package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// lockFile keeps a file open the way most Windows programs do, so it can't be moved or deleted.
func lockFile(t *testing.T, path string) (unlock func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	open := true
	unlock = func() {
		if open {
			open = false
			windows.CloseHandle(h)
		}
	}
	t.Cleanup(unlock)
	return unlock
}

func TestTrashLeavesFolderInUseAlone(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	for _, name := range []string{"a.txt", "m.txt", "z.txt"} {
		put(t, filepath.Join(folder, name), name)
	}
	unlock := lockFile(t, filepath.Join(folder, "m.txt"))
	got := callTool(t, s, "trash_file", object{"path": folder})
	if !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, "Nothing was changed") {
		t.Error(got)
	}
	for _, name := range []string{"a.txt", "m.txt", "z.txt"} {
		if !there(filepath.Join(folder, name)) {
			t.Errorf("%s is gone", name)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(home, ".geminipc-trash")); len(left) != 0 || len(s.undo.list()) != 0 {
		t.Errorf("left in the trash: %v, undo: %v", left, s.undo.list())
	}
	unlock()
	if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.HasPrefix(got, "Moved to trash") {
		t.Error(got)
	}
}

// The real thing: a delete that stops halfway on a drive that isn't the one of the trash.
func TestTrashFromOtherDriveInUse(t *testing.T) {
	tempHome(t)
	otherDrive(t)
	s := startServer(t)
	folder := filepath.Join(t.TempDir(), "project")
	for _, name := range []string{"a.txt", "m.txt", "z.txt"} {
		put(t, filepath.Join(folder, name), name)
	}
	unlock := lockFile(t, filepath.Join(folder, "m.txt"))
	got := callTool(t, s, "trash_file", object{"path": folder})
	entries := s.undo.list()
	if len(entries) != 1 || !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, entries[0].Snapshot) || !strings.Contains(got, "(#u1)") {
		t.Fatalf("%s %+v", got, entries)
	}
	unlock()
	put(t, filepath.Join(folder, "m.txt"), "changed later")
	if msg, err := s.undo.revert(1); err != nil || !strings.Contains(msg, entries[0].Snapshot) {
		t.Fatal(msg, err)
	}
	for name, want := range map[string]string{"a.txt": "a.txt", "m.txt": "changed later", "z.txt": "z.txt"} {
		if data, err := os.ReadFile(filepath.Join(folder, name)); string(data) != want {
			t.Errorf("%s: %q %v", name, data, err)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(entries[0].Snapshot, "m.txt")); string(data) != "m.txt" {
		t.Error("the copy is gone, though undo did not use all of it")
	}
}

// sameKind tells links to folders from links to files, which mode does not.
func sameKind(a, b os.FileInfo) bool {
	attributes := func(info os.FileInfo) uint32 { return info.Sys().(*syscall.Win32FileAttributeData).FileAttributes }
	return a.Mode() == b.Mode() && (attributes(a)^attributes(b))&windows.FILE_ATTRIBUTE_DIRECTORY == 0
}

func TestChangeCloudFiles(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	root := t.TempDir()
	names := []string{"edit.txt", "write.txt", "upload.txt", "trash.txt"}
	for _, name := range names {
		put(t, filepath.Join(root, "sub", name), "one")
	}
	cloudFolder(t, root)
	in := func(name string) string { return filepath.Join(root, "sub", name) }
	if got := callTool(t, s, "edit_file", object{"path": in("edit.txt"), "old_text": "one", "new_text": "two"}); got != "Saved" {
		t.Error(got)
	}
	if got := callTool(t, s, "write_file", object{"path": in("write.txt"), "content": "two"}); got != "Saved" {
		t.Error(got)
	}
	if resp, body := send(t, "PUT", callTool(t, s, "upload_link", object{"path": in("upload.txt")}), "two", "X-Replace", "yes"); resp.StatusCode != 201 {
		t.Error(body)
	}
	for _, name := range names[:3] {
		if data, _ := os.ReadFile(in(name)); string(data) != "two" {
			t.Errorf("%s: %q", name, data)
		}
	}
	for _, e := range s.undo.list() {
		if msg, err := s.undo.revert(e.ID); err != nil {
			t.Error(msg, err)
		}
	}
	otherDrive(t)
	if got := callTool(t, s, "trash_file", object{"path": in("trash.txt")}); !strings.HasPrefix(got, "Moved") {
		t.Error(got)
	}
	if got := callTool(t, s, "trash_file", object{"path": filepath.Dir(in("x"))}); !strings.HasPrefix(got, "Moved") {
		t.Error(got)
	}
	for _, e := range s.undo.list() {
		if msg, err := s.undo.revert(e.ID); err != nil {
			t.Error(msg, err)
		}
	}
	for _, name := range names {
		if data, _ := os.ReadFile(in(name)); string(data) != "one" {
			t.Errorf("%s after undo: %q", name, data)
		}
	}

	put(t, filepath.Join(home, "in the way.txt"), "old")
	if got := callTool(t, s, "move_file", object{"path": filepath.Join(root, "sub"), "overwrite": true, "moves": moves("edit.txt", "Edit.TXT", "write.txt", home+`\`, "trash.txt", filepath.Join(home, "in the way.txt"), filepath.Join(root, "sub"), filepath.Join(home, "sub2"))}); !strings.HasPrefix(got, "Moved all 4") {
		t.Error(got)
	}
	if got := tree(t, filepath.Join(home, "sub2")); got != "Edit.TXT=one upload.txt=one" {
		t.Error(got)
	}
	if got := undoLast(t, s); tree(t, root) != "sub/ sub/edit.txt=one sub/trash.txt=one sub/upload.txt=one sub/write.txt=one" {
		t.Errorf("%s: %s", got, tree(t, root))
	}

	// a junction looks the same, but must not be written or copied
	junction := in("junction")
	linkFolder(t, home, junction)
	if _, err := s.undo.write("write", junction, strings.NewReader("x"), true, nil); err == nil {
		t.Error("replaced a junction")
	}
	if got := callTool(t, s, "trash_file", object{"path": junction}); !strings.HasPrefix(got, "Error: ") {
		t.Error(got)
	}
	if _, err := os.Readlink(junction); err != nil {
		t.Error("the junction is gone")
	}
}
