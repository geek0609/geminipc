package main

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Gemini's request can drop while the question is open. The phone can then still answer, as after a timeout.
func TestAskOnPhoneAfterDroppedRequest(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	dir := fullFolder(t)
	drop := func() string {
		t.Helper()
		dropCall(t, s, "run_command", checked(t, s, deleteFolder(dir)), func() bool { return openQuestions(s) == 1 })
		eventually(t, "the end of the question", func() bool { return openQuestions(s) == 0 })
		return nextPush(t, sent).link
	}
	run := func() string { t.Helper(); return callTool(t, s, "run_command", deleteFolder(dir)) }

	link := drop()
	if shownText(s) != "" {
		t.Error("still asked in the window")
	}
	press(s, "a") // only the phone may still answer
	if page := answerOnPhone(t, link, cookie, "allow"); !strings.Contains(page, "try again") {
		t.Fatal(page)
	}
	time.Sleep(200 * time.Millisecond)
	if !there(dir) {
		t.Fatal("ran by itself")
	}
	other := deleteFolder(dir)
	other["command"] = "rm -r ./victim"
	for _, args := range []object{other, deleteFolder(fullFolder(t))} {
		if text := callTool(t, s, "run_command", args); !strings.Contains(text, "not run yet") {
			t.Fatalf("counts for something else: %s", text)
		}
	}
	if text := run(); !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
	if text := run(); !strings.Contains(text, "not run yet") {
		t.Fatalf("ran twice: %s", text)
	}

	dir = fullFolder(t)
	answerOnPhone(t, drop(), cookie, "refuse")
	if text := run(); !strings.Contains(text, "not run yet") || !there(dir) {
		t.Fatal(text)
	}
	link = drop()
	press(s, "pp") // pausing takes it back
	if status, _, _ := browse(t, link, cookie, nil); status != 404 {
		t.Error("open after a pause")
	}
}

// When Gemini sends the command again before the drop is noticed, only the new question may be answered.
// With both open, one command could run twice.
func TestDroppedQuestionIsReplaced(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	dir := fullFolder(t)
	args, again := checked(t, s, deleteFolder(dir)), checked(t, s, deleteFolder(dir))
	got := make(chan string, 1)
	links := make(chan string, 1)
	dropCall(t, s, "run_command", args, func() bool {
		if openQuestions(s) == 1 && len(links) == 0 {
			links <- nextPush(t, sent).link
			go func() { got <- callTool(t, s, "run_command", again) }()
		}
		return openQuestions(s) == 2
	})
	eventually(t, "the end of the first question", func() bool { return openQuestions(s) == 1 })
	if status, _, _ := browse(t, <-links, cookie, nil); status != 404 {
		t.Error("the replaced question is still open")
	}
	answerOnPhone(t, nextPush(t, sent).link, cookie, "allow")
	if text := <-got; !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "not run yet") {
		t.Fatalf("ran twice: %s", text)
	}
}

// A late answer that arrives while the same thing is asked again must not count for a run after that one.
func TestNewQuestionReplacesALateAnswer(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, _, _ := withPhone(t)
	c := s.cockpit
	c.grants = map[string]time.Time{"key": time.Now().Add(time.Hour)}
	done := make(chan error)
	q := &question{key: "key", phone: func(string) {}}
	go func() { done <- c.ask(t.Context(), q, time.Now()) }()
	eventually(t, "the question", func() bool { return openQuestions(s) == 1 })
	press(s, "a")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if c.hasGrant("key") {
		t.Error("the earlier answer counts for one more run")
	}
}

// Whatever the order of dropped requests, repeated calls, answers, expiry, pausing and read-only,
// each time that the user allows something it runs at most once, and nothing else does.
func TestApprovalsInAnyOrder(t *testing.T) {
	setWaits(t, 30*time.Millisecond, 0, 30*time.Second)
	s := askingServer(t)
	s.phone = &phoneSettings{Push: "\x7f"} // can answer, but notifications fail at once, or they would outlive the test
	c := s.cockpit
	keys := []string{"rm -r a", "rm -r b"}
	var allowed, ran [2]atomic.Int64
	var ids sync.Map // by question ID, which command it is about
	folder := t.TempDir()
	stop := time.Now().Add(time.Second)
	var all sync.WaitGroup
	loop := func(step func()) {
		all.Go(func() {
			for time.Now().Before(stop) {
				step()
				time.Sleep(time.Duration(rand.IntN(5)) * time.Millisecond)
			}
		})
	}
	open := func() (q *question) { // a random one, and remembers the IDs
		c.logMu.Lock()
		defer c.logMu.Unlock()
		for _, q := range c.questions {
			ids.Store(q.id, slices.IndexFunc(keys, func(k string) bool { return q.key == questionKey(askCommand, k, folder) }))
		}
		if len(c.questions) == 0 {
			return nil
		}
		return c.questions[rand.IntN(len(c.questions))]
	}
	for range 6 {
		loop(func() {
			i := rand.IntN(len(keys))
			ctx, cancel := context.WithTimeout(t.Context(), time.Duration(rand.IntN(60))*time.Millisecond)
			defer cancel()
			if _, err := s.askUser(askCommand, keys[i], folder, &callMeta{ctx: ctx, began: time.Now()}); err == nil {
				ran[i].Add(1)
			}
		})
	}
	loop(func() { // the window
		q := open()
		if q == nil {
			return
		}
		which, _ := ids.Load(q.id)
		allow := rand.IntN(3) > 0
		if allow {
			allowed[which.(int)].Add(1) // before, because it runs at once
		}
		var answer error
		if !allow {
			answer = errAskRefused
		}
		c.logMu.Lock()
		settled := c.settle(q, answer)
		c.logMu.Unlock()
		if allow && !settled {
			allowed[which.(int)].Add(-1)
		}
	})
	for range 2 {
		loop(func() { // the phone, also for questions that ended
			open()
			ids.Range(func(id, which any) bool {
				if rand.IntN(4) > 0 {
					return true
				}
				allowed[which.(int)].Add(1)
				if found, _ := c.answerFromPhone(id.(string), true); !found {
					allowed[which.(int)].Add(-1)
				}
				return rand.IntN(8) > 0
			})
		})
	}
	loop(func() {
		if rand.IntN(100) == 0 {
			key := []string{"p", "r"}[rand.IntN(2)]
			press(s, key+key)
		}
	})
	all.Wait()
	for i := range keys {
		a, r := allowed[i].Load(), ran[i].Load()
		t.Logf("%s: allowed %d times, ran %d times", keys[i], a, r)
		if r > a || r == 0 {
			t.Errorf("%s was allowed %d times and ran %d times", keys[i], a, r)
		}
	}
}
