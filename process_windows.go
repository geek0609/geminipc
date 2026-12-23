package main

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const shellName = "PowerShell"

func shell(command string) *exec.Cmd {
	return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		// > writes UTF-16 by default, which read_file calls binary, and the curl alias hides the curl.exe that upload_link needs
		`[Console]::OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference="SilentlyContinue"; `+
			`$PSDefaultParameterValues['Out-File:Encoding']='utf8'; Remove-Item alias:curl -ErrorAction SilentlyContinue`+"\n"+command)
}

// start runs a program that Windows stops, with everything it started, when geminipc closes for any reason.
// Calling release lets what it left running stay open. Calling kill terminates the entire process tree.
func start(cmd *exec.Cmd) (*procHandle, error) {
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

// stopAll restores the terminal first, runs cleanup hooks, and exits. Windows stops assigned jobs when geminipc closes.
func stopAll() {
	restoreTerminal()
	runStopHooks()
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
