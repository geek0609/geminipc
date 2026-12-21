// geminipc lets Gemini run commands and use files on this computer while its window is open.
package main

import (
	"bufio"
	"errors"
	"fmt"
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
  geminipc          let Gemini use this computer until you close the window
  geminipc login    sign in with Google (or switch accounts)
  geminipc logout   sign out and remove this computer's subdomain and tunnel
  geminipc update   install the newest version
  geminipc reset    replace the client secret, which disconnects Gemini
  geminipc share    show the line that lets your main computer use this one
  geminipc add      let Gemini use another computer through this one
  geminipc remove   stop letting Gemini use another computer
  geminipc project  let Gemini open this folder as a project
  geminipc mcp      copy MCP servers from Antigravity or Gemini CLI
  geminipc version  show the installed version`

var version = "dev" // set when a release is built

func main() {
	var err error
	switch strings.Join(os.Args[1:], " ") {
	case "":
		err = run()
	case "login", "setup":
		err = loginCmd()
	case "logout":
		err = logout()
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
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run() error {
	listener, err := net.Listen("tcp", "127.0.0.1:3006") // also makes sure only one copy runs
	if err != nil {
		return fmt.Errorf("geminipc seems to be running in another window (%w)", err)
	}
	set, err := loadSettings()
	if err != nil {
		return err
	}
	removeOldVersion()
	go announceUpdate()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-quit
		stopAll()
		os.Exit(0)
	}()
	defer stopAll()
	mcpTools := startMCP(set.MCPServers)

	var served sync.Once
	serve := func(base string) {
		served.Do(func() {
			srv := newServer(base, set.Key)
			srv.others = set.Computers
			srv.projects = set.Projects
			srv.mcpTools = mcpTools
			// a header timeout only: longer ones would cut the 80-second waits for output and big downloads.
			web := &http.Server{Handler: srv.handler(), ReadHeaderTimeout: 10 * time.Second}
			go web.Serve(listener)
			srv.welcome(set.Email)
		})
	}
	return tunnel(&set, serve)
}

func (s *server) welcome(email string) {
	folder, _ := os.Getwd()
	fmt.Printf("\ngeminipc is on. Close this window or press Ctrl+C to stop.\nFolder: %s\n", folder)
	if email != "" {
		fmt.Printf("Account: %s\n", email)
	}
	if len(s.others) > 0 {
		fmt.Printf("Other computers: %s\n", strings.Join(s.names()[1:], ", "))
	}
	if len(s.projects) > 0 {
		fmt.Println("Projects:", strings.Join(slices.Sorted(maps.Keys(s.projects)), ", "))
	}
	fmt.Print(s.mcpLine())
	fmt.Println()
	fmt.Printf("To connect Gemini the first time, enter these in its \"Connect to an MCP server\" form:\n"+
		"  MCP server URL:  %s/mcp\n  Client ID:       %s\n  Client secret:   %s\n\n", s.base, clientID, s.sign("client secret"))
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

// tunnel fetches this machine's remotely-managed tunnel token and runs cloudflared until it stops.
func tunnel(set *settings, connected func(base string)) error {
	fmt.Println("Connecting...")
	hostname, token, err := fetchTunnel(set, false)
	if err != nil {
		return err
	}

	recovered, http2 := false, false
	for {
		outcome, output, err := runCloudflared(token, http2, func() {
			connected("https://" + hostname)
		})
		if err != nil {
			return err
		}
		switch outcome {
		case outcomeRejected:
			if !recovered {
				recovered = true
				fmt.Println("Tunnel credentials changed; re-provisioning...")
				hostname, token, err = fetchTunnel(set, true)
				if err != nil {
					return err
				}
				continue
			}
			return errors.New("the tunnel was refused by Cloudflare. Run geminipc login to sign in again\n" + output)
		case outcomeQuicTimeout:
			if !http2 {
				http2 = true
				fmt.Println("QUIC connection timed out; retrying over HTTP/2...")
				continue
			}
			return errors.New("the tunnel did not start. Check your internet connection or firewall\n" + output)
		case outcomeStopped:
			return errors.New("the tunnel stopped. To connect again, run: geminipc")
		default:
			return errors.New("the tunnel did not start. Check the internet connection, or run geminipc login to sign in again\n" + output)
		}
	}
}

func runCloudflared(token string, http2 bool, onConnected func()) (tunnelOutcome, string, error) {
	args := []string{"tunnel", "--no-autoupdate", "--loglevel", "info", "--output", "default"}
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
	release, err := start(cmd)
	if err != nil {
		return outcomeFailed, "", fmt.Errorf("could not start cloudflared (%w). To install it, run the install command from the README again", err)
	}

	var output strings.Builder
	ready, rejectedCount, quicTimedOut := false, 0, false
	for lines := bufio.NewReader(stderr); ; {
		line, rerr := lines.ReadString('\n')
		if line != "" {
			safe := strings.ReplaceAll(line, token, "<redacted>")
			if !ready {
				output.WriteString(safe)
				if isRejectedTunnelLine(safe) {
					rejectedCount++
					if rejectedCount >= 3 {
						_ = cmd.Process.Kill()
						break
					}
				}
				if isQuicStartupTimeout(safe) {
					quicTimedOut = true
				}
				if strings.Contains(safe, "Registered tunnel connection") {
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
	release()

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

// logf shows what Gemini does. Hidden characters are removed and extra lines are indented,
// so a command cannot disguise itself as something else.
func logf(format string, a ...any) {
	text := visible(fmt.Sprintf(format, a...))
	fmt.Println(time.Now().Format("15:04:05") + "  " + strings.ReplaceAll(text, "\n", "\n          "))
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
