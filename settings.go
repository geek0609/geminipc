package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
)

type settings struct {
	Connection string `json:"connection,omitempty"` // how Gemini reaches this computer, see checkConnection

	// the sign-in at the relay
	Address     string `json:"address"`               // such as pc-a3f8c219d04b.dsashwin.dpdns.org
	Email       string `json:"email,omitempty"`       // Google account email (display only)
	MachineID   string `json:"machineId,omitempty"`   // stable per-machine ID for deterministic subdomain
	RelayToken  string `json:"relayToken,omitempty"`  // bearer token for the provisioning relay
	TunnelToken string `json:"tunnelToken,omitempty"` // cached cloudflared token for transient relay outages
	RelayURL    string `json:"relayUrl,omitempty"`    // the relay that gave out RelayToken. Sign-ins up to v2.2.1 get it when they connect

	Own *ownDomain `json:"own,omitempty"` // the address on the user's own domain. Both stay when the user switches

	Key string `json:"key"` // the client secret, tokens and links are made from this

	SecretPending bool `json:"secretPending,omitempty"` // shown at every start until Gemini has signed in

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

	file []byte // what was read, because save keeps the names in it that this version doesn't know
}

const (
	hosted = "hosted" // an address and tunnel from the relay, after signing in with Google
	own    = "own"    // an address on the user's own domain, see connect.go
	unset  = "ask"    // after logout from another way than geminipc's own server: the user has to choose again
)

func (s settings) connectionMode() string {
	if s.Connection == "" {
		return hosted // the only way there was from v2.0.0 to v2.2.1
	}
	return s.Connection
}

// nothingChosen reports whether the user still has to say how Gemini reaches this computer.
// machineId stays after a logout, so nobody who ever signed in has to choose, except after leaving another way.
func (s settings) nothingChosen() bool {
	return s.Connection == "" && s.RelayToken == "" && s.MachineID == "" || s.Connection == unset
}

// connectionID changes when geminipc has to restart to use the settings.
func (s settings) connectionID() string {
	if mode := s.connectionMode(); mode != own {
		return mode // a new hosted address is noticed when the tunnel connects again
	}
	return own + " " + s.address()
}

// checkConnection refuses what this version can't do. Using the hosted way instead
// would give the computer an address that the user did not choose.
func (s settings) checkConnection() error {
	switch mode := s.connectionMode(); mode {
	case hosted:
	case own:
		if !s.Own.complete() {
			return fmt.Errorf("the settings for your own domain in %s are not complete. Run geminipc setup with your address, such as geminipc setup pc.example.com, or geminipc login to sign in with Google", homeFile(".geminipc.json"))
		}
	case unset:
		return errors.New("this computer has no address. " + setupCommands)
	default:
		return fmt.Errorf("this version of geminipc doesn't know the connection %q in %s. Run geminipc update to get the newest version, or geminipc login to sign in with Google", visible(mode), homeFile(".geminipc.json"))
	}
	return nil
}

// address is where Gemini reaches this computer, or "".
func (s settings) address() string {
	switch s.connectionMode() {
	case hosted:
		return s.Address
	case own:
		if s.Own != nil {
			return s.Own.Address
		}
	}
	return ""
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
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(unknownNames(s.file, reflect.TypeFor[settings](), "")) > 0 {
		data = keepUnknown(data, s.file, reflect.TypeFor[settings]())
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, data, "", "  "); err != nil {
		return err
	}
	data = indented.Bytes()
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
		if s, err = parseSettings(data); err == nil {
			warnOnce(settingsWarnings(data, s))
		}
	}
	return s, err
}

// loadSettings reads the settings. The first time, the user chooses how to connect. Without a terminal, it signs in with Google.
func loadSettings() (settings, error) {
	s, err := readSettings()
	if err != nil {
		return s, err
	}
	if s.nothingChosen() && interactive {
		if err := choose(s, os.Stdin); err != nil {
			return s, err
		}
		if s, err = readSettings(); err != nil {
			return s, err
		}
	}
	if err := s.checkConnection(); err != nil {
		return s, err
	}
	if s.nothingChosen() {
		fmt.Println("To choose another way to connect, such as your own domain, run geminipc setup in a terminal.")
	}
	if s.connectionMode() == hosted && (s.RelayToken == "" || s.Address == "") {
		err := s.signInAndSave(s.nextRelay())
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
func (s *settings) signInAndSave(relay string) error {
	if err := s.signIn(relay); err != nil {
		return err
	}
	current, err := readSettings()
	if err != nil {
		return notSaved{err}
	}
	before, left := current.address(), ""
	switched := current.connectionMode() != hosted || current.nothingChosen() // v1 has an address and a secret, but no sign-in
	if old := current.lastRelay(); !sameRelay(old, relay) {
		switched = true
		if current.RelayToken != "" {
			left = old
		}
	}
	current.copySignIn(*s)
	current.Connection, current.MachineID = s.Connection, s.MachineID
	moved := (switched || before != "") && current.movedFrom(before) // another Google account has another address
	if current.Key == "" {
		current.replaceKey()
	}
	*s = current
	if err := s.save(); err != nil {
		return notSaved{err}
	}
	if moved {
		fmt.Print(movedNote)
	}
	if left != "" {
		fmt.Printf("\n  This replaces the sign-in at %s. To delete your account there, run geminipc login --relay %s, then geminipc delete-account.\n", left, left)
	}
	return nil
}

// notSaved is a problem after the relay approved the sign-in. The relay may then refuse the sign-in from before.
type notSaved struct{ error }

func (e notSaved) Unwrap() error { return e.error }

func (e notSaved) Error() string {
	return "you signed in, but it could not be saved: " + e.error.Error() + "\nTo connect, fix this problem and then run geminipc login again"
}

func newKey() string { return rand.Text() + rand.Text() }

const savedNote = "\n  Saved. Start geminipc, or restart it if it is open."

// loginCmd signs in through relay, or through the usual one when it is "".
func loginCmd(relay string) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if env := apiFromEnv(); relay != "" && env != "" && !sameRelay(env, relay) {
		return errors.New("GEMINIPC_API_URL names another sign-in server than --relay. Remove the variable, then try again")
	}
	if relay == "" {
		relay = s.nextRelay()
	}
	if err := login(s, relay); err != nil {
		return err
	}
	fmt.Println(savedNote)
	return nil
}

func login(s settings, relay string) error {
	before := s
	err := s.signInAndSave(relay)
	if err != nil && !errors.As(err, new(notSaved)) && before.address() != "" && !before.nothingChosen() {
		return fmt.Errorf("%w\nNothing was saved. This computer keeps its address %s", err, visible(before.address()))
	}
	return err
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
	fmt.Println("The client secret was replaced, so Gemini is disconnected.")
	if interactive && s.address() != "" && !s.nothingChosen() { // v1 left an address that is gone
		fmt.Print(connectionDetails("https://"+s.address(), hmacSign(s.Key, "client secret")) + "  If geminipc isn't open, start it before you connect Gemini.\n")
	} else {
		fmt.Println("To see the new one, run geminipc in a terminal.")
	}
	return nil
}

func (s *settings) replaceKey() {
	s.Key = newKey()
	s.SecretPending = true
}

// secretNeeded reports whether to show the client secret. It reads the settings again,
// because connecting can take long, and after a reset meanwhile the secret in s is useless.
func (s settings) secretNeeded() bool {
	if !s.SecretPending {
		return false
	}
	current, err := readSettings()
	return err != nil || current.SecretPending && current.Key == s.Key
}

// geminiConnected keeps the next starts from showing the client secret. It reports whether this one did.
// Any request that is signed in counts: after going back to an old address, Gemini needs no new sign-in there.
func (s *server) geminiConnected() bool {
	if !s.secretPending.CompareAndSwap(true, false) {
		return false
	}
	first, err := func() (bool, error) {
		s.phoneFileMu.Lock() // or the phone that savePhone adds at this moment could get lost
		defer s.phoneFileMu.Unlock()
		set, err := readSettings()
		// after a reset or a new address in another window, the user still needs what the next start shows
		if err != nil || !set.SecretPending || set.Key != s.currentKey() || "https://"+set.address() != s.base {
			return false, err
		}
		set.SecretPending = false
		return true, set.save()
	}()
	if err != nil {
		logf("Could not save that Gemini is connected, so the next start shows the client secret again: %v", err)
	}
	return first
}
