package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openedPath tells where an open file really is.
func openedPath(f *os.File) (string, error) {
	var buf [unix.PathMax]byte
	if _, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", errno
	}
	return unix.ByteSliceToString(buf[:]), nil
}
