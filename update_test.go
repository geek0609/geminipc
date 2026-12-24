package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFreshReleaseRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/latest" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
			return
		}
		tag := "v2.0.0"
		switch r.URL.Query().Get("check") {
		case "1":
			tag = "v2.0.1"
		case "2":
			tag = "v2.0.2"
		case "3":
			tag = "vbad"
		case "4":
			w.WriteHeader(503)
			return
		case "5":
			http.Redirect(w, r, "https://example.org/tag/v2.0.3", 302)
			return
		}
		http.Redirect(w, r, "/tag/"+tag, 302)
	}))
	defer server.Close()
	for i, want := range []string{"v2.0.1", "v2.0.2", "", "", ""} {
		got, err := releaseTag(server.URL, time.Unix(0, int64(i+1)))
		if got != want || (err != nil) != (want == "") {
			t.Errorf("check %d: got %q, %v, want %q", i+1, got, err, want)
		}
	}
}

// Windows does not delete or replace a program that runs, so each version that is still open keeps its own old file.
func TestUpdateWhileOlderVersionsRun(t *testing.T) {
	folder := t.TempDir()
	program := filepath.Join(folder, "geminipc.exe")
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	put := func(file string) {
		t.Helper()
		if err := os.WriteFile(file, self, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(program)
	var stops []func()
	stopAll := func() {
		for _, stop := range stops {
			stop()
		}
		stops = nil
	}
	t.Cleanup(stopAll)
	for i := range 3 {
		cmd := exec.Command(program)
		cmd.Env = append(os.Environ(), "GEMINIPC_FAKE_OPEN=1")
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stops = append(stops, func() { in.Close(); _ = cmd.Wait() })
		if _, err := out.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		put(program + ".new")
		if err := replaceProgram(program); err != nil {
			t.Fatalf("update %d: %v", i+1, err)
		}
	}
	files := func() int { all, _ := os.ReadDir(folder); return len(all) }
	if n := files(); runtime.GOOS == "windows" && n != 4 || runtime.GOOS != "windows" && n != 1 {
		t.Errorf("%d files after the updates", n)
	}
	stopAll()
	removeOldVersions(program)
	if n := files(); n != 1 {
		t.Errorf("%d files are left after the old versions closed", n)
	}
}

// Whatever fails, the program people have must stay in its place.
func TestFailedUpdateKeepsProgram(t *testing.T) {
	folder := t.TempDir()
	program := filepath.Join(folder, "geminipc.exe")
	check := func(what string) {
		t.Helper()
		if err := replaceProgram(program); err == nil {
			t.Errorf("%s: no error", what)
		}
		if got, _ := os.ReadFile(program); string(got) != "current" {
			t.Errorf("%s: the program is %q", what, got)
		}
	}
	if err := os.WriteFile(program, []byte("current"), 0o755); err != nil {
		t.Fatal(err)
	}
	check("the new version is missing")

	if err := os.WriteFile(program+".new", []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, old := range oldNames(program) { // a folder can't be replaced, like a program that runs on Windows
		if err := os.MkdirAll(filepath.Join(old, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	check("all names are taken")
}

func TestOldCloudflared(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	for answer, want := range map[string]string{
		"cloudflared version 2026.12.2 (built 2026-12-17T05:15 UTC)\n": "",
		"cloudflared version 2025.12.0 (built 2025-12-01)":             "", // may be less than a year old
		"cloudflared version 2025.11.1 (built 2025-11-07)":             "2025.11.1",
		"cloudflared version 2024.2.1":                                 "2024.2.1",
		"cloudflared version DEV (built unknown)":                      "",
		"something else 2020.1.1":                                      "",
		"":                                                             "",
	} {
		if got := oldCloudflared(answer, now); got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
}

func TestAnnounceOldCloudflared(t *testing.T) {
	log := logged(t)
	installFakeCloudflared(t)
	t.Setenv("GEMINIPC_FAKE_CLOUDFLARED", time.Now().Format("2006.1")+".0")
	announceOldCloudflared()
	if got := log(); got != "" {
		t.Errorf("a new version gave %q", got)
	}
	t.Setenv("GEMINIPC_FAKE_CLOUDFLARED", "2024.2.1 (built 2024-02-20)")
	announceOldCloudflared()
	if got := log(); !strings.Contains(got, "cloudflared 2024.2.1 is over a year old") || !strings.Contains(got, "such as winget, Homebrew or apt") {
		t.Errorf("got %q", got)
	}
}

func TestOwnCloudflared(t *testing.T) {
	self, err := programFile()
	if err != nil {
		t.Fatal(err)
	}
	if !ownCloudflared(self) { // any file next to geminipc
		t.Error("a file next to geminipc is not taken as ours")
	}
	other := filepath.Join(t.TempDir(), "cloudflared")
	if err := os.WriteFile(other, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if ownCloudflared(other) {
		t.Error("a file in another folder is taken as ours")
	}
	link := filepath.Join(filepath.Dir(self), "cloudflared-test-link")
	if err := os.Symlink(other, link); err != nil {
		t.Skip("cannot make links:", err)
	}
	defer os.Remove(link)
	if ownCloudflared(link) {
		t.Error("a link of a package manager is taken as ours")
	}
}
