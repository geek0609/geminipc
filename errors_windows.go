package main

import (
	"syscall"

	"golang.org/x/sys/windows"
)

var (
	errsInUse     = []error{windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION, windows.ERROR_USER_MAPPED_FILE}
	errsDiskFull  = []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL}
	errsNotFolder = []error{windows.ERROR_DIRECTORY, syscall.ENOTDIR} // Go itself uses the second one
)

const errPortInUse = windows.WSAEADDRINUSE
