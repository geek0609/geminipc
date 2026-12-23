package main

import (
	"os/exec"
	"regexp"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const shellName = "Windows PowerShell 5.1"

// shellNote follows the description of run_command, in which Gemini reads it before each command.
const shellNote = " && and || don't work in it: use ; or if ($?) {}. Set-Content and Add-Content damage text that isn't plain English: use write_file or edit_file. If Get-Content shows \uFFFD, add -Encoding Default."

// powershellSetup runs before each command.
//   - > writes UTF-16 by default, which read_file calls binary, and the curl alias hides the curl.exe that upload_link needs.
//   - Text for other programs goes out as ASCII by default, so everything else becomes ?. Python also has to be told to read UTF-8.
const powershellSetup = `[Console]::OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference="SilentlyContinue"; ` +
	`$PSDefaultParameterValues['Out-File:Encoding']='utf8'; Remove-Item alias:curl -ErrorAction SilentlyContinue; ` +
	`$OutputEncoding=New-Object Text.UTF8Encoding $false; if(!$env:PYTHONIOENCODING){$env:PYTHONIOENCODING='utf-8'}`

// readUTF8 makes Get-Content read files without a BOM as UTF-8. A BOM still counts, and so does an -Encoding in the command.
// Script files keep the old default, because they may write what they read with Set-Content (see readsAsUTF8).
const readUTF8 = `; $PSDefaultParameterValues['Get-Content:Encoding']={if((Get-PSCallStack).ScriptName -match '.'){'Default'}else{'UTF8'}}`

var (
	writesANSI = regexp.MustCompile(`(?i)\b(?:set-content|add-content|sc|ac)\b[^;|\n]*`)
	encodingOf = regexp.MustCompile(`(?i)\s-en[a-z]*[\s:]`)
	usesANSI   = regexp.MustCompile(`(?i)\bdefault\b`)
)

// readsAsUTF8 is false for commands that write in the old encoding of Windows. Set-Content does that by default, and
// (Get-Content f) | Set-Content f only keeps the text when both use the same one. PowerShell 5.1 can't write
// UTF-8 without a BOM there, and a BOM breaks JSON, scripts and source files.
func readsAsUTF8(command string) bool {
	for _, write := range writesANSI.FindAllString(command, -1) {
		if !encodingOf.MatchString(write) {
			return false
		}
	}
	return !usesANSI.MatchString(command)
}

func shell(command string) *exec.Cmd {
	setup := powershellSetup
	if readsAsUTF8(command) {
		setup += readUTF8
	}
	return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", setup+"\n"+command)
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
