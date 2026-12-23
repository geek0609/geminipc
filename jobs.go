package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// procHandle owns a started process tree. Both kill and release are safe and idempotent in any order.
type procHandle struct {
	kill    func()
	release func()
}

var (
	stopHooksMu sync.Mutex
	stopHooks   []func()
)

func addStopHook(fn func()) {
	stopHooksMu.Lock()
	stopHooks = append(stopHooks, fn)
	stopHooksMu.Unlock()
}

func runStopHooks() {
	stopHooksMu.Lock()
	hooks := slices.Clone(stopHooks)
	stopHooks = nil
	stopHooksMu.Unlock()
	for _, fn := range hooks {
		fn()
	}
}

// Cloudflare drops requests after about 100 seconds, so the output of longer commands is collected in parts.
var maxWait = 80 * time.Second

// how long stopping a command may take before it is reported as still running
var stopWait = 3 * time.Second

// A job is a command that Gemini started.
type job struct {
	id   int
	done chan struct{}
	end  string // how it ended, set before done is closed
	proc *procHandle

	command string
	began   time.Time

	mu  sync.Mutex
	out []byte
}

var (
	jobsMu  sync.Mutex
	jobs    = map[int]*job{}
	lastJob int
)

func findJob(id int) *job {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	return jobs[id]
}

func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		k, _, _ := strings.Cut(entry, "=")
		skip := false
		for ek := range extra {
			if (runtime.GOOS == "windows" && strings.EqualFold(k, ek)) || (runtime.GOOS != "windows" && k == ek) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

func startJob(command, folder string) (*job, error) {
	return startJobWithEnv(command, folder, nil)
}

func startJobWithEnv(command, folder string, extraEnv map[string]string) (*job, error) {
	folder, err := filepath.Abs(folder)
	if err != nil {
		return nil, err
	}
	// otherwise a missing folder is reported as a missing shell
	if _, err := os.Stat(folder); err != nil {
		return nil, err
	}
	cmd := shell(command)
	cmd.Dir = folder
	if len(extraEnv) > 0 {
		cmd.Env = mergeEnv(os.Environ(), extraEnv)
	}
	// a pipe of our own, because cmd.Wait would otherwise wait for programs the command leaves running
	output, input, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = input, input

	jobsMu.Lock()
	lastJob++
	j := &job{id: lastJob, command: command, began: time.Now(), done: make(chan struct{})}
	jobs[j.id] = j
	jobsMu.Unlock()

	logf("#%d RUN  %s", j.id, command)
	proc, err := start(cmd)
	input.Close()
	if err != nil {
		output.Close()
		j.remove()
		return nil, err
	}
	j.proc = proc
	copied := make(chan struct{})
	go func() {
		io.Copy(j, output)
		output.Close()
		close(copied)
	}()
	go func() {
		cmd.Wait()
		proc.release()
		// programs the command left running keep the pipe open, so their output is not awaited for long
		select {
		case <-copied:
		case <-time.After(time.Second):
		}
		// ExitCode says -1 where String says signal: killed
		j.end = strings.Replace(cmd.ProcessState.String(), "exit status", "exit code", 1)
		logf("#%d %s after %.1f s", j.id, j.end, time.Since(j.began).Seconds())
		close(j.done)
	}()
	return j, nil
}

func jobFirstLine(command string, maxLen int) string {
	first, _, _ := strings.Cut(command, "\n") // a heredoc would otherwise come back whole
	if len(first) > maxLen {
		return first[:maxLen]
	}
	return first
}

func jobStateSummary(j *job) (running bool, label string) {
	select {
	case <-j.done:
		return false, j.end
	default:
		return true, fmt.Sprintf("running %ds", int(time.Since(j.began).Seconds()))
	}
}

// noJob says which jobs are open, so a new chat can find work that an earlier one started.
func noJob() string {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	var open []string
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		j := jobs[id]
		first := jobFirstLine(j.command, 60)
		state := fmt.Sprintf("%d min", int(time.Since(j.began).Minutes()))
		if running, doneLabel := jobStateSummary(j); !running {
			state = doneLabel
		}
		open = append(open, fmt.Sprintf("%d (%s, %s)", id, first, state))
	}
	if open == nil {
		return "no such job, and none are open"
	}
	return "no such job. Open jobs: " + strings.Join(open, ", ")
}

func listJobs() string {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	if len(jobs) == 0 {
		return "No open jobs."
	}
	var lines []string
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		j := jobs[id]
		_, state := jobStateSummary(j)
		lines = append(lines, fmt.Sprintf("#%d  %s  %s", id, state, jobFirstLine(j.command, 80)))
	}
	return strings.Join(lines, "\n")
}

func activeJobCount() int {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	count := 0
	for _, j := range jobs {
		if running, _ := jobStateSummary(j); running {
			count++
		}
	}
	return count
}

func runningJobs() []*job {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	var list []*job
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		j := jobs[id]
		if running, _ := jobStateSummary(j); running {
			list = append(list, j)
		}
	}
	return list
}

func stopJobParts(id int) (out, state string, err error) {
	j := findJob(id)
	if j == nil {
		return "", "", errors.New(noJob())
	}
	select {
	case <-j.done:
		j.remove()
		return j.drainOutput(), "already finished: " + j.end, nil
	default:
	}
	logf("#%d STOP", j.id)
	if j.proc != nil {
		j.proc.kill()
	}
	select {
	case <-j.done:
		j.remove()
		return j.drainOutput(), "stopped", nil
	case <-time.After(stopWait):
		// it stays listed, so nobody mistakes a job that would not die for a stopped one
		return j.drainOutput() + "\nStop was requested, but the command has not exited yet.", fmt.Sprintf("still running as job %d", j.id), nil
	}
}

func (j *job) remove() {
	jobsMu.Lock()
	delete(jobs, j.id)
	jobsMu.Unlock()
}

// Write keeps the newest output.
func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out = append(j.out, p...)
	if len(j.out) > 2_000_000 {
		j.out = append([]byte(nil), j.out[len(j.out)-1_000_000:]...)
	}
	return len(p), nil
}

// lastRedraws keeps the last redraw of each line, so progress bars drawn with \r don't fill the output.
func lastRedraws(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		// \r just before \n ends a Windows line (twice through a terminal), so it is not a redraw
		if k := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); k >= 0 {
			lines[i] = line[k+1:]
		}
	}
	return strings.Join(lines, "\n")
}

func (j *job) drainOutput() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := lastRedraws(string(j.out))
	j.out = nil
	return out
}

// reportParts waits for the command and returns its raw (unshortened) output and state tag.
func (j *job) reportParts() (out, state string) { return j.reportWithin(maxWait) }

func (j *job) reportWithin(wait time.Duration) (out, state string) {
	select {
	case <-j.done:
		state = j.end
		j.remove()
	case <-time.After(wait):
		state = fmt.Sprintf("still running as job %d", j.id)
	}
	return j.drainOutput(), state
}

// report waits for the command and returns its output since the last report.
func (j *job) report() string {
	out, state := j.reportParts()
	return shorten(out) + "\n[" + state + "]"
}
