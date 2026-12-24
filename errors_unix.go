//go:build !windows

package main

import "syscall"

var (
	errsInUse     = []error{syscall.EBUSY, syscall.ETXTBSY}
	errsDiskFull  = []error{syscall.ENOSPC, syscall.EDQUOT}
	errsNotFolder = []error{syscall.ENOTDIR}
)

const errPortInUse = syscall.EADDRINUSE
