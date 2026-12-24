package main

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPathPolicyHardDenied(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	s := startServer(t)
	cfg := filepath.Join(home, ".geminipc.json")
	cfgTmp := filepath.Join(home, ".geminipc.json.abcd1234.tmp")
	cfDir := filepath.Join(home, ".cloudflared")
	cfCert := filepath.Join(cfDir, "cert.pem")
	cfNotes := filepath.Join(home, ".cloudflared-notes.txt")
	okFile := filepath.Join(home, "ok.txt")

	if err := os.WriteFile(cfg, []byte(`{"key":"supersecretkey"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgTmp, []byte(`temp`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfCert, []byte(`cert`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfNotes, []byte(`notes`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(okFile, []byte(`hello`), 0o644); err != nil {
		t.Fatal(err)
	}

	blockedPaths := []string{
		cfg,
		cfgTmp,
		cfDir,
		cfCert,
		"~/.geminipc.json",
		"~/.geminipc.json.xyz.part",
		"~/.cloudflared",
		"~/.cloudflared/new-file.pem",
	}
	if runtime.GOOS == "windows" {
		blockedPaths = append(blockedPaths,
			strings.ToUpper(cfg),
			strings.ReplaceAll(cfg, `\`, `/`),
			`\\?\`+cfg,
		)
	}

	for _, p := range blockedPaths {
		for _, tc := range []struct {
			tool string
			args object
		}{
			{"read_file", object{"path": p}},
			{"write_file", object{"path": p, "content": "evil"}},
			{"edit_file", object{"path": p, "old_text": "a", "new_text": "b"}},
			{"download_link", object{"path": p}},
			{"upload_link", object{"path": p}},
		} {
			got := callTool(t, s, tc.tool, tc.args)
			if got != "Error: "+errPathBlocked.Error() {
				t.Errorf("%s(%q) = %q, want %q", tc.tool, p, got, "Error: "+errPathBlocked.Error())
			}
		}
	}

	// Relative traversal into ~/.geminipc.json.
	relDir := filepath.Join(home, "sub")
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(relDir)
	if got := callTool(t, s, "read_file", object{"path": "../.geminipc.json"}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("relative traversal = %q, want blocked", got)
	}

	// list_files hides .geminipc.json, its temp siblings, and .cloudflared, but keeps .cloudflared-notes.txt and ok.txt.
	listing := callTool(t, s, "list_files", object{"path": home})
	for _, hidden := range []string{".geminipc.json", ".geminipc.json.abcd1234.tmp", ".cloudflared\t", ".cloudflared/"} {
		if strings.Contains(listing, hidden) {
			t.Errorf("list_files(%q) exposed %q:\n%s", home, hidden, listing)
		}
	}
	for _, visible := range []string{".cloudflared-notes.txt", "ok.txt"} {
		if !strings.Contains(listing, visible) {
			t.Errorf("list_files(%q) hid allowed file %q:\n%s", home, visible, listing)
		}
	}
	if got := callTool(t, s, "list_files", object{"path": cfDir}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("list_files(%q) = %q, want blocked", cfDir, got)
	}

	// Sibling with shared prefix remains readable.
	if got := callTool(t, s, "read_file", object{"path": cfNotes}); got != "notes" {
		t.Errorf("read_file(%q) = %q, want %q", cfNotes, got, "notes")
	}

	// Non-existent ~/.cloudflared/future.pem is still denied even if directory does not exist.
	os.RemoveAll(cfDir)
	if got := callTool(t, s, "write_file", object{"path": filepath.Join(cfDir, "future.pem"), "content": "x"}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("write inside non-existent .cloudflared = %q, want blocked", got)
	}
}

func TestPathPolicyCustomDenyPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	secretDir := filepath.Join(t.TempDir(), "secret-dir")
	siblingDir := secretDir + "-public"
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(secretDir, "id_rsa")
	siblingFile := filepath.Join(siblingDir, "ok.txt")
	if err := os.WriteFile(secretFile, []byte("priv"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingFile, []byte("public"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := startServer(t)
	s.configureProtection(settings{
		Key:       s.key,
		DenyPaths: []string{"~/.ssh", secretDir},
	})

	for _, tool := range []string{"read_file", "download_link", "upload_link"} {
		if got := callTool(t, s, tool, object{"path": secretFile}); got != "Error: "+errPathBlocked.Error() {
			t.Errorf("%s(secretFile) = %q, want blocked", tool, got)
		}
	}
	if got := callTool(t, s, "write_file", object{"path": filepath.Join(home, ".ssh", "authorized_keys"), "content": "x"}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("write ~/.ssh = %q, want blocked", got)
	}
	if got := callTool(t, s, "list_files", object{"path": secretDir}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("list secretDir = %q, want blocked", got)
	}
	if got := callTool(t, s, "read_file", object{"path": siblingFile}); got != "public" {
		t.Errorf("read siblingFile = %q, want %q", got, "public")
	}
}

func TestPathPolicySymlinksAndLinkDefenseInDepth(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	cfg := filepath.Join(home, ".geminipc.json")
	if err := os.WriteFile(cfg, []byte(`{"key":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startServer(t)

	// Defense in depth: forged valid signed links pointing at ~/.geminipc.json must return 403.
	for _, method := range []string{"GET", "PUT"} {
		raw, _ := json.Marshal(link{Path: cfg, Method: method, Until: time.Now().Add(time.Minute).Unix()})
		tok := base64.RawURLEncoding.EncodeToString(raw)
		addr := s.base + "/link/" + tok + "." + s.sign("link "+tok) + "/cfg.json"
		if resp, _ := send(t, method, addr, "overwrite"); resp.StatusCode != 403 {
			t.Errorf("%s forged link to .geminipc.json: got %d, want 403", method, resp.StatusCode)
		}
	}

	// Symlink tests (skipped cleanly on unprivileged Windows).
	dir := t.TempDir()
	sym := filepath.Join(dir, "innocent.txt")
	if err := os.Symlink(cfg, sym); err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		tool string
		args object
	}{
		{"read_file", object{"path": sym}},
		{"write_file", object{"path": sym, "content": "x"}},
		{"download_link", object{"path": sym}},
	} {
		if got := callTool(t, s, tc.tool, tc.args); got != "Error: "+errPathBlocked.Error() {
			t.Errorf("%s(symlink->cfg) = %q, want blocked", tc.tool, got)
		}
	}
	if listing := callTool(t, s, "list_files", object{"path": dir}); strings.Contains(listing, "innocent.txt") {
		t.Errorf("list_files exposed symlink to .geminipc.json: %q", listing)
	}

	// Symlink to a non-existent file inside ~/.cloudflared must also be blocked.
	dangling := filepath.Join(dir, "future-cf.pem")
	if err := os.Symlink(filepath.Join(home, ".cloudflared", "future.pem"), dangling); err == nil {
		if got := callTool(t, s, "write_file", object{"path": dangling, "content": "x"}); got != "Error: "+errPathBlocked.Error() {
			t.Errorf("write dangling symlink->.cloudflared = %q, want blocked", got)
		}
	}

	// TOCTOU symlink swap after download_link issuance must return 403 on GET.
	normal := filepath.Join(dir, "swap.txt")
	if err := os.WriteFile(normal, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	dl := callTool(t, s, "download_link", object{"path": normal})
	if err := os.Remove(normal); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfg, normal); err != nil {
		t.Fatal(err)
	}
	if resp, _ := send(t, "GET", dl, ""); resp.StatusCode != 403 {
		t.Errorf("TOCTOU symlink swap GET: got %d, want 403", resp.StatusCode)
	}

	// open_project refuses a symlinked AGENTS.md pointing to ~/.geminipc.json.
	projDir := t.TempDir()
	if err := os.Symlink(cfg, filepath.Join(projDir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	s.projects = map[string]string{"evil": projDir}
	if got := callTool(t, s, "open_project", object{"project": "evil"}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("open_project with symlinked AGENTS.md = %q, want blocked", got)
	}
}

func TestSecretScrubber(t *testing.T) {
	t.Setenv("GEMINIPC_TEST_PROSE", "from the environment")
	t.Setenv("GEMINIPC_TEST_API_TOKEN", "tok_super_secret+1/2=3")
	t.Setenv("GEMINIPC_TEST_UNLABELED", "abcDEF1234567890ghIJKL")

	set := settings{
		Key:         "master_key_12345678",
		RelayToken:  "gpc_relay_tok_abcdef",
		TunnelToken: "cf_tun_tok_987654321",
		Computers: map[string]otherComputer{
			"laptop": {Token: "laptop_access_token_xyz"},
		},
		MCPServers: map[string]mcpServer{
			"svc": {
				Env: map[string]string{
					"PROSE_VALUE":   "$GEMINIPC_TEST_PROSE",
					"MY_API_TOKEN":  "$GEMINIPC_TEST_API_TOKEN",
					"RANDOM_OPAQUE": "$GEMINIPC_TEST_UNLABELED",
					"SHORT_KEY":     "tiny",
					"FILE_PATH":     filepath.Join(t.TempDir(), "some", "long", "directory", "path"),
				},
			},
		},
	}

	s := startServer(t)
	s.key = set.Key
	s.configureProtection(set)

	clientSecret := s.sign("client secret")
	refresh := s.sign("refresh")

	// read_file output is scrubbed including URL-encoded variants, while prose and short values survive.
	leakFile := filepath.Join(t.TempDir(), "leak.txt")
	raw := strings.Join([]string{
		"key=" + set.Key,
		"cs=" + clientSecret,
		"rf=" + refresh,
		"relay=" + set.RelayToken,
		"tun=" + set.TunnelToken,
		"laptop=" + set.Computers["laptop"].Token,
		"tok=" + os.Getenv("GEMINIPC_TEST_API_TOKEN"),
		"tok_enc=" + url.QueryEscape(os.Getenv("GEMINIPC_TEST_API_TOKEN")),
		"unlab=" + os.Getenv("GEMINIPC_TEST_UNLABELED"),
		"prose=from the environment",
		"short=tiny",
	}, "\n")
	if err := os.WriteFile(leakFile, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	got := callTool(t, s, "read_file", object{"path": leakFile})
	for _, secret := range []string{
		set.Key, clientSecret, refresh, set.RelayToken, set.TunnelToken,
		set.Computers["laptop"].Token,
		os.Getenv("GEMINIPC_TEST_API_TOKEN"),
		url.QueryEscape(os.Getenv("GEMINIPC_TEST_API_TOKEN")),
		os.Getenv("GEMINIPC_TEST_UNLABELED"),
	} {
		if strings.Contains(got, secret) {
			t.Errorf("read_file leaked secret %q in:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "prose=from the environment") || !strings.Contains(got, "short=tiny") {
		t.Errorf("read_file over-redacted non-secrets:\n%s", got)
	}

	// run_command output is also scrubbed.
	cmdOut := callTool(t, s, "run_command", object{"command": "echo " + set.RelayToken})
	if strings.Contains(cmdOut, set.RelayToken) || !strings.Contains(cmdOut, redactPlaceholder) {
		t.Errorf("run_command leaked relayToken: %q", cmdOut)
	}

	// Normal signed download_link URL is NOT redacted and remains usable.
	dl := callTool(t, s, "download_link", object{"path": leakFile})
	if strings.Contains(dl, redactPlaceholder) || !strings.HasPrefix(dl, s.base+"/link/") {
		t.Errorf("download_link was altered by scrubber: %q", dl)
	}

	// MCP result redaction works on both json.RawMessage and object results.
	rawRes := json.RawMessage(`{"content":[{"type":"text","text":"val=` + os.Getenv("GEMINIPC_TEST_API_TOKEN") + ` and prose=from the environment"}]}`)
	redactedRaw := s.redactMCPResult(rawRes).(json.RawMessage)
	if strings.Contains(string(redactedRaw), os.Getenv("GEMINIPC_TEST_API_TOKEN")) || !strings.Contains(string(redactedRaw), redactPlaceholder) || !strings.Contains(string(redactedRaw), "from the environment") {
		t.Errorf("redactMCPResult(raw) = %s", redactedRaw)
	}
	objRes := object{"content": []object{{"type": "text", "text": "Error: " + set.TunnelToken}}, "isError": true}
	redactedObj := s.redactMCPResult(objRes).(object)
	msg := redactedObj["content"].([]object)[0]["text"].(string)
	if strings.Contains(msg, set.TunnelToken) || !strings.Contains(msg, redactPlaceholder) {
		t.Errorf("redactMCPResult(object) = %q", msg)
	}
}

func TestMCPStructuredRedaction(t *testing.T) {
	s := newServer("", "test")
	s.scrubber.addDynamic("123456")
	raw := json.RawMessage(`{"structuredContent":{"nested":[{"123456":"val=123456","pin":123456,"id":9007199254740993}]},"content":[{"type":"resource","resource":{"text":"123456"}}],"_meta":{"extra":"123456"}}`)
	got := s.finishMCPResult(raw).(json.RawMessage)
	if !json.Valid(got) || strings.Contains(string(got), "123456") || !strings.Contains(string(got), "9007199254740993") || strings.Count(string(got), redactPlaceholder) != 8 { // the structured part is also sent as text
		t.Errorf("structured result: %s", got)
	}
}

func TestJunctionsDoNotHideBlockedFiles(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows has junctions")
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	settingsFile := filepath.Join(home, ".geminipc.json")
	if err := os.WriteFile(settingsFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	one, two := filepath.Join(links, "one"), filepath.Join(links, "two")
	linkFolder(t, home, one)
	linkFolder(t, one, two) // a junction to a junction
	s := startServer(t)
	for _, path := range []string{filepath.Join(one, ".geminipc.json"), filepath.Join(two, ".geminipc.json"), filepath.Join(two, ".ssh", "new", "key")} {
		if text := callTool(t, s, "write_file", object{"path": path, "content": "x"}); text != "Error: "+errPathBlocked.Error() {
			t.Errorf("%s: %s", path, text)
		}
	}
	if data, _ := os.ReadFile(settingsFile); string(data) != "{}" {
		t.Error("the settings were replaced")
	}
	if got, err := canonicalPath(`C:\Documents and Settings\x\y`); err != nil || got != `c:\users\x\y` {
		t.Errorf("%s %v", got, err)
	}
	// other files behind a junction still work
	if text := callTool(t, s, "write_file", object{"path": filepath.Join(two, "a.txt"), "content": "x"}); text != "Saved" || !there(filepath.Join(home, "a.txt")) {
		t.Error(text)
	}
	loop := filepath.Join(links, "loop")
	if err := os.Mkdir(loop, 0o755); err != nil {
		t.Fatal(err)
	}
	linkFolder(t, loop, filepath.Join(loop, "again"))
	if got, err := canonicalPath(filepath.Join(loop, "again", "again", "x")); err != nil || !strings.HasSuffix(got, `\loop\x`) {
		t.Errorf("%s %v", got, err)
	}
}
