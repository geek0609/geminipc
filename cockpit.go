package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	hotkeyLegend = "Keys: [p]ause  [r]ead-only  [k]ill job  [n]ote  [u]ndo  [x]wipe secrets  [?]help  [Ctrl+C] quit"
	maxNoteRunes = 1000
)

type rawTerminal interface {
	enterRaw() error
	exitRaw() error
	readKey() (byte, error)
}

type cockpitState struct {
	paused   atomic.Bool
	readOnly atomic.Bool

	noteMu      sync.Mutex
	pendingNote string

	promptMu sync.Mutex // held while reading a line for n/k/u
	logMu    sync.Mutex // serializes stdout writes and prompt buffering
	bufLogs  []string
	inPrompt bool

	term    rawTerminal
	undo    *undoTape
	secrets *secretStore
}

var (
	activeCockpit atomic.Pointer[cockpitState]
	restoreMu     sync.Mutex
	restoreFn     func()
)

func setRestoreTerminal(fn func()) {
	restoreMu.Lock()
	restoreFn = fn
	restoreMu.Unlock()
}

// restoreTerminal restores the terminal to its original mode and resets the window title.
// It never acquires cockpit locks so Ctrl+C during a prompt cannot deadlock.
func restoreTerminal() {
	restoreMu.Lock()
	fn := restoreFn
	restoreFn = nil
	restoreMu.Unlock()
	if fn != nil {
		fn()
	}
	setTitle("")
}

func newCockpitState(undo *undoTape) *cockpitState {
	return &cockpitState{undo: undo}
}

func (c *cockpitState) logLine(formatted string) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if c.inPrompt {
		c.bufLogs = append(c.bufLogs, formatted)
		return
	}
	writeStdout(formatted)
}

func (c *cockpitState) beginPrompt() {
	c.logMu.Lock()
	c.inPrompt = true
	c.logMu.Unlock()
	if c.term != nil {
		_ = c.term.exitRaw()
	}
}

func (c *cockpitState) endPrompt() {
	c.logMu.Lock()
	c.inPrompt = false
	buffered := c.bufLogs
	c.bufLogs = nil
	for _, line := range buffered {
		writeStdout(line)
	}
	c.logMu.Unlock()
	if c.term != nil {
		_ = c.term.enterRaw()
	}
}

func (c *cockpitState) setNote(note string) bool {
	clean := strings.TrimSpace(visible(note))
	if clean == "" {
		return false
	}
	clean = truncateRunes(clean, maxNoteRunes)
	c.noteMu.Lock()
	c.pendingNote = clean
	c.noteMu.Unlock()
	return true
}

func (c *cockpitState) takeNote() string {
	c.noteMu.Lock()
	note := c.pendingNote
	c.pendingNote = ""
	c.noteMu.Unlock()
	return note
}

func (c *cockpitState) statusTitle() string {
	if c.paused.Load() {
		return "geminipc • PAUSED"
	}
	if c.readOnly.Load() {
		return "geminipc • READ-ONLY"
	}
	if n := activeJobCount(); n > 0 {
		if n == 1 {
			return "geminipc • 1 job"
		}
		return fmt.Sprintf("geminipc • %d jobs", n)
	}
	return "geminipc"
}

func (c *cockpitState) updateTitle() {
	setTitle(c.statusTitle())
}

func (c *cockpitState) startInteractive(term rawTerminal) error {
	if term == nil {
		return nil
	}
	if err := term.enterRaw(); err != nil {
		return err
	}
	c.term = term
	activeCockpit.Store(c)
	setRestoreTerminal(func() {
		activeCockpit.Store(nil)
		_ = term.exitRaw()
	})
	c.updateTitle()
	go func() {
		for {
			b, err := term.readKey()
			if err != nil {
				return
			}
			c.handleKey(b, bufio.NewReader(os.Stdin))
		}
	}()
	return nil
}

func (c *cockpitState) readPromptLine(prompt string, r *bufio.Reader) string {
	writeStdout(prompt)
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

func (c *cockpitState) handleKey(b byte, r *bufio.Reader) {
	switch b {
	case 'p', 'P':
		paused := !c.paused.Load()
		c.paused.Store(paused)
		c.updateTitle()
		if paused {
			logf("PAUSED — incoming calls refused until resumed (press p)")
		} else {
			logf("RESUMED — incoming calls allowed")
		}
	case 'r', 'R':
		ro := !c.readOnly.Load()
		c.readOnly.Store(ro)
		c.updateTitle()
		if ro {
			logf("READ-ONLY ON — destructive tools and uploads blocked (press r)")
		} else {
			logf("READ-ONLY OFF — all tools allowed")
		}
	case 'k', 'K':
		c.handleKillKey(r)
	case 'n', 'N':
		c.promptMu.Lock()
		c.beginPrompt()
		line := c.readPromptLine("Note for Gemini> ", r)
		c.endPrompt()
		c.promptMu.Unlock()
		if c.setNote(line) {
			logf("NOTE queued for next tool call")
		}
	case 'u', 'U':
		c.handleUndoKey(r)
	case 'x', 'X':
		if c.secrets != nil {
			c.secrets.clear()
		}
		logf("Cleared active RAM secrets")
	case '?':
		logf("%s", hotkeyLegend)
	}
}

func (c *cockpitState) handleKillKey(r *bufio.Reader) {
	running := runningJobs()
	switch len(running) {
	case 0:
		logf("No running jobs.")
	case 1:
		id := running[0].id
		_, _, err := stopJobParts(id)
		c.updateTitle()
		if err != nil {
			logf("Error: %v", err)
		} else {
			logf("Killed job #%d", id)
		}
	default:
		c.promptMu.Lock()
		c.beginPrompt()
		for _, j := range running {
			_, state := jobStateSummary(j)
			writeStdout(fmt.Sprintf("  #%d  %s  %s\n", j.id, state, jobFirstLine(j.command, 60)))
		}
		choice := c.readPromptLine("Kill job # (or 'all', Enter to cancel): ", r)
		c.endPrompt()
		c.promptMu.Unlock()
		if choice == "" {
			return
		}
		if strings.EqualFold(choice, "all") {
			for _, j := range running {
				_, _, _ = stopJobParts(j.id)
			}
			c.updateTitle()
			logf("Killed %d jobs", len(running))
			return
		}
		id, err := strconv.Atoi(strings.TrimPrefix(choice, "#"))
		if err != nil {
			logf("Cancelled (invalid job number %q)", choice)
			return
		}
		_, _, err = stopJobParts(id)
		c.updateTitle()
		if err != nil {
			logf("Error: %v", err)
		} else {
			logf("Killed job #%d", id)
		}
	}
}

func (c *cockpitState) handleUndoKey(r *bufio.Reader) {
	if c.undo == nil {
		logf("Nothing to undo.")
		return
	}
	entries := c.undo.list()
	if len(entries) == 0 {
		logf("Nothing to undo.")
		return
	}
	c.promptMu.Lock()
	c.beginPrompt()
	limit := min(len(entries), 10)
	for _, e := range entries[:limit] {
		note := ""
		if e.Existed && e.Snapshot == "" {
			note = " (no snapshot)"
		}
		writeStdout(fmt.Sprintf("  #u%d  %s  %s%s\n", e.ID, strings.ToUpper(e.Kind), e.Path, note))
	}
	choice := c.readPromptLine("Undo # (Enter for latest, 'c' to cancel): ", r)
	c.endPrompt()
	c.promptMu.Unlock()
	if strings.EqualFold(choice, "c") {
		return
	}
	id := entries[0].ID
	if choice != "" {
		parsed, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(choice, "#"), "u"))
		if err != nil {
			logf("Cancelled (invalid undo id %q)", choice)
			return
		}
		id = parsed
	}
	msg, err := c.undo.revert(id)
	if err != nil {
		logf("Undo failed: %v", err)
		return
	}
	logf("UNDO  %s", msg)
}
