package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func utf16le(text string) string {
	out := "\xff\xfe"
	for _, u := range utf16.Encode([]rune(text)) {
		out += string([]byte{byte(u), byte(u >> 8)})
	}
	return out
}

func TestPowerShellEncodings(t *testing.T) {
	const text = "日本 é ✓"
	const ansi = "\xe9 \xfc" // é ü in the old encoding of Western Windows
	s := startServer(t)
	dir := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("utf8.txt", text+"\r\n")
	write("bom.txt", "\xef\xbb\xbf"+text+"\r\n")
	write("utf16.txt", utf16le(text+"\r\n"))
	write("ansi.txt", ansi+"\r\n")
	write("same.txt", text+"\r\n")
	write("old.txt", ansi+"\r\n")
	write("config.json", `{"name":"a日本"}`+"\r\n")
	write("replace.ps1", "(Get-Content config.json) -replace 'a','b' | Set-Content config.json")
	run := func(command string) string {
		t.Helper()
		return callTool(t, s, "run_command", object{"command": command, "cwd": dir})
	}
	acp := run("[Text.Encoding]::Default.WindowsCodePage")

	t.Run("commands", func(t *testing.T) {
		for command, want := range map[string]string{
			"Get-Content utf8.txt":           text,
			"(cat utf8.txt -Raw).Trim()":     text,
			"gc utf8.txt -Tail 1":            text,
			"gci utf8.txt | gc":              text,
			"gc bom.txt":                     text,
			"gc utf16.txt":                   text,
			"gc utf16.txt -Encoding Unicode": text,
			"(gc utf8.txt -Encoding Byte -TotalCount 3) -join ' '":    "230 151 165",
			"$env:X='y'; gc env:X":                                    "y",
			"gc utf8.txt > copy.txt; gc copy.txt":                     text,
			"gc utf8.txt | sc copy2.txt -Encoding UTF8; gc copy2.txt": text,
			"gc ansi.txt":                   "\uFFFD \uFFFD", // visibly wrong, not silently
			"'" + text + "' | findstr /r .": text,
		} {
			t.Run(command, func(t *testing.T) {
				t.Parallel()
				if got := callTool(t, s, "run_command", object{"command": command, "cwd": dir}); got != want+"\r\n\n[exit code 0]" {
					t.Errorf("got %q", got)
				}
			})
		}
	})
	if strings.HasPrefix(acp, "1252") {
		if got := run("gc ansi.txt -Encoding Default"); !strings.HasPrefix(got, "é ü\r\n") {
			t.Errorf("-Encoding Default: %q", got)
		}
		if got := run("gc old.txt | Set-Content new.txt; exit"); !strings.HasSuffix(got, "[exit code 0]") {
			t.Error(got)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "new.txt")); string(got) != ansi+"\r\n" {
			t.Errorf("an old file became %q", got)
		}
		// what is read and written back stays the same, also in a script
		run("(gc same.txt) | Set-Content same.txt")
		if got, _ := os.ReadFile(filepath.Join(dir, "same.txt")); string(got) != text+"\r\n" {
			t.Errorf("a UTF-8 file became %q", got)
		}
		run("Set-ExecutionPolicy Bypass -Scope Process; ./replace.ps1")
		if got, _ := os.ReadFile(filepath.Join(dir, "config.json")); string(got) != `{"nbme":"b日本"}`+"\r\n" {
			t.Errorf("a script made %q", got)
		}
	}
	if got := run("gc missing.txt"); !strings.Contains(got, "missing.txt") || !strings.HasSuffix(got, "[exit code 1]") {
		t.Errorf("missing file: %q", got)
	}
	if _, err := exec.LookPath("python"); err == nil {
		if got := run("'" + text + "' | python -c \"import sys; t=sys.stdin.read(); print(len(t.strip()), t)\""); !strings.HasPrefix(got, "6 "+text) {
			t.Errorf("python: %q", got)
		}
	}
}

func TestReadsAsUTF8(t *testing.T) {
	for command, want := range map[string]bool{
		"Get-Content a.txt":                                            true,
		"gc a | sc b -Encoding UTF8":                                   true,
		"gc a | Set-Content b -enc:utf8":                               true,
		"gc a | Out-File b":                                            true,
		"(gc a) | SET-CONTENT a":                                       false,
		"gc a | ac b":                                                  false,
		"gc a | sc b -Encoding UTF8; gc c | sc d":                      false,
		"gc a | Out-File -Encoding default b":                          false,
		"[IO.File]::WriteAllText('b',(gc a),[Text.Encoding]::Default)": false,
	} {
		if readsAsUTF8(command) != want {
			t.Errorf("%s: want %v", command, want)
		}
	}
}
