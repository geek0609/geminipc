//go:build darwin

package main

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

type unixRawTerminal struct {
	mu      sync.Mutex
	fd      int
	orig    *unix.Termios
	entered bool
}

func newRawTerminal() rawTerminal {
	return &unixRawTerminal{fd: int(os.Stdin.Fd())}
}

func (t *unixRawTerminal) enterRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.orig == nil {
		cur, err := unix.IoctlGetTermios(t.fd, unix.TIOCGETA)
		if err != nil {
			return err
		}
		cp := *cur
		t.orig = &cp
	}
	next := *t.orig
	// Disable canonical mode and echo while preserving ISIG so Ctrl+C still sends SIGINT.
	next.Lflag &^= unix.ICANON | unix.ECHO
	next.Lflag |= unix.ISIG
	next.Cc[unix.VMIN] = 1
	next.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(t.fd, unix.TIOCSETA, &next); err != nil {
		return err
	}
	t.entered = true
	return nil
}

func (t *unixRawTerminal) exitRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.orig == nil {
		return nil
	}
	err := unix.IoctlSetTermios(t.fd, unix.TIOCSETA, t.orig)
	t.entered = false
	return err
}

func (t *unixRawTerminal) flushKeys() error {
	return unix.IoctlSetPointerInt(t.fd, unix.TIOCFLUSH, unix.TCIFLUSH)
}

func (t *unixRawTerminal) readKey() (byte, error) {
	var buf [1]byte
	_, err := os.Stdin.Read(buf[:])
	return buf[0], err
}
