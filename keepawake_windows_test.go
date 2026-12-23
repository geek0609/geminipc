package main

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Seeing the request from outside takes powercfg /requests as an administrator. Without it, this shows that Windows
// has the request, because only one that is set can be cleared.
func TestKeepAwakeRequest(t *testing.T) {
	request, err := requestAwake()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(request)
	clear := kernel32.NewProc("PowerClearRequest")
	if ok, _, err := clear.Call(uintptr(request), powerRequestSystemRequired); ok == 0 {
		t.Error("the request was not set:", err)
	}
	if ok, _, _ := clear.Call(uintptr(request), powerRequestSystemRequired); ok != 0 {
		t.Error("cleared twice, so clearing shows nothing")
	}

	a, err := keepAwake()
	if err != nil || a.ended != nil {
		t.Fatalf("%+v, %v", a, err)
	}
	a.stop()
	a.stop() // a second stop must not close a handle that something else got meanwhile
}

func fakeAwake() { time.Sleep(time.Minute) } // only the tests on macOS and Linux use it
