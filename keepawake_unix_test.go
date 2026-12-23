//go:build !windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAwakeCommand(t *testing.T) {
	const linux = "6.17.0-20-generic\n"
	for _, step := range []struct{ kernel, desktop, program, problem string }{
		{linux, "", "systemd-inhibit", ""},
		{linux, "GNOME", "gnome-session-inhibit", ""},
		{linux, "ubuntu:GNOME", "gnome-session-inhibit", ""},
		{linux, "KDE", "", "KDE"},
		{"6.6.87.2-microsoft-standard-WSL2\n", "", "", "WSL"},
		{"4.4.0-19041-Microsoft\n", "ubuntu:GNOME", "", "WSL"},
	} {
		args, _, err := awakeCommand(step.kernel, step.desktop)
		if step.problem != "" {
			if err == nil || !strings.Contains(err.Error(), step.problem) {
				t.Errorf("%+v: %v, %v", step, args, err)
			}
		} else if err != nil || args[0] != step.program {
			t.Errorf("%+v: %v, %v", step, args, err)
		}
	}
}

func TestHoldAwakeProblems(t *testing.T) {
	for name, step := range map[string]struct {
		script   string
		confirms bool
		want     string
	}{
		"refused":              {"echo 'Failed to inhibit: Access denied.' >&2; echo more >&2; exit 1", true, "sh: Failed to inhibit: Access denied"},
		"silent":               {"exit 0", false, "sh: it stopped right away"},
		"never says it worked": {"exec sleep 60", true, "sh did not answer"},
	} {
		started := time.Now()
		wait := 30 * time.Second // the first two end by themselves, however slow the computer is
		if name == "never says it worked" {
			wait = time.Second
		}
		if _, err := holdAwake(exec.Command("sh", "-c", step.script), step.confirms, wait); err == nil || err.Error() != step.want {
			t.Errorf("%s: %v", name, err)
		}
		if time.Since(started) > 25*time.Second {
			t.Errorf("%s: waited too long", name)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := keepLinuxAwake("", ""); err == nil || !strings.Contains(err.Error(), "systemd-inhibit, which is not installed") {
		t.Error(err)
	}
}

// awakeHere is what keepAwake does on this system. In WSL it leaves out the check for WSL, because systemd works there.
func awakeHere() (awake, error) {
	if runtime.GOOS == "darwin" {
		return keepAwake()
	}
	return keepLinuxAwake("", "")
}

// heldBy asks the system whether the program with this process ID keeps the computer awake.
func heldBy(t *testing.T, pid string) bool {
	t.Helper()
	list := exec.Command("systemd-inhibit", "--list", "--no-legend", "--no-pager")
	want := []string{"geminipc", " " + pid + " ", " idle ", "block"}
	if runtime.GOOS == "darwin" {
		list = exec.Command("pmset", "-g", "assertions")
		want = []string{"pid " + pid + "(caffeinate)", "PreventUserIdleSystemSleep"}
	}
	out, err := list.Output()
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(out)) {
		if !slices.ContainsFunc(want, func(part string) bool { return !strings.Contains(line, part) }) {
			return true
		}
	}
	return false
}

func waitDropped(t *testing.T, pid string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); heldBy(t, pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the computer is still kept awake")
		}
	}
}

// fakeAwake is the geminipc that TestKeepAwakeEnds kills: the test binary run again.
func fakeAwake() {
	if _, err := awakeHere(); err != nil {
		fmt.Println("error:", err)
		return
	}
	groupsMu.Lock()
	for pid := range groups {
		fmt.Println(pid)
	}
	groupsMu.Unlock()
	time.Sleep(time.Minute)
}

func TestKeepAwakeEnds(t *testing.T) {
	a, err := awakeHere()
	if err != nil {
		if runtime.GOOS == "linux" {
			t.Skip("no systemd here: ", err)
		}
		t.Fatal(err)
	}
	groupsMu.Lock()
	var pids []string
	for pid := range groups {
		pids = append(pids, fmt.Sprint(pid))
	}
	groupsMu.Unlock()
	held := slices.IndexFunc(pids, func(pid string) bool { return heldBy(t, pid) })
	if held < 0 {
		t.Fatal("the system doesn't know about it")
	}
	a.stop()
	<-a.ended
	waitDropped(t, pids[held])

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "GEMINIPC_FAKE_AWAKE=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }() // also when the test stops early
	line, _ := bufio.NewReader(out).ReadString('\n')
	pid := strings.TrimSpace(line)
	if !heldBy(t, pid) {
		t.Errorf("%q does not keep the computer awake", pid)
	}
	_ = cmd.Process.Kill() // SIGKILL, so geminipc can't clean up
	_ = cmd.Wait()
	waitDropped(t, pid)
}
