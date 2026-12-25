package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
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
	codeFor  = 5 * time.Minute

	maxRefusals = 5 // lines in the log per refusalsFor. Anyone on the internet can cause one
	refusalsFor = 10 * time.Minute
)

const (
	copyAgain = ". If you are connecting Gemini now, copy both from here again. If they are not shown here, run geminipc reset"

	examples = "  @geminipc which files did I download this week?\n" +
		"  @geminipc find the PDF I downloaded last and summarize it"
)

var google = regexp.MustCompile(`^https://oauth-redirect(-sandbox|-test)?\.googleusercontent\.com/[ra]/`)

// A code carries what it was given for and a signature, so nothing is kept for the many that strangers can ask for.
// Only used ones are kept, and using one takes the client secret. It has the time on both clocks, see clocks.
type code struct {
	id                  string
	steady, wall        time.Duration // since geminipc started, and since 1970
	redirect, challenge string        // redirect is from shortHash
}

// shortHash keeps a code under 200 characters. Google documents no limit, but its own codes have at most 256.
func shortHash(text string) string { return hashOf(text)[:32] }

func (s *server) newCode(redirect, challenge string) string {
	now := time.Now()
	text := fmt.Sprintf("%s.%d.%d.%s.%s", rand.Text(), now.Sub(s.started), now.UnixNano(), shortHash(redirect), challenge)
	return text + "." + s.signCode(text)
}

// signCode ends the codes from before a restart, because their time on the steady clock says nothing anymore.
func (s *server) signCode(text string) string {
	return s.sign(fmt.Sprintf("code %d %s", s.started.UnixNano(), text))
}

func (s *server) readCode(text string) (c code, ok bool) {
	end := strings.LastIndexByte(text, '.')
	if end < 0 || !same(text[end+1:], s.signCode(text[:end])) {
		return code{}, false
	}
	parts := strings.SplitN(text[:end], ".", 5)
	if len(parts) != 5 {
		return code{}, false
	}
	steady, err1 := strconv.ParseInt(parts[1], 10, 64)
	wall, err2 := strconv.ParseInt(parts[2], 10, 64)
	return code{parts[0], time.Duration(steady), time.Duration(wall), parts[3], parts[4]}, err1 == nil && err2 == nil
}

func (s *server) codeExpired(c code) bool {
	steady, wall := clocks()
	return max(steady.Sub(s.started)-c.steady, time.Duration(wall.UnixNano())-c.wall) >= codeFor
}

// logRefusal limits the lines, or a stranger could fill the window and the log file.
func (s *server) logRefusal(why string) {
	s.mu.Lock()
	if elapsed(s.refusalsBegan) >= refusalsFor {
		s.refusalsBegan, s.refusals = time.Now(), 0
	}
	s.refusals++
	n := s.refusals
	s.mu.Unlock()
	switch {
	case n < maxRefusals:
		logf("Sign-in refused: %s", why)
	case n == maxRefusals:
		logf("Sign-in refused: %s. More of these are not shown for up to %d minutes", why, int(refusalsFor.Minutes()))
	}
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
	if strings.TrimSpace(q.Get("client_id")) != clientID {
		s.logRefusal("wrong client ID" + copyAgain)
		http.Error(w, "The client ID in Gemini is wrong. It has to be "+clientID+". Enter it again in Gemini, with the client secret from the geminipc window. "+
			"If the window doesn't show the secret, run geminipc reset.", 400)
		return
	}
	if err != nil || !google.MatchString(redirect) || q.Get("response_type") != "code" ||
		challenge != "" && q.Get("code_challenge_method") != "S256" {
		s.logRefusal("unexpected return address or method")
		http.Error(w, "This sign-in request is not valid. Start again in Gemini, under Settings > Connected Apps.", 400)
		return
	}
	back := to.Query()
	back.Set("code", s.newCode(redirect, challenge))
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
	} else { // OAuth encodes both here, which changes nothing but added spaces
		if v, err := url.QueryUnescape(id); err == nil {
			id = v
		}
		if v, err := url.QueryUnescape(secret); err == nil {
			secret = v
		}
	}
	// what the user pasted into Gemini can have a space or a line end around it
	id, secret = strings.TrimSpace(id), strings.TrimSpace(secret)
	if id != clientID || !same(secret, s.sign("client secret")) {
		s.logRefusal("wrong client ID or secret" + copyAgain)
		reply(w, 401, object{"error": "invalid_client", "error_description": "The client ID or client secret is wrong. " +
			"Copy both from the geminipc window to Gemini again. If the window does not show them, run geminipc reset."})
		return
	}
	refresh := s.sign("refresh")
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		if !s.useCode(r) {
			logf("Sign-in refused: the code has expired or does not match. Start the sign-in in Gemini again")
			reply(w, 400, object{"error": "invalid_grant"})
			return
		}
		if s.geminiConnected() {
			logf("Gemini signed in. Now try this in Gemini:\n\n%s\n", examples)
		} else {
			logf("Gemini signed in")
		}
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

// useCode checks a code from the sign-in page. Each code works once. The caller has checked the client secret.
func (s *server) useCode(r *http.Request) bool {
	c, ok := s.readCode(r.PostFormValue("code"))
	if !ok {
		return false
	}
	steady, _ := clocks()
	s.mu.Lock()
	for id, at := range s.usedCodes {
		// only this clock, because the other one can be set forward and back again, and then the code is still valid
		if steady.Sub(at) >= codeFor {
			delete(s.usedCodes, id)
		}
	}
	_, used := s.usedCodes[c.id]
	s.usedCodes[c.id] = steady
	s.mu.Unlock()
	if used || s.codeExpired(c) {
		return false
	}
	if redirect := r.PostFormValue("redirect_uri"); redirect != "" && shortHash(redirect) != c.redirect {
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
