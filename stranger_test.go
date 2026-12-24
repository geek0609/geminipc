package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Everyone on the internet can open the sign-in page, and all requests come from cloudflared on this computer.
// So a stranger can't be told apart from the user, and must not be able to get in the user's way.
func TestStrangersDontStopTheSignIn(t *testing.T) {
	s := startServer(t)
	log := logged(t)
	redeem := func(code string) int {
		status, _ := askToken(t, s, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {googleRedirect}, "code_verifier": {verifier}})
		return status
	}
	_, mine := authorizeAs(t, s, clientID, googleRedirect)
	h := s.handler()
	stranger := func(method, path, body string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	valid := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {googleRedirect}}.Encode()
	for range 2000 {
		stranger("GET", "/oauth/authorize?"+valid, "")
		stranger("GET", "/oauth/authorize", "")
		stranger("POST", "/oauth/token", "client_id=geminipc&client_secret=wrong&grant_type=authorization_code&code="+mine)
	}
	if status := redeem(mine); status != 200 {
		t.Errorf("a stranger ended the user's sign-in: %d", status)
	}
	if status := redeem(mine); status != 400 {
		t.Errorf("a code worked twice: %d", status)
	}
	if _, code := authorizeAs(t, s, clientID, googleRedirect); redeem(code) != 200 {
		t.Error("the user can't sign in anymore")
	}
	if lines := strings.Count(log(), "Sign-in refused"); lines == 0 || lines != maxRefusals+1 { // one is from using the code twice
		t.Errorf("%d lines in the log", lines)
	}
}

func TestCodeOutlivesItsRecord(t *testing.T) {
	s := startServer(t)
	_, code := authorizeAs(t, s, clientID, googleRedirect)
	if len(code) > 300 {
		t.Errorf("%d characters: %s", len(code), code)
	}
	use := func(code string) int {
		status, _ := askToken(t, s, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}})
		return status
	}
	if use(code) != 200 {
		t.Fatal("refused")
	}
	_, next := authorizeAs(t, s, clientID, googleRedirect)
	for _, jump := range []struct{ steady, wall time.Duration }{{codeFor, 0}, {0, codeFor}} { // when records are dropped
		jumpClocks(t, jump.steady, jump.wall)
		if use(code) != 400 || use(next) != 400 {
			t.Errorf("an old code works after %v", jump)
		}
	}
	jumpClocks(t, codeFor+time.Second, codeFor+time.Second)
	use(next)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.usedCodes) > 1 {
		t.Errorf("%d codes are kept", len(s.usedCodes))
	}
}
