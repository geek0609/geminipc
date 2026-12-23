//go:build windows

package main

import (
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

type windowsRawTerminal struct {
	mu       sync.Mutex
	origMode uint32
	saved    bool
	raw      bool
}

func newRawTerminal() rawTerminal {
	return &windowsRawTerminal{}
}

func (t *windowsRawTerminal) enterRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.saved {
		if err := windows.GetConsoleMode(windows.Stdin, &t.origMode); err != nil {
			return err
		}
		t.saved = true
	}
	// Clear line buffering and echo while preserving ENABLE_PROCESSED_INPUT so Ctrl+C still fires os.Interrupt.
	mode := t.origMode &^ (windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT)
	mode |= windows.ENABLE_PROCESSED_INPUT
	if err := windows.SetConsoleMode(windows.Stdin, mode); err != nil {
		return err
	}
	t.raw = true
	return nil
}

func (t *windowsRawTerminal) exitRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.saved {
		return nil
	}
	err := windows.SetConsoleMode(windows.Stdin, t.origMode)
	t.raw = false
	return err
}

func (t *windowsRawTerminal) flushKeys() error { return windows.FlushConsoleInputBuffer(windows.Stdin) }

func (t *windowsRawTerminal) readKey() (byte, error) {
	var buf [1]byte
	_, err := os.Stdin.Read(buf[:])
	return buf[0], err
}
