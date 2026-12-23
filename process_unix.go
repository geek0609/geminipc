//go:build !windows

package main

import (
	"os"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const shellName = "bash"
const shellNote = ""

func shell(command string) *exec.Cmd { return exec.Command("bash", "-c", command) }

var (
	groupsMu sync.Mutex
	groups   = map[int]bool{}
)

// start runs a program in a session of its own, so it has no terminal to ask for a password on,
// and its process group lets kill and stopAll stop it with everything it started.
// Calling release lets what it left running stay open and prevents killing a recycled PID.
func start(cmd *exec.Cmd) (*procHandle, error) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := cmd.Process.Pid
	groups[group] = true
	return &procHandle{
		kill: func() {
			groupsMu.Lock()
			alive := groups[group]
			if alive {
				_ = syscall.Kill(-group, syscall.SIGKILL)
			}
			groupsMu.Unlock()
		},
		release: func() {
			groupsMu.Lock()
			delete(groups, group)
			groupsMu.Unlock()
		},
	}, nil
}

// stopAll restores the terminal first, runs cleanup hooks, then keeps groupsMu locked so nothing new can start while geminipc closes.
func stopAll() {
	restoreTerminal()
	runStopHooks()
	groupsMu.Lock()
	for group := range groups {
		syscall.Kill(-group, syscall.SIGKILL)
	}
	flushWindow(exitFlush)
}

func terminalCapabilities() (interactive, ansi bool) {
	_, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	return err == nil, err == nil
}

// terminalWidth is 0 when it is not known.
func terminalWidth() int {
	size, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0
	}
	return int(size.Col)
}
