package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

const (
	lateFor  = 10 * time.Minute // how long the phone may still answer after the request ended
	grantFor = 5 * time.Minute  // and how long Gemini then has to send it again
	maxLate  = 20
)

const maxAskLines = 200 // more than anyone can check in the time there is

var (
	errAskRefused = errors.New("not run, because the user refused it. " +
		"Do not send it again, and do not try to get the same result in another way, such as a different command, a script or smaller steps. " +
		"Tell the user that it was refused and ask what they want instead")
	errAskNoAnswer = errors.New("not run, because nobody allowed it in the geminipc window in time. " +
		"That computer is set to ask the user first. " +
		"Do not try another way. Tell the user, and send it again only when they say they are at that computer")
	errAskLate = errors.New("not run yet, because nobody answered in time. The user can still answer on their phone for 10 minutes. " +
		"Do not try another way. Tell the user. When they say they allowed it, send exactly the same thing again, once")
	errAskNoKeys = errors.New("not run. That computer is set to ask the user first in the geminipc window, but geminipc can't read keys there, because it is not running in a terminal. " +
		"Do not try another way. Tell the user. They can start geminipc in a terminal on that computer, or run the command themselves")
	errAskTooLong = errors.New("not run, because the user has to allow this in the geminipc window and it is too long to check there. " +
		"Send the part that needs it as something short of its own")
	errAskClosing = errors.New("not run, because geminipc is closing")
	errAskGone    = errors.New("not run, because the request was cancelled before the user answered")
)

type askKind struct{ title, note, what string }

var (
	askCommand = askKind{"ALLOW THIS COMMAND?", "It can delete whole folders or erase a disk.", "Command"}
	askTool    = askKind{"ALLOW THIS TOOL CALL?", "This MCP server is set to ask you first.", "Tool and what Gemini sends it"}
)

type question struct {
	id, key      string
	kind         askKind
	command, cwd string          // redacted, for the page on the phone
	phone        func(id string) // tells the phone; nil without one

	text    string
	folder  string // F allows deletes in it for this session; "" when that is not offered
	warned  bool
	byPhone bool       // who answered, set before done
	until   time.Time  // when the phone may no longer answer it
	done    chan error // gets one answer, nil when the command may run
}

// showing is one time that a question is put on the screen.
type showing struct {
	over atomic.Bool               // it was answered or taken away, so it is not written anymore
	at   atomic.Pointer[time.Time] // when it was on the screen; nil before
}

// questionKey is the same only for exactly the same thing in the same folder.
func questionKey(kind askKind, command, cwd string) string {
	if kind == askCommand {
		if folder, err := filepath.Abs(cwd); err == nil {
			cwd = folder
		}
	}
	return kind.what + "\x00" + strings.TrimSpace(command) + "\x00" + cwd
}

// askUser waits until the user allows a command that already passed Gemini's own check, or a tool call.
// It returns how long it may still be waited for in this request.
func (s *server) askUser(kind askKind, command, cwd string, meta *callMeta) (time.Duration, error) {
	ctx, began := context.Background(), time.Now()
	if meta != nil && meta.ctx != nil {
		ctx, began = meta.ctx, meta.began
	}
	folder, offer := "", ""
	var err error
	if kind == askCommand {
		if folder, err = filepath.Abs(cwd); err != nil {
			return 0, err
		}
		offer = folderToAllow(command, folder)
	}
	text, err := questionText(kind, s.scrubber.redact(command), s.scrubber.redact(folder), offer != "", terminalWidth())
	how, answer := "", "" // for the window and for the recent activity
	key := questionKey(kind, command, cwd)
	if err == nil {
		if s.cockpit.takeGrant(key) {
			how, answer = "ALLOWED on your phone earlier", "allowed on the phone earlier"
		} else if kind == askCommand && s.cockpit.folderAllowed(command, folder) {
			how, answer = "ALLOWED, because you allowed deletes in this folder. Press f to ask again", "allowed for this folder in the window"
		} else {
			q := &question{id: rand.Text(), key: key, kind: kind, command: s.scrubber.redact(command), cwd: s.scrubber.redact(folder), text: text, folder: offer}
			if s.currentPhone() != nil {
				q.phone = s.tellPhone
			}
			err = s.cockpit.ask(ctx, q, began)
			how, answer = "ALLOWED in this window", "allowed in the window"
			if q.byPhone {
				how, answer = "ALLOWED on your phone", "allowed on the phone"
			}
			if errors.Is(err, errAskRefused) {
				how, answer = strings.Replace(how, "ALLOWED", "REFUSED", 1), strings.Replace(answer, "allowed", "refused by the user", 1)
			}
		}
	}
	if err == nil {
		logf("%s", how)
		// checked last, right before the command starts
		err = s.cockpit.stillAllowed(ctx, began)
	}
	if err != nil {
		status, tool := "not run", ""
		if kind == askTool { // a command was already shown when it was held
			tool, _, _ = strings.Cut(command, " ")
			tool = "  " + tool
		}
		switch {
		case errors.Is(err, errAskRefused):
			status = answer
			logf("%s%s", how, tool)
		case errors.Is(err, errAskNoAnswer), errors.Is(err, errAskLate):
			status = "no answer"
			logf("NOT RUN, because nobody answered in time%s", tool)
		default:
			logf("NOT RUN  %v%s", err, tool)
		}
		if meta != nil {
			meta.status = status
		}
		return 0, err
	}
	if meta != nil {
		meta.answer = answer
	}
	return max(maxWait-time.Since(began), 0), nil
}

// ask shows a question and waits for its answer. Questions are shown one at a time.
func (c *cockpitState) ask(ctx context.Context, q *question, began time.Time) error {
	left := askWait - time.Since(began)
	if left <= 0 { // an earlier call in the same request took the time
		return errAskNoAnswer
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	q.done = make(chan error, 1)

	c.logMu.Lock()
	err := c.blocked()
	if err == nil && !c.keys && q.phone == nil {
		err = errAskNoKeys
	}
	if err != nil {
		c.logMu.Unlock()
		return err
	}
	// the new question replaces an earlier one, also when that was just allowed. Both could otherwise let it run
	c.dropLateKey(q.key)
	delete(c.grants, q.key)
	c.questions = append(c.questions, q)
	if c.inPrompt {
		writeStdout("\a\n  A command is waiting for your answer. Finish or cancel this first.\n")
	}
	c.showQuestion()
	c.logMu.Unlock()
	c.updateTitle()
	defer c.updateTitle()
	if c.notify != nil {
		go c.notify()
	}
	if q.phone != nil {
		go q.phone(q.id)
	}

	select {
	case err = <-q.done:
		return err
	case <-ctx.Done():
		err = errAskGone
	case <-timer.C:
		err = errAskNoAnswer
		if q.phone != nil {
			err = errAskLate
		}
	}
	c.logMu.Lock()
	if c.settle(q, err) && q.phone != nil { // Gemini can send it again after a dropped request too
		c.keepLate(q)
	}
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

// settle answers a question once and shows the next one. It reports false when it had an answer. The caller holds logMu.
func (c *cockpitState) settle(q *question, answer error) bool {
	for i, open := range c.questions {
		if open != q {
			continue
		}
		c.questions = append(c.questions[:i:i], c.questions[i+1:]...)
		q.done <- answer
		if c.shown == q {
			c.hideQuestion()
			c.showQuestion()
		}
		return true
	}
	return false
}

// refuseQuestions ends every open question with the same answer.
func (c *cockpitState) refuseQuestions(answer error) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	open := c.questions
	c.questions = nil
	c.hideQuestion()
	c.late, c.grants = nil, nil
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
	if len(c.questions) == 0 || !c.keys { // without keys only the phone answers
		return
	}
	c.shown = c.questions[0]
	c.shown.warned = false
	c.lastKey = time.Now()
	show, term := &showing{}, c.term
	c.showing = show
	// the window can be behind, and a key must not answer a question that nobody has seen yet
	queueWindow(windowItem{text: "\a" + c.shown.text, stale: &show.over, after: func() {
		_ = term.flushKeys() // typed before the question was there
		now := time.Now()
		show.at.Store(&now)
	}})
}

// hideQuestion is for a question that ended or is shown again later. The caller holds logMu.
func (c *cockpitState) hideQuestion() {
	if c.showing != nil {
		c.showing.over.Store(true)
	}
	c.shown, c.showing = nil, nil
}

func (c *cockpitState) flushLogs() {
	if c.inPrompt || c.shown != nil {
		return
	}
	if c.bufLost > 0 {
		writeStdout(droppedNote(c.bufLost))
		c.bufLost = 0
	}
	for _, line := range c.bufLogs {
		writeLog(line)
	}
	c.bufLogs = nil
}

// refreshQuestion shows what another key did, with the question below it again.
func (c *cockpitState) refreshQuestion() {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if c.shown != nil && len(c.bufLogs) > 0 {
		c.hideQuestion()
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
	at := c.showing.at.Load()
	if at == nil { // not on the screen yet
		return strings.ContainsRune("aAfFdD", rune(b))
	}
	if at.After(c.lastKey) {
		c.lastKey = *at
	}
	now := time.Now()
	soon := now.Sub(c.lastKey) < askQuiet
	c.lastKey = now
	var answer error
	switch b {
	case 'a', 'A':
	case 'f', 'F':
		if q.folder == "" {
			return true
		}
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
	if b == 'f' || b == 'F' {
		c.folders = append(c.folders, q.folder)
	}
	c.settle(q, answer)
	return true
}

func (c *cockpitState) folderAllowed(command, cwd string) bool {
	c.logMu.Lock()
	folders := slices.Clone(c.folders)
	c.logMu.Unlock()
	return slices.ContainsFunc(folders, func(folder string) bool { return plainDeleteInside(command, cwd, folder) })
}

// The functions below are for answers from the phone.

func (c *cockpitState) keepLate(q *question) {
	if slices.ContainsFunc(c.questions, func(open *question) bool { return open.key == q.key }) {
		return // it was sent again already, and only the new question counts
	}
	now := time.Now()
	for id, old := range c.late {
		if now.After(old.until) {
			delete(c.late, id)
		}
	}
	if c.late == nil || len(c.late) >= maxLate {
		c.late = map[string]*question{}
	}
	q.until = now.Add(lateFor)
	c.late[q.id] = q
}

func (c *cockpitState) dropLateKey(key string) {
	for id, q := range c.late {
		if q.key == key {
			delete(c.late, id)
		}
	}
}

func (c *cockpitState) dropLate() {
	c.logMu.Lock()
	c.late, c.grants = nil, nil
	c.logMu.Unlock()
}

// find returns a question the phone may answer. The caller holds logMu.
func (c *cockpitState) find(id string) (q *question, late bool) {
	for _, q := range c.questions {
		if q.phone != nil && q.id == id {
			return q, false
		}
	}
	if q := c.late[id]; q != nil && time.Now().Before(q.until) {
		return q, true
	}
	return nil, false
}

func (c *cockpitState) questionFor(id string) *question {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	q, _ := c.find(id)
	return q
}

func (c *cockpitState) answerFromPhone(id string, allow bool) (found, late bool) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	q, late := c.find(id)
	if q == nil || c.blocked() != nil {
		return false, false
	}
	if !late {
		var answer error
		if !allow {
			answer = errAskRefused
		}
		q.byPhone = true
		return c.settle(q, answer), false
	}
	delete(c.late, id)
	if allow {
		if c.grants == nil || len(c.grants) >= maxLate {
			c.grants = map[string]time.Time{}
		}
		c.grants[q.key] = time.Now().Add(grantFor)
	}
	return true, true
}

func (c *cockpitState) hasGrant(key string) bool {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return time.Now().Before(c.grants[key])
}

func (c *cockpitState) takeGrant(key string) bool {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	until, ok := c.grants[key]
	delete(c.grants, key)
	return ok && time.Now().Before(until)
}

// questionText builds the question. Every line of the command gets a mark in front, also where it
// wraps, so no part of it can pass for geminipc's own text. The keys come last, where they stay visible.
func questionText(kind askKind, command, folder string, offerFolder bool, width int) (string, error) {
	if len(command)+len(folder) > 64<<10 {
		return "", errAskTooLong
	}
	const indent = 6
	if width <= 0 {
		width = 80
	}
	width = max(width-1-indent, 16)
	lines := markedLines(command, width)
	var where []string
	if folder != "" {
		where = markedLines(strings.ReplaceAll(folder, "\n", "<U+000A>"), width)
	}
	if len(lines)+len(where) > maxAskLines {
		return "", errAskTooLong
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n  %s\n  %s\n\n  %s:\n%s", styled("1;33", kind.title), kind.note, kind.what, strings.Join(lines, ""))
	if where != nil {
		fmt.Fprintf(&out, "  Folder:\n%s", strings.Join(where, ""))
	}
	out.WriteString("\n")
	if len(lines) > 10 {
		fmt.Fprintf(&out, "  It takes up %d lines. Scroll up to read all of it.\n", len(lines))
	}
	if offerFolder {
		fmt.Fprintf(&out, "  Press %s to allow this and other simple deletes inside this folder until geminipc closes.\n", styled("1", "F"))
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
