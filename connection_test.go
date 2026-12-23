package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordingRelay signs everyone in with its own token and records the token of each request.
type recordingRelay struct {
	url   string
	token string
	host  string
	got   []string

	page  string // the sign-in page, or "" for one of the relay
	fails int    // the status of each answer to a poll
}

func newRecordingRelay(t *testing.T, name string) *recordingRelay {
	t.Helper()
	r := &recordingRelay{token: name + "-token", host: "pc-" + name + ".example.org"}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.got = append(r.got, strings.TrimSpace(req.URL.Path+" "+req.Header.Get("Authorization")))
		switch req.URL.Path {
		case "/v1/auth/start":
			page := r.page
			if page == "" {
				page = r.url + "/auth/start?id=x"
			}
			reply(w, 200, object{"login_id": "id", "user_code": "CODE", "auth_url": page})
		case "/v1/auth/poll":
			if r.fails != 0 {
				reply(w, r.fails, object{"error": "refused\x1b[2J"})
				return
			}
			reply(w, 200, object{"email": "a@example.com", "hostname": r.host, "relay_token": r.token, "tunnel_token": name + "-tunnel"})
		default:
			reply(w, 200, object{"hostname": r.host, "tunnel_token": name + "-tunnel"})
		}
	}))
	t.Cleanup(ts.Close)
	r.url = ts.URL
	return r
}

func (r *recordingRelay) take() string {
	got := strings.Join(r.got, ", ")
	r.got = nil
	return got
}

// useRelays makes normal the built-in relay and returns the sign-in pages that were opened.
func useRelays(t *testing.T, normal *recordingRelay) *[]string {
	t.Helper()
	tempHome(t)
	t.Setenv("GEMINIPC_API_URL", "")
	oldURL, oldBrowser, oldSleep := relayURL, launchBrowser, sleepPoll
	t.Cleanup(func() { relayURL, launchBrowser, sleepPoll = oldURL, oldBrowser, oldSleep })
	opened := &[]string{}
	relayURL, sleepPoll = normal.url, func(time.Duration) {}
	launchBrowser = func(address string) { *opened = append(*opened, address) }
	return opened
}

func writeSettings(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(homeFile(".geminipc.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Settings as the earlier versions wrote them.
func TestEarlierSettingsStayHosted(t *testing.T) {
	const (
		signIn = `"address": "pc-a.example.org", "email": "a@example.com", "machineId": "machine", "relayToken": "a-token", "tunnelToken": "a-tunnel", "key": "old key"`
		v210   = `, "mcpServers": {"x": {"command": "x"}}, "mcpMode": "search", "denyPaths": ["/x"]`
	)
	for name, text := range map[string]string{
		"v2.0.0": signIn + `, "computers": {"pc": {"url": "https://x.example.org/mcp", "token": "t"}}, "projects": {"x": "/x"}`,
		"v2.1.0": signIn + v210,
		"v2.2.0": signIn + v210 + `, "allowPaths": ["/y"]`,
	} {
		t.Run(name, func(t *testing.T) {
			relay := newRecordingRelay(t, "a")
			opened := useRelays(t, relay)
			writeSettings(t, "{"+text+"}")
			set, err := loadSettings()
			if err != nil || len(*opened) != 0 || relay.take() != "" || set.connectionMode() != hosted {
				t.Fatalf("%v, opened %v, %+v", err, *opened, set)
			}
			if data, _ := os.ReadFile(homeFile(".geminipc.json")); string(data) != "{"+text+"}" {
				t.Errorf("the settings were changed: %s", data)
			}
			if plan, err := hostedConnection(&set).prepare(false); err != nil || plan != (tunnelPlan{hostname: "pc-a.example.org", token: "a-tunnel"}) {
				t.Errorf("%+v %v", plan, err)
			}
			if got := relay.take(); got != "/v1/tunnels/connect Bearer a-token" {
				t.Errorf("the relay got %s", got)
			}
		})
	}
	for name, text := range map[string]string{
		"after logout": `{"address": "", "machineId": "machine", "key": "old key"}`,
		"v1":           `{"address": "pc.example.com", "tunnel": "geminipc", "key": "old key"}`,
		"new":          `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			relay := newRecordingRelay(t, "a")
			opened := useRelays(t, relay)
			writeSettings(t, text)
			set, err := loadSettings()
			if err != nil || len(*opened) != 1 || set.Address != relay.host || set.Key == "" {
				t.Fatalf("%v, opened %v, %+v", err, *opened, set)
			}
			if name != "new" && (set.Key != "old key" || set.SecretPending != (name == "v1")) || name == "after logout" && set.MachineID != "machine" {
				t.Errorf("%+v", set)
			}
		})
	}
}

func TestUnknownConnection(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	opened := useRelays(t, relay)
	for _, mode := range []string{"temporary", "Own", "Hosted", "x"} {
		text := `{"connection": "` + mode + `", "address": "", "key": "key"}`
		writeSettings(t, text)
		if _, err := loadSettings(); err == nil || !strings.Contains(err.Error(), `"`+mode+`"`) || !strings.Contains(err.Error(), "geminipc login") {
			t.Errorf("%s: %v", mode, err)
		}
		if data, _ := os.ReadFile(homeFile(".geminipc.json")); string(data) != text || len(*opened) != 0 || relay.take() != "" {
			t.Errorf("%s: signed in anyway: %s", mode, data)
		}
	}
	if err := loginCmd(""); err != nil {
		t.Fatal(err)
	}
	if set, err := loadSettings(); err != nil || set.Address != relay.host || len(*opened) != 1 {
		t.Errorf("login does not help: %v %+v", err, set)
	}
}

func TestCheckRelay(t *testing.T) {
	for text, want := range map[string]string{
		"https://api.example.com": "https://api.example.com", " HTTPS://API.example.com:443/ ": "https://api.example.com", "https://api.example.com:8443": "https://api.example.com:8443",
		"http://localhost:8080": "http://localhost:8080", "http://127.0.0.1:8080/": "http://127.0.0.1:8080", "http://127.9.9.9": "http://127.9.9.9", "http://[::1]:80": "http://[::1]", "https://192.168.1.5": "https://192.168.1.5",
	} {
		if got, err := checkRelay(text); err != nil || got != want {
			t.Errorf("%q: %q %v", text, got, err)
		}
	}
	for _, text := range []string{"", " ", "api.example.com", "api.example.com:443", "https://", "https://:443", "https:api.example.com", "ftp://api.example.com", "file:///x", "javascript:alert(1)",
		"http://api.example.com", "http://192.168.1.5", "http://localhost.example.com", "http://127.0.0.1.example.com", "http://127.1", "http://[::]", "http://0.0.0.0",
		"https://user@api.example.com", "https://a:b@api.example.com", "https://api.example.com/x", "https://api.example.com//", "https://api.example.com/%2e", "https://api.example.com?", "https://api.example.com/?a=b", "https://api.example.com#", "https://api.example.com/#x",
		"https://api.exa\u200bmple.com", "https://b\u00fccher.example", "https://api.example.com\n", "https://api.example.com\\x", "https://a b.example.com", "https://-a.example.com", "https://api..example.com", "https://[::1%25x]", "https://api.example.com:x"} {
		if strings.HasSuffix(text, "\n") {
			text = "https://api.example.com\nx"
		}
		if got, err := checkRelay(text); err == nil {
			t.Errorf("%q was accepted as %q", text, got)
		}
	}
}

func TestParseLogin(t *testing.T) {
	for _, args := range [][]string{{"--relay", "https://api.example.com/"}, {"--relay=https://api.example.com"}} {
		if relay, err := parseLogin(args); err != nil || relay != "https://api.example.com" {
			t.Errorf("%q: %q %v", args, relay, err)
		}
	}
	if relay, err := parseLogin(nil); err != nil || relay != "" {
		t.Errorf("%q %v", relay, err)
	}
	for _, args := range [][]string{{"--relay"}, {"--relay", ""}, {"--relay", "http://api.example.com"}, {"https://api.example.com"}, {"--relay", "https://api.example.com", "x"}, {"--x"}} {
		if relay, err := parseLogin(args); err == nil {
			t.Errorf("%q: accepted %q", args, relay)
		}
	}
}

func TestSignInPage(t *testing.T) {
	const relay = "https://api.example.com"
	for _, good := range []string{relay + "/auth/start?id=x", "HTTPS://API.example.com:443/auth"} {
		if page, err := signInPage(relay, good); err != nil || !strings.HasPrefix(page, "https://") {
			t.Errorf("%q: %q %v", good, page, err)
		}
	}
	for _, bad := range []string{"", "/auth", "//api.example.com/auth", "http://api.example.com/auth", "https://api.example.com:8443/auth", "https://api.example.com.evil.example/", "https://evil.example/", "https://api.example.com@evil.example/",
		"https://x@api.example.com/", "https://api.example.com./", "https://api.example.com:/", `https://api.example.com/?a=" -x "`, "https://api.example.com/?a b", "https://api.example.com/?a=\u202e", `https://api.example.com/\x`, "file:///C:/Windows/System32/calc.exe", "file://api.example.com/x", "ms-settings:", `C:\Windows\System32\calc.exe`, "-a", "https://api.example.com/\x1b[2J"} {
		if page, err := signInPage(relay, bad); err == nil {
			t.Errorf("%q was accepted as %q", bad, page)
		}
	}

	// the sign-in page of geminipc's own server may be on another domain, but it is always a web page
	for _, own := range []string{relayURL, strings.ToUpper(relayURL) + ":443"} {
		for _, good := range []string{relayURL + "/auth/start?id=x", "https://login.example.org/auth/start?id=x", "https://login.example.org:8443/"} {
			if page, err := signInPage(own, good); err != nil || page != good {
				t.Errorf("%s, %q: %q %v", own, good, page, err)
			}
		}
		for _, bad := range []string{"", "/auth", "//login.example.org/auth", "http://login.example.org/", strings.Replace(relayURL, "https", "http", 1), "https://", "https://:443/", "https://x@login.example.org/", "https://a:b@login.example.org/",
			"https:login.example.org", "file://login.example.org/x", "file:///C:/Windows/System32/calc.exe", "ms-settings:", `https://login.example.org/" -x`, "https://login.example.org/\n"} {
			if page, err := signInPage(own, bad); err == nil {
				t.Errorf("%s, %q was accepted as %q", own, bad, page)
			}
		}
	}
	for _, other := range []string{"https://login.example.org", relayURL + ".example.org", relayURL + ":8443", "http" + strings.TrimPrefix(relayURL, "https")} {
		if page, err := signInPage(other, relayURL+"/auth"); err == nil {
			t.Errorf("%s: accepted %q", other, page)
		}
	}
}

// geminipc login --relay: built is geminipc's own server, mine is the user's.
func TestLoginWithOwnRelay(t *testing.T) {
	built, mine, third := newRecordingRelay(t, "built"), newRecordingRelay(t, "mine"), newRecordingRelay(t, "third")
	const signIn = "/v1/auth/start, /v1/auth/poll"
	begin := func(t *testing.T) *[]string { // signed in at mine, with the secret already seen
		t.Helper()
		opened := useRelays(t, built)
		if err := loginCmd(mine.url); err != nil {
			t.Fatal(err)
		}
		s := savedSettings(t)
		if s.RelayURL != mine.url || s.RelayToken != mine.token || s.Address != mine.host || !s.SecretPending || built.take() != "" || mine.take() != signIn || !slices.Equal(*opened, []string{mine.url + "/auth/start?id=x"}) {
			t.Fatalf("%+v, opened %v", s, *opened)
		}
		if _, err := s.takeSecret(); err != nil {
			t.Fatal(err)
		}
		return opened
	}
	unchanged := func(t *testing.T, run func() error) error {
		t.Helper()
		before, _ := os.ReadFile(homeFile(".geminipc.json"))
		err := run()
		if after, _ := os.ReadFile(homeFile(".geminipc.json")); err == nil || string(after) != string(before) {
			t.Errorf("%v, the settings are now %s", err, after)
		}
		return err
	}

	t.Run("later starts use it", func(t *testing.T) {
		begin(t)
		s, err := loadSettings()
		if err != nil {
			t.Fatal(err)
		}
		if plan, err := hostedConnection(&s).prepare(false); err != nil || plan.hostname != mine.host || mine.take() != "/v1/tunnels/connect Bearer mine-token" || built.take() != "" {
			t.Errorf("%+v %v", plan, err)
		}
	})

	t.Run("plain login stays there", func(t *testing.T) {
		begin(t)
		var err error
		out := shown(t, func() { err = loginCmd("") })
		if s := savedSettings(t); err != nil || s.RelayURL != mine.url || s.SecretPending || mine.take() != signIn || built.take() != "" {
			t.Errorf("%v %+v", err, s)
		}
		if !strings.Contains(out, mine.url) || !strings.Contains(out, "geminipc login --relay "+built.url) || strings.Contains(out, "remove the geminipc app") {
			t.Errorf("%s", out)
		}
	})

	t.Run("to another relay", func(t *testing.T) {
		begin(t)
		var err error
		out := shown(t, func() { err = loginCmd(built.url) })
		if s := savedSettings(t); err != nil || s.RelayURL != built.url || s.RelayToken != built.token || !s.SecretPending || built.take() != signIn || mine.take() != "" {
			t.Errorf("%v %+v", err, s)
		}
		if !strings.Contains(out, "remove the geminipc app") || !strings.Contains(out, "run geminipc login --relay "+mine.url+", then geminipc delete-account") || strings.Contains(out, "Sign-in server ") {
			t.Errorf("%s", out)
		}
	})

	t.Run("a login that fails changes nothing", func(t *testing.T) {
		opened := begin(t)
		third.fails = 403
		err := unchanged(t, func() error { return loginCmd(third.url) })
		if !strings.Contains(err.Error(), "keeps its address "+mine.host) || strings.Contains(err.Error(), "\x1b") || third.take() != signIn || mine.take()+built.take() != "" {
			t.Error(err)
		}
		third.fails, *opened = 0, nil
		for _, page := range []string{built.url + "/auth", "file:///C:/Windows/System32/calc.exe"} {
			third.page = page
			unchanged(t, func() error { return loginCmd(third.url) })
		}
		third.page = ""
		if third.take() != "/v1/auth/start, /v1/auth/start" || len(*opened) != 0 {
			t.Errorf("opened %v", *opened)
		}
		unchanged(t, func() error { return loginCmd("http://127.0.0.1:1") })
	})

	t.Run("the variable names another one", func(t *testing.T) {
		begin(t)
		t.Setenv("GEMINIPC_API_URL", third.url)
		for what, run := range map[string]func() error{
			"connect":        func() error { s := savedSettings(t); _, _, err := fetchTunnel(&s, false); return err },
			"logout":         logout,
			"delete-account": func() error { return deleteAccount(strings.NewReader("delete\n")) },
			"login --relay":  func() error { return loginCmd(mine.url) },
		} {
			if err := unchanged(t, run); !strings.Contains(err.Error(), "GEMINIPC_API_URL") {
				t.Errorf("%s: %v", what, err)
			}
		}
		if got := mine.take() + built.take() + third.take(); got != "" {
			t.Errorf("sent %s", got)
		}
		// plain login follows the variable, without the old token
		if err := loginCmd(""); err != nil || third.take() != signIn || mine.take()+built.take() != "" || savedSettings(t).RelayURL != third.url {
			t.Errorf("%v %+v", err, savedSettings(t))
		}
	})

	for name, run := range map[string]struct {
		run  func() error
		sent string
	}{
		"logout":         {logout, "/v1/tunnels/unlink Bearer mine-token"},
		"delete-account": {func() error { return deleteAccount(strings.NewReader("delete\n")) }, "/v1/account/delete Bearer mine-token"},
	} {
		t.Run(name, func(t *testing.T) {
			opened := begin(t)
			var err error
			out := shown(t, func() { err = run.run() })
			if s := savedSettings(t); err != nil || s.RelayToken != "" || s.RelayURL != "" || s.connectionMode() != unset || mine.take() != run.sent || built.take() != "" || !strings.Contains(out, mine.url) {
				t.Errorf("%v %+v\n%s", err, s, out)
			}
			// the next start does not go to geminipc's own server by itself
			*opened = nil
			if _, err := loadSettings(); err == nil || len(*opened) != 0 || built.take()+mine.take() != "" {
				t.Errorf("%v, opened %v", err, *opened)
			}
			if err := loginCmd(""); err != nil || built.take() != signIn || mine.take() != "" {
				t.Error(err)
			}
		})
	}

	t.Run("logout with the variable for the same one", func(t *testing.T) { // the next start goes there again
		begin(t)
		t.Setenv("GEMINIPC_API_URL", mine.url)
		if err := logout(); err != nil || savedSettings(t).connectionMode() != hosted {
			t.Errorf("%v %+v", err, savedSettings(t))
		}
		mine.take()
	})
}

func TestConnectionChangeNeedsRestart(t *testing.T) {
	tempHome(t)
	s := newServer("https://pc.example.org", "test key")
	log := logged(t)
	for _, c := range []struct {
		mode, address string
		want          int
	}{{"", "", 0}, {hosted, "", 0}, {hosted, "pc.example.com", 0}, {own, "pc.example.com", 1}, {own, "pc.example.com", 1}, {own, "x.example.com", 2}, {unset, "", 3}} {
		s.applyReloadedSettings(settings{Key: "test key", Connection: c.mode, Own: &ownDomain{Address: c.address}})
		if got := strings.Count(log(), "Restart geminipc to use it"); got != c.want {
			t.Errorf("%q: said %d times, want %d", c.mode, got, c.want)
		}
	}
}

func TestTokenStaysWithItsRelay(t *testing.T) {
	const connect = "/v1/tunnels/connect Bearer "
	a, b := newRecordingRelay(t, "a"), newRecordingRelay(t, "b")

	t.Run("without the variable", func(t *testing.T) {
		useRelays(t, a)
		t.Setenv("GEMINIPC_API_URL", b.url+"/")
		set, err := loadSettings()
		if err != nil || set.RelayURL != b.url {
			t.Fatalf("%v %+v", err, set)
		}
		b.take()
		t.Setenv("GEMINIPC_API_URL", "")
		if set, err = loadSettings(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := fetchTunnel(&set, false); err != nil || a.take() != "" || b.take() != connect+"b-token" {
			t.Errorf("%v", err)
		}
		if err := logout(); err != nil || a.take() != "" || b.take() != "/v1/tunnels/unlink Bearer b-token" {
			t.Errorf("logout: %v", err)
		}
		if saved, _ := readSettings(); saved.RelayURL != "" || saved.RelayToken != "" {
			t.Errorf("after logout: %+v", saved)
		}
	})

	t.Run("the variable names another one", func(t *testing.T) {
		useRelays(t, a)
		if err := loginCmd(""); err != nil {
			t.Fatal(err)
		}
		a.take()
		before, _ := os.ReadFile(homeFile(".geminipc.json"))
		t.Setenv("GEMINIPC_API_URL", b.url)
		set, err := loadSettings()
		if err != nil {
			t.Fatal(err)
		}
		_, token, connectErr := fetchTunnel(&set, false)
		for what, err := range map[string]error{"connect": connectErr, "logout": logout(), "delete-account": deleteAccount(strings.NewReader("delete\n"))} {
			if !errors.Is(err, errOtherRelay) {
				t.Errorf("%s: %v", what, err)
			}
		}
		if got := a.take() + b.take(); got != "" || token != "" {
			t.Errorf("sent %s, tunnel token %q", got, token)
		}
		if after, _ := os.ReadFile(homeFile(".geminipc.json")); string(after) != string(before) {
			t.Errorf("the settings were changed: %s", after)
		}
		// geminipc login is the way out, and must not send the old token either
		if err := loginCmd(""); err != nil {
			t.Fatal(err)
		}
		if got := b.take(); got != "/v1/auth/start, /v1/auth/poll" || a.take() != "" {
			t.Errorf("login sent %s", got)
		}
		if set, _ = loadSettings(); set.RelayToken != b.token || set.RelayURL != b.url {
			t.Errorf("%+v", set)
		}
	})

	t.Run("signed in before relays were saved", func(t *testing.T) {
		useRelays(t, a)
		for env, relay := range map[string]*recordingRelay{"": a, b.url: b} {
			t.Setenv("GEMINIPC_API_URL", env)
			set := settings{Address: relay.host, RelayToken: relay.token, TunnelToken: "x", Key: "key"}
			if err := set.save(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := fetchTunnel(&set, false); err != nil || a.take()+b.take() != connect+relay.token {
				t.Errorf("%q: %v", env, err)
			}
			// the relay knew the token, so from now on it goes nowhere else
			t.Setenv("GEMINIPC_API_URL", map[string]string{"": b.url, b.url: a.url}[env])
			set, _ = readSettings()
			if _, _, err := fetchTunnel(&set, false); !errors.Is(err, errOtherRelay) || set.RelayURL != relay.url || a.take()+b.take() != "" {
				t.Errorf("%q, then another one: %v %+v", env, err, set)
			}
		}
	})

	t.Run("the variable spells the same one differently", func(t *testing.T) {
		set := settings{RelayURL: "https://api.example.org"}
		for env, same := range map[string]bool{
			"https://api.example.org/": true, " HTTPS://API.example.org:443// ": true,
			"http://api.example.org": false, "https://api.example.org:8443": false, "https://api.example.org.evil.example": false, "https://api.example.org/x": false, "%": false,
		} {
			t.Setenv("GEMINIPC_API_URL", env)
			if relay, err := set.tokenRelay(); same && (err != nil || relay != set.RelayURL) || !same && !errors.Is(err, errOtherRelay) {
				t.Errorf("%q: %q %v", env, relay, err)
			}
		}
	})

	// geminipc runs, and another window signs in to another relay
	for _, env := range []string{"", a.url} {
		t.Run("new sign-in while running, variable "+strings.TrimPrefix(env, "http://"), func(t *testing.T) {
			useRelays(t, a)
			t.Setenv("GEMINIPC_API_URL", env)
			set := settings{Address: a.host, RelayToken: a.token, TunnelToken: "x", RelayURL: a.url, Key: "key"}
			if err := set.save(); err != nil {
				t.Fatal(err)
			}
			defer func(start func(tunnelPlan, bool, func()) (tunnelOutcome, string, error), sleep func(time.Duration)) {
				startTunnel, reconnectSleep = start, sleep
			}(startTunnel, reconnectSleep)
			tries := 0
			reconnectSleep = func(time.Duration) {
				if tries++; tries == 3 {
					next, _ := readSettings()
					next.RelayToken = ""
					if err := next.save(); err != nil {
						t.Error(err)
					}
				}
			}
			startTunnel = func(_ tunnelPlan, _ bool, up func()) (tunnelOutcome, string, error) {
				up()
				next, _ := readSettings()
				next.Address, next.RelayToken, next.RelayURL = b.host, b.token, b.url
				if err := next.save(); err != nil {
					t.Error(err)
				}
				return outcomeStopped, "", nil
			}
			err := tunnel(&set, func(string) {})
			if got := a.take(); got != connect+"a-token" {
				t.Errorf("the old relay got %s", got)
			}
			got := b.take()
			// with the variable, commands keep running until the user signs in to the first relay again or signs out
			if env == "" && (got != connect+"b-token" || err == nil || !strings.Contains(err.Error(), "address changed")) ||
				env != "" && (got != "" || tries != 3 || !errors.Is(err, errSignedOut)) {
				t.Errorf("the new relay got %q, err %v", got, err)
			}
		})
	}
}

// What another window saves while the relay is answering must not be lost.
// After the relay approved the new sign-in, it may refuse the old one, so the user must not be told that it still works.
func TestSignInNotSaved(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	useRelays(t, relay)
	if err := loginCmd(""); err != nil {
		t.Fatal(err)
	}
	launchBrowser = func(string) { writeSettings(t, "{") }
	if err := loginCmd(""); err == nil || strings.Contains(err.Error(), "keeps its address") || !strings.Contains(err.Error(), "run geminipc login again") || settingsFile() != "{" {
		t.Error(err)
	}
}

func TestSignInKeepsNewerSettings(t *testing.T) {
	var during func(path string)
	var tokens []string
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		during(r.URL.Path)
		tokens = append(tokens, r.Header.Get("Authorization"))
		reply(w, 200, object{"login_id": "id", "auth_url": ts.URL + "/auth", "hostname": "pc-new.example.org", "relay_token": "new", "tunnel_token": "new"})
	}))
	defer ts.Close()
	useRelays(t, &recordingRelay{url: ts.URL})
	change := func(set *settings) {
		set.Key, set.Phone, set.Projects = "reset key", nil, map[string]string{"x": "/x"}
	}
	for name, run := range map[string]func() error{
		"login": func() error { return loginCmd("") }, "logout": logout,
		"first start": func() error {
			set, err := loadSettings()
			if set.Key != "reset key" || set.Phone != nil {
				t.Errorf("first start uses old settings: %+v", set)
			}
			return err
		},
	} {
		old := settings{MachineID: "machine", Key: "old key", Phone: &phoneSettings{Push: "https://ntfy.example.com/x", Key: "x"}}
		if name != "first start" {
			old.Address, old.RelayToken, old.TunnelToken = "pc-old.example.org", "old", "old"
		}
		if err := old.save(); err != nil {
			t.Fatal(err)
		}
		during = func(path string) {
			if path == "/v1/auth/start" {
				return
			}
			set, _ := readSettings()
			change(&set)
			if err := set.save(); err != nil {
				t.Error(err)
			}
		}
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		set, _ := readSettings()
		if set.Key != "reset key" || set.Phone != nil || set.Projects["x"] == "" || set.MachineID != "machine" {
			t.Errorf("%s lost newer settings: %+v", name, set)
		}
		if name == "logout" && set.RelayToken != "" || name != "logout" && (set.RelayToken != "new" || set.RelayURL != ts.URL) {
			t.Errorf("%s: %+v", name, set)
		}
	}

	// signing in while logout waits for the relay: the new sign-in stays
	if err := (settings{Address: "pc-old.example.org", RelayToken: "old"}).save(); err != nil {
		t.Fatal(err)
	}
	during = func(string) { _ = settings{Address: "pc-new.example.org", RelayToken: "newer"}.save() }
	tokens = nil
	err := logout()
	if set, _ := readSettings(); set.RelayToken != "newer" || !errors.Is(err, errSignInChanged) || len(tokens) != 1 || tokens[0] != "Bearer old" {
		t.Errorf("%v %+v, sent %v", err, set, tokens)
	}
}

func TestOnlyPublicPaths(t *testing.T) {
	s := newServer("https://pc.example.org", "test key")
	all := s.routes()
	if len(all) < 17 {
		t.Fatalf("only %d routes", len(all))
	}
	h := s.handler()
	for _, r := range all {
		method, path, ok := strings.Cut(r.pattern, " ")
		if !ok {
			method, path = "POST", r.pattern
		}
		for _, name := range []string{"x", "a..b.txt", "...", "%2e%2e", "50%25.txt", "%E6%97%A5%20%0A"} {
			address := strings.NewReplacer("{token}", "x", "{id}", "x", "{data}", "x", "{name}", name).Replace(path)
			w := httptest.NewRecorder()
			req := httptest.NewRequest(method, address, nil)
			blocked := name == "%2e%2e" && strings.Contains(path, "{name}")
			if isPublicPath(req.URL.Path) == blocked {
				t.Errorf("%s %s: public = %v", method, address, !blocked)
			}
			if h.ServeHTTP(w, req); (w.Code == 404) != blocked {
				t.Errorf("%s %s: %d", method, address, w.Code)
			}
		}
	}

	for _, path := range []string{
		"/", "/admin", "/mcpx", "/mcp/x", "/MCP", "/link", "/oauth", "/.well-known", "//mcp", "//link/x/y", "/x/mcp", "/linkx/y",
		"/link/../x", "/link/../mcp", "/link/x/..", "/link/./x", "/link/%2e%2e/mcp", "/link/%2E./mcp", "/link/x%2f..%2f..%2fmcp", "/link%2f..%2fmcp",
		"/%2e%2e/mcp", "/.well-known/../mcp", "/oauth/../mcp", "/mcp/..", "/mcp%0a", "/mcp%2fx", "/admin%2f..%2fmcp",
	} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "OPTIONS"} {
			before := s.lastActivity.Load()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code != 404 || w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" || s.lastActivity.Load() != before {
				t.Errorf("%s %s: %d %v", method, path, w.Code, w.Header())
			}
		}
	}
	for _, r := range []*http.Request{{Method: "OPTIONS", URL: &url.URL{Path: "*"}}, {Method: "CONNECT", URL: &url.URL{Host: "x"}}} {
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != 404 {
			t.Errorf("%s: %d", r.Method, w.Code)
		}
	}
}

func TestPhoneBelongsToAnAddress(t *testing.T) {
	tempHome(t)
	s, cookie, _ := withPhone(t)
	can := func() bool {
		status, _, _ := browse(t, s.base+"/link/approve/x", cookie, nil)
		return status != 403
	}
	// saved before phones had a host
	var old phoneSettings
	if err := json.Unmarshal([]byte(`{"push": "https://ntfy.example.com/topic", "key": "`+hashOf(cookie)+`"}`), &old); err != nil {
		t.Fatal(err)
	}
	set := settings{Key: "test key", Phone: &old}
	s.configureProtection(set)
	if !can() || !strings.Contains(s.welcome("", false), "Can answer questions") {
		t.Error("a phone paired earlier can't answer")
	}

	// a new pairing saves the address
	s.pairing = &pairing{id: "id", code: "AAAAAAAA", push: "https://ntfy.example.com/new", until: time.Now().Add(time.Minute)}
	_, _, cookie = browse(t, s.base+"/link/phone/id", "", url.Values{"code": {"AAAAAAAA"}})
	set, err := readSettings()
	if err != nil || set.Phone == nil || set.Phone.Host != "127.0.0.1" || !can() {
		t.Fatalf("%v %+v", err, set.Phone)
	}

	// the computer gets another address
	set.Phone.Host = "pc-other.example.org"
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	s.configureProtection(set)
	if can() || s.currentPhone() != nil || strings.Contains(s.welcome("", false), "Can answer questions") {
		t.Error("the phone still counts at another address")
	}

	// it stays saved, and other changes to the file are not taken for a new phone
	log := logged(t)
	w := newConfigWatcher(homeFile(".geminipc.json"), time.Hour)
	set.Projects = map[string]string{"x": "/x"}
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.pollOnce(s); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if text := log(); strings.Contains(text, "phone") || strings.Contains(s.scrubber.redact(set.Phone.Push), "new") {
		t.Errorf("%s", text)
	}

	// and it works again at its own address
	s.base = strings.Replace(s.base, "127.0.0.1", "pc-other.example.org", 1)
	if phone := s.currentPhone(); phone == nil || s.host() != "pc-other.example.org" {
		t.Error("the phone does not work again at its own address")
	}

	// removing it always counts
	s.base = "https://pc-third.example.org"
	set.Phone, set.Projects = nil, nil
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	w.pollOnce(s)
	s.base = "https://pc-other.example.org"
	if s.currentPhone() != nil {
		t.Error("a removed phone came back with its address")
	}
}

// A relay says "denied" after Cancel in the browser and, since it stopped keeping people waiting, also when it refuses the account.
func TestDeniedSignInStops(t *testing.T) {
	polls := 0
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/start" {
			polls = 0
			reply(w, 200, object{"login_id": "id", "user_code": "CODE", "auth_url": "http://" + r.Host + "/auth"})
			return
		}
		if polls++; polls < 3 {
			reply(w, 202, object{"status": "pending"})
			return
		}
		reply(w, 403, object{"status": "denied", "error": "sign-in was denied in the browser"})
	}))
	defer relay.Close()
	const keeps = "\nNothing was saved. This computer keeps its address "
	hosted := settings{Key: "old key", RelayToken: "old", Address: "pc-old.example.org"}
	own := settings{Key: "old key", Connection: own, Own: &ownDomain{Address: "pc.example.com", TunnelID: "id", TunnelToken: "token"}}
	for name, tc := range map[string]struct {
		before settings
		run    func() error
		end    string
	}{
		"login":             {hosted, func() error { return loginCmd("") }, keeps + "pc-old.example.org"},
		"login --relay":     {hosted, func() error { return loginCmd(relay.URL) }, keeps + "pc-old.example.org"},
		"setup hosted":      {own, func() error { return setupCmd([]string{"hosted"}) }, keeps + "pc.example.com"},
		"the first start":   {settings{}, func() error { _, err := loadSettings(); return err }, ""},
		"the first --relay": {settings{}, func() error { return loginCmd(relay.URL) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			normal := relay.URL
			if strings.Contains(name, "--relay") {
				normal = "http://127.0.0.1:1"
			}
			useRelays(t, &recordingRelay{url: normal})
			if tc.before.Key != "" {
				if err := tc.before.save(); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(homeFile(".geminipc.json"))
			err := tc.run()
			// "geminipc login" alone would go to another relay after --relay, and skip the choices at the first start
			if err == nil || polls != 3 || !strings.Contains(err.Error(), "cancelled") || !strings.Contains(err.Error(), "doesn't accept") || !strings.HasSuffix(err.Error(), "run the same command"+tc.end) {
				t.Errorf("%d polls: %v", polls, err)
			}
			if after, _ := os.ReadFile(homeFile(".geminipc.json")); string(after) != string(before) {
				t.Errorf("the settings changed: %s", after)
			}
		})
	}
}
