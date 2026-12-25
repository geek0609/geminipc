package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const listOnly = windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)

// accessOf gives the access list as text, with its inherited entries and whether it is protected.
func accessOf(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, listOnly)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

// setAccess changes the access list the way the Security tab does. In sddl, ME is the user.
func setAccess(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(strings.ReplaceAll(sddl, "ME", userSID(t)))
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	kind := windows.SECURITY_INFORMATION(windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if strings.HasPrefix(sddl, "D:P") {
		kind = windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, listOnly|kind, nil, nil, list, nil); err != nil {
		t.Fatal(err)
	}
}

func userSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid.String()
}

func attributesOf(t *testing.T, path string) uint32 {
	t.Helper()
	a, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		t.Fatal(err)
	}
	return a &^ windows.FILE_ATTRIBUTE_ARCHIVE
}

func setAttributes(t *testing.T, path string, a uint32) {
	t.Helper()
	if err := windows.SetFileAttributes(windows.StringToUTF16Ptr(path), a); err != nil {
		t.Fatal(err)
	}
}

// sharedFolder is a folder whose new files everyone can read.
func sharedFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	setAccess(t, dir, "D:P(A;OICI;FA;;;ME)(A;OICI;FA;;;SY)(A;OICI;FR;;;WD)")
	return dir
}

func TestReplacingKeepsAccess(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	moved := func(t *testing.T, path string) { // from a private folder, so its inherited entries are not those of its folder
		private := t.TempDir()
		setAccess(t, private, "D:P(A;OICI;FA;;;ME)")
		os.Remove(path)
		put(t, filepath.Join(private, "x"), "one")
		if err := os.Rename(filepath.Join(private, "x"), path); err != nil {
			t.Fatal(err)
		}
	}
	list := func(sddl string) func(*testing.T, string) {
		return func(t *testing.T, path string) { setAccess(t, path, sddl) }
	}
	for name, prepare := range map[string]func(*testing.T, string){
		"only the user":     list("D:P(A;;FA;;;ME)"),
		"protected":         list("D:P(A;;FA;;;ME)(A;;FR;;;BU)"),
		"inherited":         func(*testing.T, string) {},
		"inherited and own": list("D:(D;;FW;;;BG)"),
		"moved here":        moved,
		"no list":           list("D:NO_ACCESS_CONTROL"),
		"can't delete":      list("D:P(A;;FRFWWDRC;;;ME)"), // the folder allows it
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(sharedFolder(t), "a.txt")
			put(t, path, "one")
			prepare(t, path)
			setAttributes(t, path, windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM)
			want, attributes := accessOf(t, path), attributesOf(t, path)
			check := func(what, content string) {
				t.Helper()
				if data, _ := os.ReadFile(path); string(data) != content {
					t.Errorf("%s: content %q", what, data)
				}
				if got := accessOf(t, path); got != want {
					t.Errorf("%s: access\n got %s\nwant %s", what, got, want)
				}
				if got := attributesOf(t, path); got != attributes {
					t.Errorf("%s: attributes %x, want %x", what, got, attributes)
				}
				if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
					t.Errorf("%s: left over: %v", what, left)
				}
			}
			if got := callTool(t, s, "edit_file", object{"path": path, "old_text": "one", "new_text": "two"}); got != "Saved" {
				t.Fatal(got)
			}
			check("edit", "two")
			if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil {
				t.Fatal(err)
			}
			check("undo", "one")
			if got := callTool(t, s, "write_file", object{"path": path, "content": "three"}); got != "Saved" {
				t.Fatal(got)
			}
			check("write", "three")
			if resp, body := send(t, "PUT", callTool(t, s, "upload_link", object{"path": path}), "four", "X-Replace", "yes"); resp.StatusCode != http.StatusCreated {
				t.Fatal(resp.Status, body)
			}
			check("upload", "four")
		})
	}
}

// The new contents are as private as the old ones from the first byte on.
func TestPrivateWhileWriting(t *testing.T) {
	tempHome(t)
	path := filepath.Join(sharedFolder(t), "a.txt")
	put(t, path, "one")
	setAccess(t, path, "D:P(A;;FA;;;ME)")
	u := newUndoTape()
	t.Cleanup(u.cleanup)
	done := false
	_, err := u.write("write", path, readerFunc(func(p []byte) (int, error) {
		if done {
			return 0, io.EOF
		}
		done = true
		temp, _ := filepath.Glob(path + ".*.part")
		if len(temp) != 1 {
			t.Fatal(temp)
		}
		if got := accessOf(t, temp[0]); strings.Contains(got, ";;;WD)") || !strings.HasPrefix(got, "D:P") {
			t.Errorf("others can read it while it is written: %s", got)
		}
		return copy(p, "two"), nil
	}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestReplacingRefused(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	path := filepath.Join(sharedFolder(t), "a.txt")
	put(t, path, "one")
	setAccess(t, path, "D:P(A;;FA;;;ME)")
	want := accessOf(t, path)
	refused := func(what string) {
		t.Helper()
		if got := callTool(t, s, "write_file", object{"path": path, "content": "two"}); !strings.HasPrefix(got, "Error: ") {
			t.Errorf("%s: %s", what, got)
		}
		if data, _ := os.ReadFile(path); string(data) != "one" || accessOf(t, path) != want {
			t.Errorf("%s: changed to %q %s", what, data, accessOf(t, path))
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
			t.Errorf("%s: left over: %v", what, left)
		}
	}
	setAttributes(t, path, windows.FILE_ATTRIBUTE_READONLY|windows.FILE_ATTRIBUTE_HIDDEN)
	refused("read-only")
	if got := attributesOf(t, path); got != windows.FILE_ATTRIBUTE_READONLY|windows.FILE_ATTRIBUTE_HIDDEN {
		t.Errorf("attributes %x", got)
	}
	setAttributes(t, path, windows.FILE_ATTRIBUTE_NORMAL)
	unlock := lockFile(t, path)
	refused("open elsewhere")
	unlock()

	// neither the file nor the folder lets the user delete it, so the temporary file can't be deleted like that either
	setAccess(t, path, "D:P(A;;FRFWWDRC;;;ME)")
	want = accessOf(t, path)
	setAccess(t, filepath.Dir(path), "D:P(A;OICI;FRFWFXWD;;;ME)")
	refused("can't be deleted")
	setAccess(t, filepath.Dir(path), "D:P(A;OICI;FA;;;ME)")
}

// Between two drives the file is copied, which must not open it to others either.
func TestTrashFromOtherDriveKeepsAccess(t *testing.T) {
	home := tempHome(t)
	otherDrive(t)
	s := startServer(t)
	dir := sharedFolder(t)
	folder := filepath.Join(dir, "project")
	private := filepath.Join(folder, "private.txt")
	put(t, private, "one")
	put(t, filepath.Join(folder, "normal.txt"), "one")
	setAccess(t, private, "D:P(A;;FA;;;ME)")
	setAttributes(t, private, windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_READONLY)
	want, normal := accessOf(t, private), accessOf(t, filepath.Join(folder, "normal.txt"))
	if got := callTool(t, s, "trash_file", object{"path": folder}); !strings.HasPrefix(got, "Moved") {
		t.Fatal(got)
	}
	kept, _ := filepath.Glob(filepath.Join(home, ".geminipc-trash", "*", "private.txt"))
	if len(kept) != 1 || accessOf(t, kept[0]) != want {
		t.Errorf("in the trash: %v", kept)
	}
	if _, err := s.undo.revert(1); err != nil {
		t.Fatal(err)
	}
	if got := accessOf(t, private); got != want {
		t.Errorf("restored: %s, want %s", got, want)
	}
	if got := attributesOf(t, private); got != windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_READONLY {
		t.Errorf("attributes %x", got)
	}
	if got := accessOf(t, filepath.Join(folder, "normal.txt")); got != normal {
		t.Errorf("normal file: %s, want %s", got, normal)
	}
	os.Chmod(private, 0o600)
}

// Where permissions can't be copied, as on some network drives, a change still works and shows the file to nobody else.
func TestReplacingWithoutCopyingAccess(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	path := filepath.Join(sharedFolder(t), "a.txt")
	put(t, path, "one, which is longer")
	setAccess(t, path, "D:P(A;;FA;;;ME)")
	want := accessOf(t, path)
	keep = func(string, string) error { return os.ErrPermission }
	t.Cleanup(func() { keep = keepAccess })
	check := func(content string) {
		t.Helper()
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("content %q", data)
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
			t.Errorf("left over: %v", left)
		}
		if got := accessOf(t, path); got != want {
			t.Errorf("access is now %s", got)
		}
	}
	if got := callTool(t, s, "write_file", object{"path": path, "content": "two"}); got != "Saved" {
		t.Fatal(got)
	}
	check("two")
	if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil {
		t.Fatal(err)
	}
	check("one, which is longer")
	// a copy on another drive that can't get them is for its owner alone
	otherDrive(t)
	if got := callTool(t, s, "trash_file", object{"path": path}); !strings.HasPrefix(got, "Moved") {
		t.Fatal(got)
	}
	if got := accessOf(t, s.undo.list()[0].Snapshot); !strings.HasPrefix(got, "D:P") || strings.Count(got, "(") != 1 {
		t.Errorf("in the trash: %s", got)
	}
}
