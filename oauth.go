package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Gemini signs in with the client ID and secret that the user enters in its form.
// The sign-in page approves by itself: anyone can get a code, but it is useless without the client secret. It redirects only to Google.

const (
	clientID = "geminipc"
	year     = 365 * 24 * 60 * 60
)

var google = regexp.MustCompile(`^https://oauth-redirect(-sandbox|-test)?\.googleusercontent\.com/[ra]/`)

type code struct {
	redirect, challenge string
	until               time.Time
}

func (s *server) metadata() map[string]object {
	login := object{
		"issuer":                                s.base,
		"authorization_endpoint":                s.base + "/oauth/authorize",
		"token_endpoint":                        s.base + "/oauth/token",
		"scopes_supported":                      []string{"mcp"},
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
	}
	return map[string]object{
		"oauth-protected-resource":   {"resource": s.base + "/mcp", "authorization_servers": []string{s.base}, "scopes_supported": []string{"mcp"}},
		"oauth-authorization-server": login,
		"openid-configuration":       login,
	}
}

func (s *server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect, challenge := q.Get("redirect_uri"), q.Get("code_challenge")
	to, err := url.Parse(redirect)
	if err != nil || !google.MatchString(redirect) || q.Get("client_id") != clientID || q.Get("response_type") != "code" ||
		challenge != "" && q.Get("code_challenge_method") != "S256" {
		logf("Sign-in refused: unexpected client ID, return address or method")
		http.Error(w, "This sign-in request is not valid. Check that the client ID is "+clientID+" and that you are connecting from Gemini.", 400)
		return
	}
	id := rand.Text()
	s.mu.Lock()
	if len(s.codes) > 100 {
		clear(s.codes)
	}
	s.codes[id] = code{redirect, challenge, time.Now().Add(5 * time.Minute)}
	s.mu.Unlock()

	back := to.Query()
	back.Set("code", id)
	if state := q.Get("state"); state != "" {
		back.Set("state", state)
	}
	to.RawQuery = back.Encode()
	http.Redirect(w, r, to.String(), http.StatusFound)
}

func (s *server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if id != clientID || !same(secret, s.sign("client secret")) {
		logf("Sign-in refused: wrong client ID or secret")
		reply(w, 401, object{"error": "invalid_client"})
		return
	}
	refresh := s.sign("refresh")
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		if !s.useCode(r) {
			logf("Sign-in refused: the code has expired or does not match")
			reply(w, 400, object{"error": "invalid_grant"})
			return
		}
		logf("Gemini signed in")
	case "refresh_token":
		if !same(r.PostFormValue("refresh_token"), refresh) {
			reply(w, 400, object{"error": "invalid_grant"})
			return
		}
	default:
		reply(w, 400, object{"error": "unsupported_grant_type"})
		return
	}
	reply(w, 200, object{
		"token_type": "Bearer", "access_token": s.accessToken(), "expires_in": year,
		"refresh_token": refresh, "scope": "mcp",
	})
}

// useCode checks a code from the sign-in page. Each code works once.
func (s *server) useCode(r *http.Request) bool {
	id := r.PostFormValue("code")
	s.mu.Lock()
	c, ok := s.codes[id]
	delete(s.codes, id)
	s.mu.Unlock()
	if !ok || time.Now().After(c.until) {
		return false
	}
	if redirect := r.PostFormValue("redirect_uri"); redirect != "" && redirect != c.redirect {
		return false
	}
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	return c.challenge == "" || base64.RawURLEncoding.EncodeToString(sum[:]) == c.challenge
}

func (s *server) accessToken() string {
	until := strconv.FormatInt(time.Now().Unix()+year, 10)
	return until + "." + s.sign("access "+until)
}

func (s *server) signedIn(r *http.Request) bool {
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	until, signature, _ := strings.Cut(token, ".")
	seconds, _ := strconv.ParseInt(until, 10, 64)
	return seconds > time.Now().Unix() && same(signature, s.sign("access "+until))
}
