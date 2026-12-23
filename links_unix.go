//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

const errOtherDrive = syscall.EXDEV // a move between two drives, which only a copy can do

func copySymlink(target, dst string, _ os.FileInfo) error { return os.Symlink(target, dst) }

func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }
