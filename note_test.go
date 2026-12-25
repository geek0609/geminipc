package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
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
	for _, line := range []string{"It goes with the next tool call", "because you wrote a newer one"} {
		if !strings.Contains(log(), line) {
			t.Errorf("the window does not say: %s", line)
		}
	}
}

func TestNoteWithAResultWithoutContent(t *testing.T) {
	res, _ := prependMCPNote(json.RawMessage(`{"structuredContent":{"a":1}}`), "hello").(json.RawMessage)
	if !strings.Contains(string(res), "Note from user at terminal: hello") || !strings.Contains(string(res), `"a":1`) {
		t.Errorf("%s", res)
	}
}

// With several calls at once and dropped connections, each note arrives once and in order.
func TestNotesWithSeveralCalls(t *testing.T) {
	s := startServer(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`
	arrived := make(chan string, 1000)
	call := func(drop bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, "POST", "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.accessToken())
		w := httptest.NewRecorder()
		if drop {
			s.mcp(cancelOnWrite{w, cancel}, req)
			return
		}
		s.mcp(w, req)
		if _, rest, ok := strings.Cut(w.Body.String(), "Note from user at terminal: "); ok {
			note, _, _ := strings.Cut(rest, "]")
			arrived <- note
		}
	}
	for i := range 50 {
		want := fmt.Sprintf("note %d", i)
		s.cockpit.setNote(want)
		var calls sync.WaitGroup
		for n := range 8 {
			calls.Go(func() { call(n%2 == 0) })
		}
		calls.Wait()
		call(false) // when each of the others came while a dropped one had the note
		if len(arrived) != 1 {
			t.Fatalf("%s arrived %d times", want, len(arrived))
		}
		if got := <-arrived; got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}
