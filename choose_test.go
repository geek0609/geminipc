package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	screenTitle = "How should Gemini reach this computer?"
	hint        = "run geminipc setup in a terminal"
)

// typed makes text the input, as in a terminal. The input then ends.
func typed(t *testing.T, text string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "typed")
	put(t, file, text)
	in, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = in
	t.Cleanup(func() { os.Stdin = stdin; in.Close() })
}

func inTerminal(t *testing.T, yes bool) {
	old := interactive
	interactive = yes
	t.Cleanup(func() { interactive = old })
}

// useCloud is newCloud together with a relay that works.
func useCloud(t *testing.T) (*cloud, *recordingRelay) {
	t.Helper()
	relay := newRecordingRelay(t, "a")
	c := newCloud(t)
	useRelays(t, relay)
	c.home, _ = os.UserHomeDir()
	launchBrowser = func(address string) { c.opened = append(c.opened, address) }
	return c, relay
}

func firstStart(t *testing.T) (set settings, out string, err error) {
	t.Helper()
	out = shown(t, func() { set, err = loadSettings() })
	return set, out, err
}

func settingsFile() string {
	data, _ := os.ReadFile(homeFile(".geminipc.json"))
	return string(data)
}

const signInSteps = "/v1/auth/start, /v1/auth/poll"

func TestFirstStart(t *testing.T) {
	t.Run("Google", func(t *testing.T) {
		c, relay := useCloud(t)
		inTerminal(t, true)
		typed(t, "x\nno\n3\n12\n 1 \n") // anything else asks again
		set, out, err := firstStart(t)
		if err != nil || set.Address != relay.host || set.Key == "" || !set.SecretPending || relay.take() != signInSteps || c.steps() != "" {
			t.Fatalf("%v %+v", err, set)
		}
		if strings.Count(out, screenTitle) != 1 || strings.Count(out, "Type 1 or 2, or press Enter for Google: ") != 5 || strings.Contains(out, "In use") || strings.Contains(out, hint) || strings.Contains(out, "remove the geminipc app") ||
			!strings.Contains(out, "on geminipc's domain") || strings.Contains(strings.ToLower(out), "temporary") || strings.Contains(out, "Start geminipc, or restart") {
			t.Errorf("%s", out)
		}
		typed(t, "") // the second start does not ask
		if again, out, err := firstStart(t); err != nil || out != "" || again.Key != set.Key || relay.take() != "" {
			t.Errorf("%v\n%s", err, out)
		}
	})

	t.Run("Google after v1", func(t *testing.T) { // a new address, so the user needs the secret again
		_, relay := useCloud(t)
		inTerminal(t, true)
		writeSettings(t, `{"address": "pc.example.com", "tunnel": "geminipc", "key": "old key"}`)
		typed(t, "1\n")
		set, out, err := firstStart(t)
		if err != nil || set.Address != relay.host || set.Key != "old key" || !set.SecretPending || !strings.Contains(out, "remove the geminipc app") {
			t.Errorf("%v %+v\n%s", err, set, out)
		}
	})

	t.Run("own domain", func(t *testing.T) {
		c, relay := useCloud(t)
		inTerminal(t, true)
		typed(t, "2\n\n2\nhttps://pc.example.com\nx.trycloudflare.com\n PC.example.com ") // back, two wrong ones, no line end
		set, out, err := firstStart(t)
		if err != nil || set.address() != "pc.example.com" || set.connectionMode() != own || set.Key == "" || !set.SecretPending || relay.take() != "" || c.steps() != "login create token route" {
			t.Fatalf("%v %+v", err, set)
		}
		c.noSecrets(out)
		if strings.Count(out, screenTitle) != 2 || !strings.Contains(out, `"https://pc.example.com" is not an address`) || !strings.Contains(out, "belongs to Cloudflare") || !strings.Contains(out, "your browser opens Cloudflare") ||
			strings.Contains(out, "remove the geminipc app") || strings.Contains(out, "Start geminipc, or restart") {
			t.Errorf("%s", out)
		}
	})

	t.Run("own domain fails", func(t *testing.T) {
		c, _ := useCloud(t)
		inTerminal(t, true)
		c.fail("route")
		typed(t, "2\npc.example.com\n")
		if _, _, err := firstStart(t); err == nil || !strings.Contains(err.Error(), "Nothing was saved") || settingsFile() != "" || len(c.list("tunnels")) != 0 {
			t.Errorf("%v %s", err, settingsFile())
		}
		typed(t, "")
		if _, out, _ := firstStart(t); !strings.Contains(out, screenTitle) {
			t.Errorf("the next start does not ask: %s", out)
		}
	})

	t.Run("Google fails", func(t *testing.T) {
		_, relay := useCloud(t)
		inTerminal(t, true)
		relay.fails = 403
		typed(t, "1\n")
		if _, _, err := firstStart(t); err == nil || strings.Contains(err.Error(), "keeps its address") || settingsFile() != "" {
			t.Errorf("%v %s", err, settingsFile())
		}
	})

	t.Run("the input ends", func(t *testing.T) {
		c, relay := useCloud(t)
		inTerminal(t, true)
		for _, text := range []string{"", "x", "2", "2\n", "2\nwrong", "2\n\n"} {
			typed(t, text)
			_, _, err := firstStart(t)
			if err == nil || !strings.Contains(err.Error(), "geminipc setup hosted") || !strings.Contains(err.Error(), "geminipc setup pc.example.com") || settingsFile() != "" {
				t.Errorf("%q: %v", text, err)
			}
		}
		if relay.take() != "" || c.steps() != "" || len(c.opened) != 0 {
			t.Errorf("opened %v", c.opened)
		}
	})

	t.Run("no terminal", func(t *testing.T) {
		_, relay := useCloud(t)
		typed(t, "2\npc.example.com\n") // not read
		set, out, err := firstStart(t)
		if err != nil || set.Address != relay.host || relay.take() != signInSteps || strings.Contains(out, screenTitle) || strings.Count(out, hint) != 1 || !strings.Contains(out, relay.url+"/auth/start?id=x") {
			t.Errorf("%v %+v\n%s", err, set, out)
		}
	})

	t.Run("the variable names the server", func(t *testing.T) {
		_, relay := useCloud(t)
		inTerminal(t, true)
		mine := newRecordingRelay(t, "mine")
		t.Setenv("GEMINIPC_API_URL", mine.url)
		typed(t, "1\n")
		if set, out, err := firstStart(t); err != nil || set.RelayURL != mine.url || relay.take() != "" || !strings.Contains(out, "A permanent address from "+mine.url+".\n     You") {
			t.Errorf("%v %+v\n%s", err, set, out)
		}
	})
}

// Who sees the screen, with settings as each version and command leaves them.
func TestWhoHasToChoose(t *testing.T) {
	const signIn = `"address": "pc-a.example.org", "email": "a@example.com", "machineId": "machine", "relayToken": "a-token", "tunnelToken": "a-tunnel", "key": "old key"`
	for name, x := range map[string]struct {
		text   string
		screen bool
		google bool // in a terminal, without the screen
	}{
		"no file":                {"", true, false},
		"empty":                  {`{}`, true, false},
		"only projects":          {`{"address": "", "key": "old key", "projects": {"x": "/x"}}`, true, false},
		"v1":                     {`{"address": "pc.example.com", "tunnel": "geminipc", "key": "old key"}`, true, false},
		"after leaving":          {`{"connection": "ask", "address": "", "machineId": "machine", "key": "old key"}`, true, false},
		"v2.0.0":                 {`{` + signIn + `, "computers": {"pc": {"url": "https://x.example.org/mcp", "token": "t"}}}`, false, false},
		"v2.2.0":                 {`{` + signIn + `, "mcpMode": "search", "denyPaths": ["/x"], "allowPaths": ["/y"]}`, false, false},
		"hosted":                 {`{"connection": "hosted", ` + signIn + `}`, false, false},
		"token without an ID":    {`{"address": "pc-a.example.org", "relayToken": "a-token", "key": "old key"}`, false, false},
		"token without address":  {`{"address": "", "relayToken": "a-token", "key": "old key"}`, false, true},
		"after logout":           {`{"address": "", "machineId": "machine", "key": "old key"}`, false, true},
		"hosted, after logout":   {`{"connection": "hosted", "address": "", "machineId": "machine", "key": "old key"}`, false, true},
		"own domain":             {`{"connection": "own", "own": {"address": "pc.example.com", "tunnelId": "x", "tunnelToken": "x"}, "address": "", "key": "old key"}`, false, false},
		"own domain and account": {`{"connection": "own", "own": {"address": "pc.example.com", "tunnelId": "x", "tunnelToken": "x"}, ` + signIn + `}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			relay := newRecordingRelay(t, "a")
			opened := useRelays(t, relay)
			inTerminal(t, true)
			if x.text != "" {
				writeSettings(t, x.text)
			}
			typed(t, "")
			_, out, err := firstStart(t)
			if strings.Contains(out, screenTitle) != x.screen || (err != nil) != x.screen || (len(*opened) == 1) != x.google || strings.Contains(out, hint) {
				t.Errorf("%v, opened %v\n%s", err, *opened, out)
			}
			if !x.google && settingsFile() != x.text {
				t.Errorf("the settings were changed: %s", settingsFile())
			}

			// without a terminal nobody sees it, and leaving another way does not lead to Google by itself
			if !x.screen {
				return
			}
			interactive, *opened = false, nil
			_, out, err = firstStart(t)
			if ask := name == "after leaving"; strings.Contains(out, screenTitle) || (err != nil) != ask || (len(*opened) == 0) != ask || strings.Contains(out, hint) == ask {
				t.Errorf("no terminal: %v, opened %v\n%s", err, *opened, out)
			}
		})
	}
}

func TestSetupCommand(t *testing.T) {
	c, relay := useCloud(t)
	run := func(text string, args ...string) (settings, string) {
		t.Helper()
		typed(t, text)
		var err error
		out := shown(t, func() { err = setupCmd(args) })
		if err != nil || !strings.HasSuffix(out, "Start geminipc, or restart it if it is open.\n") || strings.Contains(out, screenTitle) != (len(args) == 0) {
			t.Errorf("%q: %v\n%s", args, err, out)
		}
		c.noSecrets(out)
		return savedSettings(t), out
	}
	marked := func(out string) string { // the choice that is in use
		for line := range strings.Lines(out) {
			if name, address, ok := strings.Cut(line, "In use: "); ok {
				return strings.TrimSpace(name) + "=" + strings.TrimSpace(address)
			}
		}
		return ""
	}
	// without the screen
	if s, _ := run("", " Hosted"); s.address() != relay.host || relay.take() != signInSteps || c.steps() != "" {
		t.Errorf("%+v", s)
	}
	// from Google to an own domain, on the screen
	if s, out := run("2\npc.example.com\n"); s.address() != "pc.example.com" || s.RelayToken == "" || relay.take() != "" || c.steps() != "login create token route" || !strings.HasPrefix(marked(out), "1  Sign in with Google") || !strings.HasSuffix(marked(out), "="+relay.host) || !strings.Contains(out, "remove the geminipc app") {
		t.Errorf("%+v\n%s", s, out)
	}
	// and back
	if s, out := run("1\n"); s.address() != relay.host || s.Own == nil || relay.take() != signInSteps || marked(out) != "2  Your own domain=pc.example.com" {
		t.Errorf("%+v\n%s", s, out)
	}
	if _, out := run("2\npc.example.com\n"); !strings.Contains(out, "You set up pc.example.com before. To use it again, enter it.") || c.steps() != "" {
		t.Errorf("%s", out)
	}
	run("", "hosted")
	relay.take()
	if s, _ := run("", "pc.example.com"); s.address() != "pc.example.com" || relay.take() != "" || c.steps() != "" {
		t.Errorf("%+v", s)
	}

	before := settingsFile()
	for name, x := range map[string]struct {
		text, want string
		args       []string
	}{
		"no answer":    {"", "geminipc setup hosted", nil},
		"not a choice": {"", "geminipc setup hosted", []string{"temporary"}},
		"a web page":   {"", "geminipc setup hosted", []string{"https://pc.example.com"}},
		"Cloudflare's": {"", "belongs to Cloudflare", []string{"x.trycloudflare.com"}},
	} {
		typed(t, x.text)
		var err error
		shown(t, func() { err = setupCmd(x.args) })
		if err == nil || !strings.Contains(err.Error(), x.want) || settingsFile() != before {
			t.Errorf("%s: %v", name, err)
		}
	}
	relay.fails = 403
	if err := setupCmd([]string{"hosted"}); err == nil || !strings.Contains(err.Error(), "keeps its address pc.example.com") || settingsFile() != before {
		t.Error(err)
	}
	relay.fails = 0
	relay.take()

	// logout from the own domain: the next start asks, and nothing is in use
	if err := logout(); err != nil {
		t.Fatal(err)
	}
	inTerminal(t, true)
	c.opened = nil
	typed(t, "")
	if _, out, err := firstStart(t); err == nil || !strings.Contains(out, screenTitle) || marked(out) != "" || len(c.opened) != 0 {
		t.Errorf("%v\n%s", err, out)
	}
	typed(t, "1\n")
	if s, _, err := firstStart(t); err != nil || s.address() != relay.host || s.connectionMode() != hosted {
		t.Errorf("%v %+v", err, s)
	}
}

// Lines that a window of 80 columns breaks are hard to read.
func TestScreenWidth(t *testing.T) {
	useCloud(t)
	oldURL := relayURL
	relayURL = "https://api.dsashwin.dpdns.org"
	t.Cleanup(func() { relayURL = oldURL })
	for _, text := range []string{"", `{"connection": "own", "own": {"address": "pc.example.com", "tunnelId": "x", "tunnelToken": "x"}}`, `{"connection": "ask", "own": {"address": "pc.example.com", "tunnelId": "x", "tunnelToken": "x"}}`} {
		if text != "" {
			writeSettings(t, text)
		}
		typed(t, "2\n")
		for line := range strings.Lines(shown(t, func() { _ = setupCmd(nil) })) {
			if len(strings.TrimRight(line, "\n")) >= 80 {
				t.Errorf("%d: %q", len(line), line)
			}
		}
	}
}

// The certificate that cloudflared already has decides which domain works, so the user has to know before typing.
func TestChooseWithCertificate(t *testing.T) {
	c, _ := useCloud(t)
	cert := filepath.Join(c.home, ".cloudflared", "cert.pem")
	put(t, cert, fakeCert)
	inTerminal(t, true)
	typed(t, "2\npc.example.com\n")
	set, out, err := firstStart(t)
	first, _, _ := strings.Cut(out, "Address for this computer")
	if data, _ := os.ReadFile(cert); err != nil || set.address() != "pc.example.com" || !strings.Contains(first, "cloudflared is already signed in") || len(c.opened) != 0 || string(data) != fakeCert {
		t.Errorf("%v %+v\n%s", err, set, out)
	}
}

// An unknown or incomplete connection is an error as before, and geminipc setup repairs it.
func TestSetupRepairs(t *testing.T) {
	_, relay := useCloud(t)
	inTerminal(t, true)
	for _, text := range []string{`{"connection": "later", "key": "key"}`, `{"connection": "own", "address": "", "key": "key"}`} {
		writeSettings(t, text)
		typed(t, "")
		if _, out, err := firstStart(t); err == nil || strings.Contains(out, screenTitle) || errors.Is(err, errBack) {
			t.Errorf("%v\n%s", err, out)
		}
		typed(t, "1\n")
		var err error
		out := shown(t, func() { err = setupCmd(nil) })
		if err != nil || savedSettings(t).address() != relay.host || strings.Contains(out, "In use") {
			t.Errorf("%v\n%s", err, out)
		}
	}
	if !slices.Contains(relay.got, "/v1/auth/start") {
		t.Error("no sign-in")
	}
}

func TestFirstQuestionAnswers(t *testing.T) {
	for _, answer := range []string{"\n", "google\n", " Google \n", "sign in with Google\n", "1.\n", "maybe\n\n"} {
		c, relay := useCloud(t)
		inTerminal(t, true)
		typed(t, answer)
		if set, out, err := firstStart(t); err != nil || set.Address != relay.host || c.steps() != "" || !strings.Contains(out, "(default, easiest)") {
			t.Errorf("%q: %v\n%s", answer, err, out)
		}
	}
	for _, answer := range []string{"domain", "my own Domain", "2)"} {
		c, relay := useCloud(t)
		inTerminal(t, true)
		typed(t, answer+"\npc.example.com\n")
		if set, _, err := firstStart(t); err != nil || set.address() != "pc.example.com" || relay.take() != "" {
			t.Errorf("%q: %v %s", answer, err, c.steps())
		}
	}
	c, relay := useCloud(t)
	if out := shown(t, func() {
		if err := setupCmd([]string{"Google"}); err != nil {
			t.Error(err)
		}
	}); savedSettings(t).Address != relay.host {
		t.Errorf("%s", out)
	}
	typed(t, "pc.example.com\n")
	if out := shown(t, func() {
		if err := setupCmd([]string{"domain"}); err != nil {
			t.Error(err)
		}
	}); savedSettings(t).address() != "pc.example.com" {
		t.Errorf("%s %s", out, c.steps())
	}
}
