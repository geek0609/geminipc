package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	t.Setenv("PYTHONUTF8", "")   // some people set it for the whole computer
	const ansi = "\xe9 \xfc\r\n" // é ü in the old encoding of Western Windows
	s := startServer(t)
	western := strings.HasPrefix(callTool(t, s, "run_command", object{"command": "[Text.Encoding]::Default.WindowsCodePage"}), "1252")
	for _, test := range []struct {
		command, output string
		saved           string // in out.txt
		western         bool   // only with the old encoding of Western Windows
		needs           string
	}{
		{command: "Get-Content utf8.txt -Encoding UTF8", output: text},
		{command: "gc bom.txt", output: text},
		{command: "gc utf16.txt", output: text},
		{command: "gc utf8.txt -Encoding UTF8 > out.txt; gc out.txt", output: text, saved: "\xef\xbb\xbf" + text + "\r\n"},
		{command: "'" + text + "' | findstr /r .", output: text},
		// files in the old encoding keep their text, however they are written back
		{command: "gc ansi.txt", output: "é ü", western: true},
		{command: "gc ansi.txt | sc out.txt", saved: ansi, western: true},
		{command: "gc ansi.txt | sc out.txt -Encoding UTF8", saved: "\xef\xbb\xbfé ü\r\n", western: true},
		{command: "gc ansi.txt > out.txt", saved: "\xef\xbb\xbfé ü\r\n", western: true},
		{command: "[IO.File]::WriteAllText(\"$pwd/out.txt\", (gc ansi.txt -Raw))", saved: "é ü\r\n", western: true},
		// and so do UTF-8 files that are read and written the same way
		{command: "gc utf8.txt | sc out.txt", saved: text + "\r\n", western: true},
		{command: "Set-ExecutionPolicy Bypass -Scope Process; ./copy.ps1", saved: text + "\r\n", western: true},
		{command: "'" + text + "' | python -c \"import sys; sys.stdout.buffer.write(sys.stdin.buffer.read())\"", output: text, needs: "python"},
		{command: "$env:PYTHONUTF8=1; '" + text + "' | python -c \"print(input())\"", output: text, needs: "python"},
		{command: "python parent.py", saved: "\xe9", western: true, needs: "python"},
		{command: "'" + text + "' | node -e \"process.stdin.pipe(process.stdout)\"", output: text, needs: "node"},
	} {
		t.Run(test.command, func(t *testing.T) {
			t.Parallel()
			if test.western && !western {
				t.Skip("another old encoding")
			}
			if _, err := exec.LookPath(test.needs); test.needs != "" && err != nil {
				t.Skip(err)
			}
			dir := t.TempDir()
			for name, data := range map[string]string{
				"utf8.txt": text + "\r\n", "bom.txt": "\xef\xbb\xbf" + text + "\r\n", "utf16.txt": utf16le(text + "\r\n"), "ansi.txt": ansi,
				"copy.ps1":  "Get-Content utf8.txt | Set-Content out.txt",
				"parent.py": "import subprocess, sys\nt = subprocess.check_output([sys.executable, '-X', 'utf8=0', '-c', 'print(chr(233))'], text=True)\nopen('out.txt', 'w').write(t.strip())\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := callTool(t, s, "run_command", object{"command": test.command, "cwd": dir})
			if !strings.HasSuffix(got, "[exit code 0]") || test.output != "" && !strings.HasPrefix(got, test.output+"\r\n") {
				t.Errorf("got %q", got)
			}
			if saved, _ := os.ReadFile(filepath.Join(dir, "out.txt")); test.saved != "" && string(saved) != test.saved {
				t.Errorf("saved %q", saved)
			}
		})
	}
}

// Closing geminipc keeps startMu locked, so a command that is about to start can't be left running.
func TestNothingStartsWhileClosing(t *testing.T) {
	forgetJobs(t)
	file := filepath.Join(t.TempDir(), "ran")
	startMu.Lock()
	done := make(chan *job)
	go func() { j, _ := startJob("Set-Content '"+file+"' x", t.TempDir()); done <- j }()
	time.Sleep(1500 * time.Millisecond)
	ran, listed := there(file), len(runningJobs())
	startMu.Unlock()
	<-(<-done).done
	if ran || listed != 0 || !there(file) {
		t.Errorf("ran %v, %d jobs listed", ran, listed)
	}
}

// A program that takes long to start holds up neither other programs nor closing for long.
func TestSlowStart(t *testing.T) {
	forgetJobs(t)
	startMu.RLock() // as start does
	j, err := startJob("echo x", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	<-j.done
	j.remove()

	began := time.Now()
	blockStarts(100 * time.Millisecond)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("closing took %s", took)
	}
	if startMu.TryRLock() {
		startMu.RUnlock()
		t.Error("something new can start")
	}
	startMu.RUnlock()
	for startMu.TryRLock() { // blockStarts gets the lock now
		startMu.RUnlock()
		time.Sleep(time.Millisecond)
	}
	blocked := make(chan struct{})
	go func() { startMu.RLock(); startMu.RUnlock(); close(blocked) }()
	select {
	case <-blocked:
		t.Error("something new can start")
	case <-time.After(100 * time.Millisecond):
	}
	startMu.Unlock()
	<-blocked
}
