package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func tempHome(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSensitivePaths(t *testing.T) {
	home := tempHome(t)
	key, config := filepath.Join(home, ".ssh", "id_rsa"), filepath.Join(home, ".ssh", "config")
	put(t, key, "private")
	put(t, config, "Host x")
	put(t, filepath.Join(home, "work", "a.txt"), "fine")
	put(t, filepath.Join(home, "work", ".ssh", "id_rsa"), "not the home folder")
	blocked := "Error: " + errPathBlocked.Error()

	s := startServer(t)
	for _, tool := range []string{"read_file", "download_link", "upload_link", "trash_file", "grep_files", "write_file"} {
		if got := callTool(t, s, tool, object{"path": key, "query": "private", "content": "x"}); got != blocked {
			t.Errorf("%s = %q, want blocked", tool, got)
		}
	}
	for _, name := range sensitivePaths {
		if !s.currentPolicy().isDenied(filepath.Join(home, name, "x")) {
			t.Errorf("%s is not blocked", name)
		}
	}
	if got := callTool(t, s, "read_file", object{"path": filepath.Join(home, "work", "a.txt")}); got != "fine" {
		t.Errorf("ordinary file = %q", got)
	}

	// moving a parent folder would give the blocked files a path that is not blocked
	if got := callTool(t, s, "trash_file", object{"path": home}); !strings.Contains(got, "geminipc blocks") {
		t.Errorf("trash home = %q", got)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	if got := callTool(t, s, "trash_file", object{"path": filepath.Join(home, "work")}); !strings.HasPrefix(got, "Moved") {
		t.Errorf("trash work = %q", got)
	}

	// a blocked file that cannot be checked counts as there
	func() {
		defer func() { lstat = os.Lstat }()
		lstat = func(string) (os.FileInfo, error) { return nil, os.ErrPermission }
		if !s.currentPolicy().matcher().holdsDenied(home) {
			t.Error("an unreadable blocked file was treated as missing")
		}
	}()

	// an exception lifts only the default, and denyPaths still wins
	s.configureProtection(settings{Key: s.key, AllowPaths: []string{"~/.ssh/config", "~/.geminipc.json"}})
	if got := callTool(t, s, "read_file", object{"path": config}); got != "Host x" {
		t.Errorf("allowed file = %q", got)
	}
	for _, path := range []string{key, filepath.Join(home, ".geminipc.json")} {
		if got := callTool(t, s, "read_file", object{"path": path}); got != blocked {
			t.Errorf("%s = %q, want blocked", path, got)
		}
	}
	s.applyReloadedSettings(settings{AllowPaths: []string{"~/.ssh"}, DenyPaths: []string{"~/.ssh/id_rsa"}})
	if got := callTool(t, s, "read_file", object{"path": key}); got != blocked {
		t.Errorf("denyPaths = %q, want blocked", got)
	}
	if got := callTool(t, s, "read_file", object{"path": config}); got != "Host x" {
		t.Errorf("reloaded exception = %q", got)
	}
}

func TestWindowsPathAliases(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	home := tempHome(t)
	put(t, filepath.Join(home, ".geminipc.json"), "{}")
	put(t, filepath.Join(home, "ok.txt"), "fine")
	file := filepath.Join(home, ".geminipc.json")
	pol := newPathPolicy(nil, nil)
	for _, path := range []string{
		file + "::$DATA", file + ".", file + " ", `\\?\` + file, `\\.\` + file, `\??\` + file,
		`\\?\Volume{00000000-0000-0000-0000-000000000000}` + file[2:],
		`\\localhost\` + file[:1] + `$` + file[2:], `//127.0.0.1/` + file[:1] + `$` + filepath.ToSlash(file[2:]),
		strings.ToUpper(file), filepath.ToSlash(file),
	} {
		if !pol.isDenied(path) {
			t.Errorf("%s is not blocked", path)
		}
	}
	for _, path := range []string{filepath.Join(home, "ok.txt"), `\\?\` + filepath.Join(home, "ok.txt"), `\\server\home$\me\a.txt`} {
		if pol.isDenied(path) {
			t.Errorf("%s is blocked", path)
		}
	}
}

func TestTrailingDotsAndSpaces(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	home := tempHome(t)
	put(t, filepath.Join(home, "work", "a.txt"), "fine")
	s := startServer(t)
	blocked := "Error: " + errPathBlocked.Error()
	for _, folder := range []string{".ssh ", ".ssh...", ".ssh. .", ".ssh  ", `work\...`, `new \sub`} {
		path := home + `\` + folder + `\authorized_keys`
		for _, tool := range []string{"write_file", "read_file", "list_files", "trash_file", "upload_link", "download_link", "search_files", "grep_files"} {
			if got := callTool(t, s, tool, object{"path": path, "content": "x", "query": "x"}); got != blocked {
				t.Errorf("%s %q: %s", tool, folder, got)
			}
		}
	}
	if left, _ := os.ReadDir(home); len(left) != 1 {
		t.Errorf("created: %v", left)
	}
	// Windows' own way to write a path leaves these out, so they lead to the file and are checked like it
	for _, path := range []string{`\work.\a.txt`, `\work\a.txt `, `\work\a.txt.`, `\work\.\a.txt`, `\work\..\work\a.txt`} {
		if got := callTool(t, s, "read_file", object{"path": home + path}); got != "fine" {
			t.Errorf("%q: %s", path, got)
		}
	}
}

func TestStopUnresponsiveJob(t *testing.T) {
	defer func(wait, stop time.Duration) { maxWait, stopWait = wait, stop }(maxWait, stopWait)
	maxWait, stopWait = 250*time.Millisecond, -1 // give up at once, like a job that does not die
	command := "sleep 30"
	if runtime.GOOS == "windows" {
		command = "Start-Sleep 30"
	}
	s := startServer(t)
	m := stillRunning.FindStringSubmatch(callTool(t, s, "run_command", object{"command": command}))
	if m == nil {
		t.Fatal("the command did not keep running")
	}
	stopped := callTool(t, s, "stop_command", object{"job": json.Number(m[1])})
	if !stillRunning.MatchString(stopped) || !strings.Contains(stopped, "has not exited") {
		t.Errorf("stop_command = %q", stopped)
	}
	if got := listJobs(); !strings.Contains(got, "#"+m[1]+" ") {
		t.Errorf("the job is no longer listed: %q", got)
	}
	maxWait = 10 * time.Second
	if got := callTool(t, s, "check_command", object{"job": json.Number(m[1])}); stillRunning.MatchString(got) {
		t.Errorf("check_command = %q", got)
	}
}

// tunnelRun is one run of cloudflared: whether it connected, how it ended, and what happens meanwhile.
type tunnelRun struct {
	connects bool
	outcome  tunnelOutcome
	err      error
	during   func()
}

func TestTunnelReconnect(t *testing.T) {
	const host = "pc-aabbccddeeff.dsashwin.dpdns.org"
	var relay func(recover bool) (int, object)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Recover bool }
		json.NewDecoder(r.Body).Decode(&req)
		status, body := relay(req.Recover)
		reply(w, status, body)
	}))
	defer ts.Close()
	defer func(start func(tunnelPlan, bool, func()) (tunnelOutcome, string, error), sleep func(time.Duration)) {
		startTunnel, reconnectSleep = start, sleep
	}(startTunnel, reconnectSleep)

	// play runs the tunnel until the relay refuses it, which is what ends every online case
	play := func(t *testing.T, runs []tunnelRun) (tokens []string, waits []time.Duration, connected int, err error) {
		tempHome(t)
		t.Setenv("GEMINIPC_API_URL", ts.URL)
		set := settings{Address: host, RelayToken: "relay-token", TunnelToken: "saved", Key: "first-key"}
		if err := set.save(); err != nil {
			t.Fatal(err)
		}
		ok := relay
		relay = func(recover bool) (int, object) {
			if len(tokens) >= len(runs) {
				return 401, object{"error": "revoked"}
			}
			return ok(recover)
		}
		startTunnel = func(plan tunnelPlan, http2 bool, up func()) (tunnelOutcome, string, error) {
			run := runs[len(tokens)]
			tokens = append(tokens, plan.token)
			if run.connects {
				up()
			}
			if run.during != nil {
				run.during()
			}
			return run.outcome, "", run.err
		}
		reconnectSleep = func(d time.Duration) { waits = append(waits, d) }
		err = tunnel(&set, func(base string) {
			connected++
			if base != "https://"+host {
				t.Errorf("base = %q", base)
			}
		})
		return
	}
	healthy := func(recover bool) (int, object) {
		if recover {
			return 200, object{"hostname": host, "tunnel_token": "recovered"}
		}
		return 200, object{"hostname": host, "tunnel_token": "normal"}
	}

	t.Run("keeps trying", func(t *testing.T) {
		relay = healthy
		runs := []tunnelRun{{connects: true, outcome: outcomeStopped}, {outcome: outcomeFailed}, {err: errors.New("no cloudflared")},
			{outcome: outcomeQuicTimeout}, {outcome: outcomeQuicTimeout}, {connects: true, outcome: outcomeStopped}}
		tokens, waits, connected, err := play(t, runs)
		if err == nil || !strings.Contains(err.Error(), "revoked") || len(tokens) != len(runs) || connected != 1 {
			t.Fatalf("err %v, %d runs, connected %d times", err, len(tokens), connected)
		}
		for i, d := range waits {
			if want := time.Second << i; d != want {
				t.Errorf("wait %d = %s, want %s", i, d, want)
			}
		}
	})
	t.Run("keeps newer settings", func(t *testing.T) {
		relay = healthy
		changed := func() {
			s, _ := readSettings()
			s.Key, s.TunnelToken = "second-key", "older"
			s.Projects = map[string]string{"work": "/work"}
			if err := s.save(); err != nil {
				t.Error(err)
			}
		}
		play(t, []tunnelRun{{connects: true, outcome: outcomeStopped, during: changed}, {connects: true, outcome: outcomeStopped}})
		if s, _ := readSettings(); s.Key != "second-key" || s.Projects["work"] == "" || s.TunnelToken != "normal" {
			t.Errorf("settings = %+v", s)
		}
	})
	t.Run("recovers rejected credentials", func(t *testing.T) {
		relay = healthy
		tokens, _, _, _ := play(t, []tunnelRun{{connects: true, outcome: outcomeStopped}, {outcome: outcomeRejected}, {connects: true, outcome: outcomeStopped}})
		if got := strings.Join(tokens, " "); got != "normal normal recovered" {
			t.Errorf("tokens = %s", got)
		}
	})
	t.Run("signed out", func(t *testing.T) {
		relay = healthy
		signOut := func() {
			s, _ := readSettings()
			s.RelayToken = ""
			s.save()
		}
		tokens, _, _, err := play(t, []tunnelRun{{connects: true, outcome: outcomeStopped, during: signOut}, {}})
		if len(tokens) != 1 || err == nil || !strings.Contains(err.Error(), "signed out") {
			t.Errorf("%d runs, err %v", len(tokens), err)
		}
	})
	// the sign-in changes while the relay is answering, both when it answers and when it fails
	for _, status := range []int{200, 401, 403, 503} {
		for _, token := range []string{"", "new-token"} {
			t.Run(fmt.Sprintf("sign-in changed to %q during %d", token, status), func(t *testing.T) {
				calls := 0
				relay = func(bool) (int, object) {
					if calls++; calls == 2 {
						s, _ := readSettings()
						s.RelayToken = token
						s.save()
						return status, object{"hostname": host, "tunnel_token": "of the old sign-in"}
					}
					return healthy(false)
				}
				runs := []tunnelRun{{connects: true, outcome: outcomeStopped}, {connects: true, outcome: outcomeStopped}}
				want := 2
				if token == "" {
					want = 1 // the second run must not happen
				}
				tokens, _, _, err := play(t, runs)
				if len(tokens) != want || err == nil {
					t.Fatalf("%d runs, want %d, err %v", len(tokens), want, err)
				}
				if token == "" && !errors.Is(err, errSignedOut) {
					t.Errorf("err = %v", err)
				}
				if token != "" && (tokens[1] != "normal" || calls != 3) {
					t.Errorf("tokens %v after %d calls", tokens, calls)
				}
			})
		}
	}
	for _, token := range []string{"", "new-token"} {
		t.Run(fmt.Sprintf("sign-in changed to %q before HTTP/2", token), func(t *testing.T) {
			relay = healthy
			change := func() {
				s, _ := readSettings()
				s.RelayToken = token
				s.save()
			}
			// while starting, any change ends it; once it has connected, a new sign-in is used
			tokens, _, _, err := play(t, []tunnelRun{{outcome: outcomeQuicTimeout, during: change}, {}})
			if len(tokens) != 1 || !errors.Is(err, map[string]error{"": errSignedOut, "new-token": errSignInChanged}[token]) {
				t.Errorf("starting: %d runs, err %v", len(tokens), err)
			}
			want := map[string]int{"": 2, "new-token": 3}[token]
			tokens, _, _, err = play(t, []tunnelRun{{connects: true, outcome: outcomeStopped}, {outcome: outcomeQuicTimeout, during: change}, {connects: true, outcome: outcomeStopped}})
			if len(tokens) != want || err == nil {
				t.Errorf("reconnecting: %d runs, want %d, err %v", len(tokens), want, err)
			}
		})
	}
	t.Run("address changed", func(t *testing.T) {
		calls := 0
		relay = func(bool) (int, object) {
			if calls++; calls > 1 {
				return 200, object{"hostname": "pc-other.example.org", "tunnel_token": "x"}
			}
			return healthy(false)
		}
		if _, _, _, err := play(t, []tunnelRun{{connects: true, outcome: outcomeStopped}, {}}); err == nil || !strings.Contains(err.Error(), "address changed") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("fails before connecting", func(t *testing.T) {
		for _, runs := range [][]tunnelRun{
			{{outcome: outcomeFailed}, {}}, {{outcome: outcomeRejected}, {outcome: outcomeRejected}, {}}, {{err: errors.New("no cloudflared")}, {}},
		} {
			relay = healthy
			tokens, waits, connected, err := play(t, runs)
			if err == nil || len(tokens) != len(runs)-1 || len(waits) != 0 || connected != 0 {
				t.Errorf("err %v, %d runs, %d waits, connected %d times", err, len(tokens), len(waits), connected)
			}
		}
	})
}

func TestRefusalWithCutOffBody(t *testing.T) {
	tempHome(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(401)
		w.Write([]byte("{"))
	}))
	defer ts.Close()
	t.Setenv("GEMINIPC_API_URL", ts.URL)
	set := settings{Address: "pc-1.example.org", RelayToken: "x", TunnelToken: "saved"}
	if _, token, err := fetchTunnel(&set, false); err == nil || token != "" {
		t.Errorf("got %q, %v", token, err)
	}
}

// The test binary, run again as cloudflared.
func TestRunCloudflared(t *testing.T) {
	installFakeCloudflared(t)
	defer func(old time.Duration) { connectWait = old }(connectWait)

	run := func(mode string, wait time.Duration) (tunnelOutcome, int, time.Duration) {
		t.Setenv("GEMINIPC_FAKE_CLOUDFLARED", mode)
		connectWait = wait
		connected, began := 0, time.Now()
		outcome, _, err := runCloudflared(tunnelPlan{token: "token"}, false, func() { connected++ })
		if err != nil {
			t.Fatal(err)
		}
		return outcome, connected, time.Since(began)
	}
	if outcome, connected, took := run("hangs", 300*time.Millisecond); outcome != outcomeFailed || connected != 0 || took > 20*time.Second {
		t.Errorf("hanging: outcome %d, connected %d times, took %s", outcome, connected, took)
	}
	if outcome, connected, _ := run("connects", 20*time.Second); outcome != outcomeStopped || connected != 1 {
		t.Errorf("connecting: outcome %d, connected %d times", outcome, connected)
	}
	t.Setenv("TUNNEL_POST_QUANTUM", "")
	_, output, err := runCloudflared(tunnelPlan{token: "token", config: "rules.yml"}, true, func() {})
	if want := `started with ["tunnel" "--no-autoupdate" "--loglevel" "info" "--output" "default" "--config" "rules.yml" "--protocol" "http2" "run"], has <redacted> true, post-quantum true` + "\n"; err != nil || !strings.HasPrefix(output, want) {
		t.Errorf("own domain: got %s %v, want %s", output, err, want)
	}
	for http2, args := range map[bool]string{
		false: `["tunnel" "--no-autoupdate" "--loglevel" "info" "--output" "default" "run"]`,
		true:  `["tunnel" "--no-autoupdate" "--loglevel" "info" "--output" "default" "--protocol" "http2" "run"]`,
	} {
		_, output, err := runCloudflared(tunnelPlan{token: "token"}, http2, func() {})
		if want := "started with " + args + ", has <redacted> true, post-quantum true\n"; err != nil || !strings.HasPrefix(output, want) {
			t.Errorf("http2 %v: got %s %v, want %s", http2, output, err, want)
		}
	}
}

func TestDownloadRelease(t *testing.T) {
	const name, program = "geminipc-linux-amd64", "the new program"
	sum := sha256.Sum256([]byte(program))
	good := hex.EncodeToString(sum[:])
	for _, c := range []struct{ about, sums, body, problem string }{
		{"good", "00  other\n" + good + "  " + name + "\n", program, ""},
		{"binary mode", good + " *" + name + "\n", program, ""},
		{"damaged", good + "  " + name + "\n", program[:5], "does not match"},
		{"not listed", good + "  " + name + ".exe\n", program, "no checksum"},
		{"no list", "", program, "404"},
		{"no program", good + "  " + name + "\n", "", "404"},
	} {
		t.Run(c.about, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := map[string]string{"/checksums.txt": c.sums, "/" + name: c.body}[r.URL.Path]
				if body == "" {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(body))
			}))
			defer ts.Close()
			folder := t.TempDir()
			target := filepath.Join(folder, "geminipc.new")
			err := downloadRelease(ts.URL, name, target)
			got, _ := os.ReadFile(target)
			if c.problem == "" && (err != nil || string(got) != program) {
				t.Errorf("got %q, %v", got, err)
			}
			if c.problem != "" {
				if err == nil || !strings.Contains(err.Error(), c.problem) {
					t.Errorf("err = %v, want %s", err, c.problem)
				}
				if left, _ := os.ReadDir(folder); len(left) != 0 {
					t.Errorf("left %v behind", left)
				}
			}
		})
	}
}
