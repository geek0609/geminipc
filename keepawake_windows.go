package main

import (
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	powerCreateRequest = kernel32.NewProc("PowerCreateRequest")
	powerSetRequest    = kernel32.NewProc("PowerSetRequest")
)

// reasonContext is REASON_CONTEXT with a simple text. The rest is room for the longer form of its union.
type reasonContext struct {
	version, flags uint32
	reason         *uint16
	_              [2]uintptr
}

const (
	powerRequestContextSimpleString = 1
	powerRequestSystemRequired      = 1 // the screen may still turn off
)

// keepAwake makes a power request. Unlike SetThreadExecutionState it belongs to a handle and not to a thread,
// so it doesn't matter which thread Go uses. Windows closes the handle when geminipc ends, even if it is killed.
func keepAwake() (awake, error) {
	request, err := requestAwake()
	if err != nil {
		return awake{}, fmt.Errorf("Windows refused the request (%w)", err)
	}
	return awake{
		// Windows drops the request without telling geminipc when the user puts the computer to sleep, and with
		// Modern Standby on battery 5 minutes after the sleep timeout
		note: "If it slept, restart geminipc to turn this back on.\n  On battery, some laptops still go to sleep about 5 minutes after their usual time.",
		stop: sync.OnceFunc(func() { windows.CloseHandle(request) }),
	}, nil
}

func requestAwake() (windows.Handle, error) {
	reason, err := windows.UTF16PtrFromString("geminipc was started with --keep-awake")
	if err != nil {
		return 0, err
	}
	context := reasonContext{flags: powerRequestContextSimpleString, reason: reason}
	h, _, err := powerCreateRequest.Call(uintptr(unsafe.Pointer(&context)))
	request := windows.Handle(h)
	if request == windows.InvalidHandle || request == 0 {
		return 0, err
	}
	if ok, _, err := powerSetRequest.Call(h, powerRequestSystemRequired); ok == 0 {
		windows.CloseHandle(request)
		return 0, err
	}
	return request, nil
}
