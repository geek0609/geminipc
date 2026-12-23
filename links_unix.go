//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
)

// openNoWait keeps opening a named pipe from waiting for a program at its other end.
const openNoWait = syscall.O_NONBLOCK

func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }
