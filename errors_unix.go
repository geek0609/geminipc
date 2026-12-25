//go:build !windows

package main

import "syscall"

var (
	errsInUse     = []error{syscall.EBUSY, syscall.ETXTBSY}
	errsDiskFull  = []error{syscall.ENOSPC, syscall.EDQUOT}
	errsNotFolder = []error{syscall.ENOTDIR}
	errsOffline   = []error{syscall.EHOSTDOWN, syscall.EHOSTUNREACH, syscall.ENETUNREACH, syscall.ENOTCONN, syscall.ESTALE, syscall.ETIMEDOUT}
	errsBadName   = []error{syscall.ENAMETOOLONG}
)

const badName = "this path, or a name in it, is too long"

const errPortInUse = syscall.EADDRINUSE
