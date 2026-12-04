//go:build !windows

package main

import (
	"os/exec"
	"sync"
	"syscall"
)

const shellName = "bash"

func shell(command string) *exec.Cmd { return exec.Command("bash", "-c", command) }

var (
	groupsMu sync.Mutex
	groups   = map[int]bool{}
)

// start runs a program in its own process group, so stopAll can stop it with everything it started.
// Calling release lets what it left running stay open.
func start(cmd *exec.Cmd) (release func(), err error) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := cmd.Process.Pid
	groups[group] = true
	return func() {
		groupsMu.Lock()
		delete(groups, group)
		groupsMu.Unlock()
	}, nil
}

// stopAll keeps the lock, so nothing new can start while geminipc closes.
func stopAll() {
	groupsMu.Lock()
	for group := range groups {
		syscall.Kill(-group, syscall.SIGKILL)
	}
}
