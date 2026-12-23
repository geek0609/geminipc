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
	Connection string `json:"connection,omitempty"` // how Gemini reaches this computer, see checkConnection

	// the sign-in at the relay
	Address     string `json:"address"`               // such as pc-a3f8c219d04b.dsashwin.dpdns.org
	Email       string `json:"email,omitempty"`       // Google account email (display only)
	MachineID   string `json:"machineId,omitempty"`   // stable per-machine ID for deterministic subdomain
	RelayToken  string `json:"relayToken,omitempty"`  // bearer token for the provisioning relay
	TunnelToken string `json:"tunnelToken,omitempty"` // cached cloudflared token for transient relay outages
	RelayURL    string `json:"relayUrl,omitempty"`    // the relay that gave out RelayToken. Sign-ins up to v2.2.1 don't have it

	Key string `json:"key"` // the client secret, tokens and links are made from this

	SecretPending bool `json:"secretPending,omitempty"`

	Computers  map[string]otherComputer `json:"computers,omitempty"`  // other computers that Gemini can use through this one
	Projects   map[string]string        `json:"projects,omitempty"`   // folders by name, which Gemini can open
	MCPServers map[string]mcpServer     `json:"mcpServers,omitempty"` // programs or local HTTP endpoints whose MCP tools Gemini may use, by name
	MCPMode    string                   `json:"mcpMode,omitempty"`    // "" / "direct" or "search"
	DenyPaths  []string                 `json:"denyPaths,omitempty"`  // extra paths Gemini cannot read, write, list, or link
	AllowPaths []string                 `json:"allowPaths,omitempty"` // exceptions to the sensitive paths that are blocked by default

	Phone *phoneSettings `json:"phone,omitempty"` // the paired phone that may answer questions

	// on unless they are false, so a missing setting is nil
	AskInWindow *bool `json:"askInWindow,omitempty"` // the riskiest commands wait for a key in the window
	ActivityLog *bool `json:"activityLog,omitempty"` // what the window shows is also kept in ~/.geminipc.log
}

const hosted = "hosted" // an address and tunnel from the relay, after signing in with Google

func (s settings) connectionMode() string {
	if s.Connection == "" {
		return hosted // the only way there was from v2.0.0 to v2.2.1
	}
	return s.Connection
}

// checkConnection refuses what this version can't do. Using the hosted way instead
// would give the computer an address that the user did not choose.
func (s settings) checkConnection() error {
	if mode := s.connectionMode(); mode != hosted {
		return fmt.Errorf("this version of geminipc doesn't know the connection %q in %s. Run geminipc update to get the newest version, or geminipc login to sign in with Google", visible(mode), homeFile(".geminipc.json"))
	}
	return nil
}

func onByDefault(setting *bool) bool { return setting == nil || *setting }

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
	target := homeFile(".geminipc.json")
	tmp := target + "." + rand.Text()[:8] + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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
	if err := s.checkConnection(); err != nil {
		return s, err
	}
	if s.RelayToken == "" || s.Address == "" {
		err := s.signInAndSave()
		return s, err
	}
	if s.Key == "" {
		s.replaceKey()
		if err := s.save(); err != nil {
			return s, err
		}
	}
	return s, nil
}

// signInAndSave reads the settings again after signing in. That can take minutes,
// and saving the older copy would undo a reset secret or a removed phone.
func (s *settings) signInAndSave() error {
	if err := s.signIn(); err != nil {
		return err
	}
	current, err := readSettings()
	if err != nil {
		return err
	}
	current.copySignIn(*s)
	current.Connection, current.MachineID = s.Connection, s.MachineID
	if current.Key == "" {
		current.replaceKey()
	}
	*s = current
	return s.save()
}

func newKey() string { return rand.Text() + rand.Text() }

func loginCmd() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if err := s.signInAndSave(); err != nil {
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
	fmt.Println("The client secret was replaced. If geminipc is open, it will pick this up automatically (existing sessions disconnected). Run geminipc to see the new secret.")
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
