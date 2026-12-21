package main

import (
	"os"
	"strings"
	"sync"
)

var interactive, ansi = terminalCapabilities()
var colorEnabled = ansi && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"

// outMu is the lowest-level leaf lock. Never acquire any other lock while holding outMu.
var outMu sync.Mutex

func writeStdout(s string) {
	outMu.Lock()
	_, _ = os.Stdout.WriteString(s)
	outMu.Unlock()
}

func setTitle(title string) {
	if !ansi {
		return
	}
	clean := strings.Map(func(r rune) rune {
		if r == '\x1b' || r == '\x07' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, title)
	writeStdout("\x1b]0;" + clean + "\x07")
}

func styled(style, text string) string {
	if !colorEnabled {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

func accent(text string) string { return styled("1;36", text) }
