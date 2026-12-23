package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func utf16File(order binary.AppendByteOrder, text string) string {
	data := order.AppendUint16(nil, 0xFEFF)
	for _, unit := range utf16.Encode([]rune(text)) {
		data = order.AppendUint16(data, unit)
	}
	return string(data)
}

func TestGrepSaysWhatItSkipped(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	// lines longer than any buffer, and matches at the very start and end
	big := "first needle\n" + strings.Repeat(strings.Repeat("x", 99)+"\n", 60_000) + strings.Repeat("y", 100_000) + "needle\nlast needle"
	put(t, filepath.Join(dir, "sub", "big.log"), big)
	put(t, filepath.Join(dir, "bin.dat"), "needle\x00")
	put(t, filepath.Join(dir, "a.txt"), "nothing\n")
	linkFolder(t, t.TempDir(), filepath.Join(dir, "elsewhere"))

	got := callTool(t, s, "grep_files", object{"path": dir, "query": "needle"})
	for _, want := range []string{"No matches found", "[not searched: 1 over 5 MB (sub/big.log;", "1 binary", "1 link to a folder]"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in %q", want, got)
		}
	}
	put(t, filepath.Join(dir, "a.txt"), "a needle\n")
	if got := callTool(t, s, "grep_files", object{"path": dir, "query": "needle"}); !strings.HasPrefix(got, "a.txt:1: a needle\n[") || !strings.Contains(got, "1 link to a folder]") {
		t.Error(got)
	}
	if got := callTool(t, s, "grep_files", object{"path": filepath.Join(dir, "a.txt"), "query": "nowhere"}); got != "No matches found." {
		t.Error(got)
	}
	if got := callTool(t, s, "grep_files", object{"path": filepath.Join(dir, "bin.dat"), "query": "needle"}); !strings.Contains(got, "binary") {
		t.Error(got)
	}

	file := filepath.Join(dir, "sub", "big.log")
	got = callTool(t, s, "grep_files", object{"path": file, "query": "NEEDLE", "context": 1})
	for _, want := range []string{"big.log:1: first needle\nbig.log-2- xxx", "\n--\nbig.log-60001- xxx", "\nbig.log:60002: yyy", "\nbig.log:60003: last needle"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in %.900q", want, got)
		}
	}
	if got := callTool(t, s, "grep_files", object{"path": file, "query": "absent"}); got != "No matches found." {
		t.Error(got)
	}
	if got := callTool(t, s, "grep_files", object{"path": file, "query": "needle", "max_results": 1, "context": 2}); !strings.HasPrefix(got, "big.log:1: first needle\nbig.log-2- xxx") ||
		!strings.Contains(got, "\nbig.log-3- xxx") || strings.Contains(got, "-4-") || !strings.Contains(got, "max_results limit of 1") {
		t.Errorf("%.600q", got)
	}
}

func TestGrepVeryLongLine(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "one.json")
	put(t, file, "early"+strings.Repeat("x", maxGrepLineBytes)+"late\nnext line")
	if got := callTool(t, s, "grep_files", object{"path": file, "query": "early"}); !strings.HasPrefix(got, "one.json:1: early") {
		t.Errorf("%.300q", got)
	}
	if got := callTool(t, s, "grep_files", object{"path": file, "query": "late"}); !strings.Contains(got, "No matches found") || !strings.Contains(got, "1 line after its first 5 MB") {
		t.Errorf("%.300q", got)
	}
	if got := callTool(t, s, "grep_files", object{"path": file, "query": "next"}); !strings.HasPrefix(got, "one.json:2: next line") {
		t.Errorf("%.300q", got)
	}
}

func TestUTF16(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	text := "first line\r\ncafé 🎉 needle\r\n" + strings.Repeat("filler 🎉\r\n", 3000) + "the end"
	for name, order := range map[string]binary.AppendByteOrder{"le.txt": binary.LittleEndian, "be.txt": binary.BigEndian} {
		file := filepath.Join(dir, name)
		put(t, file, utf16File(order, text))
		if got := callTool(t, s, "read_file", object{"path": file, "offset": 2, "limit": 1}); !strings.HasPrefix(got, "café 🎉 needle") {
			t.Errorf("%s: %.200q", name, got)
		}
		if got := callTool(t, s, "grep_files", object{"path": file, "query": "É 🎉 NEEDLE"}); got != name+":2: café 🎉 needle" {
			t.Errorf("%s: %.200q", name, got)
		}
		if got := callTool(t, s, "edit_file", object{"path": file, "old_text": "🎉 needle\nfiller", "new_text": "日本\nneedle 🚀"}); got != "Saved" {
			t.Errorf("%s: %s", name, got)
		}
		want := utf16File(order, strings.Replace(text, "🎉 needle\r\nfiller", "日本\r\nneedle 🚀", 1))
		if data, _ := os.ReadFile(file); string(data) != want {
			t.Errorf("%s: edit_file changed the encoding: %.60q", name, data)
		}
		// a half character can't be written back as it was
		broken := utf16File(order, "needle") + "\x00\xd8"
		if name == "be.txt" {
			broken = utf16File(order, "needle") + "\xd8\x00"
		}
		for _, broken := range []string{broken, utf16File(order, "needle") + "x"} {
			put(t, file, broken)
			if got := callTool(t, s, "edit_file", object{"path": file, "old_text": "needle", "new_text": "x"}); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, "UTF-16") {
				t.Errorf("%s: %s", name, got)
			}
			if data, _ := os.ReadFile(file); string(data) != broken {
				t.Errorf("%s: a file with broken text was changed", name)
			}
		}
	}
	utf32 := filepath.Join(dir, "utf32.txt")
	put(t, utf32, "\xff\xfe\x00\x00n\x00\x00\x00")
	if got := callTool(t, s, "read_file", object{"path": utf32}); !strings.Contains(got, "binary file") {
		t.Errorf("%q", got)
	}
}

func TestFileToolsNeedAFile(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	for _, tool := range []string{"read_file", "edit_file"} {
		if got := callTool(t, s, tool, object{"path": t.TempDir(), "old_text": "a", "new_text": "b"}); !strings.Contains(got, "folder") {
			t.Errorf("%s: %s", tool, got)
		}
	}
}

func TestReadFilePages(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "long.txt")
	var all strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&all, "line %d é%s\n", i, strings.Repeat("x", i%30))
	}
	put(t, file, all.String())
	read := func(args object) string {
		args["path"] = file
		return callTool(t, s, "read_file", args)
	}

	// following the notes gives every line once
	footer := regexp.MustCompile(`\n\[lines (\d+)-(\d+) of 5000(?:\. Use offset (\d+) to go on)?\]$`)
	var joined strings.Builder
	pages := 0
	for next := "1"; next != ""; pages++ {
		offset, _ := strconv.Atoi(next)
		got := read(object{"offset": offset})
		m := footer.FindStringSubmatchIndex(got)
		if m == nil || pages > 20 || len(got) > shortenLimit+100 {
			t.Fatalf("page %d, %d bytes: %q", pages, len(got), got[max(0, len(got)-100):])
		}
		if from := got[m[2]:m[3]]; from != next {
			t.Errorf("starts at %s, not %s", from, next)
		}
		joined.WriteString(got[:m[0]] + "\n")
		next = ""
		if m[6] >= 0 {
			next = got[m[6]:m[7]]
		}
	}
	if joined.String() != all.String() || pages < 4 {
		t.Errorf("%d pages don't make up the file", pages)
	}

	put(t, file, "one\ntwo\nthree\nfour\n")
	for _, c := range []struct {
		args object
		want string
	}{
		{object{}, "one\ntwo\nthree\nfour\n"},
		{object{"offset": 2, "limit": 2}, "two\nthree\n[lines 2-3 of 4. Use offset 4 to go on]"},
		{object{"limit": 1}, "one\n[line 1 of 4. Use offset 2 to go on]"},
		{object{"offset": 3, "limit": 1e18}, "three\nfour\n[lines 3-4 of 4]"},
		{object{"offset": -3, "limit": 2}, "two\nthree\n[lines 2-3 of 4. Use offset 4 to go on]"},
		{object{"offset": -2}, "three\nfour"},
		{object{"offset": 5}, "[offset 5 is past the end. The last line is 4]"},
	} {
		if got := read(c.args); got != c.want {
			t.Errorf("%v: %q", c.args, got)
		}
	}
	put(t, file, "")
	if got := read(object{"offset": 1}); got != "[this file is empty]" {
		t.Errorf("empty: %q", got)
	}

	// a line that doesn't fit on a page, cut between two characters
	put(t, file, "short\n"+strings.Repeat("é", 20000)+"END\nlast")
	if got := read(object{"offset": 1}); got != "short\n[line 1 of 3. Use offset 2 to go on]" {
		t.Errorf("%.200q", got)
	}
	want := strings.Repeat("é", 12000) + "\n[line 2 of 3. Use offset 3 to go on. Only the first 24000 of its 40003 bytes fit here, so use run_command for the rest of it]"
	if got := read(object{"offset": 2}); got != want {
		t.Errorf("%.100q ... %q", got, got[max(0, len(got)-200):])
	}
	if got := read(object{"offset": 3}); got != "last\n[line 3 of 3]" {
		t.Errorf("%q", got)
	}
	put(t, file, strings.Repeat("x", shortenLimit)+"\r\nlast\r\n") // a line that just fits
	if got := read(object{"offset": 1}); !strings.HasSuffix(got, "xx\r\n[line 1 of 2. Use offset 2 to go on]") {
		t.Errorf("%q", got[max(0, len(got)-200):])
	}
}

// linkFile makes a symlink to a file, which Windows may not allow.
func linkFile(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
}

func TestWritesThroughLinks(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "Real Folder", "Config.TXT")
	put(t, real, "one two")
	direct, chain, inside := filepath.Join(dir, "direct"), filepath.Join(dir, "chain"), filepath.Join(dir, "folder", "config")
	linkFile(t, filepath.Join("Real Folder", "Config.TXT"), direct)
	linkFile(t, direct, chain)
	linkFolder(t, filepath.Join(dir, "Real Folder"), filepath.Join(dir, "folder")) // a junction on Windows
	linkFile(t, "Config.TXT", inside)

	for _, path := range []string{direct, chain, inside} {
		for tool, args := range map[string]object{
			"edit_file":  {"path": path, "old_text": "two", "new_text": "2"},
			"write_file": {"path": path, "content": "one 2"},
		} {
			if got := callTool(t, s, tool, args); !strings.HasPrefix(got, "Saved in ") || !strings.HasSuffix(got, "Config.TXT, which this link leads to") {
				t.Errorf("%s %s: %s", tool, path, got)
			}
			check := func(want string) {
				t.Helper()
				if data, _ := os.ReadFile(real); string(data) != want {
					t.Errorf("%s %s: the real file has %q", tool, path, data)
				}
				if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Errorf("%s %s: the link is gone", tool, path)
				}
			}
			check("one 2")
			if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil {
				t.Error(err)
			}
			check("one two")
		}
	}

	// undo changes the file that was edited, not where the link leads by then
	other := filepath.Join(dir, "other.txt")
	put(t, other, "one 2")
	callTool(t, s, "write_file", object{"path": direct, "content": "one 2"})
	os.Remove(direct)
	linkFile(t, other, direct)
	if _, err := s.undo.revert(s.undo.list()[0].ID); err != nil {
		t.Error(err)
	}
	if a, _ := os.ReadFile(real); string(a) != "one two" {
		t.Errorf("not restored: %q", a)
	}
	if b, _ := os.ReadFile(other); string(b) != "one 2" {
		t.Errorf("undo changed another file: %q", b)
	}
}

func TestLinksThatCannotBeWritten(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	blocked, private := filepath.Join(home, ".geminipc.json"), filepath.Join(dir, "private")
	put(t, blocked, "hidden")
	put(t, filepath.Join(private, "a.txt"), "hidden")
	put(t, filepath.Join(home, "sub", "x"), "")
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{private}})
	linkFolder(t, home, filepath.Join(dir, "home"))

	links := map[string]string{
		"settings":             blocked,
		"through a folder":     filepath.Join(dir, "home", ".geminipc.json"),
		"denyPaths":            filepath.Join(private, "a.txt"),
		"relative":             filepath.Join("private", "a.txt"),
		"missing blocked file": filepath.Join(home, ".cloudflared", "cert.pem"),
	}
	n := 0
	for name, target := range links {
		n++
		first, second := filepath.Join(dir, fmt.Sprint("l", n)), filepath.Join(dir, fmt.Sprint("m", n))
		linkFile(t, target, first)
		linkFile(t, first, second)
		for _, path := range []string{first, second} {
			for _, tool := range []string{"write_file", "edit_file"} {
				if got := callTool(t, s, tool, object{"path": path, "content": "x", "old_text": "hidden", "new_text": "x"}); got != "Error: "+errPathBlocked.Error() {
					t.Errorf("%s, %s: %s", name, tool, got)
				}
			}
		}
	}

	missing, folder, loop := filepath.Join(dir, "to-missing"), filepath.Join(dir, "to-folder"), filepath.Join(dir, "loop")
	linkFile(t, filepath.Join(dir, "nothing"), missing)
	linkFile(t, home, folder)
	linkFile(t, loop, loop)
	wants := map[string]string{missing: "doesn't exist", folder: "folder", loop: ""}
	at := time.Now()
	if newPathPolicy(nil, nil).checkPath(loop); time.Since(at) > 2*time.Second {
		t.Errorf("checking a link to itself took %v", time.Since(at))
	}
	for path, want := range wants {
		for _, tool := range []string{"write_file", "edit_file"} {
			if got := callTool(t, s, tool, object{"path": path, "content": "x", "old_text": "a", "new_text": "x"}); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, want) {
				t.Errorf("%s %s: %s", tool, path, got)
			}
		}
	}
	if there(filepath.Join(dir, "nothing")) || len(s.undo.list()) != 0 {
		t.Error("something was written")
	}
	for _, path := range []string{blocked, filepath.Join(private, "a.txt")} {
		if data, _ := os.ReadFile(path); string(data) != "hidden" {
			t.Errorf("%s was changed", path)
		}
	}
}

// The link changes after the check. The checked file is written, never the new target.
func TestLinkSwappedBeforeWrite(t *testing.T) {
	home := tempHome(t)
	dir := t.TempDir()
	real, blocked, path := filepath.Join(dir, "real.txt"), filepath.Join(home, ".geminipc.json"), filepath.Join(dir, "link")
	put(t, real, "one")
	put(t, blocked, "one")
	linkFile(t, real, path)
	target, err := newPathPolicy(nil, nil).writeTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	linkFile(t, blocked, path)
	u := newUndoTape()
	t.Cleanup(u.cleanup)
	if _, err := u.write("write", target, strings.NewReader("two"), true, nil); err != nil {
		t.Fatal(err)
	}
	// and a real file that became a link is not followed
	os.Remove(real)
	linkFile(t, blocked, real)
	if _, err := u.write("write", target, strings.NewReader("three"), true, nil); err == nil {
		t.Error("wrote through a link that came later")
	}
	if data, _ := os.ReadFile(blocked); string(data) != "one" {
		t.Errorf("the settings were changed to %q", data)
	}
}

// A link that is switched between the check and opening must not show a blocked file.
func TestLinkSwappedBeforeRead(t *testing.T) {
	home := tempHome(t)
	dir := t.TempDir()
	fine, blocked, path := filepath.Join(dir, "fine.txt"), filepath.Join(home, ".geminipc.json"), filepath.Join(dir, "link")
	put(t, fine, "fine")
	put(t, blocked, "hidden")
	linkFile(t, blocked, path)
	m := newPathPolicy(nil, nil).matcher()
	if _, _, err := openChecked(path, m.check); err != errPathBlocked {
		t.Errorf("still leads to the blocked file: %v", err)
	}
	opened, err := os.Open(path) // the blocked file
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	os.Remove(path)
	linkFile(t, fine, path)
	if _, err := checkOpened(opened, path, m.check); err == nil {
		t.Error("the blocked file counts as the one that the link leads to now")
	}
	file, _, err := openChecked(path, m.check)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()

	// the same for a folder on the way to a file that is written
	linkFolder(t, home, filepath.Join(dir, "folder"))
	s := startServer(t)
	for _, name := range []string{".geminipc.json", filepath.Join(".ssh", "authorized_keys")} {
		if _, err := s.undo.write("upload", filepath.Join(dir, "folder", name), strings.NewReader("x"), true, nil); err != errPathBlocked {
			t.Errorf("%s: %v", name, err)
		}
		if left, _ := filepath.Glob(filepath.Join(home, name+"*.part")); len(left) != 0 {
			t.Errorf("left over: %v", left)
		}
	}
	if data, _ := os.ReadFile(blocked); string(data) != "hidden" || there(filepath.Join(home, ".ssh", "authorized_keys")) {
		t.Error("a blocked file was written")
	}
}

func TestSearchInLinkedFolder(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	dir := t.TempDir()
	put(t, filepath.Join(dir, "real", "sub", "a.txt"), "needle")
	put(t, filepath.Join(home, ".ssh", "id"), "needle")
	link, blocked := filepath.Join(dir, "link"), filepath.Join(dir, "blocked")
	linkFolder(t, filepath.Join(dir, "real"), link)
	linkFolder(t, home, blocked)
	if got := callTool(t, s, "grep_files", object{"path": link, "query": "needle"}); got != "sub/a.txt:1: needle" {
		t.Error(got)
	}
	if got := callTool(t, s, "search_files", object{"path": link}); !strings.HasPrefix(got, "sub/a.txt\t") {
		t.Error(got)
	}
	if got := callTool(t, s, "grep_files", object{"path": blocked, "query": "needle"}); got != "No matches found." {
		t.Error(got)
	}
}

// Blocked files must not show up in what was not searched.
func TestGrepHidesBlockedFiles(t *testing.T) {
	home := tempHome(t)
	s := startServer(t)
	private := filepath.Join(home, "private")
	big := strings.Repeat("x", maxGrepFileBytes+1)
	put(t, filepath.Join(home, ".ssh", "big"), big)
	put(t, filepath.Join(home, ".geminipc.json.old"), big)
	put(t, filepath.Join(private, "bin"), "\x00")
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{private}})
	linkFolder(t, private, filepath.Join(home, "to-private"))
	if got := callTool(t, s, "grep_files", object{"path": home, "query": "needle", "include_ignored": true}); got != "No matches found." {
		t.Error(got)
	}
}
