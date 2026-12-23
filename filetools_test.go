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
}
