//go:build !windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func keepAwake() (awake, error) {
	if runtime.GOOS == "darwin" {
		// -i only stops sleep from being idle, and -w ends it with geminipc. It says nothing when it works,
		// but it ends right away when it doesn't.
		return holdAwake(exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())), false, 500*time.Millisecond)
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return keepLinuxAwake(string(kernel), os.Getenv("XDG_CURRENT_DESKTOP"))
}

func keepLinuxAwake(kernel, desktop string) (awake, error) {
	args, note, err := awakeCommand(kernel, desktop)
	if err != nil {
		return awake{}, err
	}
	if _, err := exec.LookPath(args[0]); err != nil {
		return awake{}, fmt.Errorf("it needs %s, which is not installed", args[0])
	}
	// The command starts only once the request was accepted. It ends when its input closes, which the system does
	// when geminipc ends for any reason.
	args = append(args, "sh", "-c", "echo on; exec cat >/dev/null 2>&1")
	a, err := holdAwake(exec.Command(args[0], args[1:]...), true, 5*time.Second)
	a.note = note
	return a, err
}

// awakeCommand returns the Linux program that keeps the computer awake while the command after it runs.
func awakeCommand(kernel, desktop string) (args []string, note string, err error) {
	switch {
	case strings.Contains(strings.ToLower(kernel), "microsoft"):
		// systemd accepts the request in WSL, but Windows decides about sleep and never hears of it
		return nil, "", errors.New("WSL can't keep Windows awake. Run geminipc in Windows for that")
	case slices.Contains(strings.Split(desktop, ":"), "GNOME"):
		// GNOME has a sleep timer of its own, which ignores systemd's idle lock
		return []string{"gnome-session-inhibit", "--app-id", "geminipc", "--reason", "started with --keep-awake", "--inhibit", "suspend"}, "", nil
	case desktop != "":
		// others also have their own timer. KDE's takes systemd's idle lock only as a wish to keep the screen on
		return nil, "", fmt.Errorf("geminipc can't do this on the %s desktop. Turn off automatic sleep in its power settings instead", desktop)
	}
	// Only idle: a sleep lock would also stop the user from choosing Sleep.
	return []string{"systemd-inhibit", "--what=idle", "--mode=block", "--who=geminipc", "--why=started with --keep-awake"},
		"If a desktop such as GNOME or KDE also runs here, its own sleep timer can still put it to sleep.", nil
}

// holdAwake runs a program that keeps the computer awake for as long as it runs. If confirms is set, it writes
// something once that works. Otherwise it works if the program is still running after wait.
func holdAwake(cmd *exec.Cmd, confirms bool, wait time.Duration) (awake, error) {
	input, err := cmd.StdinPipe()
	if err != nil {
		return awake{}, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return awake{}, err
	}
	var problem bytes.Buffer
	cmd.Stderr = &problem
	proc, err := start(cmd)
	if err != nil {
		return awake{}, err
	}
	ready, ended := make(chan struct{}), make(chan struct{})
	go func() {
		if n, _ := output.Read(make([]byte, 1)); n > 0 {
			close(ready)
		}
		_, _ = io.Copy(io.Discard, output)
		_ = cmd.Wait()
		proc.release()
		close(ended)
	}()
	select {
	case <-ready:
	case <-ended:
		reason, _, _ := strings.Cut(strings.TrimSpace(problem.String()), "\n")
		if reason == "" {
			reason = "it stopped right away"
		}
		return awake{}, fmt.Errorf("%s: %s", cmd.Args[0], strings.TrimRight(reason, "."))
	case <-time.After(wait):
		if confirms {
			proc.kill()
			return awake{}, fmt.Errorf("%s did not answer", cmd.Args[0])
		}
	}
	return awake{stop: sync.OnceFunc(proc.kill), ended: ended}, nil
}
