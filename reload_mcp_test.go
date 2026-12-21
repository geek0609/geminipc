package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAtomicSettingsSave(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	s := settings{Address: "pc-abc.dsashwin.dpdns.org", Key: "atomic-key-12345"}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".geminipc.json" {
		t.Fatalf("unexpected files after atomic save: %v", entries)
	}
	if runtime.GOOS != "windows" {
		info, _ := entries[0].Info()
		if info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 0600", info.Mode().Perm())
		}
	}
	// Verify clean empty settings JSON omits MCPMode and DenyPaths too.
	raw, _ := json.MarshalIndent(settings{Address: "pc-1234567890ab.dsashwin.dpdns.org", Key: "k"}, "", "  ")
	if string(raw) != "{\n  \"address\": \"pc-1234567890ab.dsashwin.dpdns.org\",\n  \"key\": \"k\"\n}" {
		t.Errorf("settings JSON not clean: %s", raw)
	}
}

func TestConfigHotReloadAndResilience(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	projDir := t.TempDir()
	deniedDir := t.TempDir()
	deniedFile := filepath.Join(deniedDir, "secret.txt")
	os.WriteFile(deniedFile, []byte("topsecret"), 0o644)

	cfgPath := filepath.Join(home, ".geminipc.json")
	initial := settings{Key: "initial-key-123456"}
	if err := initial.save(); err != nil {
		t.Fatal(err)
	}

	s := startServer(t)
	s.cfgMu.Lock()
	s.key = initial.Key
	s.cfgMu.Unlock()
	s.configureProtection(initial)
	t.Cleanup(func() {
		s.mcpMgr.stopAll()
		s.mcpMgr.wg.Wait()
	})

	oldToken := s.accessToken()
	w := newConfigWatcher(cfgPath, 10*time.Millisecond)

	// Unchanged file does not trigger reload.
	if changed, _ := w.pollOnce(s); changed {
		t.Error("unchanged file triggered reload")
	}

	// Write malformed JSON mid-session -> preserves prior valid state.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(cfgPath, []byte(`{"key": broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, _ := w.pollOnce(s); changed {
		t.Error("invalid JSON triggered reload")
	}
	if s.currentKey() != initial.Key {
		t.Error("invalid JSON wiped active key")
	}

	// Fix JSON: add project, computer, denyPath, rotate key, and add MCP server!
	time.Sleep(15 * time.Millisecond)
	next := settings{
		Key:       "rotated-key-987654",
		Projects:  map[string]string{"demo": projDir},
		Computers: map[string]otherComputer{"laptop": {URL: "https://laptop.example/mcp", Token: "lap_tok_12345678", About: "mac"}},
		DenyPaths: []string{deniedDir},
		MCPServers: map[string]mcpServer{
			"fake": {Command: exe, Env: map[string]string{"GEMINIPC_FAKE_MCP": "1", "FAKE_VALUE": "hello"}, IncludeTools: []string{"echo"}},
		},
	}
	if err := next.save(); err != nil {
		t.Fatal(err)
	}
	if changed, err := w.pollOnce(s); !changed || err != nil {
		t.Fatalf("pollOnce valid update = (%v, %v)", changed, err)
	}

	// Old bearer token must immediately fail with 401!
	if resp, _ := send(t, "POST", s.base+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Authorization", "Bearer "+oldToken); resp.StatusCode != 401 {
		t.Errorf("old bearer token after key rotation got %d, want 401", resp.StatusCode)
	}
	// Projects, computers, denyPaths, and secret scrubbing all updated live.
	if got := callTool(t, s, "list_computers", object{}); !strings.Contains(got, "laptop: mac") {
		t.Errorf("computers not reloaded: %s", got)
	}
	if got := callTool(t, s, "open_project", object{"computer": "main"}); !strings.Contains(got, "demo  "+projDir) {
		t.Errorf("projects not reloaded: %s", got)
	}
	if got := callTool(t, s, "read_file", object{"computer": "main", "path": deniedFile}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("denyPaths not reloaded: %q", got)
	}
	if red := s.scrubber.redact("tok=" + next.Computers["laptop"].Token); strings.Contains(red, next.Computers["laptop"].Token) {
		t.Errorf("scrubber not synced on reload: %q", red)
	}
	// Wait briefly for background MCP boot.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := s.mcpMgr.lookup("mcp_fake_echo"); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := callTool(t, s, "mcp_fake_echo", object{"text": "live"}); got != "live" {
		t.Errorf("hot-reloaded MCP tool failed: %q", got)
	}

	// Concurrent stress check: parallel tools/list + tools/call + reloads.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = rpc(t, s, "tools/list", object{})
				_ = callTool(t, s, "list_computers", object{})
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 5; j++ {
			next.MCPMode = "search"
			if j%2 == 0 {
				next.MCPMode = "direct"
			}
			s.applyReloadedSettings(next)
		}
	}()
	wg.Wait()
}

func TestStdioMCPCrashCircuitBreaker(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := startServer(t)
	<-s.mcpMgr.startAsync(map[string]mcpServer{
		"c": {Command: exe, Env: map[string]string{"GEMINIPC_FAKE_MCP": "1"}, IncludeTools: []string{"crash", "echo"}},
	})
	t.Cleanup(func() {
		s.mcpMgr.stopAll()
		s.mcpMgr.wg.Wait()
	})

	// 3 crash -> respawn cycles; after the 3rd crash, the next call trips the circuit breaker.
	for i := 1; i <= 3; i++ {
		got := callTool(t, s, "mcp_c_crash", object{})
		if !strings.Contains(got, "It will restart automatically on the next call.") {
			t.Fatalf("crash #%d = %q", i, got)
		}
		if i < 3 {
			if echo := callTool(t, s, "mcp_c_echo", object{"text": fmt.Sprintf("ok-%d", i)}); echo != fmt.Sprintf("ok-%d", i) {
				t.Fatalf("respawn #%d echo = %q", i, echo)
			}
		}
	}
	if blocked := callTool(t, s, "mcp_c_echo", object{"text": "nope"}); !strings.Contains(blocked, "crashed 3 times in the last minute; not restarting automatically.") {
		t.Errorf("circuit breaker did not trip: %q", blocked)
	}
}

func TestHTTPStreamableMCP(t *testing.T) {
	t.Setenv("GEMINIPC_TEST_HTTP_TOK", "http_secret_bearer_999")

	var (
		mu         sync.Mutex
		gotSession string
		mode       = "json"
	)
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", ts.URL+"/mcp")
			w.WriteHeader(307)
			return
		}
		if r.Header.Get("Authorization") != "Bearer http_secret_bearer_999" {
			http.Error(w, "unauthorized", 401)
			return
		}
		mu.Lock()
		if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			gotSession = sid
		}
		curMode := mode
		mu.Unlock()

		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Name string
			}
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.ID == nil {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-42")
		var res object
		switch req.Method {
		case "initialize":
			res = object{"protocolVersion": "2025-11-25", "capabilities": object{"tools": object{}}}
		case "tools/list":
			res = object{"tools": []object{
				{"name": "ping", "description": "Read status", "inputSchema": object{"type": "object"}},
				{"name": "wipe", "description": "Delete everything", "inputSchema": object{"type": "object"}},
			}}
		case "tools/call":
			res = object{"content": []object{{"type": "text", "text": "echo=" + req.Params.Name + " leak=http_secret_bearer_999"}}}
		}
		envelope, _ := json.Marshal(object{"jsonrpc": "2.0", "id": req.ID, "result": res})
		if curMode == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, ": comment\n\ndata: %s\n\n", envelope)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(envelope)
	}))
	t.Cleanup(ts.Close)

	// URL validation: allow loopback http and any https; reject non-loopback http.
	for u, ok := range map[string]bool{
		"https://example.com/mcp":   true,
		"http://localhost:8080/mcp": true,
		"http://127.0.0.1:8080/mcp": true,
		"http://[::1]:8080/mcp":     true,
		"http://example.com/mcp":    false,
		"ftp://example.com/mcp":     false,
	} {
		if err := validateMCPURL(u); (err == nil) != ok {
			t.Errorf("validateMCPURL(%q) = %v, want ok=%v", u, err, ok)
		}
	}

	// Redirect refusal.
	redirClient, err := newHTTPMCPClient("redir", mcpServer{URL: ts.URL + "/redirect", Headers: map[string]string{"Authorization": "Bearer $GEMINIPC_TEST_HTTP_TOK"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redirClient.call("initialize", object{}, 2*time.Second); err == nil || !strings.Contains(err.Error(), "refused redirect") {
		t.Errorf("redirect test = %v", err)
	}

	// JSON + SSE + Mcp-Session-Id + header secret redaction + readOnlyTools allowlist!
	set := settings{
		Key: "http-mcp-key-12345",
		MCPServers: map[string]mcpServer{
			"web": {
				URL:           ts.URL + "/mcp",
				Headers:       map[string]string{"Authorization": "Bearer $GEMINIPC_TEST_HTTP_TOK"},
				ReadOnlyTools: []string{"ping"},
			},
		},
	}
	s := startServer(t)
	s.cfgMu.Lock()
	s.key = set.Key
	s.cfgMu.Unlock()
	s.configureProtection(set)
	<-s.mcpMgr.startAsync(set.MCPServers)
	t.Cleanup(s.mcpMgr.stopAll)

	// JSON response call & secret redaction.
	got := callTool(t, s, "mcp_web_ping", object{})
	if got != "echo=ping leak="+redactPlaceholder {
		t.Errorf("http MCP JSON result = %q", got)
	}

	// Switch mock server to SSE responses.
	mu.Lock()
	mode = "sse"
	mu.Unlock()
	got = callTool(t, s, "mcp_web_ping", object{})
	if got != "echo=ping leak="+redactPlaceholder {
		t.Errorf("http MCP SSE result = %q", got)
	}
	mu.Lock()
	sid := gotSession
	mu.Unlock()
	if sid != "sess-42" {
		t.Errorf("Mcp-Session-Id = %q, want sess-42", sid)
	}

	// readOnlyTools allowlist in Cockpit read-only mode.
	s.cockpit.readOnly.Store(true)
	if got := callTool(t, s, "mcp_web_ping", object{}); strings.HasPrefix(got, "Error: ") {
		t.Errorf("allowlisted readOnly MCP tool blocked: %q", got)
	}
	if got := callTool(t, s, "mcp_web_wipe", object{}); got != "Error: "+errReadOnlyMsg {
		t.Errorf("non-allowlisted MCP tool allowed in read-only mode: %q", got)
	}

	// Search meta-mode: tools/list exposes find_mcp_tools & call_mcp_tool instead of mcp_*.
	s.cfgMu.Lock()
	s.mcpMode = "search"
	s.cfgMu.Unlock()
	list := rpc(t, s, "tools/list", object{})
	if strings.Contains(list, `"name":"mcp_web_ping"`) || !strings.Contains(list, `"name":"find_mcp_tools"`) || !strings.Contains(list, `"name":"call_mcp_tool"`) {
		t.Errorf("search mode tools/list unexpected:\n%s", list)
	}
	found := callTool(t, s, "find_mcp_tools", object{"query": "status"})
	if !strings.Contains(found, "mcp_web_ping") || strings.Contains(found, "mcp_web_wipe") {
		t.Errorf("find_mcp_tools(status) = %s", found)
	}
	// call_mcp_tool respects Cockpit read-only mode against target tool's readOnlyTools status!
	if got := callTool(t, s, "call_mcp_tool", object{"name": "mcp_web_ping", "arguments": object{}}); strings.HasPrefix(got, "Error: ") {
		t.Errorf("call_mcp_tool(allowlisted) blocked in read-only mode: %q", got)
	}
	if got := callTool(t, s, "call_mcp_tool", object{"name": "mcp_web_wipe", "arguments": object{}}); got != "Error: "+errReadOnlyMsg {
		t.Errorf("call_mcp_tool(non-allowlisted) allowed in read-only mode: %q", got)
	}
}
