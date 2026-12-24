//go:build !windows

package main

import (
	"os"
	"syscall"
)

// It can only be read by changing it for the whole program, so this happens once, before anything else runs.
var umask = func() os.FileMode {
	mask := syscall.Umask(0o077)
	syscall.Umask(mask)
	return os.FileMode(mask)
}()

// usualMode gives a new file the mode that other programs would give it.
func usualMode(path string) {
	_ = os.Chmod(path, 0o666&^umask) // some drives have no modes
}

// createLike creates a file for the contents of another one, or for what replaces them.
func createLike(name, _ string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
}

// keepAccess gives a file or folder the permissions of another one.
func keepAccess(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	return os.Chmod(to, info.Mode().Perm())
}

func removeStaged(path string) { os.Remove(path) }
