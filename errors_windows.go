package main

import "golang.org/x/sys/windows"

var (
	errsInUse     = []error{windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION, windows.ERROR_USER_MAPPED_FILE}
	errsDiskFull  = []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL}
	errsNotFolder = []error{windows.ERROR_DIRECTORY} // not syscall.ENOTDIR, which is the same number as ERROR_PATH_NOT_FOUND
	errsOffline   = []error{windows.ERROR_BAD_NETPATH, windows.ERROR_BAD_NET_NAME, windows.ERROR_NETNAME_DELETED, windows.ERROR_UNEXP_NET_ERR, windows.ERROR_NOT_READY,
		windows.ERROR_NO_NET_OR_BAD_PATH, windows.ERROR_CONNECTION_UNAVAIL, windows.ERROR_NETWORK_UNREACHABLE, windows.ERROR_HOST_UNREACHABLE, windows.ERROR_SEM_TIMEOUT}
	errsBadName = []error{windows.ERROR_INVALID_NAME, windows.ERROR_BAD_PATHNAME, windows.ERROR_FILENAME_EXCED_RANGE}
)

const badName = `a name in this path is too long, or has one of the characters < > " | ? * that Windows doesn't allow`

const errPortInUse = windows.WSAEADDRINUSE
