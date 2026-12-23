package main

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The window is gone after closing, so what it showed is also kept in a file, except on request.
// Lines are redacted in logf before they get here.

const (
	activityLogName = ".geminipc.log"
	maxActivityLog  = 5 << 20 // then it becomes .geminipc.log.1, which replaces the one before
)

var (
	logScrubber  atomic.Pointer[secretScrubber] // set while serving
	activityFile atomic.Pointer[fileLog]        // set while serving
)

type fileLog struct {
	mu   sync.Mutex // a leaf lock, like outMu
	path string
	max  int64
	on   bool
	file *os.File
	size int64
}

func (l *fileLog) isOn() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.on
}

func (l *fileLog) set(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.on = on
	if !on {
		l.close()
	}
}

func (l *fileLog) close() {
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
}

// write gives up on this line when the file can't be written. Gemini's work goes on without it.
func (l *fileLog) write(now time.Time, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.on {
		return
	}
	line := now.Format("2006-01-02 15:04:05") + "  " + strings.ReplaceAll(text, "\n", "\n                     ") + "\n"
	if int64(len(line)) > l.max { // a command can be megabytes long
		const cut = "\n                     [cut]\n"
		line = utf8Prefix(line, int(l.max)-len(cut)) + cut
	}
	if l.file != nil && l.size+int64(len(line)) > l.max {
		l.close()
		_ = os.Rename(l.path, l.path+".1")
	}
	if l.file == nil {
		file, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			file.Close()
			return
		}
		l.file, l.size = file, info.Size()
	}
	n, err := l.file.WriteString(line)
	l.size += int64(n)
	if err != nil {
		l.close()
	}
}
