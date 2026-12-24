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
	if len(code) > 200 {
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

// Setting the clock forward makes geminipc forget nothing that is still needed when it is set back.
func TestUsedCodeAfterClockChanges(t *testing.T) {
	s := startServer(t)
	_, code := authorizeAs(t, s, clientID, googleRedirect)
	_, other := authorizeAs(t, s, clientID, googleRedirect)
	use := func(code string) int {
		status, _ := askToken(t, s, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}})
		return status
	}
	if use(code) != 200 {
		t.Fatal("refused")
	}
	jumpClocks(t, 0, time.Hour)
	use(other)
	jumpClocks(t, 0, 0)
	if use(code) != 400 {
		t.Error("a code worked twice")
	}
}

func TestCodeAttacks(t *testing.T) {
	s := startServer(t)
	use := func(code string, change ...string) int {
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {googleRedirect}, "code_verifier": {verifier}}
		for i := 0; i < len(change); i += 2 {
			form.Set(change[i], change[i+1])
		}
		status, _ := askToken(t, s, form)
		return status
	}
	fresh := func() string { _, code := authorizeAs(t, s, clientID, googleRedirect); return code }

	// at the same moment
	code := fresh()
	statuses := make(chan int)
	for range 30 {
		go func() { statuses <- use(code) }()
	}
	worked := 0
	for range 30 {
		if <-statuses == 200 {
			worked++
		}
	}
	if worked != 1 {
		t.Errorf("a code worked %d times", worked)
	}

	// every change and every shorter part
	code = fresh()
	for i := range code {
		changed := []byte(code)
		changed[i]++
		if _, ok := s.readCode(string(changed)); ok {
			t.Errorf("character %d can be changed", i)
		}
		if _, ok := s.readCode(code[:i]); ok {
			t.Errorf("%d characters are enough", i)
		}
	}
	if use(fresh(), "redirect_uri", googleRedirect+"x") == 200 || use(fresh(), "code_verifier", "") == 200 {
		t.Error("worked with another address or verifier")
	}

	// signed texts for one purpose don't work for another
	text, signature := code[:strings.LastIndex(code, ".")], code[strings.LastIndex(code, ".")+1:]
	for _, swapped := range []string{s.accessToken(), s.sign("refresh"), s.sign("client secret"), text + "." + s.sign("link "+text), text + "." + s.sign("access "+text)} {
		if use(swapped) == 200 {
			t.Errorf("works as a code: %s", swapped)
		}
	}
	for _, token := range []string{code, "99999999999." + signature} {
		if resp, _ := send(t, "POST", s.base+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Authorization", "Bearer "+token); resp.StatusCode != 401 {
			t.Error("a code works as a token")
		}
	}
	if status, _ := askToken(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {code}}); status == 200 {
		t.Error("a code works as a refresh token")
	}
	if resp, _ := send(t, "GET", s.base+"/link/"+code+"/x", ""); resp.StatusCode != 403 {
		t.Error("a code works as a link")
	}
	if use(code) != 200 {
		t.Error("the attempts used up the code")
	}
}
