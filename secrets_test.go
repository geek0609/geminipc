package main

import (
	"bufio"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func extractSecretURL(t *testing.T, reply string) string {
	t.Helper()
	re := regexp.MustCompile(`http://[^\s]+/link/secret/[^\s]+`)
	u := re.FindString(reply)
	if u == "" {
		t.Fatalf("no secret link found in reply:\n%s", reply)
	}
	return u
}

func extractCSRFInput(t *testing.T, htmlBody string) string {
	t.Helper()
	re := regexp.MustCompile(`name="csrf" value="([^"]+)"`)
	m := re.FindStringSubmatch(htmlBody)
	if m == nil {
		t.Fatalf("no CSRF input found in form:\n%s", htmlBody)
	}
	return m[1]
}

func TestSecretEnvVarValidation(t *testing.T) {
	for _, good := range []string{"API_KEY", "DB_PASS_2", "MY_TOKEN", "A1"} {
		if err := validateSecretEnvVar(good); err != nil {
			t.Errorf("validateSecretEnvVar(%q) rejected: %v", good, err)
		}
	}
	for _, bad := range []string{
		"api_key", "A-B", "1ABC", "A", "",
		"PATH", "HOME", "USERPROFILE", "SHELL",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES",
		"NODE_OPTIONS", "PYTHONPATH", "GIT_SSH_COMMAND",
		"GEMINIPC_API_URL", "TUNNEL_TOKEN", "HTTP_PROXY",
		"PSMODULEPATH", "BASH_FUNC_FOO",
	} {
		if err := validateSecretEnvVar(bad); err == nil {
			t.Errorf("validateSecretEnvVar(%q) unexpectedly accepted", bad)
		}
	}
}

func TestSecretHandoffHappyPathAndSecurity(t *testing.T) {
	s := startServer(t)

	// 1. Request secret link with HTML special chars in reason to confirm auto-escaping.
	res := callTool(t, s, "request_secret", object{
		"env_var":     "MY_SECRET",
		"reason":      `Deploy <script>alert(1)</script> token`,
		"ttl_minutes": 10,
	})
	secretURL := extractSecretURL(t, res)

	// 2. GET form: verify security headers, CSRF cookie, env var, and escaped reason.
	resp, body := send(t, "GET", secretURL, "")
	if resp.StatusCode != 200 {
		t.Fatalf("GET secret form = %d:\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") ||
		resp.Header.Get("X-Frame-Options") != "DENY" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Referrer-Policy") != "no-referrer" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("missing security headers: %+v", resp.Header)
	}
	if strings.Contains(body, "<script>alert(1)</script>") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("reason was not HTML-escaped:\n%s", body)
	}
	if !strings.Contains(body, "$MY_SECRET") || strings.Contains(strings.ToLower(body), "<script") {
		t.Errorf("form missing env var or contains script tag:\n%s", body)
	}
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == secretCSRFCookie {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || !csrfCookie.HttpOnly || csrfCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("invalid CSRF cookie: %+v", csrfCookie)
	}
	formCSRF := extractCSRFInput(t, body)
	if formCSRF != csrfCookie.Value {
		t.Fatalf("form CSRF %q != cookie %q", formCSRF, csrfCookie.Value)
	}

	// 3. Mismatched / missing CSRF rejected with 403.
	secretVal := "s3cr3t-value-42"
	form := url.Values{"csrf": {formCSRF}, "value": {secretVal}}.Encode()
	if r, _ := send(t, "POST", secretURL, form, "Content-Type", "application/x-www-form-urlencoded"); r.StatusCode != 403 {
		t.Errorf("missing CSRF cookie got %d, want 403", r.StatusCode)
	}
	badForm := url.Values{"csrf": {"wrong"}, "value": {secretVal}}.Encode()
	if r, _ := send(t, "POST", secretURL, badForm, "Content-Type", "application/x-www-form-urlencoded", "Cookie", csrfCookie.String()); r.StatusCode != 403 {
		t.Errorf("mismatched CSRF got %d, want 403", r.StatusCode)
	}

	for _, invalid := range []string{"12345", "abc\x00def"} {
		rejected := url.Values{"csrf": {formCSRF}, "value": {invalid}}.Encode()
		if r, _ := send(t, "POST", secretURL, rejected, "Content-Type", "application/x-www-form-urlencoded", "Cookie", csrfCookie.String()); r.StatusCode != 400 || len(s.secrets.snapshotEnv()) != 0 {
			t.Fatal("invalid secret accepted")
		}
	}
	// 4. Valid POST consumes link and stores secret in RAM only.
	if r, postBody := send(t, "POST", secretURL, form, "Content-Type", "application/x-www-form-urlencoded", "Cookie", csrfCookie.String()); r.StatusCode != 200 || !strings.Contains(postBody, "Saved $MY_SECRET") {
		t.Fatalf("POST secret submit = %d:\n%s", r.StatusCode, postBody)
	}

	// 5. Isolation: os.Environ() MUST NOT contain MY_SECRET.
	if _, leaked := os.LookupEnv("MY_SECRET"); leaked {
		t.Fatal("secret leaked into os.Environ()")
	}

	// 6. Single-use: second GET or second POST returns 403.
	if r, _ := send(t, "GET", secretURL, ""); r.StatusCode != 403 {
		t.Errorf("reused GET got %d, want 403", r.StatusCode)
	}
	if r, _ := send(t, "POST", secretURL, form, "Content-Type", "application/x-www-form-urlencoded", "Cookie", csrfCookie.String()); r.StatusCode != 403 {
		t.Errorf("reused POST got %d, want 403", r.StatusCode)
	}

	// 7. run_command sees $MY_SECRET (verify length=15), while printing $MY_SECRET directly comes back [REDACTED]!
	var lenCmd, leakCmd string
	if runtime.GOOS == "windows" {
		lenCmd = `Write-Output "len=$($env:MY_SECRET.Length)"`
		leakCmd = `Write-Output "val=$env:MY_SECRET"`
	} else {
		lenCmd = `printf "len=%d\n" "${#MY_SECRET}"`
		leakCmd = `printf "val=%s\n" "$MY_SECRET"`
	}
	if got := callTool(t, s, "run_command", object{"command": lenCmd}); !strings.Contains(got, "len=15") {
		t.Errorf("run_command could not read injected secret: %q", got)
	}
	if got := callTool(t, s, "run_command", object{"command": leakCmd}); strings.Contains(got, secretVal) || !strings.Contains(got, redactPlaceholder) {
		t.Errorf("run_command leaked RAM secret: %q", got)
	}

	// 8. TTL expiry stops injection into new commands while scrubber keeps redacting!
	jumpClocks(t, 11*time.Minute, 11*time.Minute)
	if got := callTool(t, s, "run_command", object{"command": lenCmd}); strings.Contains(got, "len=15") {
		t.Errorf("expired secret was still injected: %q", got)
	}
	if red := s.scrubber.redact("late " + secretVal); strings.Contains(red, secretVal) || !strings.Contains(red, redactPlaceholder) {
		t.Errorf("expired secret stopped being redacted: %q", red)
	}

	jumpClocks(t, 0, 0)

	// 9. Pause mode returns 503; tampered HMAC and rotated key return 403; expired pending link returns 403.
	res2 := callTool(t, s, "request_secret", object{"env_var": "OTHER_SECRET", "reason": "test"})
	url2 := extractSecretURL(t, res2)

	s.cockpit.paused.Store(true)
	if r, _ := send(t, "GET", url2, ""); r.StatusCode != 503 {
		t.Errorf("paused GET secret = %d, want 503", r.StatusCode)
	}
	s.cockpit.paused.Store(false)

	tampered := url2 + "x"
	if r, _ := send(t, "GET", tampered, ""); r.StatusCode != 403 {
		t.Errorf("tampered HMAC got %d, want 403", r.StatusCode)
	}

	jumpClocks(t, 6*time.Minute, 6*time.Minute)
	if r, _ := send(t, "GET", url2, ""); r.StatusCode != 403 {
		t.Errorf("expired secret link got %d, want 403", r.StatusCode)
	}

	jumpClocks(t, 0, 0)
	res3 := callTool(t, s, "request_secret", object{"env_var": "ROT_SECRET", "reason": "test"})
	url3 := extractSecretURL(t, res3)
	s.cfgMu.Lock()
	s.key = "brand-new-rotated-key"
	s.cfgMu.Unlock()
	if r, _ := send(t, "GET", url3, ""); r.StatusCode != 403 {
		t.Errorf("key-rotated secret link got %d, want 403", r.StatusCode)
	}

	// Cockpit 'x' key wipes active RAM secrets.
	s.secrets.mu.Lock()
	s.secrets.active["WIPE_ME"] = storedSecret{value: "abc12345", expiresAt: time.Now().Add(time.Hour)}
	s.secrets.mu.Unlock()
	s.cockpit.handleKey('x', bufio.NewReader(strings.NewReader("")))
	if env := s.secrets.snapshotEnv(); len(env) != 0 {
		t.Errorf("cockpit 'x' did not clear active secrets: %+v", env)
	}

	// Windows/case-insensitive env merge check.
	merged := mergeEnv([]string{"MY_SECRET=old", "KEEP=yes"}, map[string]string{"MY_SECRET": "new"})
	count := 0
	for _, kv := range merged {
		if strings.HasPrefix(kv, "MY_SECRET=") {
			count++
			if kv != "MY_SECRET=new" {
				t.Errorf("unexpected merged entry: %q", kv)
			}
		}
	}
	if count != 1 {
		t.Errorf("duplicate MY_SECRET entries in merged env: %v", merged)
	}
}

func TestSecretMultiComputerForwarding(t *testing.T) {
	mainSrv, laptop := startServer(t), startServer(t)
	laptop.cfgMu.Lock()
	laptop.key = "laptop-unique-key-1234"
	laptop.cfgMu.Unlock()
	mainSrv.cfgMu.Lock()
	mainSrv.others = map[string]otherComputer{
		"laptop": {URL: laptop.base + "/mcp", Token: laptop.accessToken(), About: "laptop"},
	}
	mainSrv.cfgMu.Unlock()

	res := callTool(t, mainSrv, "request_secret", object{
		"computer": "laptop",
		"env_var":  "LAPTOP_TOK",
		"reason":   "test forwarding",
	})
	u := extractSecretURL(t, res)
	if !strings.HasPrefix(u, laptop.base+"/link/secret/") {
		t.Fatalf("forwarded secret URL should point to laptop (%s), got %s", laptop.base, u)
	}
	resp, body := send(t, "GET", u, "")
	if resp.StatusCode != 200 {
		t.Fatalf("GET laptop secret form = %d", resp.StatusCode)
	}
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == secretCSRFCookie {
			csrfCookie = c
		}
	}
	form := url.Values{"csrf": {extractCSRFInput(t, body)}, "value": {"lap-only-secret"}}.Encode()
	if r, _ := send(t, "POST", u, form, "Content-Type", "application/x-www-form-urlencoded", "Cookie", csrfCookie.String()); r.StatusCode != 200 {
		t.Fatalf("POST laptop secret = %d", r.StatusCode)
	}
	if env := mainSrv.secrets.snapshotEnv(); len(env) != 0 {
		t.Errorf("secret leaked to main server instead of laptop: %+v", env)
	}
	if env := laptop.secrets.snapshotEnv(); env["LAPTOP_TOK"] != "lap-only-secret" {
		t.Errorf("laptop did not receive secret: %+v", env)
	}
}
