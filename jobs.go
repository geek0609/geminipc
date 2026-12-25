package main

import (
	"context"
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

	command, folder string
	began           time.Time
	ended           time.Time // set before done is closed

	// guarded by jobsMu
	lost time.Time // when a request ended without its result, or zero
	told bool      // Gemini sent the command again and was told about this job

	mu      sync.Mutex
	out     []byte
	missing int // bytes dropped before out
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
	if info, err := os.Stat(folder); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("commands can't start in %s, because it is a file and not a folder", folder)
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
	j := &job{id: lastJob, command: command, folder: folder, began: time.Now(), done: make(chan struct{})}
	jobsMu.Unlock()

	logf("#%d RUN  %s", j.id, command)
	proc, err := start(cmd)
	input.Close()
	if err != nil {
		output.Close()
		return nil, err
	}
	j.proc = proc
	jobsMu.Lock()
	jobs[j.id] = j // only now, because whoever finds it may stop it
	jobsMu.Unlock()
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
		j.ended = time.Now()
		close(j.done)
		dropOldJobs()
	}()
	return j, nil
}

func jobFirstLine(command string, maxLen int) string {
	// secrets first, because half of one is not recognized later
	first, _, _ := strings.Cut(logScrubber.Load().redact(command), "\n") // a heredoc would otherwise come back whole
	return utf8Prefix(first, maxLen)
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
		open = append(open, fmt.Sprintf("%d (%s, %s%s)", id, first, state, j.lostNote()))
	}
	if open == nil {
		return "no such job, and none are open"
	}
	return "no such job. Open jobs: " + strings.Join(open, ", ")
}

// lostNote needs jobsMu held.
func (j *job) lostNote() string {
	if j.lost.IsZero() {
		return ""
	}
	return ", result not delivered: use check_command"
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
		lines = append(lines, fmt.Sprintf("#%d  %s%s  %s", id, state, j.lostNote(), jobFirstLine(j.command, 80)))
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

func stopJobParts(id int) (*job, jobOutput, error) {
	j := findJob(id)
	if j == nil {
		return nil, jobOutput{}, errors.New(noJob())
	}
	select {
	case <-j.done:
		j.remove()
		return j, j.drainOutput("already finished: " + j.end), nil
	default:
	}
	logf("#%d STOP", j.id)
	if j.proc != nil {
		j.proc.kill()
	}
	select {
	case <-j.done:
		j.remove()
		return j, j.drainOutput("stopped"), nil
	case <-time.After(stopWait):
		// it stays listed, so nobody mistakes a job that would not die for a stopped one
		out := j.drainOutput(fmt.Sprintf("still running as job %d", j.id))
		out.text += "\nStop was requested, but the command has not exited yet."
		return j, out, nil
	}
}

func (j *job) remove() {
	jobsMu.Lock()
	delete(jobs, j.id)
	jobsMu.Unlock()
}

const (
	maxOutput  = 2_000_000 // then only the newest half is kept
	keepOutput = maxOutput / 2
)

// Write keeps the newest output.
func (j *job) Write(p []byte) (int, error) {
	hidden := logScrubber.Load().snapshot()
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out = append(j.out, p...)
	j.trim(hidden)
	return len(p), nil
}

// trim hides secrets before it cuts, because half a secret is not recognized later. The caller holds j.mu.
func (j *job) trim(hidden secretSet) {
	if len(j.out) <= maxOutput {
		return
	}
	safe := hidden.redact(string(j.out))
	kept := utf8Suffix(safe, keepOutput)
	j.missing += len(safe) - len(kept)
	j.out = []byte(kept)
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

// jobOutput is what a job printed since the last report.
type jobOutput struct {
	text    string
	missing int // bytes that were dropped before the text
	state   string
}

// drainOutput takes the output. While the job runs, the start of a secret stays behind until the rest is there.
func (j *job) drainOutput(state string) jobOutput {
	hidden := logScrubber.Load().snapshot()
	running, _ := jobStateSummary(j)
	j.mu.Lock()
	defer j.mu.Unlock()
	raw, rest := j.out, []byte(nil)
	if running {
		n := len(raw) - hidden.unfinished(string(raw[max(0, len(raw)-hidden.longest()):]))
		raw, rest = raw[:n], append(rest, raw[n:]...)
	}
	out := jobOutput{text: lastRedraws(string(raw)), missing: j.missing, state: state}
	j.out, j.missing = rest, 0
	return out
}

var errRequestGone = errors.New("the request ended before the command did. Its output is kept for check_command")

// report waits for the command and returns its output since the last report.
// When the request ends first, the output stays with the job.
func (j *job) report(ctx context.Context, wait time.Duration) (jobOutput, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-j.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		j.keep()
		return jobOutput{}, errRequestGone
	}
	select {
	case <-j.done:
		j.remove()
		return j.drainOutput(j.end), nil
	default:
		return j.drainOutput(fmt.Sprintf("still running as job %d", j.id)), nil
	}
}

const (
	maxFinished = 20               // finished jobs that wait for someone to get their output
	lostFor     = 10 * time.Minute // how long a finished job with a lost result holds back the same command once
)

// keep lists a job whose result did not reach Gemini.
func (j *job) keep() {
	jobsMu.Lock()
	jobs[j.id] = j
	j.lost, j.told = time.Now(), false
	jobsMu.Unlock()
	dropOldJobs()
}

// delivered is for a job whose result is on its way to Gemini.
func (j *job) delivered() {
	jobsMu.Lock()
	j.lost = time.Time{}
	jobsMu.Unlock()
}

// putBack returns output that was taken for an answer that did not arrive.
func (j *job) putBack(out jobOutput) {
	hidden := logScrubber.Load().snapshot()
	j.mu.Lock()
	if j.missing > 0 { // what came after it is gone, so it would be in the wrong place
		j.missing += out.missing + len(out.text)
	} else {
		j.out = append([]byte(out.text), j.out...)
		j.missing = out.missing
		j.trim(hidden)
	}
	j.mu.Unlock()
	j.keep()
}

// dropOldJobs forgets the jobs that finished first when too many wait for someone to get their output.
func dropOldJobs() {
	jobsMu.Lock()
	var finished []*job
	for _, j := range jobs {
		if running, _ := jobStateSummary(j); !running {
			finished = append(finished, j)
		}
	}
	slices.SortFunc(finished, func(a, b *job) int { return a.ended.Compare(b.ended) })
	finished = finished[:max(len(finished)-maxFinished, 0)]
	for _, j := range finished {
		delete(jobs, j.id)
	}
	jobsMu.Unlock()
	for _, j := range finished {
		logf("#%d output dropped, because nobody asked for it", j.id)
	}
}

// alreadyRan holds back a command once when its last result did not reach Gemini, so that it doesn't run twice by accident.
// It only names the job. An old result in place of a new one could be mistaken for the state after a change.
// If the answer gets lost as well, forget makes the next call hear it again.
func alreadyRan(command, folder string) (id int, forget func(), err error) {
	folder, err = filepath.Abs(folder)
	if err != nil {
		return 0, nil, err
	}
	jobsMu.Lock()
	defer jobsMu.Unlock()
	var found []*job
	var newest *job
	for _, j := range jobs {
		running, _ := jobStateSummary(j)
		if j.lost.IsZero() || j.told || !running && elapsed(j.lost) >= lostFor ||
			j.folder != folder || strings.TrimSpace(j.command) != strings.TrimSpace(command) {
			continue
		}
		found = append(found, j)
		if newest == nil || j.id > newest.id {
			newest = j
		}
	}
	if newest == nil {
		return 0, nil, nil
	}
	tell := func(told bool) {
		for _, j := range found {
			j.told = told
		}
	}
	tell(true)
	_, state := jobStateSummary(newest)
	return newest.id, func() {
			jobsMu.Lock()
			defer jobsMu.Unlock()
			tell(false)
		}, fmt.Errorf("not run again. This command already started %s ago as job %d (%s), but the connection dropped before you got the result. "+
			"To get that result, use check_command with job %d. To run the command again, for example because something changed since, send it once more",
			elapsed(newest.began).Round(time.Second), newest.id, state, newest.id)
}
