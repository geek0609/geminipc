package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Address is one of these when the user has no domain.
const (
	temporary = "temporary"
	localOnly = "localhost"
)

type settings struct {
	Address string `json:"address"` // such as pc.example.com
	Tunnel  string `json:"tunnel"`  // name of the Cloudflare tunnel for that address
	Key     string `json:"key"`     // the client secret, tokens and links are made from this

	Computers  map[string]otherComputer `json:"computers,omitempty"`  // other computers that Gemini can use through this one
	Projects   map[string]string        `json:"projects,omitempty"`   // folders by name, which Gemini can open
	MCPServers map[string]mcpServer     `json:"mcpServers,omitempty"` // programs whose MCP tools Gemini may use, by name
}

func homeFile(name ...string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
	return filepath.Join(append([]string{home}, name...)...)
}

func (s settings) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(homeFile(".geminipc.json"), data, 0o600)
}

func readSettings() (s settings, err error) {
	data, err := os.ReadFile(homeFile(".geminipc.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		if err = json.Unmarshal(data, &s); err != nil {
			err = fmt.Errorf("could not read %s (%w)", homeFile(".geminipc.json"), err)
		}
	}
	return s, err
}

// loadSettings reads the settings, and asks for what is missing the first time.
func loadSettings() (settings, error) {
	s, err := readSettings()
	if err != nil || s.Address != "" && s.Key != "" {
		return s, err
	}
	if s.Address == "" {
		if err := s.chooseAddress(); err != nil {
			return s, err
		}
	}
	if s.Key == "" {
		s.Key = newKey()
	}
	return s, s.save()
}

func newKey() string { return rand.Text() + rand.Text() }

func setup() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if err := s.chooseAddress(); err != nil {
		return err
	}
	if s.Key == "" {
		s.Key = newKey()
	}
	if err := s.save(); err != nil {
		return err
	}
	fmt.Println("Saved. Start geminipc, or restart it if it is open.")
	return nil
}

func reset() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	s.Key = newKey()
	if err := s.save(); err != nil {
		return err
	}
	fmt.Println("The client secret was replaced. Restart geminipc to see the new one, then connect Gemini again.")
	return nil
}

func (s *settings) chooseAddress() error {
	fmt.Print(`How should Gemini reach this computer?

  1  Your own domain on Cloudflare (recommended)
     The address never changes, so you set up Gemini once.

  2  A temporary Cloudflare address
     Needs no domain or account, but changes every time you start geminipc,
     so you have to add it to Gemini again each time.

  3  This computer only
     Nothing is reachable from the internet, but the Gemini website cannot connect.
     Only for apps on this computer, such as Antigravity.

`)
	input := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("Enter 1, 2 or 3: ")
		if !input.Scan() {
			return errors.New("nothing was chosen")
		}
		switch strings.TrimSpace(input.Text()) {
		case "1":
			return s.connectDomain(input)
		case "2":
			s.Address = temporary
			return nil
		case "3":
			s.Address = localOnly
			return nil
		}
	}
}

var routed = regexp.MustCompile(`(\S+) (?:which will route|is already configured to route)`)

// connectDomain points an address on the user's own domain to this computer.
func (s *settings) connectDomain(input *bufio.Scanner) error {
	if _, err := os.Stat(homeFile(".cloudflared", "cert.pem")); err != nil {
		fmt.Println("Sign in to Cloudflare in your browser and pick your domain.")
		if err := cloudflared("tunnel", "login"); err != nil {
			return err
		}
	}
	for {
		fmt.Print("\nChoose an address for this computer on your domain, such as pc.example.com: ")
		if !input.Scan() {
			return errors.New("no address was given")
		}
		address := strings.ToLower(strings.Trim(strings.TrimPrefix(strings.TrimSpace(input.Text()), "https://"), "/"))
		if address == "" || strings.HasPrefix(address, "-") {
			continue
		}
		if s.Tunnel == "" {
			name := "geminipc-" + strings.ToLower(rand.Text()[:6])
			if err := cloudflared("tunnel", "create", name); err != nil {
				return err
			}
			s.Tunnel = name
		}
		out, err := exec.Command("cloudflared", "tunnel", "--config", os.DevNull, "route", "dns", s.Tunnel, address).CombinedOutput()
		added := routed.FindSubmatch(out)
		if err != nil || added == nil {
			fmt.Printf("That address could not be used:\n%s", out)
			if strings.Contains(string(out), "neither the ID nor the name") {
				s.Tunnel = "" // deleted in Cloudflare or made with another account, so the next try makes a new one
			}
			continue
		}
		full := string(added[1])
		if full != address && strings.Contains(address, ".") {
			return fmt.Errorf("Cloudflare added %s, because you signed in with a different domain.\nDelete that record in Cloudflare and the file %s, then start again", full, homeFile(".cloudflared", "cert.pem"))
		}
		s.Address = full
		return nil
	}
}

func cloudflared(args ...string) error {
	cmd := exec.Command("cloudflared", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); errors.Is(err, exec.ErrNotFound) {
		return errors.New("cloudflared is not installed. To install it, run the install command from the README again")
	} else if err != nil {
		return fmt.Errorf("cloudflared %s: %w", strings.Join(args, " "), err)
	}
	return nil
}
