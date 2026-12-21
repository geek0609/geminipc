package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type settings struct {
	Address     string `json:"address"`               // such as pc-a3f8c219d04b.dsashwin.dpdns.org
	Email       string `json:"email,omitempty"`       // Google account email (display only)
	MachineID   string `json:"machineId,omitempty"`   // stable per-machine ID for deterministic subdomain
	RelayToken  string `json:"relayToken,omitempty"`  // bearer token for the provisioning relay
	TunnelToken string `json:"tunnelToken,omitempty"` // cached cloudflared token for transient relay outages
	Key         string `json:"key"`                   // the client secret, tokens and links are made from this

	SecretPending bool `json:"secretPending,omitempty"`

	Computers  map[string]otherComputer `json:"computers,omitempty"`  // other computers that Gemini can use through this one
	Projects   map[string]string        `json:"projects,omitempty"`   // folders by name, which Gemini can open
	MCPServers map[string]mcpServer     `json:"mcpServers,omitempty"` // programs whose MCP tools Gemini may use, by name
	DenyPaths  []string                 `json:"denyPaths,omitempty"`  // extra paths Gemini cannot read, write, list, or link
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

// loadSettings reads the settings, signing in with Google the first time (or when upgrading from an older setup).
func loadSettings() (settings, error) {
	s, err := readSettings()
	if err != nil {
		return s, err
	}
	changed := false
	if s.RelayToken == "" || s.Address == "" {
		if err := s.signIn(); err != nil {
			return s, err
		}
		changed = true
	}
	if s.Key == "" {
		s.replaceKey()
		changed = true
	}
	if changed {
		if err := s.save(); err != nil {
			return s, err
		}
	}
	return s, nil
}

func newKey() string { return rand.Text() + rand.Text() }

func loginCmd() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if err := s.signIn(); err != nil {
		return err
	}
	if s.Key == "" {
		s.replaceKey()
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
	s.replaceKey()
	if err := s.save(); err != nil {
		return err
	}
	fmt.Println("The client secret was replaced. Restart geminipc to see the new one, then connect Gemini again.")
	return nil
}

func (s *settings) replaceKey() {
	s.Key = newKey()
	s.SecretPending = true
}

// Only consume the one-time display after the tunnel connects. Reload so we
// don't overwrite a reset or other settings changes made during startup.
func (s *settings) takeSecret() (bool, error) {
	if !s.SecretPending {
		return false, nil
	}
	current, err := readSettings()
	if err != nil || !current.SecretPending || current.Key != s.Key {
		return false, err
	}
	current.SecretPending = false
	if err := current.save(); err != nil {
		return false, err
	}
	s.SecretPending = false
	return true, nil
}
