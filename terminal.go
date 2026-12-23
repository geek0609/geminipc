package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var interactive, ansi = terminalCapabilities()
var colorEnabled = ansi && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"

// outMu is the lowest-level leaf lock. Never acquire any other lock while holding outMu.
var outMu sync.Mutex

// While text is selected in the classic Windows console, every write to it waits until the selection ends.
// Gemini's work must not wait for that, so while geminipc serves, only the goroutine of startWindow writes.
// Everything here is guarded by outMu.
var window struct {
	wake    chan struct{} // nil until startWindow: then writes go out directly
	items   []windowItem
	lines   int // in log items
	bytes   int // the same
	dropped int // lines, not reported yet
	title   *string
}

const (
	maxWindowLines = 1000 // log lines that wait for the window. Older ones are dropped
	maxWindowBytes = 1 << 20
	exitFlush      = 2 * time.Second // Windows ends geminipc about 5 seconds after its window is closed
)

type windowItem struct {
	text  string
	log   bool         // a log line, which can be dropped because the log file has it too
	stale *atomic.Bool // when it becomes true before the text is written, the text is skipped
	after func()       // called without locks when the text is on the screen
}

func (i windowItem) isStale() bool { return i.stale != nil && i.stale.Load() }

// startWindow lets writes return at once from now on.
func startWindow() {
	outMu.Lock()
	defer outMu.Unlock()
	if window.wake == nil {
		window.wake = make(chan struct{}, 1)
		go writeWindow(window.wake)
	}
}

func writeWindow(wake chan struct{}) {
	for range wake {
		for {
			outMu.Lock()
			title, dropped, more := window.title, window.dropped, len(window.items) > 0
			window.title = nil
			var item windowItem
			if more {
				item = window.items[0]
				window.items[0] = windowItem{}
				window.items = window.items[1:]
				window.dropped = 0
				if item.log {
					window.lines -= strings.Count(item.text, "\n")
					window.bytes -= len(item.text)
				}
			}
			outMu.Unlock()
			if title != nil {
				_, _ = os.Stdout.WriteString(*title)
			}
			if !more {
				break
			}
			if dropped > 0 {
				_, _ = os.Stdout.WriteString(droppedNote(dropped))
			}
			if item.isStale() {
				continue
			}
			if item.text != "" {
				_, _ = os.Stdout.WriteString(item.text)
			}
			if item.after != nil {
				item.after()
			}
		}
	}
}

func droppedNote(lines int) string {
	note := fmt.Sprintf("  [%d lines are not shown, because this window could not keep up", lines)
	if l := activityFile.Load(); l != nil && l.isOn() {
		note += ". They are in ~/" + activityLogName
	}
	return note + "]\n"
}

func queueWindow(item windowItem) {
	outMu.Lock()
	if window.wake == nil {
		_, _ = os.Stdout.WriteString(item.text)
		outMu.Unlock()
		if item.after != nil {
			item.after()
		}
		return
	}
	// questions that ended would otherwise pile up while the window is blocked
	window.items = append(slices.DeleteFunc(window.items, windowItem.isStale), item)
	if item.log {
		window.lines += strings.Count(item.text, "\n")
		window.bytes += len(item.text)
	}
	// the newest item always stays
	for i := 0; i < len(window.items)-1 && (window.lines > maxWindowLines || window.bytes > maxWindowBytes); {
		old := window.items[i]
		if !old.log {
			i++
			continue
		}
		lines := strings.Count(old.text, "\n")
		window.lines -= lines
		window.bytes -= len(old.text)
		window.dropped += lines
		window.items = slices.Delete(window.items, i, i+1)
	}
	wakeWindow()
	outMu.Unlock()
}

// wakeWindow never waits. The caller holds outMu.
func wakeWindow() {
	select {
	case window.wake <- struct{}{}:
	default: // it is awake already
	}
}

// flushWindow waits until everything written so far is on the screen, or for the given time. 0 is without a limit.
func flushWindow(limit time.Duration) {
	done := make(chan struct{})
	queueWindow(windowItem{after: func() { close(done) }})
	var late <-chan time.Time
	if limit > 0 {
		late = time.After(limit)
	}
	select {
	case <-done:
	case <-late:
	}
}

// writeStdout is for prompts and other text that must not get lost. logf writes log lines.
func writeStdout(s string) { queueWindow(windowItem{text: s}) }

func writeLog(s string) { queueWindow(windowItem{text: s, log: true}) }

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
	text := "\x1b]0;" + clean + "\x07"
	outMu.Lock()
	if window.wake == nil {
		_, _ = os.Stdout.WriteString(text)
		outMu.Unlock()
		return
	}
	window.title = &text // only the newest title matters
	wakeWindow()
	outMu.Unlock()
}

func styled(style, text string) string {
	if !colorEnabled {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

func accent(text string) string { return styled("1;36", text) }
