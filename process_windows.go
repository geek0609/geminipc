package main

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const shellName = "Windows PowerShell 5.1"

// shellNote follows the description of run_command, in which Gemini reads it before each command.
const shellNote = " && and || don't work in it: use ; or if ($?) {}. Get-Content, Set-Content and Add-Content garble text that isn't plain English: " +
	"use read_file, write_file and edit_file, or read with Get-Content -Encoding UTF8. If Python garbles such text, set $env:PYTHONUTF8=1 first."

// powershellSetup runs before each command. It only changes defaults that can't damage what works without it.
//   - > writes UTF-16 by default, which read_file calls binary, and the curl alias hides the curl.exe that upload_link needs.
//   - Text for other programs goes out as ASCII by default, so everything else becomes ?.
//
// Get-Content and Python keep their old encodings. With UTF-8 as the default, a file in the old encoding of Windows
// loses its text when it is read and written back, and a Python script misreads the Python programs that it starts.
const powershellSetup = `[Console]::OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference="SilentlyContinue"; ` +
	`$PSDefaultParameterValues['Out-File:Encoding']='utf8'; Remove-Item alias:curl -ErrorAction SilentlyContinue; ` +
	`$OutputEncoding=New-Object Text.UTF8Encoding $false`

func shell(command string) *exec.Cmd {
	return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", powershellSetup+"\n"+command)
}

// startMu is read-locked while a program runs that Windows would not stop yet when geminipc closes.
// Programs can start at the same time, because one can take long, such as while a virus scanner checks it.
var startMu sync.RWMutex

const startWait = 3 * time.Second // when the window is closed, Windows ends geminipc after 5 seconds

// blockStarts lets nothing new start and waits for what is just starting, but not forever.
func blockStarts(limit time.Duration) {
	locked := make(chan struct{})
	go func() { startMu.Lock(); close(locked) }() // from here on nothing new gets the read lock
	select {
	case <-locked:
	case <-time.After(limit):
	}
}

// start runs a program that Windows stops, with everything it started, when geminipc closes for any reason.
// Calling release lets what it left running stay open. Calling kill terminates the entire process tree.
func start(cmd *exec.Cmd) (*procHandle, error) {
	startMu.RLock()
	defer startMu.RUnlock()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	stopOnClose := func(flag uint32) error {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = flag
		_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		return err
	}
	if err = stopOnClose(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE); err != nil {
		return nil, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	process, openErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if openErr != nil {
		err = openErr
	} else {
		err = windows.AssignProcessToJobObject(job, process)
		windows.CloseHandle(process)
	}
	if err != nil {
		cmd.Process.Kill()
		return nil, err
	}
	var mu sync.Mutex
	var closed bool
	return &procHandle{
		kill: func() {
			mu.Lock()
			defer mu.Unlock()
			if closed {
				return
			}
			if windows.TerminateJobObject(job, 1) != nil {
				return // keep the handle, so stopping can be tried again
			}
			closed = true
			_ = windows.CloseHandle(job)
		},
		release: func() {
			mu.Lock()
			defer mu.Unlock()
			if closed {
				return
			}
			closed = true
			_ = stopOnClose(0)
			_ = windows.CloseHandle(job)
		},
	}, nil
}

// stopAll restores the terminal first, runs cleanup hooks, then lets nothing new start while
// geminipc closes. Windows stops everything that was started when it has closed.
func stopAll() {
	restoreTerminal()
	runStopHooks()
	blockStarts(startWait)
	flushWindow(exitFlush)
}

func terminalCapabilities() (interactive, ansi bool) {
	var mode uint32
	interactive = windows.GetConsoleMode(windows.Stdout, &mode) == nil
	return interactive, interactive && mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0
}

// terminalWidth is 0 when it is not known.
func terminalWidth() int {
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(windows.Stdout, &info) != nil {
		return 0
	}
	return int(info.Window.Right-info.Window.Left) + 1
}
