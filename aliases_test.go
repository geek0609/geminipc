package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// makeLink runs mklink. A junction (/J) needs no permission, a symlink (/D or none) may.
func makeLink(t *testing.T, kind, target, link string) {
	t.Helper()
	args := []string{"/c", "mklink"}
	if kind != "" {
		args = append(args, kind)
	}
	if out, err := exec.Command("cmd", append(args, link, target)...).CombinedOutput(); err != nil {
		if kind != "/J" {
			t.Skipf("symlinks need a permission here: %s", out)
		}
		t.Fatalf("%v: %s", err, out)
	}
}

func windowsOnly(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
}

// checkAllBlocked tries a blocked file, a new file and a blocked folder under home, a second name for the home folder.
func checkAllBlocked(t *testing.T, s *server, home string) {
	t.Helper()
	blocked := "Error: " + errPathBlocked.Error()
	file, folder := home+`\.geminipc.json`, home+`\AppData\Local\Google\Chrome\User Data`
	for _, path := range []string{file, folder + `\Cookies`, home + `\.cloudflared\new\cert.pem`} {
		for _, tool := range []string{"read_file", "write_file", "edit_file", "grep_files", "trash_file", "download_link", "upload_link"} {
			args := object{"path": path, "content": "x", "old_text": "hidden", "new_text": "x", "query": "hidden"}
			if got := callTool(t, s, tool, args); got != blocked {
				t.Errorf("%s %s: %.200s", tool, path, got)
			}
		}
		for _, method := range []string{"GET", "PUT"} {
			raw, _ := json.Marshal(link{Path: path, Method: method, Until: time.Now().Add(time.Minute).Unix()})
			tok := base64.RawURLEncoding.EncodeToString(raw)
			if resp, _ := send(t, method, s.base+"/link/"+tok+"."+s.sign("link "+tok)+"/x", "x", "X-Replace", "yes"); resp.StatusCode != 403 {
				t.Errorf("%s link to %s: %d", method, path, resp.StatusCode)
			}
		}
	}
	for _, tool := range []string{"list_files", "search_files", "grep_files", "trash_file", "download_link"} {
		if got := callTool(t, s, tool, object{"path": folder, "query": "hidden"}); got != blocked {
			t.Errorf("%s %s: %.200s", tool, folder, got)
		}
	}
	for _, pair := range [][2]string{{file, home + `\x`}, {folder, home + `\x`}, {home + `\work\ok.txt`, folder + `\`}, {home + `\work\ok.txt`, home + `\.cloudflared\new\x`}} {
		if got := callTool(t, s, "move_file", object{"moves": moves(pair[0], pair[1])}); got != "Error: nothing was moved: "+errPathBlocked.Error() {
			t.Errorf("move %v: %.200s", pair, got)
		}
	}
	for _, got := range []string{
		callTool(t, s, "list_files", object{"path": home}),
		callTool(t, s, "search_files", object{"path": home + `\`, "pattern": "geminipc"}),
		callTool(t, s, "grep_files", object{"path": home + `\`, "query": "hidden"}),
	} {
		if strings.Contains(got, ".geminipc.json") || strings.Contains(got, "Cookies") {
			t.Errorf("%s shows blocked files: %s", home, got)
		}
	}
	s.projects = map[string]string{"alias": folder}
	if got := callTool(t, s, "open_project", object{"project": "alias"}); got != blocked {
		t.Errorf("open_project: %s", got)
	}
	// ordinary files under the same name still work
	if got := callTool(t, s, "read_file", object{"path": home + `\work\ok.txt`}); got != "fine" {
		t.Errorf("read %s\\work\\ok.txt: %s", home, got)
	}
	if got := callTool(t, s, "write_file", object{"path": home + `\work\new\a.txt`, "content": "x"}); got != "Saved" {
		t.Errorf("write %s\\work\\new\\a.txt: %s", home, got)
	}
}

func shortName(t *testing.T, path string) string {
	fso := "$f = New-Object -ComObject Scripting.FileSystemObject; $p = '" + path + "'; "
	out, err := exec.Command("powershell", "-NoProfile", "-Command", fso+"if ($f.FileExists($p)) {$f.GetFile($p).ShortPath} else {$f.GetFolder($p).ShortPath}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestOtherNamesForBlockedFiles(t *testing.T) {
	windowsOnly(t)
	home := tempHome(t)
	fill := func(t *testing.T) {
		put(t, home+`\.geminipc.json`, "hidden")
		put(t, home+`\AppData\Local\Google\Chrome\User Data\Cookies`, "hidden")
		put(t, home+`\work\ok.txt`, "fine")
	}
	fill(t)
	s := startServer(t)

	volume, err := exec.Command("cmd", "/c", "mountvol", home[:2], "/L").Output()
	if err != nil {
		t.Fatal(err)
	}
	share := `\\localhost\` + home[:1] + `$` + home[2:]

	for name, setup := range map[string]func(t *testing.T, dir string) string{
		"junction": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\j`)
			return dir + `\j`
		},
		"chain of junctions": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\a`)
			makeLink(t, "/J", dir+`\a`, dir+`\b`)
			makeLink(t, "/J", dir, dir+`\c`)
			return dir + `\c\c\b`
		},
		"junction to the parent folder": func(t *testing.T, dir string) string {
			makeLink(t, "/J", filepath.Dir(home), dir+`\j`)
			return dir + `\j\` + filepath.Base(home)
		},
		"dots after a junction": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\j`)
			return dir + `\j\missing\..\..\j`
		},
		"junction to a volume GUID": func(t *testing.T, dir string) string {
			makeLink(t, "/J", strings.TrimSpace(string(volume))+home[3:], dir+`\j`)
			return dir + `\j`
		},
		"symlink to a junction": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\j`)
			makeLink(t, "/D", dir+`\j`, dir+`\s`)
			return dir + `\s`
		},
		"symlink through a junction": func(t *testing.T, dir string) string {
			makeLink(t, "/J", filepath.Dir(home), dir+`\j`)
			makeLink(t, "/D", dir+`\j\`+filepath.Base(home), dir+`\s`)
			return dir + `\s`
		},
		"relative symlink behind a junction": func(t *testing.T, dir string) string {
			// Windows counts .. from where the junction is, not from the folder it leads to
			put(t, dir+`\far\deep\x`, "")
			makeLink(t, "/J", home, dir+`\home`)
			makeLink(t, "/D", `..\home`, dir+`\far\deep\s`)
			makeLink(t, "/J", dir+`\far\deep`, dir+`\j`)
			return dir + `\j\s`
		},
		"junction to a symlink": func(t *testing.T, dir string) string {
			makeLink(t, "/D", home, dir+`\s`)
			makeLink(t, "/J", dir+`\s`, dir+`\j`)
			return dir + `\j`
		},
		"subst drive": func(t *testing.T, dir string) string {
			for drive := 'Z'; drive > 'F'; drive-- {
				if exec.Command("cmd", "/c", "subst", string(drive)+":", home).Run() == nil {
					t.Cleanup(func() { exec.Command("cmd", "/c", "subst", string(drive)+":", "/D").Run() })
					return string(drive) + ":"
				}
			}
			t.Skip("no free drive letter")
			return ""
		},
		"short name of a junction": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\a long name for it`)
			short := shortName(t, dir+`\a long name for it`)
			if !strings.Contains(short, "~") {
				t.Skip("this drive has no short names")
			}
			return short
		},
		"long path prefix": func(t *testing.T, dir string) string {
			makeLink(t, "/J", home, dir+`\j`)
			return `\\?\` + dir + `\j`
		},
	} {
		t.Run(name, func(t *testing.T) {
			fill(t)
			checkAllBlocked(t, s, setup(t, t.TempDir()))
		})
	}

	fill(t)
	// these names are blocked as a whole, also behind a link
	t.Run("drive share", func(t *testing.T) {
		if _, err := os.Stat(share); err != nil {
			t.Skip(err)
		}
		dir := t.TempDir()
		makeLink(t, "/D", share, dir+`\s`)
		for _, path := range []string{share, dir + `\s`} {
			if got := callTool(t, s, "read_file", object{"path": path + `\.geminipc.json`}); got != "Error: "+errPathBlocked.Error() && got != "Error: "+errUnusualPath.Error() {
				t.Errorf("%s: %s", path, got)
			}
		}
	})
	t.Run("short name", func(t *testing.T) {
		short := shortName(t, home+`\.geminipc.json`)
		if !strings.Contains(short, "~") {
			t.Skip("this drive has no short names")
		}
		dir := t.TempDir()
		makeLink(t, "/J", home, dir+`\j`)
		for _, path := range []string{short, dir + `\j\` + filepath.Base(short), dir + `\j\.geminipc.json. `, dir + `\j\.geminipc.json::$DATA`} {
			if got := callTool(t, s, "read_file", object{"path": path}); got != "Error: "+errPathBlocked.Error() && got != "Error: "+errUnusualPath.Error() {
				t.Errorf("%s: %s", path, got)
			}
		}
	})
	if data, _ := os.ReadFile(home + `\.geminipc.json`); string(data) != "hidden" {
		t.Error("the settings were changed")
	}
}

func TestWindowsOwnJunctions(t *testing.T) {
	windowsOnly(t)
	for path, want := range map[string]string{
		`C:\Documents and Settings\x\.geminipc.json`: `c:\users\x\.geminipc.json`,
		`C:\Documents and Settings`:                  `c:\users`,
	} {
		if got, err := canonicalPath(path); err != nil || got != want {
			t.Errorf("%s: %s %v", path, got, err)
		}
	}
	// links that lead nowhere or in circles neither hang nor open anything
	dir := t.TempDir()
	home := tempHome(t)
	makeLink(t, "/J", home+`\.cloudflared`, dir+`\later`)
	makeLink(t, "/J", dir+`\two`, dir+`\one`)
	makeLink(t, "/J", dir+`\one`, dir+`\two`)
	pol := newPathPolicy(nil, nil)
	if !pol.isDenied(dir + `\later\cert.pem`) {
		t.Error("a junction to a blocked folder that does not exist yet is not blocked")
	}
	if !pol.isDenied(dir + `\one\x`) {
		t.Error("a circle of junctions is not blocked")
	}
	long := dir + strings.Repeat(`\a long folder name`, 20)
	put(t, long+`\a.txt`, "fine")
	makeLink(t, "/J", home, dir+`\j`)
	if err := os.Rename(dir+`\j`, long+`\j`); err != nil {
		t.Fatal(err)
	}
	if pol.isDenied(long+`\a.txt`) || !pol.isDenied(long+`\j\.geminipc.json`) {
		t.Error("a path over 260 letters is not handled")
	}
	if pol.isDenied(dir + `\ordinary\new.txt`) {
		t.Error("a new file next to them is blocked")
	}
}

// A folder that cannot be opened must not hide where a junction in the path leads.
func TestJunctionToUnreadableFolder(t *testing.T) {
	windowsOnly(t)
	home, dir := tempHome(t), t.TempDir()
	put(t, home+`\.ssh\id_rsa`, "hidden")
	makeLink(t, "/J", home, dir+`\j`)
	user := os.Getenv("USERNAME")
	if out, err := exec.Command("icacls", home+`\.ssh`, "/deny", user+":(OI)(CI)(F)").CombinedOutput(); err != nil {
		t.Skipf("%v: %s", err, out)
	}
	defer exec.Command("icacls", home+`\.ssh`, "/remove:d", user, "/T").Run()
	if !newPathPolicy(nil, nil).isDenied(dir + `\j\.ssh\id_rsa`) {
		t.Error("not blocked")
	}
}

func TestZipLeavesOutJunctions(t *testing.T) {
	windowsOnly(t)
	home, dir := tempHome(t), t.TempDir()
	put(t, home+`\.geminipc.json`, "hidden")
	put(t, dir+`\a.txt`, "fine")
	put(t, dir+`\z.txt`, "fine")
	makeLink(t, "/J", home, dir+`\m`)
	s := startServer(t)
	_, body := send(t, "GET", callTool(t, s, "download_link", object{"path": dir}), "")
	z, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		if strings.Contains(f.Name, "geminipc") {
			t.Errorf("zip has %s", f.Name)
		}
	}
}

func TestMacPathAliases(t *testing.T) {
	for path, want := range map[string]string{
		"/system/volumes/data/users/me/.geminipc.json": "/users/me/.geminipc.json",
		"/system/volumes/data":                         "/",
		"/system/volumes/database/x":                   "/system/volumes/database/x",
		"/users/me/a.txt":                              "/users/me/a.txt",
	} {
		if got := plainMacPath(path); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
	if runtime.GOOS == "windows" {
		return // within needs the separator of the Mac
	}
	for path, want := range map[string]bool{"/.vol/1/2/Users/me": true, "/.VOL/1/2": true, "/.volumes/x": false, "/Users/me/.vol": false} {
		if got := unusualMacPath(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	if runtime.GOOS == "darwin" {
		home := tempHome(t)
		put(t, home+"/.geminipc.json", "hidden")
		put(t, home+"/ok.txt", "fine")
		real, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		alias := "/System/Volumes/Data" + real
		if _, err := os.Stat(alias); err != nil {
			t.Skip(err)
		}
		s := startServer(t)
		if got := callTool(t, s, "read_file", object{"path": alias + "/.geminipc.json"}); got != "Error: "+errPathBlocked.Error() {
			t.Error(got)
		}
		if got := callTool(t, s, "read_file", object{"path": alias + "/ok.txt"}); got != "fine" {
			t.Error(got)
		}
		for _, tool := range []string{"search_files", "list_files"} {
			if got := callTool(t, s, tool, object{"path": alias}); !strings.Contains(got, "ok.txt") || strings.Contains(got, "geminipc") {
				t.Errorf("%s: %s", tool, got)
			}
		}
	}
}

// Not only on Windows: .. in a symlink counts from the folder the symlink is really in.
func TestRelativeLinkToMissingBlockedFile(t *testing.T) {
	home, dir := tempHome(t), t.TempDir()
	put(t, filepath.Join(home, "sub", "x"), "")
	if err := os.Symlink(filepath.Join("..", ".cloudflared", "cert.pem"), filepath.Join(home, "sub", "s")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(home, "sub"), filepath.Join(dir, "sub")); err != nil {
		t.Skip(err)
	}
	if !newPathPolicy(nil, nil).isDenied(filepath.Join(dir, "sub", "s")) {
		t.Error("not blocked")
	}
}
