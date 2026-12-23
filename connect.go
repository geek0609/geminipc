package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// An address on the user's own domain, through a tunnel in their own Cloudflare account. It never uses the relay.
//
// Setting it up needs a certificate that can manage every tunnel of the account. geminipc gets its own one in a
// private folder and deletes it afterwards. A certificate that the user already has is only read by cloudflared.

type ownDomain struct {
	Address     string `json:"address"` // such as pc.example.com
	TunnelID    string `json:"tunnelId"`
	TunnelToken string `json:"tunnelToken"` // runs this tunnel and nothing else
}

func (o *ownDomain) complete() bool {
	return o != nil && o.TunnelID != "" && o.TunnelToken != "" && checkAddress(o.Address) == nil
}

var hostnameForm = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

func checkAddress(address string) error {
	if len(address) > 253 || !hostnameForm.MatchString(address) {
		return fmt.Errorf("%q is not an address on your own domain. Enter one such as pc.example.com, without https://. To sign in with Google instead, run geminipc login", visible(address))
	}
	if strings.HasSuffix("."+address, ".trycloudflare.com") {
		return errors.New("trycloudflare.com belongs to Cloudflare. Use an address on your own domain, such as pc.example.com")
	}
	return nil
}

// ownConnection never ends because of a change or a refusal: only the user stops it.
func ownConnection(set *settings) connection {
	own := *set.Own
	files := &configFolder{}
	addStopHook(files.remove)
	return connection{
		prepare: func(bool) (tunnelPlan, error) {
			config, err := files.write(own.Address)
			return tunnelPlan{own.Address, own.TunnelToken, config}, err
		},
		refresh: func() error {
			// the user may have repaired this address in another window. Any other change waits for a restart
			if current, err := readSettings(); err == nil && current.Own.complete() && current.Own.Address == own.Address {
				own = *current.Own
			}
			return nil
		},
		refused:  "Cloudflare refused the tunnel. If you deleted it, run geminipc setup " + own.Address,
		tryAgain: "run geminipc setup " + own.Address + " again",
	}
}

// configFolder holds cloudflared's rules. It is made again before each start,
// because systems delete old temporary files while geminipc may run for weeks.
type configFolder struct {
	mu   sync.Mutex
	path string
}

func (f *configFolder) write(address string) (string, error) {
	f.remove()
	f.mu.Lock()
	defer f.mu.Unlock()
	folder, err := os.MkdirTemp("", "geminipc-tunnel-")
	if err != nil {
		return "", err
	}
	f.path = folder
	file := filepath.Join(folder, "config.yml")
	return file, os.WriteFile(file, tunnelRules(address), 0o600)
}

func (f *configFolder) remove() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path != "" {
		_ = os.RemoveAll(f.path)
		f.path = ""
	}
}

// tunnelRules lets cloudflared pass only the public paths of one address. JSON is also YAML, and needs no escaping by hand.
func tunnelRules(address string) []byte {
	data, _ := json.Marshal(object{"ingress": []object{
		{"hostname": address, "path": publicPaths.String(), "service": "http://127.0.0.1:3006"},
		{"service": "http_status:404"},
	}})
	return data
}

var (
	reachClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: relayClient.CheckRedirect}
	reachFor    = time.Minute
	reachEvery  = 5 * time.Second
)

// checkReachable warns when the tunnel is up but the address does not lead to it.
func checkReachable(base string) {
	works := func() bool {
		resp, err := reachClient.Get(base + "/.well-known/oauth-protected-resource")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var got struct{ Resource string }
		return resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&got) == nil && got.Resource == base+"/mcp"
	}
	for until := time.Now().Add(reachFor); time.Now().Before(until); time.Sleep(reachEvery) {
		if works() {
			return
		}
	}
	logf("%s does not lead to this computer yet. A new address can take a few minutes. If it stays like this, check its DNS record in Cloudflare. "+
		"Cloudflare's free certificate covers names such as pc.example.com, but not pc.home.example.com", base)
}

const (
	setupFolderName = ".geminipc.json.setup-" // file tools already block everything that starts with .geminipc.json.
	setupFolderAge  = time.Hour               // longer than a setup can take
	loginLimit      = 15 * time.Minute        // cloudflared itself gives up after 10
)

var (
	stepLimit = time.Minute
	undoLimit = 30 * time.Second

	notifySignals = signal.Notify
)

// removeOldSetups deletes what a setup left behind when the computer was turned off, because it can hold a certificate.
func removeOldSetups() {
	folders, _ := filepath.Glob(homeFile(setupFolderName + "*"))
	for _, folder := range folders {
		if info, err := os.Lstat(folder); err == nil && time.Since(info.ModTime()) > setupFolderAge {
			_ = os.RemoveAll(folder)
		}
	}
}

// domainSetup is one run of "geminipc setup pc.example.com".
type domainSetup struct {
	ctx     context.Context
	program string // cloudflared
	folder  string // private, deleted at the end
	config  string // an empty one, so the user's own is not used
	cert    string
	ownCert bool // the certificate is the user's

	address  string
	token    string // hidden in errors
	name, id string // a tunnel that this run created
	record   string // a DNS record that this run may have added
	target   string // the tunnel it leads to
}

var errStopped = errors.New("setup was stopped")

func setupOwnDomain(address string) error {
	address = strings.ToLower(strings.TrimSpace(address))
	if err := checkAddress(address); err != nil {
		return err
	}
	s, err := readSettings()
	if err != nil {
		return err
	}
	removeOldSetups()
	if s.Own.complete() && s.Own.Address == address && s.connectionMode() != own {
		return useOwnDomain(*s.Own) // set up before. Running this again repairs it
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	quit := make(chan os.Signal, 1)
	notifySignals(quit, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	defer signal.Stop(quit)
	hurry := make(chan struct{})
	go func() {
		select {
		case sig := <-quit:
			if sig != os.Interrupt {
				close(hurry) // the window is closing, and Windows then waits about 5 seconds
			}
			cancel(errStopped)
		case <-ctx.Done():
		}
	}()

	c := &domainSetup{ctx: ctx, address: address}
	defer c.close()
	made, err := c.prepare(s.Own)
	if err == nil {
		err = context.Cause(ctx)
	}
	if err == nil {
		err = useOwnDomain(made)
	}
	if err != nil {
		limit := undoLimit
		select {
		case <-hurry:
			limit = 3 * time.Second
		default:
		}
		return c.undo(err, s, limit)
	}
	if old := s.Own; old.complete() {
		var unused []string
		if old.TunnelID != made.TunnelID {
			unused = append(unused, "the tunnel "+old.TunnelID)
		}
		if old.Address != made.Address {
			unused = append(unused, "the DNS record "+old.Address)
		}
		if unused != nil {
			fmt.Printf("\n  No longer needed. If it is still in Cloudflare, you can delete it there: %s\n", strings.Join(unused, " and "))
		}
	}
	if c.ownCert {
		fmt.Printf("\n  %s was there before and stays. It can manage all tunnels of your Cloudflare account,\n"+
			"  and commands from Gemini can read it. If you don't need it, delete it.\n", c.cert)
	}
	return nil
}

// prepare makes the tunnel and its address. It asks for the token first, so that
// nothing can fail between adding the DNS record, which cloudflared can't delete, and saving.
func (c *domainSetup) prepare(old *ownDomain) (made ownDomain, err error) {
	program, err := exec.LookPath("cloudflared")
	if err == nil {
		c.program, err = filepath.Abs(program)
	}
	if err != nil {
		return made, errors.New("cloudflared is not installed. To install it, run the install command from the README again")
	}
	if c.folder, err = os.MkdirTemp(homeFile(), setupFolderName); err != nil {
		return made, err
	}
	c.config = filepath.Join(c.folder, "config.yml")
	if err := os.WriteFile(c.config, []byte("{}\n"), 0o600); err != nil {
		return made, err
	}
	if err := c.signIn(); err != nil {
		return made, err
	}

	fmt.Printf("  Setting up %s...\n", c.address)
	made.Address = c.address
	if old.complete() {
		if made.TunnelToken, err = c.tunnelToken(old.TunnelID); err == nil {
			made.TunnelID = old.TunnelID
		} else if context.Cause(c.ctx) != nil {
			return made, err
		} // else it was deleted, or it is in another account
	}
	if made.TunnelID == "" {
		if err := c.createTunnel(); err != nil {
			return made, err
		}
		made.TunnelID = c.id
		if made.TunnelToken, err = c.tunnelToken(c.id); err != nil {
			return made, err
		}
	}
	return made, c.addRecord(made.TunnelID)
}

func (c *domainSetup) signIn() error {
	theirs := homeFile(".cloudflared", "cert.pem")
	info, err := os.Stat(theirs)
	if err == nil && info.Size() > 0 {
		c.cert, c.ownCert = theirs, true
		fmt.Printf("\n  cloudflared is already signed in on this computer. %s has to be on the domain you picked then.\n\n", c.address)
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// With another home folder, the certificate never gets into the user's ~/.cloudflared. A browser that
	// is started from there would miss the user's profile, so cloudflared must not find one: geminipc opens it.
	c.cert = filepath.Join(c.folder, ".cloudflared", "cert.pem")
	env := append(setupEnv(), "HOME="+c.folder, "USERPROFILE="+c.folder, "PATH="+c.folder)
	shown := false
	_, problem, err := c.run(c.ctx, loginLimit, env, func(line string) {
		if line = strings.TrimSpace(line); shown || !strings.HasPrefix(line, "https://") || strings.Contains(line, " ") {
			return
		}
		shown = true
		fmt.Printf("\n  %s   Cloudflare sign-in\n\n"+
			"  Sign in to Cloudflare in your browser and pick the domain of %s.\n\n"+
			"  If the browser didn't open, follow this link\n  %s\n\n"+
			"  Waiting for Cloudflare...\n", accent("geminipc"), c.address, visible(line))
		launchBrowser(line)
	}, "tunnel", "--config", c.config, "login")
	if err != nil {
		return c.explain("the Cloudflare sign-in did not work", problem, err)
	}
	if info, err := os.Stat(c.cert); err != nil || info.Size() == 0 {
		return c.explain("the Cloudflare sign-in did not give a certificate", problem, errors.New("no certificate"))
	}
	return nil
}

var createdTunnel = regexp.MustCompile(`Created tunnel \S+ with id ([0-9a-fA-F-]{36})`)

func (c *domainSetup) createTunnel() error {
	c.name = "geminipc-" + strings.ToLower(rand.Text()[:16]) // before it exists, so that undo can delete it by name
	out, problem, err := c.manage(c.ctx, stepLimit, "create", "--credentials-file", filepath.Join(c.folder, "t.json"), c.name)
	if err != nil {
		return c.explain("Cloudflare did not create a tunnel", problem, err)
	}
	found := createdTunnel.FindStringSubmatch(out)
	if found == nil {
		return errors.New("cloudflared gave an unexpected answer when it created a tunnel. Update cloudflared and try again")
	}
	c.id = strings.ToLower(found[1])
	return nil
}

// tunnelToken never puts cloudflared's normal output into an error, because that is the token.
func (c *domainSetup) tunnelToken(id string) (string, error) {
	out, problem, err := c.manage(c.ctx, stepLimit, "token", id)
	if err != nil {
		return "", c.explain("Cloudflare did not give the tunnel's token", problem, err)
	}
	token := strings.TrimSpace(out)
	var content struct {
		Tunnel string `json:"t"`
	}
	data, err := base64.StdEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(data, &content) != nil || !strings.EqualFold(content.Tunnel, id) {
		return "", errors.New("cloudflared gave an unexpected answer instead of the tunnel's token. Update cloudflared and try again")
	}
	c.token = token
	return token, nil
}

var routedName = regexp.MustCompile(`(\S+) (?:which will route|is already configured to route|updated to route) to (?:this|your) tunnel`)

// addRecord never overwrites a DNS record, so an address that is in use fails.
func (c *domainSetup) addRecord(id string) error {
	c.record, c.target = c.address, id
	_, problem, err := c.manage(c.ctx, stepLimit, "route", "dns", id, c.address)
	if err != nil {
		if strings.Contains(problem, "reason:") { // Cloudflare's own refusal. Otherwise the answer may just be missing
			c.record = ""
		}
		if strings.Contains(problem, "already exists") {
			return c.explain(c.address+" already has a DNS record. Choose another address, or delete the record in Cloudflare if you don't need it", problem, err)
		}
		return c.explain("Cloudflare did not add "+c.address, problem, err)
	}
	added := routedName.FindStringSubmatch(problem)
	if added == nil {
		return errors.New("cloudflared gave an unexpected answer when it added " + c.address + ". Update cloudflared and try again")
	}
	if name := strings.ToLower(strings.TrimSuffix(added[1], ".")); name != c.address {
		c.record = visible(name)
		advice := "Run this again and pick the domain of " + c.address
		if c.ownCert {
			advice = "To pick another one, move " + c.cert + " to another folder and run this again"
		}
		return fmt.Errorf("Cloudflare added %s, because the domain you picked at the sign-in is not the one of %s. %s", c.record, c.address, advice)
	}
	return nil
}

// undo deletes the tunnel of a failed setup while the certificate is still there, and says what is left.
func (c *domainSetup) undo(cause error, before settings, limit time.Duration) error {
	text := cause.Error()
	if c.name != "" {
		fmt.Println("  Removing the new tunnel...")
		which := c.id
		if which == "" {
			which = c.name // cloudflared was stopped before it could say the ID
		}
		// not c.ctx, which may have ended. --force is for this new tunnel only
		_, problem, err := c.manage(context.Background(), limit, "delete", "--force", "--credentials-file", filepath.Join(c.folder, "t.json"), which)
		if err != nil && !(c.id == "" && strings.Contains(problem, "there should only be 1 non-deleted Tunnel")) {
			text += "\nThe new tunnel " + strings.TrimSpace(c.name+" "+c.id) + " could not be deleted. If Cloudflare lists it, delete it there"
		}
	}
	inUse := before.Own.complete() && before.Own.Address == c.record && before.Own.TunnelID == c.target
	if c.record != "" && !inUse {
		text += "\nIf Cloudflare lists a DNS record " + c.record + " that points to " + c.target + ".cfargotunnel.com, delete it. Otherwise that address stays taken"
	}
	if before.address() != "" {
		return errors.New(text + "\nNothing was saved. This computer keeps its address " + before.address())
	}
	return errors.New(text + "\nNothing was saved")
}

func (c *domainSetup) close() {
	if c.folder == "" {
		return
	}
	var err error
	for range 10 { // Windows refuses while a virus scanner reads a file
		if err = os.RemoveAll(c.folder); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "Warning: could not delete %s (%v). It can hold a certificate for your Cloudflare account, so delete it yourself.\n", c.folder, err)
}

// setupEnv leaves out cloudflared's own variables. TUNNEL_FORCE_PROVISIONING_DNS, for example, would overwrite DNS records.
func setupEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(strings.ToUpper(v), "TUNNEL_") })
}

func (c *domainSetup) manage(ctx context.Context, limit time.Duration, args ...string) (out, problem string, err error) {
	return c.run(ctx, limit, setupEnv(), nil, append([]string{"tunnel", "--config", c.config, "--origincert", c.cert}, args...)...)
}

func (c *domainSetup) run(ctx context.Context, limit time.Duration, env []string, onLine func(string), args ...string) (out, problem string, err error) {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, errors.New("cloudflared took too long"))
	defer cancel()
	if ctx.Err() != nil {
		return "", "", context.Cause(ctx)
	}
	cmd := exec.Command(c.program, args...)
	cmd.Dir, cmd.Env = c.folder, env
	cmd.WaitDelay = 2 * time.Second
	var stdout bytes.Buffer
	stderr := lineWriter{onLine: onLine}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	proc, err := start(cmd)
	if err != nil {
		return "", "", fmt.Errorf("could not start cloudflared (%w)", err)
	}
	stop := context.AfterFunc(ctx, proc.kill)
	err = cmd.Wait()
	stop()
	proc.release()
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return stdout.String(), stderr.all.String(), err
}

// lineWriter keeps the text and passes on each full line.
type lineWriter struct {
	all    bytes.Buffer
	seen   int
	onLine func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.all.Write(p)
	for w.onLine != nil {
		line, _, ok := bytes.Cut(w.all.Bytes()[w.seen:], []byte("\n"))
		if !ok {
			break
		}
		w.seen += len(line) + 1
		w.onLine(string(line))
	}
	return len(p), nil
}

// explain adds what cloudflared said about the problem, without its log lines and never with the token.
func (c *domainSetup) explain(what, problem string, err error) error {
	if errors.Is(err, errStopped) {
		return err
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		what += ": " + err.Error()
	}
	var said []string
	for line := range strings.Lines(problem) {
		line = strings.TrimSpace(visible(line))
		if line != "" && !strings.Contains(line, " INF ") && !strings.Contains(line, " WRN ") && !strings.Contains(line, "https://dash.") {
			said = append(said, "  "+line)
		}
	}
	text := strings.Join(said[max(0, len(said)-3):], "\n")
	if c.token != "" {
		text = strings.ReplaceAll(text, c.token, "<redacted>")
	}
	if text != "" {
		what += "\n" + truncateRunes(text, 1000)
	}
	return errors.New(what)
}

// useOwnDomain reads the settings again, because a Cloudflare sign-in can take minutes.
func useOwnDomain(made ownDomain) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	before := s.address()
	s.Connection, s.Own = own, &made
	moved := s.movedFrom(before)
	if err := s.save(); err != nil {
		return err
	}
	fmt.Printf("\n  %s\n  Saved. Start geminipc, or restart it if it is open.\n", styled("1;32", "This computer's address is "+made.Address))
	if moved {
		fmt.Print(movedNote)
	}
	if s.RelayToken != "" {
		fmt.Println("\n  Your Google sign-in is kept. To go back to it, run geminipc login.")
	}
	return nil
}

const movedNote = "\n  In Gemini, remove the geminipc app and add it again with the new address. The next start shows the address and the client secret.\n" +
	"  If another computer uses this one, run geminipc share here and geminipc add there.\n"

// movedFrom makes sure there is a client secret, and has it shown once more if the user needs it for a new address.
func (s *settings) movedFrom(before string) bool {
	if s.Key == "" {
		s.replaceKey()
		return false
	}
	if before == s.address() {
		return false
	}
	s.SecretPending = true
	return true
}
