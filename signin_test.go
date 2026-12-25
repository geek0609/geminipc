package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// connected saves that Gemini has signed in with the settings.
func connected(t *testing.T, s *settings) {
	t.Helper()
	s.SecretPending = false
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
}

// signInAs does what Gemini does, with the client ID and secret as the user pasted them.
func signInAs(t *testing.T, s *server, id, secret string, basic bool) (status int, token string) {
	t.Helper()
	_, code := authorizeAs(t, s, clientID, googleRedirect)
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {googleRedirect}, "code_verifier": {verifier}}
	headers := []string{"Content-Type", "application/x-www-form-urlencoded"}
	if basic {
		headers = append(headers, "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(id+":"+secret)))
	} else {
		form.Set("client_id", id)
		form.Set("client_secret", secret)
	}
	resp, body := send(t, "POST", s.base+"/oauth/token", form.Encode(), headers...)
	var got struct {
		Token string `json:"access_token"`
		Why   string `json:"error_description"`
	}
	json.Unmarshal([]byte(body), &got)
	if resp.StatusCode == 401 && !strings.Contains(got.Why, "geminipc reset") {
		t.Errorf("the answer doesn't say what to do: %s", body)
	}
	return resp.StatusCode, got.Token
}

// The secret is shown at every start until Gemini has signed in with it.
func TestSecretUntilSignIn(t *testing.T) {
	useHome(t)
	log := logged(t)
	set := settings{Address: "x"}
	set.replaceKey()
	start := func() (*server, bool) {
		t.Helper()
		s := startServer(t)
		s.key = set.Key
		s.base = "https://pc.example.com" // with a real address, unlike the test server
		current, err := readSettings()
		if err != nil {
			t.Fatal(err)
		}
		s.configureProtection(current)
		out := s.welcome("", current.secretNeeded())
		shows := strings.Contains(out, s.sign("client secret"))
		if strings.Contains(out, "https://pc.example.com/mcp") != shows || strings.Contains(out, "Client ID") != shows || strings.Contains(out, "geminipc reset") == shows || strings.Contains(out, "Address") == shows {
			t.Errorf("%s", out)
		}
		return s, shows
	}
	set.Address = "pc.example.com"
	set.Connection = hosted
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, shows := start(); !shows {
			t.Fatal("not shown before the sign-in")
		}
	}
	s, _ := start()
	secret := s.sign("client secret")

	// a new address or secret from another window still has to be shown
	for _, change := range []func(*settings){
		func(x *settings) { x.Address = "other.example.com" },
		func(x *settings) { x.Key = "other key" },
	} {
		changed := set
		change(&changed)
		if err := changed.save(); err != nil {
			t.Fatal(err)
		}
		s.secretPending.Store(true)
		if s.geminiConnected() || !savedSettings(t).SecretPending {
			t.Error("the user would not see the new address or secret")
		}
	}

	// the sign-in itself, with a phone that is added at the same moment
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	s.secretPending.Store(true)
	var both sync.WaitGroup
	both.Go(func() {
		if err := s.savePhone(&phoneSettings{Push: "https://ntfy.sh/topic", Key: "k"}); err != nil {
			t.Error(err)
		}
	})
	both.Go(func() {
		if !s.geminiConnected() {
			t.Error("the sign-in was not noticed")
		}
	})
	both.Wait()
	if got := savedSettings(t); got.SecretPending || got.Phone == nil || got.Key != set.Key {
		t.Errorf("%+v", got)
	}
	if s.geminiConnected() {
		t.Error("only the first sign-in is new")
	}
	if _, shows := start(); shows {
		t.Error("still shown after the sign-in")
	}

	inTerminal(t, true)
	out := shown(t, func() {
		if err := reset(); err != nil {
			t.Error(err)
		}
	})
	fresh := hmacSign(savedSettings(t).Key, "client secret")
	if fresh == secret || !strings.Contains(out, fresh) || !strings.Contains(out, "https://pc.example.com/mcp") {
		t.Errorf("reset: %s", out)
	}
	inTerminal(t, false)
	if out := shown(t, func() { reset() }); strings.Contains(out, hmacSign(savedSettings(t).Key, "client secret")) || !strings.Contains(out, "in a terminal") {
		t.Errorf("reset shows the secret to a program: %s", out)
	}
	set = savedSettings(t)
	if _, shows := start(); !shows {
		t.Error("not shown after a reset")
	}
	s.applyReloadedSettings(set)
	if !s.secretPending.Load() {
		t.Error("the open window doesn't wait for the new sign-in")
	}
	if text := log(); strings.Contains(text, secret) || strings.Contains(text, fresh) {
		t.Errorf("a secret is in the log: %s", text)
	}
}

func TestSignInWithPastedSpace(t *testing.T) {
	useHome(t)
	log := logged(t)
	s := startServer(t)
	secret := s.sign("client secret")
	for _, x := range []struct {
		id, secret string
		basic      bool
		status     int
	}{
		{clientID, secret, false, 200},
		{" geminipc\n", "\t" + secret + " \r\n", false, 200},
		{"geminipc ", " " + secret + "\n", true, 200},
		{"geminipc%20", "+" + secret + "%0A", true, 200},
		{clientID, secret, true, 200},
		{clientID, secret[:20] + " " + secret[20:], false, 401},
		{clientID, secret[1:], false, 401},
		{clientID, secret + "x", true, 401},
		{clientID, strings.ToUpper(secret), false, 401},
		{clientID, " ", false, 401},
		{clientID, "", false, 401},
		{"gemini", secret, false, 401},
	} {
		if status, _ := signInAs(t, s, x.id, x.secret, x.basic); status != x.status {
			t.Errorf("%q %q: %d, want %d", x.id, x.secret, status, x.status)
		}
	}
	if text := log(); !strings.Contains(text, "copy both from here again. If they are not shown here, run geminipc reset") || strings.Contains(text, "@geminipc") {
		t.Errorf("%s", text)
	}

	ask := func(id string) (int, string) {
		q := url.Values{"response_type": {"code"}, "client_id": {id}, "redirect_uri": {googleRedirect}}
		resp, body := send(t, "GET", s.base+"/oauth/authorize?"+q.Encode(), "")
		return resp.StatusCode, body
	}
	if status, body := ask(" geminipc\n"); status != http.StatusFound {
		t.Errorf("%d %s", status, body)
	}
	if status, body := ask("gemini"); status != 400 || !strings.Contains(body, "It has to be geminipc.") || !strings.Contains(body, "geminipc reset") {
		t.Errorf("%d %s", status, body)
	}
}

func TestExamplesAfterFirstSignIn(t *testing.T) {
	useHome(t)
	log := logged(t)
	s := startServer(t)
	set := settings{Connection: hosted, Address: strings.TrimPrefix(s.base, "http://"), Key: "test key", SecretPending: true}
	if err := set.save(); err != nil {
		t.Fatal(err)
	}
	s.configureProtection(set)
	// the saved address is always https, but the test server is not
	web := s.base
	redeem := func() {
		_, code := authorizeAs(t, s, clientID, googleRedirect)
		s.base = "https://" + set.Address
		r, _ := http.NewRequest("POST", web+"/oauth/token", strings.NewReader(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {googleRedirect},
			"code_verifier": {verifier}, "client_id": {clientID}, "client_secret": {s.sign("client secret")}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(r)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(err, resp)
		}
		resp.Body.Close()
		s.base = web
	}
	redeem()
	redeem()
	if text := log(); strings.Count(text, "Gemini signed in") != 2 || strings.Count(text, "@geminipc") != 2 || savedSettings(t).SecretPending {
		t.Errorf("%s", text)
	}
}
