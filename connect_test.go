package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	fakeCert   = "certificate for example.com"
	fakeSecret = "the secret of tunnel "
)

// fakeCloud is the test binary, run as cloudflared. It copies the arguments, output and errors of
// cloudflared 2026.12.2 (login.go, subcommands.go and subcommand_context.go there). The folder is the Cloudflare account:
// tunnels/<id> has the name, records/<address> the tunnel ID, calls each command line, and fail what goes wrong.
func fakeCloud(folder string, args []string) int {
	say := func(text string, a ...any) { fmt.Fprintf(os.Stderr, text+"\n", a...) }
	read := func(name ...string) string {
		data, _ := os.ReadFile(filepath.Join(append([]string{folder}, name...)...))
		return string(data)
	}
	write := func(text string, name ...string) {
		if err := os.WriteFile(filepath.Join(append([]string{folder}, name...)...), []byte(text), 0o600); err != nil {
			say("fake: %v", err)
			os.Exit(9)
		}
	}
	calls, err := os.OpenFile(filepath.Join(folder, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 9
	}
	fmt.Fprintln(calls, strings.Join(args, " "))
	calls.Close()
	fails := func(what string) bool { return slices.Contains(strings.Fields(read("fail")), what) }
	hang := func(step string) {
		if fails(step + "-hang") {
			write("", "hanging")
			time.Sleep(time.Minute)
		}
	}

	flags := map[string]string{}
	var words []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config", "--origincert", "--credentials-file", "--loglevel", "--output", "--protocol":
			i++
			flags[args[i-1]] = args[i]
		case "--force", "--no-autoupdate":
			flags[args[i]] = "true"
		default:
			if strings.HasPrefix(args[i], "-") {
				say("Incorrect Usage: flag provided but not defined: %s", args[i])
				return 1
			}
			words = append(words, args[i])
		}
	}
	if len(words) < 2 || words[0] != "tunnel" {
		return 9
	}
	words = words[1:]
	if _, err := os.Stat(flags["--config"]); err != nil && (words[0] != "run" || flags["--config"] != "") { // hosted runs have none
		say("open %s: no such file", flags["--config"])
		return 1
	}

	if words[0] == "run" {
		say("INF Starting tunnel tunnelID=x")
		token, _ := base64.StdEncoding.DecodeString(os.Getenv("TUNNEL_TOKEN"))
		var t struct{ T string }
		json.Unmarshal(token, &t)
		if read("tunnels", t.T) == "" {
			for range 5 {
				say("ERR Register tunnel error from server side error=\"Unauthorized: Tunnel not found\" connIndex=0")
			}
			time.Sleep(time.Minute)
		}
		rules, _ := os.ReadFile(flags["--config"])
		write(string(rules), "rules")
		say("INF Registered tunnel connection connIndex=0")
		os.Remove(filepath.Join(folder, "drop"))
		for {
			time.Sleep(50 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(folder, "drop")); err == nil {
				say("ERR connection lost")
				return 1
			}
		}
	}

	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "TUNNEL_") {
			say("fake: got %s", name)
			return 9
		}
	}
	if words[0] == "login" {
		home := os.Getenv("HOME")
		if runtime.GOOS == "windows" && home != os.Getenv("USERPROFILE") {
			return 9
		}
		cert := filepath.Join(home, ".cloudflared", "cert.pem")
		os.Mkdir(filepath.Dir(cert), 0o700)
		if info, err := os.Stat(cert); err == nil && info.Size() > 0 {
			say("ERR You have an existing certificate at %s which login would overwrite.", cert)
			return 0
		}
		const link = "https://dash.cloudflare.com/argotunnel?aud=&callback=https%3A%2F%2Flogin.cloudflareaccess.org%2Fkey"
		for _, browser := range []string{"cmd", "open", "xdg-open"} {
			if path, err := exec.LookPath(browser); err == nil {
				say("fake: found the browser %s", path)
				return 9
			}
		}
		say("Please open the following URL and log in with your Cloudflare account:\n\n%s\n\nLeave cloudflared running to download the cert automatically.", link)
		hang("login")
		if fails("login") {
			say("2026-12-23T10:00:00Z ERR Failed to write the certificate.\n\nYour browser will download the certificate instead. You will have to manually\ncopy it to the following path:\n\n%s\n error=\"Failed to fetch resource\"\nFailed to fetch resource", cert)
			return 1
		}
		if fails("login-empty") {
			return 0
		}
		if err := os.WriteFile(cert, []byte(fakeCert), 0o600); err != nil {
			return 1
		}
		say("2026-12-23T10:00:00Z INF You have successfully logged in.")
		return 0
	}

	if data, _ := os.ReadFile(flags["--origincert"]); string(data) != fakeCert {
		say("2026-12-23T10:00:00Z ERR Cannot find a valid certificate at the path %s", flags["--origincert"])
		return 1
	}
	find := func(ref string) string {
		if len(ref) == 36 {
			return ref
		}
		ids, _ := os.ReadDir(filepath.Join(folder, "tunnels"))
		for _, id := range ids {
			if read("tunnels", id.Name()) == ref {
				return id.Name()
			}
		}
		return ""
	}
	switch step := words[0]; step {
	case "create":
		if fails("create") {
			say("failed to create tunnel: Create Tunnel API call failed: Failed to create tunnel: code: 1000, reason: too many tunnels")
			return 1
		}
		if fails("create-offline") {
			say("failed to create tunnel: Create Tunnel API call failed: REST request failed: context deadline exceeded")
			return 1
		}
		ids, _ := os.ReadDir(filepath.Join(folder, "tunnels"))
		id := fmt.Sprintf("%08d-0000-4000-8000-000000000000", len(ids)+len(read("deleted"))+1)
		write(words[1], "tunnels", id)
		hang("create")
		if err := os.WriteFile(flags["--credentials-file"], []byte(fakeSecret+id), 0o400); err != nil {
			return 1
		}
		if fails("create-odd") {
			fmt.Println("Done")
			return 0
		}
		fmt.Printf("Tunnel credentials written to %s. Keep this file secret. To revoke these credentials, delete the tunnel.\n\nCreated tunnel %s with id %s\n", flags["--credentials-file"], words[1], id)
	case "token":
		id := find(words[1])
		if fails("token-offline") {
			say("REST request failed: dial tcp: no such host")
			return 1
		}
		if fails("token") || read("tunnels", id) == "" {
			say("2026-12-23T10:00:00Z ERR Could not get the Token for the given Tunnel %s error=\"not found\"\nnot found", id)
			return 1
		}
		if fails("token-odd") {
			fmt.Println(fakeSecret)
			return 0
		}
		hang("token")
		fmt.Println(fakeToken(id))
	case "route":
		if len(words) != 4 || words[1] != "dns" {
			return 9
		}
		id, address := find(words[2]), words[3]
		hang("route")
		if fails("route") {
			say("2026-12-23T10:00:00Z WRN Your version is outdated\nREST request failed: dial tcp: no such host")
			return 1
		}
		if fails("route-token") { // cloudflared does not do this
			say("bad token %s", fakeToken(id))
			return 1
		}
		if !strings.HasSuffix(address, ".example.com") {
			address += ".example.com" // the domain that was picked at the sign-in
		}
		switch read("records", address) {
		case "":
			write(id, "records", address)
			say("2026-12-23T10:00:00Z INF Added CNAME %s which will route to this tunnel tunnelID=%s", address, id)
		case id:
			say("2026-12-23T10:00:00Z INF %s is already configured to route to your tunnel tunnelID=%s", address, id)
		default:
			say("Failed to add route: code: 1003, reason: An A, AAAA, or CNAME record with that host already exists.")
			return 1
		}
	case "delete":
		id := find(words[1])
		if fails("delete") {
			say("REST request failed: dial tcp: no such host")
			return 1
		}
		if id == "" {
			say("there should only be 1 non-deleted Tunnel named %s", words[1])
			return 1
		}
		write(read("deleted")+"x", "deleted")
		os.Remove(filepath.Join(folder, "tunnels", id))
		os.Remove(flags["--credentials-file"])
	default:
		return 9
	}
	return 0
}

func fakeToken(id string) string {
	data, _ := json.Marshal(object{"a": "account", "s": []byte(fakeSecret + id), "t": id})
	return base64.StdEncoding.EncodeToString(data)
}

func installFakeCloudflared(t *testing.T) {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	folder, name := t.TempDir(), "cloudflared"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, name), data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// cloud is a test's Cloudflare account and home folder.
type cloud struct {
	t      *testing.T
	folder string
	home   string
	opened []string
}

func newCloud(t *testing.T) *cloud {
	t.Helper()
	c := &cloud{t: t, home: tempHome(t), folder: t.TempDir()}
	installFakeCloudflared(t)
	t.Setenv("GEMINIPC_FAKE_CLOUD", c.folder)
	t.Setenv("GEMINIPC_API_URL", "http://127.0.0.1:1") // any use of the relay fails
	for _, name := range []string{"tunnels", "records"} {
		if err := os.Mkdir(filepath.Join(c.folder, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldBrowser, oldStep, oldNotify := launchBrowser, stepLimit, notifySignals
	t.Cleanup(func() { launchBrowser, stepLimit, notifySignals = oldBrowser, oldStep, oldNotify })
	launchBrowser = func(address string) { c.opened = append(c.opened, address) }
	return c
}

func (c *cloud) file(name string) string {
	data, _ := os.ReadFile(filepath.Join(c.folder, name))
	return string(data)
}

func (c *cloud) list(name string) (all []string) {
	files, _ := os.ReadDir(filepath.Join(c.folder, name))
	for _, f := range files {
		all = append(all, f.Name()+"="+c.file(filepath.Join(name, f.Name())))
	}
	return all
}

func (c *cloud) fail(what string) { put(c.t, filepath.Join(c.folder, "fail"), what) }

// steps returns the commands since the last time, without the folders.
func (c *cloud) steps() string {
	var steps []string
	for line := range strings.Lines(c.file("calls")) {
		words := strings.Fields(line)
		for i, w := range words {
			if slices.Contains([]string{"login", "create", "token", "route", "delete", "run"}, w) {
				steps = append(steps, words[i])
				break
			}
		}
	}
	os.Remove(filepath.Join(c.folder, "calls"))
	return strings.Join(steps, " ")
}

// setup runs the command and returns its output.
func (c *cloud) setup(address string) (string, error) {
	c.t.Helper()
	var err error
	out := shown(c.t, func() { err = setupOwnDomain(address) })
	// whatever happens, the private folder is gone, and nobody gets to see a token or the certificate
	if left, _ := filepath.Glob(filepath.Join(c.home, setupFolderName+"*")); len(left) != 0 {
		c.t.Errorf("left %v behind", left)
	}
	c.noSecrets(out + fmt.Sprint(err) + c.file("calls"))
	return out, err
}

func (c *cloud) noSecrets(text string) {
	c.t.Helper()
	for i := range 9 {
		id := fmt.Sprintf("%08d-0000-4000-8000-000000000000", i)
		if strings.Contains(text, fakeToken(id)) || strings.Contains(text, fakeCert) || strings.Contains(text, fakeSecret) {
			c.t.Errorf("a secret is in %s", text)
		}
	}
}

func shown(t *testing.T, run func()) string {
	t.Helper()
	screen, err := os.Create(filepath.Join(t.TempDir(), "screen"))
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	outMu.Lock()
	os.Stdout = screen
	outMu.Unlock()
	defer func() {
		outMu.Lock()
		os.Stdout = stdout
		outMu.Unlock()
		screen.Close()
	}()
	run()
	text, _ := os.ReadFile(screen.Name())
	return string(text)
}

const (
	firstID  = "00000001-0000-4000-8000-000000000000"
	secondID = "00000002-0000-4000-8000-000000000000"
)

func hostedSettings() settings {
	return settings{Address: "pc-a.example.org", Email: "a@example.com", MachineID: "machine", RelayToken: "a-token", TunnelToken: "a-tunnel", Key: "old key"}
}

func savedSettings(t *testing.T) settings {
	t.Helper()
	s, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOwnDomainSetup(t *testing.T) {
	c := newCloud(t)
	// these would make cloudflared overwrite DNS records, or use another certificate
	t.Setenv("TUNNEL_FORCE_PROVISIONING_DNS", "true")
	t.Setenv("TUNNEL_ORIGIN_CERT", "/elsewhere")
	if err := hostedSettings().save(); err != nil {
		t.Fatal(err)
	}
	open := launchBrowser
	launchBrowser = func(address string) { // the user changes other settings while the browser is open
		open(address)
		s, _ := readSettings()
		s.Key, s.Projects = "reset key", map[string]string{"x": "/x"}
		if err := s.save(); err != nil {
			t.Error(err)
		}
	}
	out, err := c.setup(" PC.example.com ")
	if err != nil {
		t.Fatal(err)
	}
	s := savedSettings(t)
	want := hostedSettings()
	want.Connection, want.Own = own, &ownDomain{"pc.example.com", firstID, fakeToken(firstID)}
	want.Key, want.Projects, want.SecretPending = "reset key", map[string]string{"x": "/x"}, true
	got, _ := json.Marshal(s)
	if wanted, _ := json.Marshal(want); string(got) != string(wanted) {
		t.Errorf("saved %s\nwant  %s", got, wanted)
	}
	calls := c.file("calls")
	if strings.Contains(calls, "overwrite") || strings.Contains(calls, "route dns -") || strings.Count(calls, "--origincert "+c.home) != 3 || strings.Contains(calls, "elsewhere") {
		t.Errorf("calls:\n%s", calls)
	}
	if steps := c.steps(); steps != "login create token route" {
		t.Errorf("steps: %s", steps)
	}
	if _, err := os.Stat(filepath.Join(c.home, ".cloudflared")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("~/.cloudflared was used: %v", err)
	}
	if len(c.opened) != 1 || !strings.HasPrefix(c.opened[0], "https://dash.cloudflare.com/") || !strings.Contains(out, c.opened[0]) {
		t.Errorf("opened %v", c.opened)
	}
	for _, text := range []string{"address is pc.example.com", "remove the geminipc app", "geminipc login"} {
		if !strings.Contains(out, text) {
			t.Errorf("%q is missing in\n%s", text, out)
		}
	}

	// the first setup of all: there is nothing to replace in Gemini
	os.Remove(homeFile(".geminipc.json"))
	launchBrowser = open
	out, err = c.setup("new.example.com")
	if s := savedSettings(t); err != nil || s.Key == "" || !s.SecretPending || strings.Contains(out, "remove the geminipc app") || strings.Contains(out, "Google") {
		t.Errorf("%v %+v\n%s", err, s, out)
	}
}

func TestOwnDomainSetupFails(t *testing.T) {
	c := newCloud(t)
	put(t, filepath.Join(c.folder, "records", "used.example.com"), "of someone else")
	for _, x := range []struct {
		fail, address string
		says          string // in the error
		steps         string
		record        string // left at Cloudflare and named in the error
	}{
		{"login", "pc.example.com", "did not work\n  Failed to fetch resource\nIf your browser downloaded a file named cert.pem, delete it", "login", ""},
		{"login-empty", "pc.example.com", "did not give a certificate", "login", ""},
		{"create", "pc.example.com", "too many tunnels", "login create", ""},
		{"create-offline", "pc.example.com", "If Cloudflare lists a tunnel geminipc-", "login create delete", ""},
		{"create-odd", "pc.example.com", "unexpected answer", "login create delete", ""},
		{"token", "pc.example.com", "not found", "login create token delete", ""},
		{"token-odd", "pc.example.com", "unexpected answer", "login create token delete", ""},
		{"route", "pc.example.com", "no such host", "login create token route delete", "pc.example.com"},
		{"route-token", "pc.example.com", "<redacted>", "login create token route delete", "pc.example.com"},
		{"", "used.example.com", "already has a DNS record", "login create token route delete", ""},
		{"", "pc.other.org", "is not the one of pc.other.org", "login create token route delete", "pc.other.org.example.com"},
		{"token delete", "pc.example.com", "could not be deleted. If Cloudflare lists it", "login create token delete", ""},
	} {
		for _, before := range []settings{{}, hostedSettings(), {Key: "key", Connection: own, Own: &ownDomain{"old.example.com", "gone", "old token"}}} {
			t.Run(x.fail+" "+x.address+" "+before.connectionID(), func(t *testing.T) {
				c.t = t
				c.fail(x.fail)
				os.Remove(homeFile(".geminipc.json"))
				if before.Key != "" {
					if err := before.save(); err != nil {
						t.Fatal(err)
					}
				}
				old, _ := os.ReadFile(homeFile(".geminipc.json"))
				_, err := c.setup(x.address)
				if err == nil || !strings.Contains(err.Error(), x.says) || !strings.Contains(err.Error(), "Nothing was saved") {
					t.Errorf("err: %v", err)
				}
				if now, _ := os.ReadFile(homeFile(".geminipc.json")); string(now) != string(old) {
					t.Errorf("the settings changed: %s", now)
				}
				if a := before.address(); a != "" && !strings.Contains(err.Error(), "keeps its address "+a) {
					t.Errorf("err: %v", err)
				}
				if x.record == "" && strings.Contains(err.Error(), "lists a DNS record") || x.record != "" && !strings.Contains(err.Error(), "DNS record "+x.record+" that points to 0") {
					t.Errorf("record: %v", err)
				}
				steps := c.steps()
				if before.Own != nil { // it first asks for the token of the old tunnel
					steps = strings.Replace(steps, "login token create", "login create", 1)
				}
				if steps != x.steps {
					t.Errorf("steps %q, want %q", steps, x.steps)
				}
				tunnels := c.list("tunnels")
				if left := strings.Contains(x.fail, "delete"); left != (len(tunnels) == 1) || !left && len(tunnels) != 0 {
					t.Errorf("tunnels: %v", tunnels)
				}
				for _, f := range tunnels {
					id, name, _ := strings.Cut(f, "=")
					if !strings.Contains(err.Error(), name+" "+id) {
						t.Errorf("the tunnel that is left is not named: %v", err)
					}
					os.Remove(filepath.Join(c.folder, "tunnels", id))
				}
				os.Remove(filepath.Join(c.folder, "records", "pc.other.org.example.com"))
				if c.file("records/used.example.com") != "of someone else" {
					t.Error("another record was overwritten")
				}
			})
		}
	}

	t.Run("no cloudflared", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		c.t = t
		if _, err := c.setup("pc.example.com"); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Error(err)
		}
	})
	t.Run("the settings can't be saved", func(t *testing.T) {
		c.t = t
		c.fail("")
		c.steps()
		os.Remove(homeFile(".geminipc.json"))
		launchBrowser = func(string) { writeSettings(t, "{") }
		_, err := c.setup("late.example.com")
		if err == nil || !strings.Contains(err.Error(), "DNS record late.example.com that points to 0") || len(c.list("tunnels")) != 0 || c.steps() != "login create token route delete" {
			t.Errorf("%v, tunnels %v", err, c.list("tunnels"))
		}
	})
}

func TestOwnDomainSetupIsStopped(t *testing.T) {
	for _, step := range []string{"login", "create", "token", "route"} {
		for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			t.Run(step+" "+sig.String(), func(t *testing.T) {
				c := newCloud(t)
				if err := hostedSettings().save(); err != nil {
					t.Fatal(err)
				}
				old, _ := os.ReadFile(homeFile(".geminipc.json"))
				c.fail(step + "-hang")
				notifySignals = func(quit chan<- os.Signal, _ ...os.Signal) {
					go func() {
						for range 400 {
							if _, err := os.Stat(filepath.Join(c.folder, "hanging")); err == nil {
								break
							}
							time.Sleep(50 * time.Millisecond)
						}
						quit <- sig
					}()
				}
				began := time.Now()
				_, err := c.setup("pc.example.com")
				if err == nil || !strings.HasPrefix(err.Error(), errStopped.Error()) || time.Since(began) > 40*time.Second {
					t.Errorf("after %s: %v", time.Since(began), err)
				}
				if now, _ := os.ReadFile(homeFile(".geminipc.json")); string(now) != string(old) || len(c.list("tunnels")) != 0 {
					t.Errorf("tunnels %v, settings %s", c.list("tunnels"), now)
				}
				if mentioned := strings.Contains(err.Error(), "lists a DNS record"); mentioned != (step == "route") {
					t.Errorf("err: %v", err)
				}
			})
		}
	}
	t.Run("a step takes too long", func(t *testing.T) {
		c := newCloud(t)
		c.fail("create-hang")
		stepLimit = 3 * time.Second
		if _, err := c.setup("pc.example.com"); err == nil || !strings.Contains(err.Error(), "took too long") || len(c.list("tunnels")) != 0 {
			t.Errorf("%v, tunnels %v", err, c.list("tunnels"))
		}
	})
}

func TestOwnDomainKeepsTheUsersCertificate(t *testing.T) {
	c := newCloud(t)
	cert := filepath.Join(c.home, ".cloudflared", "cert.pem")
	files := map[string]string{cert: fakeCert}
	for _, name := range []string{"config.yml", firstID + ".json", "t.json"} {
		files[filepath.Join(c.home, ".cloudflared", name)] = "the user's " + name
	}
	for path, text := range files {
		put(t, path, text)
	}
	before, _ := os.Stat(cert)
	unchanged := func() {
		t.Helper()
		for path, text := range files {
			if data, _ := os.ReadFile(path); string(data) != text {
				t.Errorf("%s changed", path)
			}
		}
		now, _ := os.Stat(cert)
		if all, _ := os.ReadDir(filepath.Dir(cert)); len(all) != len(files) || !now.ModTime().Equal(before.ModTime()) {
			t.Errorf("~/.cloudflared: %v", all)
		}
	}
	c.fail("route")
	if _, err := c.setup("pc.example.com"); err == nil || c.steps() != "create token route delete" {
		t.Error(err)
	}
	unchanged()
	c.fail("create") // for example because the certificate was cancelled
	if _, err := c.setup("pc.example.com"); err == nil || !strings.Contains(err.Error(), "move that file") || strings.Contains(err.Error(), "could not be deleted") || c.steps() != "create" {
		t.Error(err)
	}
	unchanged()
	c.fail("")
	if _, err := c.setup("pc.other.org"); err == nil || !strings.Contains(err.Error(), "move "+cert) {
		t.Error(err)
	}
	c.steps()
	out, err := c.setup("pc.example.com")
	if err != nil || c.steps() != "create token route" || len(c.opened) != 0 || !strings.Contains(out, cert+" was there before and stays") || !strings.Contains(out, "already signed in") {
		t.Errorf("%v\n%s", err, out)
	}
	unchanged()

	// an empty one is as good as none, and stays too
	files[cert] = ""
	put(t, cert, "")
	before, _ = os.Stat(cert)
	if _, err := c.setup("pc.example.com"); err != nil || c.steps() != "login token route" {
		t.Error(err)
	}
	unchanged()
}

func TestOwnDomainSetupAgain(t *testing.T) {
	c := newCloud(t)
	run := func(address, steps string) (settings, string) {
		t.Helper()
		out, err := c.setup(address)
		if got := c.steps(); err != nil || got != steps {
			t.Errorf("%v, steps %q, want %q", err, got, steps)
		}
		return savedSettings(t), out
	}
	s, _ := run("pc.example.com", "login create token route")
	s.SecretPending = false
	if err := s.save(); err != nil {
		t.Fatal(err)
	}

	// the same address again: the same tunnel, and no secret
	if s, out := run("pc.example.com", "login token route"); s.Own.TunnelID != firstID || s.SecretPending || strings.Contains(out, "No longer needed") || strings.Contains(out, "remove the geminipc app") {
		t.Errorf("%+v\n%s", s.Own, out)
	}
	// it fails: the tunnel and record in use are not touched or named
	c.fail("route")
	if _, err := c.setup("pc.example.com"); err == nil || strings.Contains(err.Error(), "delete it") || c.steps() != "login token route" || len(c.list("tunnels")) != 1 {
		t.Errorf("%v, tunnels %v", err, c.list("tunnels"))
	}
	// Cloudflare can't be reached: that doesn't mean that the tunnel is gone
	c.fail("token-offline")
	if _, err := c.setup("pc.example.com"); err == nil || !strings.Contains(err.Error(), "no such host") || c.steps() != "login token" {
		t.Error(err)
	}
	c.fail("")

	// another address
	if s, out := run("x.example.com", "login token route"); s.Own.TunnelID != firstID || s.Own.Address != "x.example.com" || !s.SecretPending || !strings.Contains(out, "you can delete it there: the DNS record pc.example.com\n") {
		t.Errorf("%+v\n%s", s.Own, out)
	}
	// the user deleted the tunnel and its records
	os.Remove(filepath.Join(c.folder, "tunnels", firstID))
	os.Remove(filepath.Join(c.folder, "records", "x.example.com"))
	put(t, filepath.Join(c.folder, "deleted"), "x")
	if s, out := run("x.example.com", "login token create token route"); s.Own.TunnelID != secondID || s.Own.TunnelToken != fakeToken(secondID) || !strings.Contains(out, "there: the tunnel "+firstID+"\n") {
		t.Errorf("%+v\n%s", s.Own, out)
	}

	// a setup in another window finished meanwhile
	launchBrowser = func(string) {
		s := savedSettings(t)
		s.Own = &ownDomain{"y.example.com", "other", "token"}
		if err := s.save(); err != nil {
			t.Error(err)
		}
	}
	if _, out := run("x.example.com", "login token route"); !strings.Contains(out, "there: the tunnel other and the DNS record y.example.com\n") {
		t.Errorf("%s", out)
	}
}

// hosted to own domain and back, and what each command does in between
func TestSwitchConnection(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	c := newCloud(t)
	opened := useRelays(t, relay)
	c.home, _ = os.UserHomeDir()
	launchBrowser = func(string) {}
	if err := loginCmd(""); err != nil {
		t.Fatal(err)
	}
	s := savedSettings(t)
	connected(t, &s)
	relay.take()
	shares := func(address string) {
		t.Helper()
		var err error
		if out := shown(t, func() { err = share() }); err != nil || !strings.Contains(out, "https://"+address+"/mcp ") {
			t.Errorf("share: %v\n%s", err, out)
		}
	}
	shares(relay.host)
	if _, err := c.setup("pc.example.com"); err != nil {
		t.Fatal(err)
	}
	shares("pc.example.com")
	c.steps()
	key := savedSettings(t).Key
	s, err := loadSettings()
	if err != nil || s.address() != "pc.example.com" || s.Address != relay.host || !s.SecretPending || relay.take() != "" || len(*opened) != 0 {
		t.Fatalf("%v %+v", err, s)
	}
	connected(t, &s)

	// back to hosted, keeping the own domain
	out := shown(t, func() { err = loginCmd("") })
	if s := savedSettings(t); err != nil || s.address() != relay.host || s.Own == nil || !s.SecretPending || s.Key != key || !strings.Contains(out, "remove the geminipc app") {
		t.Errorf("%v %+v\n%s", err, s, out)
	}
	shares(relay.host)
	s = savedSettings(t)
	connected(t, &s)
	out = shown(t, func() { err = loginCmd("") }) // hosted stays hosted, as before
	if s := savedSettings(t); err != nil || s.SecretPending || strings.Contains(out, "remove the geminipc app") {
		t.Errorf("%v %+v\n%s", err, s, out)
	}

	// another Google account has another address, so Gemini has to be connected again
	before := relay.host
	relay.host = "pc-other.example.org"
	out = shown(t, func() { err = loginCmd("") })
	if s := savedSettings(t); err != nil || s.Address != relay.host || !s.SecretPending || !strings.Contains(out, "remove the geminipc app") {
		t.Errorf("%v %+v\n%s", err, s, out)
	}
	// also when the relay itself gives out another address
	relay.host = before
	s = savedSettings(t)
	connected(t, &s)
	if _, _, err := fetchTunnel(&s, false); err != nil || !s.SecretPending || !savedSettings(t).SecretPending || !s.secretNeeded() {
		t.Errorf("%v %+v", err, s)
	}

	// and to the own domain again, without another Cloudflare sign-in
	relay.take()
	if _, err := c.setup("pc.example.com"); err != nil || c.steps() != "" || relay.take() != "" {
		t.Error(err)
	}
	if s := savedSettings(t); s.address() != "pc.example.com" || !s.SecretPending || s.RelayToken == "" {
		t.Errorf("%+v", s)
	}

	// deleting the account leaves the own domain running
	var fail error
	out = shown(t, func() { fail = deleteAccount(strings.NewReader("delete\n")) })
	if s := savedSettings(t); fail != nil || s.RelayToken != "" || s.address() != "pc.example.com" || !strings.Contains(out, "stays connected through pc.example.com") || relay.take() != "/v1/account/delete Bearer a-token" {
		t.Errorf("%v %+v\n%s", fail, s, out)
	}
	if err := deleteAccount(strings.NewReader("delete\n")); err == nil || !strings.Contains(err.Error(), "there is no account to delete") || relay.take() != "" {
		t.Error(err)
	}
}

func TestLogoutFromOwnDomain(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	opened := useRelays(t, relay)
	mine := ownDomain{"pc.example.com", firstID, fakeToken(firstID)}
	for name, x := range map[string]struct {
		connection, relayToken string
		mode, sent             string
	}{
		"only own":         {own, "", unset, ""},
		"own and hosted":   {own, relay.token, unset, "/v1/tunnels/unlink Bearer a-token"},
		"hosted, kept own": {"", relay.token, hosted, "/v1/tunnels/unlink Bearer a-token"},
	} {
		t.Run(name, func(t *testing.T) {
			s := settings{Connection: x.connection, Own: &mine, Key: "key", MachineID: "machine", Projects: map[string]string{"x": "/x"}}
			if x.relayToken != "" {
				s.Address, s.RelayToken = relay.host, x.relayToken
			}
			if err := s.save(); err != nil {
				t.Fatal(err)
			}
			var err error
			out := shown(t, func() { err = logout() })
			if got := relay.take(); err != nil || got != x.sent {
				t.Errorf("%v, the relay got %q", err, got)
			}
			s = savedSettings(t)
			if s.Own != nil || s.RelayToken != "" || s.Address != "" || s.connectionMode() != x.mode || s.Key != "key" || s.MachineID != "machine" || s.Projects["x"] == "" {
				t.Errorf("%+v", s)
			}
			if !strings.Contains(out, "DNS record  pc.example.com\n  Tunnel      "+firstID+"\n") || strings.Contains(out, mine.TunnelToken) || strings.Contains(out, "Google") != (x.connection == own && x.relayToken != "") {
				t.Errorf("%s", out)
			}
			if x.mode == hosted {
				return
			}
			// the next start asks, and does not go to Google by itself
			_, err = loadSettings()
			if err == nil || !strings.Contains(err.Error(), "geminipc setup google") || !strings.Contains(err.Error(), "geminipc setup pc.example.com") || len(*opened) != 0 || relay.take() != "" {
				t.Errorf("%v, opened %v", err, *opened)
			}
			if out := shown(t, func() { err = logout() }); err != nil || !strings.Contains(out, "not signed in") {
				t.Errorf("%v %s", err, out)
			}
		})
	}

	// a setup in another window, while the relay answers, stays
	var during func()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { during(); reply(w, 200, object{}) }))
	defer ts.Close()
	relayURL = ts.URL
	for _, before := range []*ownDomain{nil, {"old.example.com", secondID, "old token"}} {
		s := hostedSettings()
		s.Own = before
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		during = func() {
			s := savedSettings(t)
			s.Connection, s.Own = own, &mine
			if err := s.save(); err != nil {
				t.Error(err)
			}
		}
		if err := logout(); err != nil {
			t.Fatal(err)
		}
		if s := savedSettings(t); s.Own == nil || *s.Own != mine || s.Connection != own || s.RelayToken != "" {
			t.Errorf("%+v", s)
		}
	}
}

func TestIncompleteOwnDomain(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	opened := useRelays(t, relay)
	for _, o := range []*ownDomain{nil, {}, {Address: "pc.example.com", TunnelID: "x"}, {TunnelID: "x", TunnelToken: "x"}, {"pc.example.com\nx: y", "x", "x"}, {"x.trycloudflare.com", "x", "x"}} {
		s := hostedSettings()
		s.Connection, s.Own = own, o
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		if _, err := loadSettings(); err == nil || !strings.Contains(err.Error(), "geminipc setup pc.example.com") || len(*opened) != 0 || relay.take() != "" {
			t.Errorf("%+v: %v", o, err)
		}
	}
}

func TestCheckAddress(t *testing.T) {
	for _, good := range []string{"pc.example.com", "example.com", "a.b.c.example.co.uk", "pc-1.xn--bcher-kva.example", "1.example.com"} {
		if err := checkAddress(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"", "pc", "hosted", "temporary", "localhost", "https://pc.example.com", "pc.example.com/", "pc.example.com:443", "pc.example.com.", ".example.com", "-pc.example.com", "--overwrite-dns",
		"*.example.com", "pc_1.example.com", "pc..example.com", "PC.example.com", "192.168.1.1", "bücher.example", "a b.example.com", "pc.example.com\n", "x.trycloudflare.com", "trycloudflare.com", strings.Repeat("a", 64) + ".example.com", strings.Repeat("a.", 130) + "com"} {
		if err := checkAddress(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestOldSetupFoldersAreDeleted(t *testing.T) {
	home := tempHome(t)
	old, fresh := filepath.Join(home, setupFolderName+"1"), filepath.Join(home, setupFolderName+"2")
	for _, folder := range []string{old, fresh} {
		put(t, filepath.Join(folder, ".cloudflared", "cert.pem"), fakeCert)
		if !newPathPolicy(nil, []string{"~"}).isDenied(filepath.Join(folder, ".cloudflared", "cert.pem")) {
			t.Error("file tools can read the certificate during a setup")
		}
	}
	put(t, filepath.Join(home, ".cloudflared", "cert.pem"), fakeCert)
	long := time.Now().Add(-2 * setupFolderAge)
	for _, path := range []string{old, filepath.Join(home, ".cloudflared")} {
		if err := os.Chtimes(path, long, long); err != nil {
			t.Fatal(err)
		}
	}
	// the user's own files, also behind links
	theirs := filepath.Join(home, setupFolderName+"notes")
	put(t, filepath.Join(theirs, "x"), "x")
	outside := t.TempDir()
	put(t, filepath.Join(outside, "x"), "x")
	link := filepath.Join(home, setupFolderName+"3")
	for _, path := range []string{link, filepath.Join(old, "link")} {
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", path, outside).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		} else if err := os.Symlink(outside, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{old, theirs, outside} {
		if err := os.Chtimes(path, long, long); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path string, want bool) {
		t.Helper()
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: %v", path, err)
		}
	}
	age := 3 * time.Second
	removeOldSetups(age)
	check(old, false)
	check(fresh, true)
	time.Sleep(2 * age) // a newer one goes later, while geminipc runs
	check(fresh, false)
	for _, path := range []string{filepath.Join(home, ".cloudflared", "cert.pem"), filepath.Join(theirs, "x"), filepath.Join(link, "x"), filepath.Join(outside, "x")} {
		check(path, true)
	}
}

// Characters that mean something in a search pattern must not lead to another folder.
func TestOldSetupFolderInOddHome(t *testing.T) {
	base := tempHome(t)
	home, neighbour := filepath.Join(base, "a[b]"), filepath.Join(base, "ab")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	long := time.Now().Add(-2 * setupFolderAge)
	for _, folder := range []string{home, neighbour} {
		put(t, filepath.Join(folder, setupFolderName+"1", "x"), "x")
		if err := os.Chtimes(filepath.Join(folder, setupFolderName+"1"), long, long); err != nil {
			t.Fatal(err)
		}
	}
	removeOldSetups(setupFolderAge)
	if _, err := os.Stat(filepath.Join(home, setupFolderName+"1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("not deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(neighbour, setupFolderName+"1")); err != nil {
		t.Error("another home folder was changed")
	}
}

func TestOwnDomainTunnel(t *testing.T) {
	relay := newRecordingRelay(t, "a")
	useRelays(t, relay)
	oldStart, oldSleep := startTunnel, reconnectSleep
	defer func() { startTunnel, reconnectSleep = oldStart, oldSleep }()
	defer runStopHooks()
	log := logged(t)

	type stopped struct{} // the loop only ends when the test ends it
	play := func(t *testing.T, runs []tunnelRun) (plans []tunnelPlan, bases []string, ended bool, err error) {
		s := hostedSettings() // a sign-in is kept, but must not be used
		s.Connection, s.Own = own, &ownDomain{"pc.example.com", firstID, "first token"}
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		startTunnel = func(plan tunnelPlan, http2 bool, up func()) (tunnelOutcome, string, error) {
			if len(plans) == len(runs) {
				panic(stopped{})
			}
			run := runs[len(plans)]
			plans = append(plans, plan)
			if data, err := os.ReadFile(plan.config); err != nil || string(data) != string(tunnelRules("pc.example.com")) {
				t.Errorf("rules: %s %v", data, err)
			}
			if run.connects {
				up()
			}
			if run.during != nil {
				run.during()
			}
			return run.outcome, "output", run.err
		}
		reconnectSleep = func(time.Duration) {}
		defer func() {
			if p := recover(); p != nil {
				if _, ok := p.(stopped); !ok {
					panic(p)
				}
			}
			if got := relay.take(); got != "" {
				t.Errorf("the relay got %s", got)
			}
		}()
		err = tunnel(&s, func(base string) { bases = append(bases, base) })
		return plans, bases, true, err
	}
	change := func(edit func(*settings)) func() {
		return func() {
			s, _ := readSettings()
			edit(&s)
			if err := s.save(); err != nil {
				t.Error(err)
			}
		}
	}
	up := tunnelRun{connects: true, outcome: outcomeStopped}
	tokens := func(plans []tunnelPlan) string {
		var all []string
		for _, p := range plans {
			all = append(all, p.token)
			if p.hostname != "pc.example.com" {
				t.Errorf("hostname %s", p.hostname)
			}
		}
		return strings.Join(all, ", ")
	}

	t.Run("keeps running", func(t *testing.T) {
		for name, edit := range map[string]func(*settings){
			"nothing changes": func(*settings) {},
			"logout":          func(s *settings) { s.copySignIn(settings{}); s.Own, s.Connection = nil, unset },
			"login":           func(s *settings) { s.Connection = hosted },
			"another address": func(s *settings) { s.Own = &ownDomain{"x.example.com", secondID, "second token"} },
			"damaged":         func(s *settings) { s.Own.TunnelToken = "" },
		} {
			runs := []tunnelRun{up, up, up}
			runs[0].during = change(edit)
			if plans, bases, ended, err := play(t, runs); ended || tokens(plans) != "first token, first token, first token" || len(bases) != 1 || bases[0] != "https://pc.example.com" {
				t.Errorf("%s: ended %v with %v, %v, %v", name, ended, err, plans, bases)
			}
		}
	})
	t.Run("uses a repaired tunnel", func(t *testing.T) {
		runs := []tunnelRun{up, {outcome: outcomeRejected}, {outcome: outcomeRejected}, {outcome: outcomeFailed}, {err: errors.New("no cloudflared")}, {outcome: outcomeQuicTimeout}, up, up}
		runs[2].during = change(func(s *settings) { s.Own.TunnelID, s.Own.TunnelToken = secondID, "second token" })
		before := strings.Count(log(), "Cloudflare refused the tunnel. If you deleted it, run geminipc setup pc.example.com")
		plans, bases, ended, _ := play(t, runs)
		if want := strings.Repeat("first token, ", 3) + strings.Repeat("second token, ", 4) + "second token"; ended || tokens(plans) != want || len(bases) != 1 {
			t.Errorf("ended %v, %v", ended, tokens(plans))
		}
		if said := strings.Count(log(), "Cloudflare refused the tunnel. If you deleted it, run geminipc setup pc.example.com") - before; said != 1 {
			t.Errorf("said %d times", said)
		}
	})
	t.Run("fails before connecting", func(t *testing.T) {
		for want, run := range map[string]tunnelRun{
			"Cloudflare refused the tunnel. If you deleted it, run geminipc setup pc.example.com": {outcome: outcomeRejected},
			"or run geminipc setup pc.example.com again":                                          {outcome: outcomeFailed},
			"no cloudflared": {err: errors.New("no cloudflared")},
		} {
			if plans, _, ended, err := play(t, []tunnelRun{run}); !ended || len(plans) != 1 || err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "login") {
				t.Errorf("%v, want %s", err, want)
			}
		}
	})
	plans, _, _, _ := play(t, []tunnelRun{up, up})
	if _, err := os.Stat(filepath.Dir(plans[0].config)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the rules of the last run are still there")
	}
	runStopHooks()
	if _, err := os.Stat(filepath.Dir(plans[1].config)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the rules are still there after stopping")
	}
}

// The rules let through what geminipc itself lets through, for this address only.
func TestTunnelRules(t *testing.T) {
	var got struct {
		Ingress []struct{ Hostname, Path, Service string }
	}
	if err := json.Unmarshal(tunnelRules("pc.example.com"), &got); err != nil || len(got.Ingress) != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	first, last := got.Ingress[0], got.Ingress[1]
	if first.Hostname != "pc.example.com" || first.Path != `^/(\.well-known/|oauth/|mcp/?$|link/)` || first.Service != "http://127.0.0.1:3006" ||
		last.Hostname != "" || last.Path != "" || last.Service != "http_status:404" {
		t.Errorf("%+v", got)
	}
}

func TestOwnDomainHidesItsToken(t *testing.T) {
	tempHome(t)
	s := newServer("https://pc.example.com", "test key")
	mine := &ownDomain{"pc.example.com", firstID, fakeToken(firstID)}
	for _, mode := range []string{own, hosted} {
		s.configureProtection(settings{Key: "test key", Connection: mode, Own: mine})
		if got := s.scrubber.redact("x " + mine.TunnelToken); got != "x "+redactPlaceholder {
			t.Errorf("%s: %s", mode, got)
		}
	}
	s.applyReloadedSettings(settings{Key: "test key", Connection: unset}) // after logout the tunnel still runs
	if got := s.scrubber.redact(mine.TunnelToken); got != redactPlaceholder {
		t.Errorf("after logout: %s", got)
	}
}

func TestPhoneFromAnotherConnection(t *testing.T) {
	tempHome(t)
	s, _, _ := withPhone(t) // without a host, as before v2.2.2
	s.base, s.mode = "https://pc.example.com", own
	if s.currentPhone() != nil || strings.Contains(s.welcome("", false), "Can answer questions") {
		t.Error("a phone of the hosted address counts for an own domain")
	}
	if err := (settings{Key: "test key", Phone: s.phone}).save(); err != nil {
		t.Fatal(err)
	}
	press := func(input string) string {
		return shown(t, func() { s.setupPhone(bufio.NewReader(strings.NewReader(input))) })
	}
	if out := press("\n"); savedSettings(t).Phone == nil || !strings.Contains(out, "is paired with the address from your Google sign-in, so it can't answer here") {
		t.Errorf("%s", out)
	}
	if out := press("new\nc\n"); savedSettings(t).Phone == nil || !strings.Contains(out, "Answer questions from your phone") {
		t.Errorf("%s", out)
	}
	s.phone.Host = "pc-a.example.org"
	if out := press("off\n"); savedSettings(t).Phone != nil || s.pairedAnywhere() != nil || !strings.Contains(out, "is paired with pc-a.example.org") || !strings.Contains(out, "The phone was removed") {
		t.Errorf("%s", out)
	}
}

func TestCheckReachable(t *testing.T) {
	tempHome(t)
	oldFor, oldEvery := reachFor, reachEvery
	defer func() { reachFor, reachEvery = oldFor, oldEvery }()
	reachFor, reachEvery = 400*time.Millisecond, 20*time.Millisecond
	log := logged(t)
	s := newServer("", "test key")
	broken := 3
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken--; broken >= 0 {
			w.WriteHeader(530)
			return
		}
		s.handler().ServeHTTP(w, r)
	}))
	defer ts.Close()
	s.base = ts.URL
	if checkReachable(ts.URL); log() != "" {
		t.Errorf("warned: %s", log())
	}
	s.base = "https://other.example.com" // another program answers there
	if checkReachable(ts.URL); strings.Count(log(), "does not lead to this computer yet") != 1 {
		t.Errorf("did not warn once: %s", log())
	}
}
