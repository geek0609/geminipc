// geminipc lets Gemini run commands and use files on this computer while its window is open.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const usage = `Usage:
  geminipc [flags]  let Gemini use this computer until you close the window
    --idle <dur>    disconnect after <dur> with no requests or running jobs (e.g. 2h)
    --for <dur>     disconnect unconditionally after <dur> (e.g. 4h)
    --dangerously-skip-permissions
                    never wait for a key in this window, even with askInWindow on
    --keep-awake    don't let this computer go to sleep from being idle (uses battery)
  geminipc login    sign in with Google (or switch accounts)
    --relay <url>   sign in through your own relay, such as https://api.example.com
  geminipc setup    choose how Gemini reaches this computer
                    To skip the question: geminipc setup google,
                    or geminipc setup pc.example.com for your own domain
  geminipc logout   sign out and remove this computer's subdomain and tunnel
  geminipc delete-account  delete your account and disconnect all its computers
  geminipc update   install the newest version
  geminipc reset    replace the client secret, which disconnects Gemini
  geminipc share    show the line that lets your main computer use this one
  geminipc add      let Gemini use another computer through this one
  geminipc remove   stop letting Gemini use another computer
  geminipc project  let Gemini open this folder as a project
  geminipc mcp      copy MCP servers from Antigravity or Gemini CLI
  geminipc version  show the installed version`

var version = "dev" // set when a release is built

// runFlags are the choices for one run. They are never saved, so nothing that changes the settings can set them.
type runFlags struct {
	idleFor, maxFor    time.Duration
	skipAsk, keepAwake bool
}

func parseRunFlags(args []string) (runFlags, error) {
	fs := flag.NewFlagSet("geminipc", flag.ContinueOnError)
	fs.SetOutput(ioDiscard{})
	idle := fs.Duration("idle", 0, "disconnect after idle duration")
	total := fs.Duration("for", 0, "disconnect after total duration")
	skip := fs.Bool("dangerously-skip-permissions", false, "never wait for a key")
	awake := fs.Bool("keep-awake", false, "don't go to sleep from being idle")
	if err := fs.Parse(args); err != nil {
		return runFlags{}, err
	}
	if fs.NArg() > 0 {
		return runFlags{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	var setIdle, setFor bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "idle":
			setIdle = true
		case "for":
			setFor = true
		}
	})
	if setIdle && *idle <= 0 {
		return runFlags{}, errors.New("--idle must be a positive duration")
	}
	if setFor && *total <= 0 {
		return runFlags{}, errors.New("--for must be a positive duration")
	}
	return runFlags{idleFor: *idle, maxFor: *total, skipAsk: *skip, keepAwake: *awake}, nil
}

// parseLogin returns the relay to sign in through, or "" when none was given.
func parseLogin(args []string) (relay string, err error) {
	fs := flag.NewFlagSet("geminipc login", flag.ContinueOnError)
	fs.SetOutput(ioDiscard{})
	fs.StringVar(&relay, "relay", "", "the relay to sign in through")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if fs.NFlag() == 0 {
		return "", nil
	}
	return checkRelay(relay)
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func shouldShutdownTimer(started, lastAct time.Time, maxIdle, maxFor time.Duration, activeJobs int) (bool, string) {
	if maxFor > 0 && elapsed(started) >= maxFor {
		return true, "Session time limit reached; disconnecting."
	}
	if maxIdle > 0 && activeJobs == 0 && elapsed(lastAct) >= maxIdle {
		return true, "Idle timeout reached; disconnecting."
	}
	return false, ""
}

func main() {
	var err error
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "-") && os.Args[1] != "-h" && os.Args[1] != "--help" {
		flags, ferr := parseRunFlags(os.Args[1:])
		if ferr != nil {
			fmt.Fprintln(os.Stderr, "Error:", ferr)
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		if err = runWith(flags); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", plain(err))
			os.Exit(1)
		}
		return
	}
	command := strings.Join(os.Args[1:], " ")
	if len(os.Args) == 3 && os.Args[1] == "setup" && !strings.HasPrefix(os.Args[2], "-") {
		command = "setup"
	}
	relay := ""
	if len(os.Args) > 2 && os.Args[1] == "login" {
		if relay, err = parseLogin(os.Args[2:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Println(usage)
				return
			}
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(2)
		}
		command = "login"
	}
	switch command {
	case "setup":
		err = setupCmd(os.Args[2:])
	case "":
		err = run()
	case "login":
		err = loginCmd(relay)
	case "logout":
		err = logout()
	case "delete-account":
		err = deleteAccount(os.Stdin)
	case "update":
		err = update()
	case "reset":
		err = reset()
	case "share":
		err = share()
	case "add":
		err = add()
	case "remove":
		err = remove()
	case "project":
		err = addProject(bufio.NewScanner(os.Stdin))
	case "mcp":
		err = importMCP()
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Println(usage)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", plain(err))
		os.Exit(1)
	}
}

func run() error {
	return runWith(runFlags{})
}

func runWith(flags runFlags) error {
	listener, err := net.Listen("tcp", "127.0.0.1:3006") // also makes sure only one copy runs
	if err != nil {
		if errors.Is(err, errPortInUse) {
			return errors.New("geminipc is already open in another window. Use that one, or close it and try again. If you can't find one, another program uses port 3006. Close it or restart the computer")
		}
		return fmt.Errorf("geminipc could not open port 3006 on this computer (%w)", err)
	}
	watcher := newConfigWatcher(homeFile(".geminipc.json"), defaultReloadInterval) // first, so it also sees changes made while connecting
	set, err := loadSettings()
	if err != nil {
		return err
	}
	removeOldVersion()
	removeOldSetups(setupFolderAge)
	go announceUpdate()
	go announceOldCloudflared()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-quit
		stopAll()
		os.Exit(0)
	}()
	defer restoreTerminal()
	defer stopAll()
	awakeText := ""
	var awakeEnded <-chan struct{}
	awakeStopped := make(chan struct{})
	if flags.keepAwake {
		held, err := keepAwake()
		awakeText, awakeEnded = awakeLines(held, err), held.ended
		if err == nil {
			addStopHook(func() { close(awakeStopped); held.stop() })
		}
	}
	mcpMgr := newMCPManager()
	ready := mcpMgr.startAsync(set.MCPServers)
	select {
	case <-ready:
	case <-time.After(mcpBootWait):
	}
	addStopHook(mcpMgr.stopAll)
	started := time.Now()
	reloadCtx, reloadCancel := context.WithCancel(context.Background())
	addStopHook(reloadCancel)

	var served sync.Once
	serve := func(base string) {
		served.Do(func() {
			srv := newServer(base, set.Key)
			srv.skipAsk = flags.skipAsk
			select {
			case <-awakeEnded: // connecting can take long, so it may have stopped meanwhile
				awakeText, awakeEnded = awakeLines(awake{}, errors.New("it stopped while geminipc was connecting")), nil
			default:
			}
			srv.awakeText = awakeText
			srv.mode = set.connectionMode()
			srv.cfgMu.Lock()
			srv.others = maps.Clone(set.Computers)
			srv.projects = maps.Clone(set.Projects)
			srv.mcpMode = strings.TrimSpace(set.MCPMode)
			srv.cfgMu.Unlock()
			srv.mcpMgr = mcpMgr
			srv.configureProtection(set)
			logScrubber.Store(srv.scrubber)
			activityFile.Store(&fileLog{path: homeFile(activityLogName), max: maxActivityLog, on: onByDefault(set.ActivityLog)})
			srv.cockpit.notify = func(title string) { _ = notifyDesktop(title) }
			addStopHook(srv.spillover.cleanup)
			addStopHook(srv.undo.cleanup)
			addStopHook(srv.secrets.clear)
			watcher.start(reloadCtx, srv)
			// a header timeout only: longer ones would cut the 80-second waits for output and big downloads.
			web := &http.Server{Handler: srv.handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(httpErrors{}, "", 0)}
			startWindow()
			go web.Serve(listener)
			showSecret := interactive && set.secretNeeded()
			if !interactive && set.SecretPending {
				writeStdout("Run geminipc in a terminal to see your client secret.\n")
			}
			account := set.Email
			if srv.mode != hosted {
				account = "" // a kept sign-in that is not in use
				go checkReachable(base)
			}
			writeStdout(srv.welcome(account, showSecret))
			if awakeEnded != nil {
				go func() {
					<-awakeEnded
					select {
					case <-awakeStopped:
					default:
						logf("--keep-awake stopped working. This computer can go to sleep again. To turn it back on, restart geminipc")
					}
				}()
			}
			if interactive {
				if err := srv.cockpit.startInteractive(newRawTerminal()); err != nil {
					logf("Hotkeys unavailable: %v", err)
				}
			}
			if flags.idleFor > 0 || flags.maxFor > 0 {
				go func() {
					tick := time.NewTicker(5 * time.Second)
					defer tick.Stop()
					for range tick.C {
						if done, msg := shouldShutdownTimer(started, *srv.lastActivity.Load(), flags.idleFor, flags.maxFor, activeJobCount()); done {
							logf("%s", msg)
							stopAll()
							os.Exit(0)
						}
					}
				}()
			}
		})
	}
	return tunnel(&set, serve)
}

func (s *server) welcome(email string, showSecret bool) string {
	folder, _ := os.Getwd()
	var panel strings.Builder
	field := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&panel, "  %-17s%s\n", name, visible(value))
		}
	}
	fmt.Fprintf(&panel, "\n  %s   %s\n\n", accent("geminipc"), styled("1;32", "Connected"))
	field("Account", email)
	field("Folder", folder)
	if !showSecret {
		field("Address", s.base)
		if !s.secretPending.Load() {
			field("Client secret", "Hidden. For a new one, run geminipc reset and connect Gemini again")
		}
	}
	if others := s.snapshotOthers(); len(others) > 0 {
		field("Other computers", strings.Join(s.names()[1:], ", "))
	}
	field("Projects", strings.Join(slices.Sorted(maps.Keys(s.snapshotProjects())), ", "))
	field("MCP servers", s.mcpLine())
	if s.currentPhone() != nil {
		off := "press m and type off"
		if !interactive {
			off = "delete \"phone\" from ~/.geminipc.json"
		}
		field("Phone", "Can answer questions. If you did not pair one, "+off)
	}
	if showSecret {
		panel.WriteString(connectionDetails(s.base, s.sign("client secret")) + "  geminipc shows this at every start until Gemini has signed in.\n")
	}
	if s.skipAsk {
		fmt.Fprintf(&panel, "\n  %s\n  Deletes outside the project and commands that change a disk run without asking you.\n", styled("1;31", "--dangerously-skip-permissions is on."))
	}
	if s.awakeText != "" {
		fmt.Fprintf(&panel, "\n  %s\n", s.awakeText)
	}
	if interactive {
		fmt.Fprintf(&panel, "\n  %s\n", hotkeyLegend)
	}
	fmt.Fprintf(&panel, "\n  Press %s to disconnect.\n\n  %s\n", styled("1", "Ctrl+C"), accent("Activity"))
	return panel.String()
}

// connectionDetails is what the user copies to Gemini. It has the client secret, so it may never go through logf.
func connectionDetails(base, secret string) string {
	return fmt.Sprintf("\n  %s\n  Gemini > Settings > Connected Apps > Custom apps\n\n"+
		"  %-17s%s\n  %-17s%s\n  %-17s%s\n\n"+
		"  The secret is a password to this computer, so don't share it.\n",
		accent("Connect Gemini"), "MCP server URL", visible(base)+"/mcp", "Client ID", clientID, "Client secret", secret)
}

type tunnelOutcome int

const (
	outcomeFailed tunnelOutcome = iota
	outcomeStopped
	outcomeRejected
	outcomeQuicTimeout
)

func isRejectedTunnelLine(line string) bool {
	low := strings.ToLower(line)
	if !strings.Contains(low, "register tunnel error from server side") {
		return false
	}
	for _, needle := range []string{"unauthorized", "failed to get tunnel", "tunnel not found", "record for tunnel not found", "invalid tunnel secret"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func isQuicStartupTimeout(line string) bool {
	return strings.Contains(line, "initial tunnel connection failed") &&
		(strings.Contains(line, "context deadline exceeded") || strings.Contains(line, "rpc: connection closed"))
}

const (
	reconnectMin = time.Second
	reconnectMax = time.Minute
)

var (
	startTunnel    = runCloudflared
	reconnectSleep = time.Sleep

	// cloudflared can keep running without ever connecting. It is then stopped and started again.
	connectWait = 2 * time.Minute
)

// connection is a way to give this computer an address. tunnel runs cloudflared the same way for each.
type connection struct {
	// prepare runs before each start of cloudflared. recover is set after Cloudflare refused the token.
	prepare func(recover bool) (tunnelPlan, error)
	// refresh runs before connecting again, to pick up what changed in another window.
	refresh func() error
	// repairs says that prepare can replace a token that Cloudflare refused.
	repairs bool

	refused  string // what to say when the token is refused for good
	tryAgain string // what to do when the tunnel does not start
}

// tunnelPlan is what cloudflared needs.
type tunnelPlan struct {
	hostname, token string
	config          string // file with the rules, or "" when the relay sets them
}

func hostedConnection(set *settings) connection {
	return connection{
		prepare: func(recover bool) (tunnelPlan, error) {
			hostname, token, err := fetchTunnel(set, recover)
			return tunnelPlan{hostname: hostname, token: token}, err
		},
		refresh:  set.refreshSignIn,
		repairs:  true,
		refused:  "the tunnel was refused by Cloudflare. Run geminipc login to sign in again",
		tryAgain: "run geminipc login to sign in again",
	}
}

// tunnel gets this computer's address and tunnel token and runs cloudflared.
// Problems before the first connection are returned. After it, the tunnel is started again
// whenever it stops, so a network problem does not end the commands Gemini is running.
func tunnel(set *settings, connected func(base string)) error {
	fmt.Println("  Connecting to Cloudflare...")
	conn := hostedConnection(set)
	if set.connectionMode() == own {
		conn = ownConnection(set)
	}
	plan, err := conn.prepare(false)
	if err != nil {
		return err
	}

	online, recovered, http2, told := false, false, false, false
	delay := reconnectMin
	for {
		var since time.Time
		outcome, output, err := startTunnel(plan, http2, func() {
			since, recovered, told = time.Now(), false, false
			if online {
				logf("Tunnel reconnected")
				return
			}
			online = true
			connected("https://" + plan.hostname)
		})
		if err != nil && !online {
			return err
		}
		recover := false
		switch {
		case err != nil:
			logf("%v", err)
		case outcome == outcomeRejected && conn.repairs && !recovered:
			recovered, recover = true, true
			logf("Tunnel credentials changed; re-provisioning...")
		case outcome == outcomeQuicTimeout && !http2:
			http2 = true
			logf("QUIC connection timed out; retrying over HTTP/2...")
		case online:
			if outcome == outcomeRejected && !conn.repairs && !told {
				told = true
				logf("%s", conn.refused)
			}
		case outcome == outcomeRejected:
			return errors.New(conn.refused + "\n" + output)
		case outcome == outcomeQuicTimeout:
			return errors.New("the tunnel did not start. Check your internet connection or firewall\n" + output)
		default:
			return errors.New("the tunnel did not start. Check the internet connection, or " + conn.tryAgain + "\n" + output)
		}

		if !since.IsZero() && elapsed(since) >= reconnectMax {
			delay = reconnectMin // it had been working, so this is a new problem
		}
		for {
			if online {
				logf("The tunnel is down. Commands keep running. Trying again in %s", delay)
				reconnectSleep(delay)
				delay = min(delay*2, reconnectMax)
				if err := conn.refresh(); err != nil {
					return err
				}
			}
			next, err := conn.prepare(recover)
			var refused relayError
			isRefusal := errors.As(err, &refused) && (refused.Status == 401 || refused.Status == 403)
			if online && !recover && isRefusal && !refused.fromRelay() && set.Address != "" && set.TunnelToken != "" {
				logf("%v. Trying the saved tunnel...", err)
				next, err = tunnelPlan{hostname: set.Address, token: set.TunnelToken}, nil
			}
			if err == nil {
				if online && next.hostname != plan.hostname {
					return errors.New("this computer's address changed. To connect with the new one, run: geminipc")
				}
				plan = next
				break
			}
			// after errSignInChanged the next try uses the new sign-in
			if !online || errors.Is(err, errSignedOut) || isRefusal && refused.fromRelay() {
				return err
			}
			logf("%v", err)
		}
	}
}

func runCloudflared(plan tunnelPlan, http2 bool, onConnected func()) (tunnelOutcome, string, error) {
	token := plan.token
	args := []string{"tunnel", "--no-autoupdate", "--loglevel", "info", "--output", "default"}
	if plan.config != "" {
		args = append(args, "--config", plan.config)
	}
	if http2 {
		args = append(args, "--protocol", "http2")
	}
	args = append(args, "run")

	cmd := exec.Command("cloudflared", args...)
	// Passing TUNNEL_TOKEN via env keeps the token out of process command lines.
	cmd.Env = append(os.Environ(), "TUNNEL_TOKEN="+token)
	if strings.TrimSpace(os.Getenv("TUNNEL_POST_QUANTUM")) == "" {
		cmd.Env = append(cmd.Env, "TUNNEL_POST_QUANTUM=true")
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return outcomeFailed, "", err
	}
	proc, err := start(cmd)
	if errors.Is(err, exec.ErrNotFound) {
		return outcomeFailed, "", errors.New("cloudflared is not installed. To install it, run the install command from the README again")
	}
	if err != nil {
		return outcomeFailed, "", fmt.Errorf("could not start cloudflared (%w). To install it, run the install command from the README again", err)
	}

	deadline := time.AfterFunc(connectWait, proc.kill)
	defer deadline.Stop()
	var output strings.Builder
	ready, rejectedCount, quicTimedOut := false, 0, false
	for lines := bufio.NewReader(stderr); ; {
		line, rerr := lines.ReadString('\n')
		if line != "" {
			safe := strings.ReplaceAll(line, token, "<redacted>")
			if !ready {
				if output.Len() < 64<<10 {
					output.WriteString(safe)
				}
				if isRejectedTunnelLine(safe) {
					rejectedCount++
					if rejectedCount >= 3 {
						proc.kill()
						break
					}
				}
				if isQuicStartupTimeout(safe) {
					quicTimedOut = true
				}
				// Stop is false when the time was already up and the process is being killed
				if strings.Contains(safe, "Registered tunnel connection") && deadline.Stop() {
					ready = true
					onConnected()
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	_ = cmd.Wait()
	proc.release()

	switch {
	case ready:
		return outcomeStopped, output.String(), nil
	case rejectedCount >= 3:
		return outcomeRejected, output.String(), nil
	case quicTimedOut:
		return outcomeQuicTimeout, output.String(), nil
	default:
		return outcomeFailed, output.String(), nil
	}
}

// httpErrors logs problems of the web server, which would otherwise write to the window directly.
type httpErrors struct{}

func (httpErrors) Write(p []byte) (int, error) {
	logf("%s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// logf shows what Gemini does. Hidden characters are removed and extra lines are indented,
// so a command cannot disguise itself as something else. Secrets are hidden here, so no caller can forget to.
func logf(format string, a ...any) {
	a = slices.Clone(a)
	for i := range a {
		if err, ok := a[i].(error); ok {
			a[i] = plain(err)
		}
	}
	text := fmt.Sprintf(format, a...)
	logBoth(text, text)
}

// logBoth is logf for something that is too long for the window, but should be in the file.
func logBoth(window, file string) {
	now := time.Now()
	scrubber := logScrubber.Load()
	// again after hidden characters are gone, because they can split a secret
	clean := func(text string) string { return scrubber.redact(visible(scrubber.redact(text))) }
	if l := activityFile.Load(); l != nil {
		l.write(now, clean(file))
	}
	text := clean(window)
	line := accent(now.Format("15:04:05")) + "  " + strings.ReplaceAll(text, "\n", "\n          ") + "\n"
	if c := activeCockpit.Load(); c != nil {
		c.logLine(line)
		return
	}
	writeLog(line)
}

// inOneLine is for names inside text that Gemini reads. A folder's name can have line breaks in it.
func inOneLine(name string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(visible(name))
}

// visible removes hidden characters, such as zero-width spaces, and keeps new lines and tabs.
func visible(text string) string {
	return strings.Map(func(r rune) rune {
		// variation selectors and other default-ignorable characters count as graphic but can carry hidden text
		if r == '\n' || r == '\t' || unicode.IsGraphic(r) && !unicode.In(r, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return r
		}
		return -1
	}, text)
}
