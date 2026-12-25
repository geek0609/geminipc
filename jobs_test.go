package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// shellFor picks the command for this system.
func shellFor(windows, unix string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return unix
}

// dropCall sends a tool call and ends the request once started says that it runs.
func dropCall(t *testing.T, s *server, name string, args object, started func() bool) {
	t.Helper()
	body, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{"name": name, "arguments": args}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", s.base+"/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.accessToken())
	ended := make(chan struct{})
	go func() {
		if resp, err := http.DefaultTransport.RoundTrip(req); err == nil {
			resp.Body.Close()
		}
		close(ended)
	}()
	eventually(t, "the command", started)
	cancel()
	<-ended
}

func forgetJobs(t *testing.T) {
	clean := func() {
		for _, j := range runningJobs() {
			j.proc.kill()
			<-j.done
		}
		jobsMu.Lock()
		clear(jobs)
		jobsMu.Unlock()
	}
	clean()
	t.Cleanup(clean)
}

func openJob(command string) *job {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	for _, j := range jobs {
		if j.command == command {
			return j
		}
	}
	return nil
}

func isLost(j *job) bool {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	return !j.lost.IsZero()
}

func TestDroppedRequestKeepsResult(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	hideInOutput(t, s, "SUPER_SECRET_VALUE")
	for _, again := range []bool{false, true} {
		file := filepath.Join(t.TempDir(), "runs")
		ready := file + ".go"
		command := shellFor(
			fmt.Sprintf(`Add-Content '%s' x; while(!(Test-Path '%s')){Start-Sleep -m 50}; 'result SUPER_SECRET_VALUE'`, file, ready),
			fmt.Sprintf(`echo x >> '%s'; while [ ! -e '%s' ]; do sleep 0.05; done; echo result SUPER_SECRET_VALUE`, file, ready))
		dropCall(t, s, "run_command", object{"command": command}, func() bool { return there(file) })
		j := openJob(command)
		if j == nil {
			t.Fatal("the job is gone")
		}
		eventually(t, "the end of the request", func() bool { return isLost(j) })
		if err := os.WriteFile(ready, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		<-j.done
		if list := callTool(t, s, "list_jobs", object{}); !strings.Contains(list, fmt.Sprintf("#%d  exit code 0, result not delivered", j.id)) {
			t.Errorf("list_jobs = %q", list)
		}
		if again { // it must not take the old result for a new one
			got := callTool(t, s, "run_command", object{"command": command})
			if !strings.HasPrefix(got, "Error: not run again.") || !strings.Contains(got, fmt.Sprintf("job %d (exit code 0)", j.id)) || strings.Contains(got, redactPlaceholder) {
				t.Errorf("sent again: %q", got)
			}
		}
		if got := callTool(t, s, "check_command", object{"job": j.id}); !strings.Contains(got, "result "+redactPlaceholder) || strings.Contains(got, "SUPER") || !strings.HasSuffix(got, "[exit code 0]") {
			t.Errorf("check_command = %q", got)
		}
		if runs, _ := os.ReadFile(file); strings.Count(string(runs), "x") != 1 {
			t.Errorf("ran more than once: %q", runs)
		}
		// asking for it once more after that runs it
		callTool(t, s, "run_command", object{"command": command})
		if runs, _ := os.ReadFile(file); strings.Count(string(runs), "x") != 2 {
			t.Errorf("did not run again: %q", runs)
		}
	}
}

// A held command that already ran is not run again, and its used code does not work for the next run.
func TestDroppedRequestOfRiskyCommand(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	s.skipAsk = true
	dir := t.TempDir()
	protectFolder(t, dir)
	file := filepath.Join(dir, "a.txt")
	os.WriteFile(file, nil, 0o600)
	command := shellFor("rm *.txt; Start-Sleep 1; 'deleted'", "rm *.txt; sleep 1; echo deleted")
	args := checked(t, s, object{"command": command, "cwd": dir})
	dropCall(t, s, "run_command", args, func() bool { return !there(file) })
	eventually(t, "the end of the request", func() bool { j := openJob(command); return j != nil && isLost(j) })
	if got := callTool(t, s, "run_command", args); !strings.HasPrefix(got, "Error: not run again.") {
		t.Errorf("got %q", got)
	}
	if got := callTool(t, s, "run_command", args); !strings.HasPrefix(got, "Error: not run yet") {
		t.Errorf("a used code worked again: %q", got)
	}
}

func TestAlreadyRan(t *testing.T) {
	forgetJobs(t)
	dir := t.TempDir()
	add := func(id int, running bool, lost time.Duration) *job {
		j := &job{id: id, command: "build", folder: dir, began: time.Now(), done: make(chan struct{}), end: "exit code 0"}
		if !running {
			close(j.done)
		}
		j.keep()
		jobsMu.Lock()
		j.lost = time.Now().Add(-lost)
		jobsMu.Unlock()
		return j
	}
	ask := func(command, folder string) int {
		id, _, _ := alreadyRan(command, folder)
		return id
	}
	old := add(1, false, lostFor)
	if id := ask("build", dir); id != 0 {
		t.Errorf("held back for job %d, which is too old", id)
	}
	add(2, false, 0)
	add(3, false, 0)
	if ask("build x", dir) != 0 || ask("build", t.TempDir()) != 0 {
		t.Error("held back another command")
	}
	id, forget, err := alreadyRan(" build\n", dir)
	if id != 3 || err == nil {
		t.Errorf("job %d, %v", id, err)
	}
	forget() // that answer was lost too
	if id := ask("build", dir); id != 3 {
		t.Errorf("job %d after a lost answer", id)
	}
	if id := ask("build", dir); id != 0 {
		t.Errorf("held back twice, for job %d", id)
	}
	old.remove()
	add(4, true, time.Hour) // still running
	id = ask("build", dir)
	jobsMu.Lock()
	delete(jobs, 4) // it has no process to stop
	jobsMu.Unlock()
	if id != 4 {
		t.Errorf("job %d while one is running", id)
	}
}

func hideInOutput(t *testing.T, s *server, secret string) {
	s.scrubber.setStatic([]string{secret})
	logScrubber.Store(s.scrubber)
	t.Cleanup(func() { logScrubber.Store(nil) })
}

func TestPutBack(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	j := &job{id: 1, done: make(chan struct{}), end: "exit code 0"}
	var lost []func()
	meta := &callMeta{lost: &lost}
	j.Write([]byte("one "))
	s.jobResult(j, j.drainOutput("still running as job 1"), meta)
	j.Write([]byte("two"))
	close(j.done)
	lost[0]()
	if findJob(1) != j || !isLost(j) {
		t.Error("not listed again")
	}
	if got, err := s.reportJob(t.Context(), j, 0, meta); err != nil || got != "one two\n[exit code 0]" || findJob(1) != nil {
		t.Errorf("%q %v", got, err)
	}
	lost[1]() // also after it finished
	if got := callTool(t, s, "check_command", object{"job": 1}); got != "one two\n[exit code 0]" {
		t.Errorf("%q", got)
	}
}

// A batch can hold several calls for one job.
func TestLostBatchKeepsOrder(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	j := &job{id: 1, done: make(chan struct{})}
	jobsMu.Lock()
	jobs[1] = j
	jobsMu.Unlock()
	t.Cleanup(j.remove) // it has no process to stop
	j.Write([]byte("one "))
	ctx, cancel := context.WithCancel(context.Background())
	check := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"check_command","arguments":{"job":1,"wait_seconds":%s}}}`
	body := "[" + fmt.Sprintf(check, "0") + "," + fmt.Sprintf(check, "0.5") + "]"
	req := httptest.NewRequestWithContext(ctx, "POST", "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.accessToken())
	go func() {
		for {
			j.mu.Lock()
			taken := len(j.out) == 0
			j.mu.Unlock()
			if taken {
				break
			}
			time.Sleep(time.Millisecond)
		}
		j.Write([]byte("two "))
	}()
	s.mcp(cancelOnWrite{httptest.NewRecorder(), cancel}, req)
	j.Write([]byte("three"))
	if out := j.drainOutput(""); out.text != "one two three" || !isLost(j) {
		t.Errorf("%q", out.text)
	}
}

// cancelOnWrite ends the request while its answer is sent.
type cancelOnWrite struct {
	*httptest.ResponseRecorder
	cancel func()
}

func (w cancelOnWrite) Write(p []byte) (int, error) { w.cancel(); return w.ResponseRecorder.Write(p) }

func TestSecretAtCutOfCommand(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	hideInOutput(t, s, "SUPER_SECRET_VALUE")
	j := &job{id: 1, done: make(chan struct{}), command: strings.Repeat("x", 55) + "SUPER_SECRET_VALUE" + strings.Repeat("é", 20)}
	close(j.done)
	j.keep()
	for _, list := range []string{noJob(), listJobs()} {
		if strings.Contains(list, "SUPER") || !utf8.ValidString(list) {
			t.Errorf("%q", list)
		}
	}
}

func TestFinishedJobsAreLimited(t *testing.T) {
	forgetJobs(t)
	for i := range maxFinished + 3 {
		j := &job{id: 1000 + i, done: make(chan struct{}), ended: time.Now().Add(time.Duration(i) * time.Second)}
		close(j.done)
		j.keep()
	}
	running := &job{id: 1, done: make(chan struct{})}
	running.keep()
	jobsMu.Lock()
	n := len(jobs)
	delete(jobs, 1) // it has no process to stop
	jobsMu.Unlock()
	if n != maxFinished+1 || findJob(1002) != nil || findJob(1003) == nil {
		t.Errorf("%d jobs are kept", n)
	}
}

func TestLongOutputLosesItsStart(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	t.Cleanup(s.spillover.cleanup)
	const secret = "SUPER_SECRET_VALUE"
	hideInOutput(t, s, secret)
	j := &job{id: 1, done: make(chan struct{}), end: "exit code 0"}
	j.Write([]byte(strings.Repeat("é", 600_000) + secret)) // where it is cut
	j.Write([]byte(strings.Repeat("x", keepOutput-9) + "\n"))
	close(j.done)
	meta := &callMeta{}
	got, err := s.reportJob(t.Context(), j, 0, meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "[") || !strings.Contains(got[:200], "bytes at the start are missing") || strings.Contains(got, "full output") || !strings.Contains(got, "[output without the missing start saved to "+meta.spillPath) {
		t.Errorf("%.200q ... %q", got, got[len(got)-300:])
	}
	saved, _ := os.ReadFile(meta.spillPath)
	if len(saved) < keepOutput-100 || strings.Contains(string(saved), "VALUE") {
		t.Errorf("saved %d bytes: %.100q", len(saved), saved)
	}
}

func TestSecretSplitBetweenReports(t *testing.T) {
	forgetJobs(t)
	s := startServer(t)
	hideInOutput(t, s, "SUPER_SECRET_VALUE")
	j := &job{id: 1, done: make(chan struct{}), end: "exit code 0"}
	j.Write([]byte("key SUPER_SEC"))
	first, _ := s.reportJob(t.Context(), j, 0, nil)
	j.Write([]byte("RET_VALUE and SUPER"))
	close(j.done)
	second, _ := s.reportJob(t.Context(), j, 0, nil)
	if first != "key \n[still running as job 1]" || second != redactPlaceholder+" and SUPER\n[exit code 0]" {
		t.Errorf("%q then %q", first, second)
	}
}

func TestWaitSeconds(t *testing.T) {
	forgetJobs(t)
	setWaits(t, askWait, askQuiet, 3*time.Second)
	s := startServer(t)
	command := shellFor("Start-Sleep 30", "sleep 30")
	for _, test := range []struct {
		wait any // "" when it is not sent
		want time.Duration
	}{{0, 0}, {-5, 0}, {0.5, 500 * time.Millisecond}, {"", 3 * time.Second}, {nil, 3 * time.Second}, {1e300, 3 * time.Second}} {
		args := object{"command": command}
		if test.wait != "" {
			args["wait_seconds"] = test.wait
		}
		began := time.Now()
		m := stillRunning.FindStringSubmatch(callTool(t, s, "run_command", args))
		if took := time.Since(began); m == nil || took < test.want || took > test.want+1500*time.Millisecond {
			t.Errorf("run_command with %v took %s", test.wait, took)
		}
	}
	args := object{"job": runningJobs()[0].id, "wait_seconds": 0.2}
	began := time.Now()
	if got := callTool(t, s, "check_command", args); !stillRunning.MatchString(got) || time.Since(began) > 1500*time.Millisecond {
		t.Errorf("check_command took %s: %q", time.Since(began), got)
	}
	// clients with an old tool list don't send it, so it is not required
	for _, tool := range s.tools() {
		if (tool.name == "run_command" || tool.name == "check_command") && strings.Contains(fmt.Sprint(tool.describe()["inputSchema"].(object)["required"]), "wait_seconds") {
			t.Error(tool.name + " requires wait_seconds")
		}
	}
}
