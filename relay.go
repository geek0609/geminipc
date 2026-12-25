package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	// Overridden in release/dev builds with -ldflags "-X main.relayURL=..." or GEMINIPC_API_URL.
	relayURL = "https://api.dsashwin.dpdns.org"

	// Redirects are refused so the machine's relay token never leaves the relay origin.
	relayClient = &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	launchBrowser = openBrowser
	sleepPoll     = time.Sleep
)

// apiBase is the relay when none is saved. Requests with a relay token go to tokenRelay instead.
func apiBase() string {
	if v := apiFromEnv(); v != "" {
		return v
	}
	return strings.TrimRight(relayURL, "/")
}

func apiFromEnv() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("GEMINIPC_API_URL")), "/")
}

var errOtherRelay = errors.New("GEMINIPC_API_URL names another sign-in server than the one this computer is signed in to. " +
	"Remove the variable to keep this sign-in, or run geminipc login to sign in to the other server")

func (s *settings) savedRelay() string { return strings.TrimRight(strings.TrimSpace(s.RelayURL), "/") }

// tokenRelay returns the relay that gave out this sign-in's token. No other relay may get the token.
func (s *settings) tokenRelay() (string, error) {
	saved := s.savedRelay()
	if saved == "" {
		return apiBase(), nil // signed in before it was saved
	}
	if env := apiFromEnv(); env != "" && !sameRelay(env, saved) {
		return "", errOtherRelay
	}
	return saved, nil
}

// nextRelay is where a sign-in without --relay goes: to the same relay as before,
// so that signing in again does not move someone from their own relay to geminipc's.
func (s *settings) nextRelay() string {
	if apiFromEnv() == "" {
		return s.lastRelay()
	}
	return apiBase()
}

// lastRelay is the relay that the saved sign-in belongs to, as in tokenRelay.
func (s *settings) lastRelay() string {
	if saved := s.savedRelay(); saved != "" {
		return saved
	}
	return apiBase()
}

func sameRelay(a, b string) bool {
	plain := func(address string) string {
		u, err := url.Parse(address)
		if err != nil {
			return address
		}
		u.Host = plainHost(u)
		return u.String()
	}
	return plain(a) == plain(b)
}

func plainHost(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if port := map[string]string{"https": ":443", "http": ":80"}[u.Scheme]; port != "" {
		host = strings.TrimSuffix(host, port)
	}
	return host
}

var relayHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// checkRelay accepts only a plain origin, and returns it in one spelling.
func checkRelay(text string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Host == "" || u.User != nil || strings.TrimPrefix(u.Path, "/") != "" || strings.ContainsAny(text, "?#") {
		return "", errors.New("enter only the address of the relay, such as https://api.example.com")
	}
	name := strings.ToLower(u.Hostname())
	ip := net.ParseIP(name)
	if ip == nil && !relayHost.MatchString(name) {
		return "", errors.New("the relay's address has an unusual name. Enter one such as https://api.example.com")
	}
	local := name == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return "", errors.New("the relay's address must start with https://. Only a relay on this computer may use http://")
	}
	return u.Scheme + "://" + strings.TrimSuffix(plainHost(u), ":"), nil
}

// signInPage returns a relay's sign-in page as the system may open it. Any other address could start another program.
// The sign-in page of geminipc's own server may be on another domain. Any other relay's has to be on the relay itself.
func signInPage(relay, page string) (string, error) {
	r, err := url.Parse(relay)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(page)
	if err != nil || u.User != nil || u.Hostname() == "" || strings.ContainsFunc(page, notInURL) {
		return "", fmt.Errorf("the sign-in server %s gave a sign-in page that is not a normal web address, so it was not opened", relay)
	}
	if u.Scheme == r.Scheme && plainHost(u) == plainHost(r) || u.Scheme == "https" && sameRelay(relay, relayURL) {
		return u.String(), nil
	}
	return "", fmt.Errorf("the sign-in server %s gave a sign-in page with another address, so it was not opened. If you run this server, check its API_BASE_URL", relay)
}

// notInURL finds what a URL can't contain. url.Parse lets some of it through, such as a quote,
// which could end the address on the command line of a browser and add options to it.
func notInURL(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("\"<>\\^`{|}", r) }

type relayError struct {
	Status     int
	Message    string
	Denied     bool // the sign-in was ended in the browser
	RetryAfter time.Duration
}

// fromRelay is false when something in front of the relay answered in its place, such as a firewall, or the answer
// was cut off. The relay gives a reason with every refusal.
func (e relayError) fromRelay() bool { return e.Message != "" }

func (e relayError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("sign-in server returned HTTP %d", e.Status)
}

func relayPost(relay, path, bearer string, payload, out any) (int, time.Duration, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest("POST", relay+path, body)
	if err != nil {
		return 0, 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := relayClient.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("could not reach %s (%w)", relay, err)
	}
	defer resp.Body.Close()

	var retryAfter time.Duration
	if secs, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && secs > 0 {
		retryAfter = time.Duration(secs) * time.Second
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil && resp.StatusCode < 400 {
		return resp.StatusCode, retryAfter, err
	}
	// a refusal counts even when its body was cut off
	if resp.StatusCode >= 400 {
		var errBody struct {
			Error  string `json:"error"`
			Status string `json:"status"`
		}
		_ = json.Unmarshal(raw, &errBody)
		return resp.StatusCode, retryAfter, relayError{
			Status:     resp.StatusCode,
			Message:    visible(errBody.Error),
			Denied:     errBody.Status == "denied",
			RetryAfter: retryAfter,
		}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, retryAfter, fmt.Errorf("unexpected response from sign-in server: %w", err)
		}
	}
	return resp.StatusCode, retryAfter, nil
}

// signIn authenticates this computer with Google through the relay and provisions its deterministic subdomain.
func (s *settings) signIn(relay string) error {
	if s.MachineID == "" {
		s.MachineID = strings.ToLower(rand.Text())
	}
	verifier := rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	label, _ := os.Hostname()

	var started struct {
		LoginID      string `json:"login_id"`
		UserCode     string `json:"user_code"`
		AuthURL      string `json:"auth_url"`
		ExpiresIn    int    `json:"expires_in"`
		PollInterval int    `json:"poll_interval"`
	}
	_, _, err := relayPost(relay, "/v1/auth/start", "", object{
		"machine_id":     s.MachineID,
		"machine_label":  label,
		"code_challenge": challenge,
	}, &started)
	if err != nil {
		return err
	}
	if started.LoginID == "" || started.AuthURL == "" {
		return errors.New("sign-in server returned an incomplete login session")
	}
	page, err := signInPage(relay, started.AuthURL)
	if err != nil {
		return err
	}
	if started.ExpiresIn <= 0 {
		started.ExpiresIn = 600
	}
	if started.PollInterval <= 0 {
		started.PollInterval = 2
	}

	fmt.Printf("\n  %s   Google sign-in\n\n", accent("geminipc"))
	if !sameRelay(relay, relayURL) {
		first := ""
		if apiFromEnv() != "" {
			first = "remove the variable GEMINIPC_API_URL, then "
		}
		fmt.Printf("  Sign-in server       %s\n"+
			"  To use geminipc's own server instead, press Ctrl+C and %srun\n  geminipc login --relay %s\n\n", relay, first, relayURL)
	}
	fmt.Printf(
		"  Verification code    %s\n"+
			"  Approve only if your browser shows this code.\n\n"+
			"  If the browser didn't open, follow this link\n  %s\n\n"+
			"  Waiting for approval...\n", styled("1;7", " "+visible(started.UserCode)+" "), visible(page))
	launchBrowser(page)

	deadline := time.Now().Add(time.Duration(started.ExpiresIn) * time.Second)
	wait := time.Duration(started.PollInterval) * time.Second
	for !passed(deadline) {
		sleepPoll(wait)
		var polled struct {
			Status      string `json:"status"`
			Email       string `json:"email"`
			Hostname    string `json:"hostname"`
			RelayToken  string `json:"relay_token"`
			TunnelToken string `json:"tunnel_token"`
		}
		status, retryAfter, err := relayPost(relay, "/v1/auth/poll", "", object{
			"login_id":      started.LoginID,
			"code_verifier": verifier,
			"origin_port":   3006,
		}, &polled)
		if err != nil {
			var re relayError
			if errors.As(err, &re) {
				if re.Status == 429 || re.Status >= 500 {
					if retryAfter > 0 {
						sleepPoll(retryAfter)
					}
					continue
				}
				if re.Denied { // the relay doesn't say which of the two it was
					return errors.New("you were not signed in. The sign-in was cancelled, or this sign-in server doesn't accept that Google account. Your browser says which. To try again or use another account, run the same command")
				}
				return re
			}
			continue
		}
		if status == 202 || polled.Status == "pending" {
			continue
		}
		if polled.Hostname == "" || polled.RelayToken == "" || polled.TunnelToken == "" {
			return errors.New("sign-in server returned an incomplete tunnel configuration")
		}
		s.Address = polled.Hostname
		s.Email = polled.Email
		s.RelayToken = polled.RelayToken
		s.RelayURL = relay
		s.TunnelToken = polled.TunnelToken
		s.Connection = hosted
		fmt.Printf("  %s as %s\n", styled("1;32", "Signed in"), visible(s.Email))
		return nil
	}
	return errors.New("the sign-in timed out. Run the same command to try again")
}

// fetchTunnel asks the relay for this machine's hostname and Cloudflare Tunnel token.
// On a transient relay outage (not 401/403), it falls back to the last saved token so geminipc can still start.
func fetchTunnel(s *settings, recover bool) (hostname, token string, err error) {
	var resp struct {
		Email       string `json:"email"`
		Hostname    string `json:"hostname"`
		TunnelToken string `json:"tunnel_token"`
	}
	relay, err := s.tokenRelay()
	if err != nil {
		return "", "", err
	}
	_, _, err = relayPost(relay, "/v1/tunnels/connect", s.RelayToken, object{
		"origin_port": 3006,
		"recover":     recover,
	}, &resp)
	// first, because signing in again makes the relay refuse the old token
	if err := s.checkSignIn(); err != nil {
		return "", "", err
	}
	if err != nil {
		var re relayError
		if errors.As(err, &re) && (re.Status == 401 || re.Status == 403) {
			return "", "", re
		}
		if !recover && s.Address != "" && s.TunnelToken != "" {
			logf("Could not reach the sign-in server; trying the saved tunnel...")
			return s.Address, s.TunnelToken, nil
		}
		return "", "", err
	}
	if resp.Hostname == "" || resp.TunnelToken == "" {
		return "", "", errors.New("sign-in server returned an empty tunnel token")
	}
	changed := s.Address != resp.Hostname || s.TunnelToken != resp.TunnelToken || (resp.Email != "" && s.Email != resp.Email) || s.RelayURL == ""
	s.Address = resp.Hostname
	s.TunnelToken = resp.TunnelToken
	s.RelayURL = relay // it knows the token. Sign-ins up to v2.2.1 don't say where they belong
	if resp.Email != "" {
		s.Email = resp.Email
	}
	if changed {
		err := s.saveTunnel()
		if errors.Is(err, errSignedOut) || errors.Is(err, errSignInChanged) {
			return "", "", err
		}
		if err != nil {
			logf("Could not save the tunnel settings: %v", err)
		}
	}
	return resp.Hostname, resp.TunnelToken, nil
}

// saveTunnel saves only what the relay returned. Reconnecting can happen days after startup,
// so writing all of s would undo later changes, such as a reset client secret.
func (s *settings) saveTunnel() error {
	current, err := readSettings()
	if err != nil {
		return err
	}
	if err := s.compareSignIn(current); err != nil {
		return err
	}
	if current.Address != "" && current.Address != s.Address { // Gemini has to be connected again
		current.SecretPending, s.SecretPending = true, true
	}
	current.Address, current.Email, current.TunnelToken, current.RelayURL = s.Address, s.Email, s.TunnelToken, s.RelayURL
	return current.save()
}

var (
	errSignedOut     = errors.New("this computer was signed out. To sign in again, run: geminipc")
	errSignInChanged = errors.New("the sign-in changed in another window. To use it, run: geminipc")
)

// checkSignIn reports a login or logout made in another window while the relay was answering,
// so a tunnel of the old sign-in is not started. Unreadable settings are ignored, because the user may be editing them.
func (s *settings) checkSignIn() error {
	current, err := readSettings()
	if err != nil {
		return nil
	}
	return s.compareSignIn(current)
}

func (s *settings) compareSignIn(current settings) error {
	switch {
	case current.RelayToken == s.RelayToken:
		return nil
	case current.RelayToken == "":
		return errSignedOut
	}
	return errSignInChanged
}

// refreshSignIn picks up a login or logout made in another window.
func (s *settings) refreshSignIn() error {
	current, err := readSettings()
	if err != nil {
		return nil
	}
	if current.RelayToken == "" {
		return errSignedOut
	}
	s.copySignIn(current)
	return nil
}

func (s *settings) copySignIn(from settings) {
	s.Address, s.Email, s.RelayToken, s.TunnelToken, s.RelayURL = from.Address, from.Email, from.RelayToken, from.TunnelToken, from.RelayURL
}

// forgetSignIn removes the sign-in. After one at the user's own relay, the next start
// must not go to another relay by itself, so the user has to choose again.
func (s *settings) forgetSignIn() {
	if s.connectionMode() == hosted && !sameRelay(s.lastRelay(), apiBase()) {
		s.Connection = unset
	}
	s.copySignIn(settings{})
}

// logout revokes this computer on the relay (deleting its tunnel and DNS record) and clears local sign-in state.
// It also forgets an own domain. Deleting that tunnel would need another Cloudflare sign-in, so the user is told what is left.
func logout() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if s.RelayToken == "" && s.Address == "" && s.Own == nil {
		fmt.Println("You are not signed in.")
		return nil
	}
	removed := true
	if s.RelayToken != "" {
		relay, err := s.tokenRelay()
		if err != nil {
			return err
		}
		if _, _, err := relayPost(relay, "/v1/tunnels/unlink", s.RelayToken, nil, nil); err != nil {
			var re relayError
			if !errors.As(err, &re) || re.Status != 401 || !re.fromRelay() {
				removed = false
				fmt.Fprintf(os.Stderr, "Warning: could not remove tunnel from server (%v). Signing out locally.\n", err)
			}
		}
	}
	// Read again, because the user may have changed other settings or signed in again meanwhile.
	current, err := readSettings()
	if err != nil {
		return err
	}
	if err := s.compareSignIn(current); errors.Is(err, errSignInChanged) {
		return err
	}
	current.forgetSignIn()
	forgotten := s.Own
	if current.Own != nil && (s.Own == nil || *current.Own != *s.Own) {
		forgotten = nil // set up in another window meanwhile, so it stays
	} else {
		current.Own = nil
		if current.connectionMode() == own {
			current.Connection = unset // the next start must not go to Google by itself
		}
	}
	if err := current.save(); err != nil {
		return err
	}
	if s.RelayToken != "" || s.Address != "" {
		if !removed {
			again := "geminipc login"
			if relay := s.lastRelay(); !sameRelay(relay, apiBase()) {
				again += " --relay " + relay
			}
			fmt.Printf("Signed out on this computer. The address %s and its tunnel may still exist, because the sign-in server did not confirm that they are gone.\n"+
				"To remove them, try again later: run %s and then geminipc logout.\n", visible(s.Address), again)
		} else if s.connectionMode() == hosted && current.connectionMode() == unset {
			relay := s.lastRelay()
			fmt.Printf("Signed out of %s. This computer's address and tunnel were removed.\nTo sign in there again, run geminipc login --relay %s.\n", relay, relay)
		} else if s.connectionMode() == hosted {
			fmt.Println("Signed out. This computer's subdomain and tunnel were removed. Run geminipc to sign in again.")
		} else {
			fmt.Printf("Signed out of Google. The address %s was removed.\n", visible(s.Address))
		}
	}
	if forgotten != nil {
		fmt.Printf("geminipc no longer knows %s. If it is still open with that address, close it.\n"+
			"The address stays in your Cloudflare account. To remove it, delete these there:\n\n"+
			"  DNS record  %s\n  Tunnel      %s\n\n%s.\n\n"+
			"To connect again, run geminipc setup.\n", visible(forgotten.Address), visible(forgotten.Address), visible(forgotten.TunnelID), whereInCloudflare)
	} else if current.Own != nil {
		fmt.Printf("%s was set up in another window and stays.\n", visible(current.Own.Address))
	}
	return nil
}

// deleteAccount deletes everything the relay stores about the signed-in Google account.
// Unlike logout, it keeps the sign-in when the relay refuses, because trying again needs it.
func deleteAccount(input io.Reader) error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if s.RelayToken == "" && s.connectionMode() != hosted {
		return errors.New("there is no account to delete, because this computer is not signed in with Google")
	}
	if s.RelayToken == "" {
		return errors.New("you are not signed in. Run geminipc login with the account you want to delete, then try again")
	}
	relay, err := s.tokenRelay()
	if err != nil {
		return err
	}
	account := visible(s.Email)
	if account == "" {
		account = "your account"
	}
	fmt.Printf("This deletes %s from the sign-in server %s and disconnects all of its computers.\n"+
		"Files on your computers stay as they are.\n", account, relay)
	if s.connectionMode() == own {
		fmt.Printf("This computer stays connected through %s.\n", visible(s.address()))
	}
	fmt.Print("\nType delete to continue: ")
	answer := bufio.NewScanner(input)
	answer.Scan()
	if strings.TrimSpace(answer.Text()) != "delete" {
		fmt.Println("Nothing was deleted.")
		return nil
	}
	status, _, err := relayPost(relay, "/v1/account/delete", s.RelayToken, nil, nil)
	if err != nil {
		var re relayError
		switch {
		case !errors.As(err, &re):
			return fmt.Errorf("could not confirm the deletion: %w. Run geminipc delete-account again. If it then says you are signed out, the deletion went through", err)
		case re.Status == 401 && re.fromRelay():
			return errors.New("the sign-in server no longer knows this sign-in. The account may already be deleted. To check, run geminipc login and then geminipc delete-account")
		case re.Status == 404:
			return errors.New("this sign-in server can't delete accounts yet. Its website says how to ask for it")
		}
		return fmt.Errorf("the account was not deleted: %w", err)
	}
	if status != 200 && status != 202 {
		return fmt.Errorf("the sign-in server gave an unexpected answer (HTTP %d). Try again later", status)
	}
	// Read again, because the user may have changed other settings or signed in with another account meanwhile.
	current, err := readSettings()
	if err != nil {
		return err
	}
	if current.RelayToken == s.RelayToken {
		current.forgetSignIn()
		if err := current.save(); err != nil {
			return fmt.Errorf("the account was deleted, but the sign-in could not be removed from this computer: %w", err)
		}
	}
	if status == 202 {
		fmt.Println("Your computers are signed out. The server is still removing their tunnels and will then delete the rest of your data.")
		return nil
	}
	fmt.Println("Your account was deleted.")
	return nil
}

func openBrowser(address string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", address)
	}
	_ = cmd.Start()
}
