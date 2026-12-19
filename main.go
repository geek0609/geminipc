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
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const usage = `Usage:
  geminipc          let Gemini use this computer until you close the window
  geminipc update   install the newest version
  geminipc setup    choose again how Gemini reaches this computer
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
	case "update":
		err = update()
	case "setup":
		err = setup()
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

	serve := func(base string) {
		srv := newServer(base, set.Key)
		srv.localOnly = set.Address == localOnly
		srv.others = set.Computers
		srv.projects = set.Projects
		srv.mcpTools = mcpTools
		// a header timeout only: longer ones would cut the 80-second waits for output and big downloads.
		web := &http.Server{Handler: srv.handler(), ReadHeaderTimeout: 10 * time.Second}
		go web.Serve(listener)
		srv.welcome(set.Address)
	}
	if set.Address == localOnly {
		serve("http://" + listener.Addr().String())
		select {}
	}
	return tunnel(set, listener.Addr().String(), serve)
}

func (s *server) welcome(address string) {
	folder, _ := os.Getwd()
	fmt.Printf("\ngeminipc is on. Close this window or press Ctrl+C to stop.\nFolder: %s\n", folder)
	if len(s.others) > 0 {
		fmt.Printf("Other computers: %s\n", strings.Join(s.names()[1:], ", "))
	}
	if len(s.projects) > 0 {
		fmt.Println("Projects:", strings.Join(slices.Sorted(maps.Keys(s.projects)), ", "))
	}
	fmt.Print(s.mcpLine())
	fmt.Println()
	if address == localOnly {
		fmt.Printf("To connect an app on this computer, use:\n  MCP server URL:  %s/mcp\n  Header:          Authorization: Bearer %s\n\n", s.base, s.accessToken())
		return
	}
	when := "the first time"
	if address == temporary {
		when = "(this address only works until you close the window)"
	}
	fmt.Printf("To connect Gemini %s, enter these in its \"Connect to an MCP server\" form:\n"+
		"  MCP server URL:  %s/mcp\n  Client ID:       %s\n  Client secret:   %s\n\n", when, s.base, clientID, s.sign("client secret"))
}

var temporaryURL = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// tunnel connects Cloudflare to the local server and returns when the connection stops.
func tunnel(set settings, local string, connected func(base string)) error {
	fmt.Println("Connecting...")
	// the empty config keeps the settings of any other tunnel on this computer out of this one
	args := []string{"tunnel", "--config", os.DevNull, "--no-autoupdate", "--url", "http://" + local}
	base := "https://" + set.Address
	if set.Address != temporary {
		args = append(args, "run", set.Tunnel)
	}
	cmd := exec.Command("cloudflared", args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if _, err := start(cmd); err != nil {
		return fmt.Errorf("could not start cloudflared (%w). To install it, run the install command from the README again", err)
	}
	output, ready := "", false
	for lines := bufio.NewReader(stderr); err == nil; {
		var line string
		line, err = lines.ReadString('\n')
		if ready {
			continue
		}
		output += line
		if set.Address == temporary && temporaryURL.MatchString(line) {
			base = temporaryURL.FindString(line)
		}
		if strings.Contains(line, "Registered tunnel connection") {
			ready = true
			connected(base)
		}
	}
	cmd.Wait()
	if ready {
		return errors.New("the tunnel stopped. To connect again, run: geminipc")
	}
	return errors.New("the tunnel did not start. Check the internet connection, or run geminipc setup to choose again\n" + output)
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
