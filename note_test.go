package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// callDropped sends a tool call whose connection drops while the answer is sent.
func callDropped(t *testing.T, s *server, name string, args object, meanwhile func()) {
	t.Helper()
	body, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{"name": name, "arguments": args}})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(ctx, "POST", "/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.accessToken())
	w := httptest.NewRecorder()
	s.mcp(cancelOnWrite{w, func() { meanwhile(); cancel() }}, req)
	if !strings.Contains(w.Body.String(), "Note from user at terminal: first") {
		t.Fatalf("the lost answer had no note: %s", w.Body)
	}
}

func TestNoteSurvivesADroppedConnection(t *testing.T) {
	s := startServer(t)
	tool := mcpTool{serverName: "x", name: "echo", about: object{"name": "mcp_x_echo", "description": "echo", "inputSchema": object{"type": "object"}}}
	s.mcpTools = map[string]mcpTool{"mcp_x_echo": tool}
	log := logged(t)
	has := func(note string) bool {
		return strings.Contains(callTool(t, s, "list_jobs", object{}), "Note from user at terminal: "+note+"]")
	}
	for name, args := range map[string]object{
		"list_jobs":      {},
		"find_mcp_tools": {"query": "echo"},
		"mcp_x_echo":     {},
		"call_mcp_tool":  {"name": "mcp_x_echo", "arguments": object{}},
	} {
		t.Run(name, func(t *testing.T) {
			s.cockpit.setNote("first")
			callDropped(t, s, name, args, func() {})
			if !has("first") {
				t.Error("the note is lost")
			}
			if has("first") {
				t.Error("delivered twice")
			}

			s.cockpit.setNote("first")
			callDropped(t, s, name, args, func() { s.cockpit.setNote("second") })
			if !has("second") || has("first") {
				t.Error("the lost note replaced a newer one")
			}

			s.cockpit.setNote("first")
			callDropped(t, s, name, args, func() { s.cockpit.setNote("second"); has("second") })
			if has("first") {
				t.Error("came after a newer one")
			}
		})
	}
	if !strings.Contains(log(), "NOTE not delivered") {
		t.Error("the window does not say that it will be sent again")
	}
}
