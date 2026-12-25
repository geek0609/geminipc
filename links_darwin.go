package main

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// renameNew is os.Rename that never replaces anything.
func renameNew(src, dst string) error {
	for {
		err := unix.RenamexNp(src, dst, unix.RENAME_EXCL)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ENOSYS):
			return renameChecked(src, dst) // this drive doesn't know it, or it is a real error, which comes again
		default:
			return &os.LinkError{Op: "rename", Old: src, New: dst, Err: err}
		}
	}
}

// openedPath tells where an open file really is.
func openedPath(f *os.File) (string, error) {
	var buf [unix.PathMax]byte
	if _, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", errno
	}
	return unix.ByteSliceToString(buf[:]), nil
}
