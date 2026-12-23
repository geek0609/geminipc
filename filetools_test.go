package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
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
