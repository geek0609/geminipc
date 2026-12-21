package main

import "os"

var interactive, ansi = terminalCapabilities()
var colorEnabled = ansi && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"

func styled(style, text string) string {
	if !colorEnabled {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

func accent(text string) string { return styled("1;36", text) }
