package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func unzip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(f.Name, err)
		}
		if _, twice := files[f.Name]; twice {
			t.Errorf("%s is there twice", f.Name)
		}
		files[f.Name] = string(text)
	}
	return files
}

func downloadZip(t *testing.T, s *server, folder string) map[string]string {
	t.Helper()
	resp, body := send(t, "GET", callTool(t, s, "download_link", object{"path": folder}), "")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	return unzip(t, []byte(body))
}

// checkZip compares the files apart from the note, and returns the note.
func checkZip(t *testing.T, got map[string]string, note string, want ...string) string {
	t.Helper()
	text := got[note]
	delete(got, note)
	for _, name := range want {
		if got[name] != "fine" {
			t.Errorf("%s: %q", name, got[name])
		}
		delete(got, name)
	}
	if len(got) != 0 {
		t.Errorf("also in the ZIP: %v", got)
	}
	return text
}

func TestZipGoesOnAfterLinks(t *testing.T) {
	home, dir, outside := tempHome(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(home, ".geminipc.json"), "hidden")
	put(t, filepath.Join(home, ".ssh", "id_rsa"), "hidden")
	put(t, filepath.Join(outside, "o.txt"), "elsewhere")
	for _, name := range []string{"a.txt", "sub/x.txt", "sub/deep/y.txt", "z.txt"} {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), "fine")
	}
	linkFolder(t, outside, filepath.Join(dir, "b-outside"))
	linkFolder(t, home, filepath.Join(dir, "sub", "c-home"))
	linkFolder(t, filepath.Join(home, ".ssh"), filepath.Join(dir, "d-secret"))
	linkFolder(t, dir, filepath.Join(dir, "sub", "e-loop"))
	linkFolder(t, filepath.Join(dir, "missing"), filepath.Join(dir, "f-nowhere"))
	s := startServer(t)

	note := checkZip(t, downloadZip(t, s, dir), "LEFT OUT.txt", "a.txt", "sub/x.txt", "sub/deep/y.txt", "z.txt")
	for _, want := range []string{"b-outside: ", "sub/c-home: ", "sub/e-loop: ", "f-nowhere: ", "1 file or folder that geminipc blocks"} {
		if !strings.Contains(note, want) {
			t.Errorf("no %q in %s", want, note)
		}
	}
	for _, private := range []string{"d-secret", ".ssh", filepath.Base(outside), outside} {
		if strings.Contains(note, private) {
			t.Errorf("%q in %s", private, note)
		}
	}

	// a link is also a good way to name the folder itself
	alias := filepath.Join(t.TempDir(), "alias")
	linkFolder(t, filepath.Join(dir, "sub", "deep"), alias)
	if note := checkZip(t, downloadZip(t, s, alias), "LEFT OUT.txt", "y.txt"); note != "" {
		t.Errorf("a note with nothing left out: %s", note)
	}
}

func TestZipFileLinks(t *testing.T) {
	home, dir, outside := tempHome(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(home, ".geminipc.json"), "hidden")
	put(t, filepath.Join(outside, "o.txt"), "elsewhere")
	put(t, filepath.Join(dir, "sub", "real.txt"), "fine")
	put(t, filepath.Join(dir, "left out.TXT"), "fine") // the user's own, which the note must not replace
	for name, target := range map[string]string{
		"inside.txt": filepath.Join("sub", "real.txt"), "outside.txt": filepath.Join(outside, "o.txt"), "secret.txt": filepath.Join(home, ".geminipc.json"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skip(err)
		}
	}
	note := checkZip(t, downloadZip(t, startServer(t), dir), "LEFT OUT 2.txt", "inside.txt", "sub/real.txt", "left out.TXT")
	if !strings.Contains(note, "outside.txt: ") || !strings.Contains(note, "1 file or folder that geminipc blocks") || strings.Contains(note, "secret") || strings.Contains(note, "inside.txt") {
		t.Error(note)
	}
}

// Files that can't be read, and ones that never end, must not stop the rest.
func TestZipGoesOnAfterUnreadableFiles(t *testing.T) {
	tempHome(t)
	dir := t.TempDir()
	put(t, filepath.Join(dir, "a.txt"), "fine")
	put(t, filepath.Join(dir, "m-closed.txt"), "closed")
	put(t, filepath.Join(dir, "z.txt"), "fine")
	want := []string{"m-closed.txt: "}
	if runtime.GOOS == "windows" {
		// another program that shares its file with nobody
		hold := exec.Command("powershell", "-NoProfile", "-Command", "$f = [IO.File]::Open('"+filepath.Join(dir, "m-closed.txt")+"', 'Open', 'Read', 'None'); 'open'; [Console]::In.ReadLine()")
		in, err := hold.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := hold.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := hold.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { in.Close(); hold.Wait() }()
		if _, err := io.ReadFull(out, make([]byte, 4)); err != nil {
			t.Fatal(err)
		}
	} else {
		if os.Getuid() == 0 {
			t.Skip("root can read everything")
		}
		if err := os.Chmod(filepath.Join(dir, "m-closed.txt"), 0); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mkfifo", filepath.Join(dir, "n-pipe")).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		want = append(want, "n-pipe: ")
	}
	note := checkZip(t, downloadZip(t, startServer(t), dir), "LEFT OUT.txt", "a.txt", "z.txt")
	for _, name := range want {
		if !strings.Contains(note, name) {
			t.Errorf("no %q in %s", name, note)
		}
	}
}

func TestZipLimits(t *testing.T) {
	tempHome(t)
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		put(t, filepath.Join(dir, name), "fine")
	}
	s := startServer(t)
	files, size := maxZipFiles, maxZipBytes
	defer func() { maxZipFiles, maxZipBytes = files, size }()
	for _, tc := range []struct {
		files int
		bytes int64
		want  int
	}{{3, 12, 200}, {2, 12, 413}, {3, 11, 413}} {
		maxZipFiles, maxZipBytes = tc.files, tc.bytes
		if resp, _ := send(t, "GET", callTool(t, s, "download_link", object{"path": dir}), ""); resp.StatusCode != tc.want {
			t.Errorf("%+v: %d", tc, resp.StatusCode)
		}
	}
}

// Between finding the files and sending them, a folder can be replaced by a link.
func TestZipChecksAgain(t *testing.T) {
	home, dir, outside := tempHome(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(home, ".ssh", "x.txt"), "hidden")
	put(t, filepath.Join(outside, "x.txt"), "elsewhere")
	for _, name := range []string{"a.txt", "swapped/x.txt", "two/x.txt", "gone.txt", "z.txt"} {
		put(t, filepath.Join(dir, filepath.FromSlash(name)), "fine")
	}
	root, err := canonicalPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	z := &folderZip{root: root, policy: newPathPolicy(nil, nil).matcher()}
	if err := z.add(dir, ""); err != nil || len(z.files) != 5 {
		t.Fatal(err, z.files)
	}
	for _, name := range []string{"swapped", "two", "gone.txt"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	linkFolder(t, filepath.Join(home, ".ssh"), filepath.Join(dir, "swapped"))
	linkFolder(t, outside, filepath.Join(dir, "two"))
	var out bytes.Buffer
	if err := z.write(&out, nil); err != nil {
		t.Fatal(err)
	}
	note := checkZip(t, unzip(t, out.Bytes()), "LEFT OUT.txt", "a.txt", "z.txt")
	if !strings.Contains(note, "two/x.txt: ") || !strings.Contains(note, "gone.txt: ") || !strings.Contains(note, "1 file or folder that") || strings.Contains(note, "swapped") {
		t.Error(note)
	}
}

// A long list is cut, and a name can't add lines or a secret to it.
func TestZipNote(t *testing.T) {
	z := &folderZip{blocked: 2}
	z.skip("a\nb\u200b", "x")
	for range maxLeftOut {
		z.skip("c", "x")
	}
	if note := z.note(); !strings.HasPrefix(note, "Left out of this ZIP:\n\na b: x\nc: x\n") || !strings.HasSuffix(note, "\nand 1 more\n2 files or folders that geminipc blocks\n") {
		t.Error(note)
	}
}

// A path can lead to a blocked file for just the moment it is opened, and look fine before and after.
func TestZipChecksTheOpenedFile(t *testing.T) {
	home, dir, outside := tempHome(t), t.TempDir(), t.TempDir()
	put(t, filepath.Join(home, ".ssh", "x.txt"), "hidden")
	put(t, filepath.Join(outside, "x.txt"), "elsewhere")
	put(t, filepath.Join(dir, "x.txt"), "fine")
	root, err := canonicalPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	for opened, want := range map[string]string{
		filepath.Join(dir, "x.txt"):          "",
		filepath.Join(home, ".ssh", "x.txt"): "1 file or folder that geminipc blocks",
		filepath.Join(outside, "x.txt"):      "x.txt: a link that leads out",
	} {
		z := &folderZip{root: root, policy: newPathPolicy(nil, nil).matcher()}
		src, err := os.Open(opened)
		if err != nil {
			t.Fatal(err)
		}
		info, err := src.Stat()
		if err != nil {
			t.Fatal(err)
		}
		ok := z.allowsOpened(src, info, zipFile{filepath.Join(dir, "x.txt"), "x.txt"})
		src.Close()
		if note := z.note(); ok != (want == "") || !strings.Contains(note, want) || want == "" && note != "" {
			t.Errorf("%s: %v %s", opened, ok, note)
		}
	}
}

// On Linux and macOS these are ordinary names, but the ZIP may be opened on Windows. And a pipe that
// takes the place of a file must not keep the download waiting.
func TestZipOddFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has neither")
	}
	tempHome(t)
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "12:30.txt", `..\..\evil.txt`, `C:evil.txt`, `D:/x.txt`, `sub/a\b/x.txt`, "swapped.txt"} {
		put(t, filepath.Join(dir, name), "fine")
	}
	root, err := canonicalPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	z := &folderZip{root: root, policy: newPathPolicy(nil, nil).matcher()}
	if err := z.add(dir, ""); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(dir, "swapped.txt")
	if err := os.Remove(pipe); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mkfifo", pipe).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- z.write(&out, nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("waits for the pipe")
	}
	note := checkZip(t, unzip(t, out.Bytes()), "LEFT OUT.txt", "a.txt", "12:30.txt")
	for _, name := range []string{`..\..\evil.txt: `, "C:evil.txt: ", "D:: ", `sub/a\b: `, "swapped.txt: "} {
		if !strings.Contains(note, name) {
			t.Errorf("no %q in %s", name, note)
		}
	}
}
