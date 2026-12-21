package main

import (
	"crypto/hmac"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed secret.html
var secretFormHTML string

var secretPageTmpl = template.Must(template.New("secret").Parse(secretFormHTML))

const (
	secretCSRFCookie        = "geminipc_secret_csrf"
	maxPendingSecrets       = 50
	secretLinkTTL           = 5 * time.Minute
	defaultSecretTTLMinutes = 15
	maxSecretTTLMinutes     = 60
	minSecretValueBytes     = 6
	maxSecretValueBytes     = 8 << 10
	maxSecretReasonRunes    = 200
)

var validEnvVarRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

var blockedEnvExact = map[string]bool{
	"PATH": true, "HOME": true, "USERPROFILE": true, "SHELL": true,
	"COMSPEC": true, "PATHEXT": true, "PS1": true, "IFS": true,
	"ENV": true, "BASH_ENV": true, "PROMPT_COMMAND": true, "CDPATH": true,
	"TMPDIR": true, "TEMP": true, "TMP": true,
	"NODE_OPTIONS": true, "PYTHONPATH": true, "PYTHONSTARTUP": true,
	"PERL5OPT": true, "RUBYOPT": true, "JAVA_TOOL_OPTIONS": true,
	"GIT_SSH_COMMAND": true, "GIT_EXEC_PATH": true, "GIT_ASKPASS": true, "SSH_ASKPASS": true,
	"EDITOR": true, "VISUAL": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"TUNNEL_TOKEN": true, "TUNNEL_POST_QUANTUM": true,
}

var blockedEnvPrefixes = []string{
	"LD_", "DYLD_", "GEMINIPC_", "BASH_FUNC_", "PSMODULEPATH",
}

func validateSecretEnvVar(name string) error {
	if !validEnvVarRe.MatchString(name) {
		return fmt.Errorf("invalid env_var %q (use uppercase letters, digits, and _, starting with a letter, length 2-64)", name)
	}
	up := strings.ToUpper(name)
	if blockedEnvExact[up] {
		return fmt.Errorf("env_var %q is blocked by geminipc security policy", name)
	}
	for _, pre := range blockedEnvPrefixes {
		if strings.HasPrefix(up, pre) {
			return fmt.Errorf("env_var %q is blocked by geminipc security policy", name)
		}
	}
	return nil
}

type pendingSecret struct {
	id         string
	envVar     string
	reason     string
	csrf       string
	ttlMinutes int
	expiresAt  time.Time
	used       bool
}

type storedSecret struct {
	value     string
	expiresAt time.Time
}

// secretStore keeps pending one-time form links and active TTL-bound RAM secrets.
// Nothing is ever written to disk.
type secretStore struct {
	mu         sync.Mutex
	now        func() time.Time
	pending    map[string]*pendingSecret
	active     map[string]storedSecret
	generation uint64
}

func newSecretStore() *secretStore {
	return &secretStore{
		now:     time.Now,
		pending: map[string]*pendingSecret{},
		active:  map[string]storedSecret{},
	}
}

func (st *secretStore) clock() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
}

func (st *secretStore) pruneLocked(now time.Time) {
	for id, p := range st.pending {
		if p.used || now.After(p.expiresAt) {
			delete(st.pending, id)
		}
	}
	for k, v := range st.active {
		if now.After(v.expiresAt) {
			delete(st.active, k)
		}
	}
}

func (st *secretStore) create(envVar, reason string, ttlMinutes int) (*pendingSecret, error) {
	if err := validateSecretEnvVar(envVar); err != nil {
		return nil, err
	}
	cleanReason := strings.TrimSpace(visible(reason))
	if cleanReason == "" {
		return nil, errors.New("reason is missing")
	}
	cleanReason = truncateRunes(cleanReason, maxSecretReasonRunes)

	if ttlMinutes <= 0 {
		ttlMinutes = defaultSecretTTLMinutes
	}
	ttlMinutes = min(ttlMinutes, maxSecretTTLMinutes)

	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.clock()
	st.pruneLocked(now)
	if len(st.pending) >= maxPendingSecrets {
		return nil, errors.New("too many pending secret requests; wait for existing links to expire or be used")
	}
	req := &pendingSecret{
		id:         rand.Text(),
		envVar:     envVar,
		reason:     cleanReason,
		csrf:       rand.Text(),
		ttlMinutes: ttlMinutes,
		expiresAt:  now.Add(secretLinkTTL),
	}
	st.pending[req.id] = req
	return req, nil
}

// snapshotEnv returns a copy of currently live RAM secrets and drops expired entries from injection.
// Expired values remain registered in secretScrubber for the remainder of the session.
func (st *secretStore) snapshotEnv() map[string]string {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(st.clock())
	if len(st.active) == 0 {
		return nil
	}
	out := make(map[string]string, len(st.active))
	for k, v := range st.active {
		out[k] = v.value
	}
	return out
}

func (st *secretStore) clear() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.generation++
	clear(st.pending)
	clear(st.active)
	st.mu.Unlock()
}

func setSecretHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

func renderSecretMessage(w http.ResponseWriter, status int, title, message string) {
	w.WriteHeader(status)
	_ = secretPageTmpl.Execute(w, struct {
		Title   string
		IsForm  bool
		Message string
	}{
		Title:   title,
		IsForm:  false,
		Message: message,
	})
}

func (s *server) verifySecretToken(r *http.Request) (id string, ok bool) {
	token := r.PathValue("token")
	id, sig, hasDot := strings.Cut(token, ".")
	if !hasDot || id == "" || sig == "" {
		return "", false
	}
	if !same(sig, s.sign("secret "+id)) {
		return "", false
	}
	return id, true
}

func (s *server) secretForm(w http.ResponseWriter, r *http.Request) {
	setSecretHeaders(w)
	id, ok := s.verifySecretToken(r)
	if !ok {
		renderSecretMessage(w, http.StatusForbidden, "Link unavailable", "This secret link is invalid or has expired.")
		return
	}
	s.touchActivity()
	if s.cockpit != nil && s.cockpit.paused.Load() {
		renderSecretMessage(w, http.StatusServiceUnavailable, "Paused", errPausedMsg)
		return
	}
	s.secrets.mu.Lock()
	now := s.secrets.clock()
	req := s.secrets.pending[id]
	if req == nil || req.used || now.After(req.expiresAt) {
		s.secrets.mu.Unlock()
		renderSecretMessage(w, http.StatusForbidden, "Link unavailable", "This secret link has expired or was already used.")
		return
	}
	data := struct {
		Title      string
		IsForm     bool
		Computer   string
		EnvVar     string
		Reason     string
		TTLMinutes int
		CSRF       string
		Message    string
	}{
		Title:      "Provide secret",
		IsForm:     true,
		Computer:   computer,
		EnvVar:     req.envVar,
		Reason:     req.reason,
		TTLMinutes: req.ttlMinutes,
		CSRF:       req.csrf,
	}
	s.secrets.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     secretCSRFCookie,
		Value:    data.CSRF,
		Path:     "/link/secret/",
		MaxAge:   int(secretLinkTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   strings.HasPrefix(s.base, "https://"),
	})
	w.WriteHeader(http.StatusOK)
	_ = secretPageTmpl.Execute(w, data)
}

func (s *server) secretSubmit(w http.ResponseWriter, r *http.Request) {
	setSecretHeaders(w)
	id, ok := s.verifySecretToken(r)
	if !ok {
		renderSecretMessage(w, http.StatusForbidden, "Link unavailable", "This secret link is invalid or has expired.")
		return
	}
	s.touchActivity()
	if s.cockpit != nil && s.cockpit.paused.Load() {
		renderSecretMessage(w, http.StatusServiceUnavailable, "Paused", errPausedMsg)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		renderSecretMessage(w, http.StatusBadRequest, "Invalid submission", "Could not read form data.")
		return
	}
	cookie, err := r.Cookie(secretCSRFCookie)
	formCSRF := r.PostFormValue("csrf")
	if err != nil || cookie.Value == "" || formCSRF == "" || !hmac.Equal([]byte(cookie.Value), []byte(formCSRF)) {
		renderSecretMessage(w, http.StatusForbidden, "Verification failed", "Missing or invalid form token. Reload the link and try again.")
		return
	}
	value := r.PostFormValue("value")
	if len(value) < minSecretValueBytes || len(value) > maxSecretValueBytes || strings.ContainsRune(value, 0) {
		renderSecretMessage(w, http.StatusBadRequest, "Invalid value", "Enter 6 to 8192 bytes without NUL characters. Reload the form to retry.")
		return
	}

	s.secrets.mu.Lock()
	now := s.secrets.clock()
	req := s.secrets.pending[id]
	if req == nil || req.used || now.After(req.expiresAt) || !hmac.Equal([]byte(req.csrf), []byte(formCSRF)) {
		s.secrets.mu.Unlock()
		renderSecretMessage(w, http.StatusForbidden, "Link unavailable", "This secret link has expired or was already used.")
		return
	}
	req.used = true
	delete(s.secrets.pending, id)
	envVar := req.envVar
	ttlMin := req.ttlMinutes
	generation := s.secrets.generation
	s.secrets.mu.Unlock()

	// Publish only after redaction is ready. Clearing secrets while the scrubber
	// is rebuilding also cancels this in-flight submission.
	s.scrubber.addDynamic(value)
	s.secrets.mu.Lock()
	if generation != s.secrets.generation {
		s.secrets.mu.Unlock()
		renderSecretMessage(w, http.StatusGone, "Request cleared", "Request a new link to try again.")
		return
	}
	s.secrets.active[envVar] = storedSecret{value: value, expiresAt: s.secrets.clock().Add(time.Duration(ttlMin) * time.Minute)}
	s.secrets.mu.Unlock()
	// Clear CSRF cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     secretCSRFCookie,
		Value:    "",
		Path:     "/link/secret/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   strings.HasPrefix(s.base, "https://"),
	})
	logf("SECRET  $%s stored in RAM (expires in %dm)", envVar, ttlMin)
	renderSecretMessage(w, http.StatusOK, "Saved", fmt.Sprintf("Saved $%s in memory on your computer. Close this tab and tell Gemini to continue.", envVar))
}

func (s *server) requestSecretLink(envVar, reason string, ttlMinutes int) (string, error) {
	req, err := s.secrets.create(envVar, reason, ttlMinutes)
	if err != nil {
		return "", err
	}
	url := s.base + "/link/secret/" + req.id + "." + s.sign("secret "+req.id)
	logf("LINK for secret  $%s", req.envVar)
	return fmt.Sprintf(
		"Ask the user to open this single-use link (expires in 5 minutes) and submit $%s directly into geminipc's memory:\n%s\n\n"+
			"Do NOT ask the user to paste the secret into chat. Wait for the user to confirm they submitted it, then reference it in run_command as $%s (Linux/macOS) or $env:%s (Windows PowerShell). New commands receive it for %d minutes. Avoid printing, storing or transmitting the value.",
		req.envVar, url, req.envVar, req.envVar, req.ttlMinutes,
	), nil
}
