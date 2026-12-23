package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// With askInWindow on, the riskiest commands wait for a key in the geminipc window.
// Gemini's own check can be talked into anything, but Gemini can't press a key here.

var (
	// Shorter than maxWait, because waiting for the key and for the output happen in one request.
	askWait = 60 * time.Second
	// A or D only counts after this long without another key. This ignores keys from someone who was
	// already typing, a key that is still held down, and arrow keys, which end in A or D on macOS and Linux.
	askQuiet = time.Second
)

const maxAskLines = 200 // more than anyone can check in the time there is

var (
	errAskRefused = errors.New("not run, because the user refused this command in the geminipc window. " +
		"Do not send it again, and do not try to get the same result in another way, such as a different command, a script or smaller steps. " +
		"Tell the user that it was refused and ask what they want instead")
	errAskNoAnswer = errors.New("not run, because nobody allowed it in the geminipc window in time. " +
		"The computer this command is for wants a key press there before a command deletes whole folders or changes a disk. " +
		"Do not try another way. Tell the user, and send it again only when they say they are at that computer")
	errAskNoKeys = errors.New("not run. The computer this command is for wants a key press in the geminipc window before a command deletes whole folders or changes a disk, " +
		"but geminipc can't read keys there, because it is not running in a terminal. " +
		"Do not try another way. Tell the user. They can start geminipc in a terminal on that computer, or run the command themselves")
	errAskTooLong = errors.New("not run, because the user has to allow this command in the geminipc window and it is too long to check there. " +
		"Send the part that deletes folders or changes a disk as a short command of its own")
	errAskClosing = errors.New("not run, because geminipc is closing")
	errAskGone    = errors.New("not run, because the request was cancelled before the user answered")
)

type question struct {
	text   string
	warned bool
	done   chan error // gets one answer, nil when the command may run
}

// askUser waits until the user allows a command that already passed Gemini's own check.
// It returns how long the command may still be waited for in this request.
func (s *server) askUser(command, cwd string, meta *callMeta) (time.Duration, error) {
	ctx, began := context.Background(), time.Now()
	if meta != nil && meta.ctx != nil {
		ctx, began = meta.ctx, meta.began
	}
	folder, err := filepath.Abs(cwd)
	if err != nil {
		return 0, err
	}
	text, err := questionText(s.scrubber.redact(command), s.scrubber.redact(folder), terminalWidth())
	if err == nil {
		err = s.cockpit.ask(ctx, text, began)
	}
	if err == nil {
		logf("ALLOWED by a key press")
		// checked last, right before the command starts
		err = s.cockpit.stillAllowed(ctx, began)
	}
	if err != nil {
		status := "not run"
		switch {
		case errors.Is(err, errAskRefused):
			status = "refused by the user"
			logf("REFUSED by a key press")
		case errors.Is(err, errAskNoAnswer):
			status = "no answer"
			logf("REFUSED, because nobody answered in time")
		default:
			logf("REFUSED  %v", err)
		}
		if meta != nil {
			meta.status = status
		}
		return 0, err
	}
	return max(maxWait-time.Since(began), 0), nil
}

// ask shows a question and waits for its answer. Questions are shown one at a time.
func (c *cockpitState) ask(ctx context.Context, text string, began time.Time) error {
	left := askWait - time.Since(began)
	if left <= 0 { // an earlier call in the same request took the time
		return errAskNoAnswer
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	q := &question{text: text, done: make(chan error, 1)}

	c.logMu.Lock()
	err := c.blocked()
	if err == nil && !c.keys {
		err = errAskNoKeys
	}
	if err != nil {
		c.logMu.Unlock()
		return err
	}
	c.questions = append(c.questions, q)
	if c.inPrompt {
		writeStdout("\a\n  A command is waiting for your answer. Finish or cancel this first.\n")
	}
	c.showQuestion()
	c.logMu.Unlock()
	c.updateTitle()
	defer c.updateTitle()

	select {
	case err = <-q.done:
		return err
	case <-ctx.Done():
		err = errAskGone
	case <-timer.C:
		err = errAskNoAnswer
	}
	c.logMu.Lock()
	c.settle(q, err)
	c.logMu.Unlock()
	return <-q.done // a key pressed at the same moment may have been first
}

// blocked says why no command may start now. Pause, read-only and closing are set before
// the open questions are ended, so checking this with logMu held misses none of them.
func (c *cockpitState) blocked() error {
	switch {
	case c.closing.Load():
		return errAskClosing
	case c.paused.Load():
		return errors.New(errPausedMsg)
	case c.readOnly.Load():
		return errors.New(errReadOnlyMsg)
	}
	return nil
}

func (c *cockpitState) stillAllowed(ctx context.Context, began time.Time) error {
	if err := c.blocked(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errAskGone
	}
	// the clock on the wall also counts time asleep, which timers may not
	if time.Since(began) >= maxWait || time.Now().Round(0).Sub(began.Round(0)) >= maxWait {
		return errAskNoAnswer
	}
	return nil
}

// settle answers a question once and shows the next one. The caller holds logMu.
func (c *cockpitState) settle(q *question, answer error) {
	for i, open := range c.questions {
		if open != q {
			continue
		}
		c.questions = append(c.questions[:i:i], c.questions[i+1:]...)
		q.done <- answer
		if c.shown == q {
			c.shown = nil
			c.showQuestion()
		}
		return
	}
}

// refuseQuestions ends every open question with the same answer.
func (c *cockpitState) refuseQuestions(answer error) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	open := c.questions
	c.questions = nil
	c.shown = nil
	for _, q := range open {
		q.done <- answer
	}
	c.flushLogs()
}

// showQuestion shows the oldest question, or the log lines that waited when there is none.
// Other lines wait while it is open, so they can't push it out of sight. The caller holds logMu.
func (c *cockpitState) showQuestion() {
	if c.inPrompt || c.shown != nil {
		return
	}
	c.flushLogs()
	if len(c.questions) == 0 {
		return
	}
	c.shown = c.questions[0]
	c.shown.warned = false
	writeStdout("\a" + c.shown.text)
	_ = c.term.flushKeys() // typed before the question was there
	c.lastKey = time.Now()
}

func (c *cockpitState) flushLogs() {
	if c.inPrompt || c.shown != nil {
		return
	}
	for _, line := range c.bufLogs {
		writeStdout(line)
	}
	c.bufLogs = nil
}

// refreshQuestion shows what another key did, with the question below it again.
func (c *cockpitState) refreshQuestion() {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if c.shown != nil && len(c.bufLogs) > 0 {
		c.shown = nil
		c.showQuestion()
	}
}

// answerKey reports whether a key was meant for the question on the screen.
func (c *cockpitState) answerKey(b byte) bool {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	q := c.shown
	if q == nil {
		return false
	}
	now := time.Now()
	soon := now.Sub(c.lastKey) < askQuiet
	c.lastKey = now
	var answer error
	switch b {
	case 'a', 'A':
	case 'd', 'D':
		answer = errAskRefused
	default:
		return false
	}
	if soon {
		if !q.warned {
			q.warned = true
			writeStdout("  That key came too soon to count. Read the command, then press A or D.\n")
		}
		return true
	}
	c.settle(q, answer)
	return true
}

// questionText builds the question. Every line of the command gets a mark in front, also where it
// wraps, so no part of it can pass for geminipc's own text. The keys come last, where they stay visible.
func questionText(command, folder string, width int) (string, error) {
	if len(command)+len(folder) > 64<<10 {
		return "", errAskTooLong
	}
	const indent = 6
	if width <= 0 {
		width = 80
	}
	width = max(width-1-indent, 16)
	lines := markedLines(command, width)
	where := markedLines(strings.ReplaceAll(folder, "\n", "<U+000A>"), width)
	if len(lines)+len(where) > maxAskLines {
		return "", errAskTooLong
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n  %s\n  It can delete whole folders or erase a disk.\n\n  Command:\n%s  Folder:\n%s\n",
		styled("1;33", "ALLOW THIS COMMAND?"), strings.Join(lines, ""), strings.Join(where, ""))
	if len(lines) > 10 {
		fmt.Fprintf(&out, "  The command takes up %d lines. Scroll up to read all of it.\n", len(lines))
	}
	fmt.Fprintf(&out, "  Press %s to allow or %s to refuse. No answer means refuse.\n\n", styled("1", "A"), styled("1", "D"))
	return out.String(), nil
}

// markedLines starts each line of the text with | and each wrapped part with :
// Hidden characters are written out, because the shell gets them too.
func markedLines(text string, width int) []string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		mark := "|"
		var part strings.Builder
		used := 0
		end := func() {
			lines = append(lines, "    "+mark+" "+part.String()+"\n")
			part.Reset()
			mark, used = ":", 0
		}
		for _, r := range line {
			shown, cells := string(r), 1
			switch {
			case r == '\t':
				shown, cells = "    ", 4
			case visible(shown) == "":
				shown = fmt.Sprintf("<U+%04X>", r)
				cells = len(shown)
			case r > '~':
				cells = 2 // some are this wide, and wrapping early does no harm
			}
			if used+cells > width {
				end()
			}
			part.WriteString(shown)
			used += cells
		}
		end()
	}
	return lines
}
