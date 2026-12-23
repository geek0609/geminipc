//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
)

const errOtherDrive = syscall.EXDEV // a move between two drives, which only a copy can do

func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }
