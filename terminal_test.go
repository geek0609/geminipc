package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stopWindow makes the window behave as while text is selected in it: writes don't return.
// The returned function lets them go on and returns everything that was written, after the first of them.
func stopWindow(t *testing.T) (resume func() string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	startWindow()
	writeStdout(strings.Repeat("#", 1<<20) + "\n") // more than a pipe holds
	text := make(chan string, 1)
	done := false
	resume = func() string {
		if done {
			return ""
		}
		done = true
		go func() { all, _ := io.ReadAll(r); text <- string(all) }()
		flushWindow(0)
		outMu.Lock()
		close(window.wake)
		window.wake = nil
		os.Stdout = stdout
		outMu.Unlock()
		w.Close()
		_, rest, _ := strings.Cut(<-text, "#\n")
		return rest
	}
	t.Cleanup(func() { resume() })
	return resume
}

func inTime(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s waits for the window", what)
	}
}

func TestToolsDontWaitForWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s := startServer(t)
	l := &fileLog{path: filepath.Join(home, activityLogName), max: maxActivityLog, on: true}
	activityFile.Store(l)
	activeCockpit.Store(s.cockpit)
	t.Cleanup(func() { activityFile.Store(nil); activeCockpit.Store(nil); l.set(false) })

	resume := stopWindow(t)
	inTime(t, "a tool", func() {
		if text := callTool(t, s, "run_command", object{"command": "echo works"}); !strings.Contains(text, "works") {
			t.Error(text)
		}
	})
	const lines = maxWindowLines + 500
	inTime(t, "a log line", func() {
		writeStdout("a prompt\n")
		for i := range lines {
			logf("line %d.", i)
		}
	})
	inTime(t, "closing", func() { flushWindow(50 * time.Millisecond) })

	shown := resume()
	last := -1
	for i := range lines {
		if at := strings.Index(shown, fmt.Sprintf("line %d.", i)); at >= 0 {
			if at < last {
				t.Fatalf("line %d is out of order", i)
			}
			last = at
		} else if i >= 500 {
			t.Fatalf("line %d is missing", i)
		}
	}
	// the command's own two lines are the oldest
	if !strings.HasPrefix(shown, "  [502 lines are not shown, because this window could not keep up. They are in ~/.geminipc.log]\na prompt\n") {
		t.Errorf("starts with %.200q", shown)
	}
	saved, _ := os.ReadFile(l.path)
	if n := strings.Count(string(saved), "line "); n != lines {
		t.Errorf("%d lines in the log file", n)
	}
}

func TestQuestionWaitsForWindow(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	activeCockpit.Store(s.cockpit)
	t.Cleanup(func() { activeCockpit.Store(nil) })
	resume := stopWindow(t)
	stale, dir := fullFolder(t), fullFolder(t)
	got := askToRun(t, s, deleteFolder(stale))
	eventually(t, "the question", func() bool { return shownText(s) != "" })
	press(s, "a")
	if !there(stale) || shownText(s) == "" {
		t.Fatal("a key answered a question that was not on the screen")
	}
	press(s, "p") // refuses it
	<-got
	press(s, "p")
	got = askToRun(t, s, deleteFolder(dir))
	eventually(t, "the second question", func() bool { return shownText(s) != "" })
	logf("after the question")

	press(s, "?")
	shown := make(chan string)
	go func() { shown <- resume() }()
	eventually(t, "the question on the screen", func() bool {
		s.cockpit.logMu.Lock()
		defer s.cockpit.logMu.Unlock()
		return s.cockpit.showing != nil && s.cockpit.showing.at.Load() != nil
	})
	press(s, "a")
	if text := <-got; !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
	text := <-shown
	if n := strings.Count(text, askCommand.title); n != 1 {
		t.Errorf("%d questions were shown", n)
	}
	// ? shows the lines that waited, and the question again below them
	if a, b := strings.Index(text, "after the question"), strings.Index(text, askCommand.title); a < 0 || a > b {
		t.Errorf("wrong order: %d and %d", a, b)
	}
}

func TestLogsWaitingForPrompt(t *testing.T) {
	s := startServer(t)
	activeCockpit.Store(s.cockpit)
	t.Cleanup(func() { activeCockpit.Store(nil) })
	resume := stopWindow(t)
	s.cockpit.beginPrompt()
	for i := range maxWindowLines + 7 {
		logf("line %d.", i)
	}
	s.cockpit.endPrompt()
	if text := resume(); !strings.HasPrefix(text, "  [7 lines are not shown") || strings.Contains(text, "line 6.") || !strings.Contains(text, "line 7.") {
		t.Errorf("%.300q", text)
	}
}

func TestEndedQuestionsLeaveQueue(t *testing.T) {
	s := askingServer(t)
	resume := stopWindow(t)
	eventually(t, "the blocked write", func() bool { outMu.Lock(); defer outMu.Unlock(); return len(window.items) == 0 })
	for range 50 {
		q := &question{title: "DELETE?", text: strings.Repeat("?", 1000), done: make(chan error, 1)}
		s.cockpit.logMu.Lock()
		s.cockpit.questions = append(s.cockpit.questions, q)
		s.cockpit.showQuestion()
		s.cockpit.settle(q, errAskNoAnswer)
		s.cockpit.logMu.Unlock()
	}
	outMu.Lock()
	n := len(window.items)
	outMu.Unlock()
	if n > 1 {
		t.Errorf("%d ended questions wait for the window", n)
	}
	if text := resume(); strings.Contains(text, "?") {
		t.Errorf("an ended question was shown: %.100q", text)
	}
}

func TestPromptWaitsForWindow(t *testing.T) {
	setWaits(t, askWait, 50*time.Millisecond, maxWait)
	s := startServer(t)
	keys := make(chan byte, 10)
	s.cockpit.term = &fakeTerminal{keys: keys}
	resume := stopWindow(t)
	keys <- '\n' // typed before the prompt can be seen
	line := make(chan string, 1)
	go func() { line <- s.cockpit.readPromptLine("Undo # ", bufio.NewReader(strings.NewReader("\n"))) }()
	select {
	case <-line:
		t.Error("read an answer to a prompt that was not on the screen")
	case <-time.After(100 * time.Millisecond):
	}
	if text := resume(); text != "Undo # " {
		t.Errorf("%q", text)
	}
	<-line
	if len(keys) != 0 {
		t.Error("a key from before the prompt was visible counts")
	}
}
