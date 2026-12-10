package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Cloudflare drops requests after about 100 seconds, so the output of longer commands is collected in parts.
const maxWait = 80 * time.Second

// A job is a command that Gemini started.
type job struct {
	id   int
	done chan struct{}
	end  string // how it ended, set before done is closed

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

func startJob(command, folder string) (*job, error) {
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
	release, err := start(cmd)
	input.Close()
	if err != nil {
		output.Close()
		j.remove()
		return nil, err
	}
	copied := make(chan struct{})
	go func() {
		io.Copy(j, output)
		output.Close()
		close(copied)
	}()
	go func() {
		cmd.Wait()
		release()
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

// noJob says which jobs are open, so a new chat can find work that an earlier one started.
func noJob() string {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	var open []string
	for _, id := range slices.Sorted(maps.Keys(jobs)) {
		j := jobs[id]
		first, _, _ := strings.Cut(j.command, "\n") // a heredoc would otherwise come back whole
		state := fmt.Sprintf("%d min", int(time.Since(j.began).Minutes()))
		select {
		case <-j.done: // ended, but its output was never collected
			state = j.end
		default:
		}
		open = append(open, fmt.Sprintf("%d (%.60s, %s)", id, first, state))
	}
	if open == nil {
		return "no such job, and none are open"
	}
	return "no such job. Open jobs: " + strings.Join(open, ", ")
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

// report waits for the command and returns its output since the last report.
func (j *job) report() string {
	state := ""
	select {
	case <-j.done:
		state = j.end
		j.remove()
	case <-time.After(maxWait):
		state = fmt.Sprintf("still running as job %d", j.id)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	out := shorten(lastRedraws(string(j.out)))
	j.out = nil
	return out + "\n[" + state + "]"
}
