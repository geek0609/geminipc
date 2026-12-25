package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	hotkeyLegend = "Keys: [p]ause  [r]ead-only  [k]ill job  [n]ote  [u]ndo  [x]wipe secrets  [m]obile approvals  [?]help  [Ctrl+C] quit"
	maxNoteRunes = 1000
)

type rawTerminal interface {
	enterRaw() error
	exitRaw() error
	readKey() (byte, error)
	flushKeys() error // drops keys that were typed but not read yet
}

type cockpitState struct {
	paused   atomic.Bool
	readOnly atomic.Bool
	closing  atomic.Bool

	noteMu      sync.Mutex
	pendingNote string
	lastNote    int // counts the notes

	promptMu sync.Mutex // held while reading a line for n/k/u
	logMu    sync.Mutex // serializes stdout writes and prompt buffering
	bufLogs  []string
	bufLost  int // lines dropped from bufLogs
	inPrompt bool

	// also guarded by logMu
	keys      bool        // someone can press keys
	questions []*question // oldest first
	shown     *question   // the one on the screen, which a and d answer
	showing   *showing    // set with shown
	lastKey   time.Time
	folders   []string // deletes inside these need no answer in this session

	late   map[string]*question // by ID: nobody answered in time, but the phone still may
	grants map[string]time.Time // by question.key: the phone allowed it late, once, until then

	setupPhone func(r *bufio.Reader)
	notify     func(title string) // tells the user that a question is waiting; nil in tests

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
	if c.inPrompt || c.shown != nil {
		var lost int
		c.bufLogs, lost = newestLogs(append(c.bufLogs, formatted))
		c.bufLost += lost
		return
	}
	writeLog(formatted)
}

// newestLogs drops the oldest entries when there are too many, and says how many lines they had.
func newestLogs(logs []string) (kept []string, lost int) {
	lines, bytes := 0, 0
	for i := len(logs) - 1; i >= 0; i-- {
		lines += strings.Count(logs[i], "\n")
		bytes += len(logs[i])
		if i < len(logs)-1 && (lines > maxWindowLines || bytes > maxWindowBytes) {
			for _, old := range logs[:i+1] {
				lost += strings.Count(old, "\n")
			}
			return slices.Clone(logs[i+1:]), lost
		}
	}
	return logs, 0
}

func (c *cockpitState) beginPrompt() {
	c.logMu.Lock()
	c.inPrompt = true
	c.hideQuestion() // shown again after the prompt
	c.logMu.Unlock()
	if c.term != nil {
		_ = c.term.exitRaw()
	}
}

func (c *cockpitState) endPrompt() {
	if c.term != nil {
		_ = c.term.enterRaw()
	}
	c.logMu.Lock()
	c.inPrompt = false
	c.showQuestion()
	c.logMu.Unlock()
}

func (c *cockpitState) setNote(note string) bool {
	clean := strings.TrimSpace(visible(note))
	if clean == "" {
		return false
	}
	clean = truncateRunes(clean, maxNoteRunes)
	c.noteMu.Lock()
	c.pendingNote = clean
	c.lastNote++
	c.noteMu.Unlock()
	return true
}

func (c *cockpitState) takeNote() string {
	note, _ := c.takeNoteFor()
	return note
}

// takeNoteFor also returns what puts the note back, unless the user wrote a newer one, also if that was sent already.
func (c *cockpitState) takeNoteFor() (note string, putBack func()) {
	c.noteMu.Lock()
	defer c.noteMu.Unlock()
	note, taken := c.pendingNote, c.lastNote
	c.pendingNote = ""
	return note, func() {
		c.noteMu.Lock()
		newest := c.lastNote == taken
		if newest {
			c.pendingNote = note
		}
		c.noteMu.Unlock()
		if newest {
			logf("NOTE not delivered, because the connection dropped. It goes with the next tool call")
		} else {
			logf("NOTE not delivered, because the connection dropped. It is not sent again, because you wrote a newer one")
		}
	}
}

func (c *cockpitState) statusTitle() string {
	if c.paused.Load() {
		return "geminipc • PAUSED"
	}
	c.logMu.Lock()
	asking := len(c.questions) > 0
	c.logMu.Unlock()
	if asking {
		return "geminipc • ALLOW COMMAND?"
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
		c.closing.Store(true)
		activeCockpit.Store(nil)
		_ = term.exitRaw()
	})
	c.logMu.Lock()
	c.keys = true
	c.logMu.Unlock()
	c.updateTitle()
	go func() {
		for {
			b, err := term.readKey()
			if err != nil {
				c.logMu.Lock()
				c.keys = false
				c.logMu.Unlock()
				c.refuseQuestions(errAskNoKeys)
				return
			}
			c.handleKey(b, bufio.NewReader(os.Stdin))
		}
	}()
	return nil
}

func (c *cockpitState) readPromptLine(prompt string, r *bufio.Reader) string {
	writeStdout(prompt)
	began := time.Now()
	flushWindow(0)
	// the window was blocked, so what was typed meanwhile is not an answer to something the user could see
	if c.term != nil && time.Since(began) > askQuiet {
		_ = c.term.flushKeys()
	}
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

func (c *cockpitState) handleKey(b byte, r *bufio.Reader) {
	if c.answerKey(b) {
		return
	}
	defer c.refreshQuestion()
	switch b {
	case 'p', 'P':
		paused := !c.paused.Load()
		c.paused.Store(paused)
		if paused {
			c.refuseQuestions(errors.New(errPausedMsg))
		}
		c.updateTitle()
		if paused {
			logf("PAUSED — incoming calls refused until resumed (press p)")
		} else {
			logf("RESUMED — incoming calls allowed")
		}
	case 'r', 'R':
		ro := !c.readOnly.Load()
		c.readOnly.Store(ro)
		if ro {
			c.refuseQuestions(errors.New(errReadOnlyMsg))
		}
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
	case 'm', 'M':
		if c.setupPhone != nil {
			c.setupPhone(r)
		}
	case 'f', 'F':
		c.logMu.Lock()
		had := len(c.folders) > 0
		c.folders = nil
		c.logMu.Unlock()
		if had {
			logf("Deletes in the allowed folders ask again")
		}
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
		c.killJob(id)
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
				c.killJob(j.id)
			}
			return
		}
		id, err := strconv.Atoi(strings.TrimPrefix(choice, "#"))
		if err != nil {
			logf("Cancelled (invalid job number %q)", choice)
			return
		}
		c.killJob(id)
	}
}

func (c *cockpitState) killJob(id int) {
	_, out, err := stopJobParts(id)
	c.updateTitle()
	if err != nil {
		logf("Error: %v", err)
	} else {
		logf("Job #%d: %s", id, out.state)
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
