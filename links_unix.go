//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

const errOtherDrive = syscall.EXDEV // a move between two drives, which only a copy can do

func copySymlink(target, dst string, _ os.FileInfo) error { return os.Symlink(target, dst) }

// openNoWait keeps opening a named pipe from waiting for a program at its other end.
const openNoWait = syscall.O_NONBLOCK

func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }

// longName is for Windows.
func longName(path string) string { return path }
