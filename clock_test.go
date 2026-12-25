package main

import (
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

var steadyJump, wallJump atomic.Int64

func init() {
	real := clocks
	clocks = func() (steady, wall time.Time) {
		steady, wall = real()
		return steady.Add(time.Duration(steadyJump.Load())), wall.Add(time.Duration(wallJump.Load()))
	}
}

// jumpClocks sets how far both clocks have moved on for everything that already has a time.
// What starts after a jump needs jumpClocks(t, 0, 0) first.
func jumpClocks(t *testing.T, steady, wall time.Duration) {
	t.Helper()
	steadyJump.Store(int64(steady))
	wallJump.Store(int64(wall))
	t.Cleanup(func() { steadyJump.Store(0); wallJump.Store(0) })
}

func TestElapsed(t *testing.T) {
	began := time.Now()
	for _, x := range []struct{ steady, wall, want time.Duration }{
		{0, 0, 0},
		{time.Hour, time.Hour, time.Hour},       // awake
		{time.Minute, time.Hour, time.Hour},     // asleep, or the clock was set forward
		{time.Hour, -24 * time.Hour, time.Hour}, // the clock was set back
	} {
		jumpClocks(t, x.steady, x.wall)
		if got := elapsed(began).Round(time.Minute); got != x.want {
			t.Errorf("%v: %s", x, got)
		}
		if !passed(began.Add(x.want)) || passed(began.Add(x.want+time.Minute)) {
			t.Errorf("%v: ends at the wrong time", x)
		}
	}
	if !passed(time.Time{}) {
		t.Error("no time at all has not passed")
	}
}

// Everything that ends by itself also ends after a sleep and when the clock was set back, but not before its time.
func TestLimitsWithJumpingClocks(t *testing.T) {
	forgetJobs(t)
	setWaits(t, askWait, 0, maxWait)
	began := time.Now()
	question := func(s *server) {
		s.cockpit.logMu.Lock()
		s.cockpit.keepLate(&question{id: "q", key: "k", phone: func(string) {}})
		s.cockpit.logMu.Unlock()
	}
	for name, limit := range map[string]struct {
		lasts time.Duration
		begin func(t *testing.T, s *server) (valid func() bool)
	}{
		"--for": {4 * time.Hour, func(t *testing.T, s *server) func() bool {
			started := time.Now()
			return func() bool { done, _ := shouldShutdownTimer(started, time.Now(), 0, 4*time.Hour, 1); return !done }
		}},
		"--idle": {time.Hour, func(t *testing.T, s *server) func() bool {
			s.touchActivity()
			last := *s.lastActivity.Load()
			return func() bool { done, _ := shouldShutdownTimer(began, last, time.Hour, 0, 0); return !done }
		}},
		"request": {maxWait, func(t *testing.T, s *server) func() bool {
			began := time.Now()
			return func() bool { return s.cockpit.stillAllowed(t.Context(), began) == nil }
		}},
		"secret": {10 * time.Minute, func(t *testing.T, s *server) func() bool {
			s.secrets.active["X"] = storedSecret{value: "value", expiresAt: time.Now().Add(10 * time.Minute)}
			return func() bool { return s.secrets.snapshotEnv()["X"] != "" }
		}},
		"secret link": {secretLinkTTL, func(t *testing.T, s *server) func() bool {
			link := extractSecretURL(t, callTool(t, s, "request_secret", object{"env_var": "MY_SECRET", "reason": "test"}))
			return func() bool { resp, _ := send(t, "GET", link, ""); return resp.StatusCode == 200 }
		}},
		"download link": {linkFor, func(t *testing.T, s *server) func() bool {
			file := filepath.Join(t.TempDir(), "a.txt")
			if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			link := s.newLink(file, "GET")
			return func() bool { resp, _ := send(t, "GET", link, ""); return resp.StatusCode == 200 }
		}},
		"late question": {lateFor, func(t *testing.T, s *server) func() bool {
			question(s)
			return func() bool { return s.cockpit.questionFor("q") != nil }
		}},
		"approval": {grantFor, func(t *testing.T, s *server) func() bool {
			question(s)
			s.cockpit.answerFromPhone("q", true)
			return func() bool { return s.cockpit.hasGrant("k") }
		}},
		"approval, when used": {grantFor, func(t *testing.T, s *server) func() bool {
			until := time.Now().Add(grantFor)
			return func() bool {
				s.cockpit.grants = map[string]time.Time{"k": until}
				return s.cockpit.takeGrant("k")
			}
		}},
		"pairing": {pairFor, func(t *testing.T, s *server) func() bool {
			s.pairing = &pairing{id: "id", code: "AAAAAAAA", until: time.Now().Add(pairFor)}
			return func() bool { status, _, _ := browse(t, s.base+"/link/phone/id", "", nil); return status == 200 }
		}},
		"held code": {holdFor, func(t *testing.T, s *server) func() bool {
			_, _, code := s.holds.review("git reset --hard", "")
			held := s.holds.held[code]
			return func() bool {
				s.holds.held = map[string]hold{code: held}
				_, why, _ := s.holds.review("git reset --hard\n# checked "+code, "")
				return why == ""
			}
		}},
		"lost result": {lostFor, func(t *testing.T, s *server) func() bool {
			j := &job{id: 1, command: "build", folder: t.TempDir(), began: time.Now(), done: make(chan struct{})}
			close(j.done)
			j.keep()
			return func() bool { id, _, _ := alreadyRan("build", j.folder); j.told = false; return id == 1 }
		}},
		"sign-in code": {5 * time.Minute, func(t *testing.T, s *server) func() bool {
			codes := make(chan string, 10)
			for range cap(codes) { // each works once
				_, code := authorizeAs(t, s, clientID, googleRedirect)
				codes <- code
			}
			return func() bool {
				status, _ := askToken(t, s, url.Values{"grant_type": {"authorization_code"}, "code": {<-codes}, "code_verifier": {verifier}})
				return status == 200
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := askingServer(t)
			valid := limit.begin(t, s)
			for _, x := range []struct {
				what         string
				steady, wall time.Duration
				want         bool
			}{
				{"at once", 0, 0, true},
				{"just before", limit.lasts - 20*time.Second, limit.lasts - 20*time.Second, true},
				{"set back", 0, -24 * time.Hour, true},
				{"set back, long after", limit.lasts, -24 * time.Hour, false},
			} {
				jumpClocks(t, x.steady, x.wall)
				if valid() != x.want {
					t.Errorf("%s: valid is %v", x.what, !x.want)
				}
			}
			jumpClocks(t, 0, 0)
			valid = limit.begin(t, s)
			jumpClocks(t, 0, limit.lasts) // asleep
			if valid() {
				t.Error("does not count time asleep")
			}
		})
	}
}
