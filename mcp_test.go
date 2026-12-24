package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// webMCP is an MCP server over HTTP whose answers a test can change. Each initialize starts a new session.
type webMCP struct {
	mu       sync.Mutex
	session  string        // the only one it knows
	starts   int           // how often it was initialized
	calls    int           // how often a tool ran
	delay    time.Duration // before each answer
	sessions bool
	gone     bool // every request gets a 404
	tools    string
	result   string
}

func (f *webMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var m struct {
		ID     json.RawMessage
		Method string
	}
	json.NewDecoder(r.Body).Decode(&m)
	f.mu.Lock()
	delay := f.delay
	f.mu.Unlock()
	if m.ID != nil {
		time.Sleep(delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone || f.sessions && m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != f.session {
		http.Error(w, "Session not found", 404)
		return
	}
	result := "{}"
	switch m.Method {
	case "initialize":
		f.starts++
		if f.sessions {
			f.session = strings.Repeat("s", f.starts)
			w.Header().Set("Mcp-Session-Id", f.session)
		}
	case "tools/list":
		result = `{"tools":` + f.tools + `}`
	case "tools/call":
		f.calls++
		result = f.result
	}
	if m.ID == nil {
		w.WriteHeader(202)
		return
	}
	reply(w, 200, object{"jsonrpc": "2.0", "id": m.ID, "result": json.RawMessage(result)})
}

func (f *webMCP) count() (starts, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.calls
}

func (f *webMCP) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// startWebMCP starts geminipc with f as its MCP server web, which has a tool named do.
func startWebMCP(t *testing.T, f *webMCP) *server {
	t.Helper()
	if f.tools == "" {
		f.tools = `[{"name":"do","inputSchema":{"type":"object"}}]`
	}
	if f.result == "" {
		f.result = `{"content":[{"type":"text","text":"done"}]}`
	}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	s := startServer(t)
	<-s.mcpMgr.startAsync(map[string]mcpServer{"web": {URL: ts.URL}})
	t.Cleanup(s.mcpMgr.stopAll)
	return s
}

func TestWebMCPRestart(t *testing.T) {
	f := &webMCP{sessions: true}
	s := startWebMCP(t, f)
	if got := callTool(t, s, "mcp_web_do", nil); got != "done" {
		t.Fatalf("before the restart: %q", got)
	}
	f.set(func() { f.session = "restarted" })
	if got := callTool(t, s, "mcp_web_do", nil); !strings.Contains(got, "not repeated") {
		t.Errorf("the first call after the restart: %q", got)
	}
	if starts, calls := f.count(); starts != 1 || calls != 1 {
		t.Errorf("after the refused call: %d starts, %d calls", starts, calls)
	}
	got := callTool(t, s, "mcp_web_do", nil)
	if starts, calls := f.count(); got != "done" || starts != 2 || calls != 2 {
		t.Errorf("the next call: %q, %d starts, %d calls", got, starts, calls)
	}
}

func TestWebMCPWrongAddress(t *testing.T) {
	f := &webMCP{}
	s := startWebMCP(t, f)
	f.set(func() { f.gone = true })
	for range mcpMaxCrashes + 1 {
		if got := callTool(t, s, "mcp_web_do", nil); !strings.Contains(got, "HTTP 404") || !strings.Contains(got, "url") {
			t.Errorf("got %q", got)
		}
	}
	if starts, _ := f.count(); starts != 1 {
		t.Errorf("connected %d times", starts)
	}
}

// A server that never ran is not started again, so nothing may promise that.
func TestMCPServerThatCannotStart(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	m := newMCPManager()
	func() {
		old := os.Stdout
		os.Stdout = w
		defer func() { os.Stdout = old }()
		<-m.startAsync(map[string]mcpServer{"ends": {Command: exe, Args: []string{"-test.run=^$"}}})
	}()
	w.Close()
	got, _ := io.ReadAll(r)
	if !strings.Contains(string(got), "MCP server ends did not start: ends stopped (exit code 0)") ||
		strings.Contains(string(got), "automatically") || !strings.Contains(string(got), "restart geminipc") {
		t.Errorf("got %s", got)
	}
}

// Starting a server again counts toward the wait, for the call that starts it and for others.
func TestMCPRestartCountsTowardTheWait(t *testing.T) {
	setWaits(t, askWait, askQuiet, 300*time.Millisecond)
	f := &webMCP{sessions: true}
	s := startWebMCP(t, f)
	f.set(func() { f.session = "restarted" })
	callTool(t, s, "mcp_web_do", nil)
	f.set(func() { f.delay = 200 * time.Millisecond }) // two answers to start, one to run the tool

	tool, _ := s.lookupMCPTool("mcp_web_do")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			began := time.Now()
			res := tool.call(nil, maxWait)
			if took := time.Since(began); took > 390*time.Millisecond || !mcpResultIsError(res) {
				t.Errorf("after %s: %s", took, res)
			}
		})
	}
	wg.Wait()
	if _, calls := f.count(); calls != 0 {
		t.Errorf("the tool ran %d times", calls)
	}
	f.set(func() { f.delay = 0 })
	if got := callTool(t, s, "mcp_web_do", nil); got != "done" {
		t.Errorf("with a fast start: %q", got)
	}

	// no time left, such as after a long question
	_, before := f.count()
	if res := tool.call(nil, 0); !mcpResultIsError(res) {
		t.Errorf("with no time: %s", res)
	}
	time.Sleep(50 * time.Millisecond)
	if _, calls := f.count(); calls != before {
		t.Error("the tool ran with no time left")
	}
}

func TestMCPResultText(t *testing.T) {
	s := newServer("", "test")
	s.scrubber.addDynamic("hunter2hunter2")
	s.scrubber.addDynamic("first line\nsecond line")
	t.Cleanup(s.spillover.cleanup)
	const image = `{"type":"image","mimeType":"image/png","data":"iVBORw0KGgo="}`
	const resource = `{"type":"resource","resource":{"uri":"file:///a","text":"in a resource"}}`
	const attached = "[1 image is attached, but it may not arrive]"
	text := func(s string) string {
		data, _ := json.Marshal(object{"type": "text", "text": s})
		return string(data)
	}
	for name, step := range map[string]struct {
		result string
		text   string // of the first block; none when empty
		others int    // blocks after it
	}{
		"one text":                  {`{"content":[` + text("a") + `]}`, "a", 0},
		"two texts":                 {`{"content":[` + text("a") + `,` + text("b") + `]}`, "a\nb", 0},
		"own line ends":             {`{"content":[` + text("a\n") + `,` + text("b\n") + `]}`, "a\nb\n", 0},
		"empty text":                {`{"content":[` + text("") + `]}`, "", 0},
		"text around an image":      {`{"content":[` + text("a") + `,` + image + `,` + text("b") + `]}`, "a\nb\n" + attached, 1},
		"only an image":             {`{"content":[` + image + `]}`, attached, 1},
		"two images":                {`{"content":[` + image + `,` + image + `]}`, "[2 images are attached, but they may not arrive]", 2},
		"a resource first":          {`{"content":[` + resource + `,` + text("a") + `]}`, "a", 1},
		"only a resource":           {`{"content":[` + resource + `]}`, "", 1},
		"only structured":           {`{"structuredContent":{"id":9007199254740993,"b":"<x>"}}`, `{"b":"<x>","id":9007199254740993}`, 0},
		"structured, empty list":    {`{"content":[],"structuredContent":{"a":1}}`, `{"a":1}`, 0},
		"structured, empty text":    {`{"content":[` + text(" ") + `],"structuredContent":{"a":1}}`, `{"a":1}`, 0},
		"structured and an image":   {`{"content":[` + image + `],"structuredContent":{"a":1}}`, `{"a":1}` + "\n" + attached, 1},
		"structured and a resource": {`{"content":[` + resource + `],"structuredContent":{"a":1}}`, `{"a":1}`, 1},
		"structured and text":       {`{"content":[` + text("a") + `],"structuredContent":{"a":1}}`, "a", 0},
		"no structured":             {`{"content":null,"structuredContent":null}`, "", 0},
		"split secret":              {`{"content":[` + text("x hunter2") + `,` + text("hunter2 y") + `]}`, "x " + redactPlaceholder + " y", 0},
		"secret in many parts":      {`{"content":[` + text("x hunt") + `,` + text("er2hu") + `,` + text("") + `,` + text("nter2") + `,` + text("y") + `]}`, "x " + redactPlaceholder + "\ny", 0},
		"secret around an image":    {`{"content":[` + text("hunter2") + `,` + image + `,` + text("hunter2") + `]}`, redactPlaceholder + "\n" + attached, 1},
		"secret once joined":        {`{"content":[` + text("first line") + `,` + text("second line") + `]}`, redactPlaceholder, 0},
		"structured secret":         {`{"structuredContent":{"a":"hunter2hunter2"}}`, `{"a":"` + redactPlaceholder + `"}`, 0},
	} {
		for _, isError := range []bool{false, true} {
			raw := step.result
			if isError {
				raw = strings.TrimSuffix(raw, "}") + `,"isError":true}`
			}
			got := s.finishMCPResult(json.RawMessage(raw))
			if mcpResultIsError(got) != isError {
				t.Errorf("%s: isError was changed: %s", name, got)
			}
			first, others := resultText(t, got)
			if first != step.text || others != step.others {
				t.Errorf("%s: %q and %d others, want %q and %d", name, first, others, step.text, step.others)
			}
			first, others = resultText(t, prependMCPNote(got, "stop"))
			if want := formatSteerNote("stop") + step.text; strings.TrimSpace(first) != strings.TrimSpace(want) || others != step.others {
				t.Errorf("%s: with a note %q and %d others, want %q and %d", name, first, others, want, step.others)
			}
		}
	}

	// one limit for all the text, and the whole text without the secret in the file
	half := strings.Repeat("x", shortenLimit/2)
	first, _ := resultText(t, s.finishMCPResult(json.RawMessage(`{"content":[`+text(half+"hunter2")+`,`+text("hunter2"+half)+`,`+image+`]}`)))
	if len(first) > shortenLimit+500 || !strings.Contains(first, "bytes cut") || !strings.Contains(first, attached) {
		t.Errorf("not shortened: %d bytes, %q", len(first), first[max(0, len(first)-300):])
	}
	_, path, _ := strings.Cut(first, "[full output saved to ")
	path, _, _ = strings.Cut(path, ";")
	if saved, err := os.ReadFile(path); err != nil || !strings.HasPrefix(string(saved), half+redactPlaceholder+half) {
		t.Errorf("the saved file: %v, %d bytes", err, len(saved))
	}
}

// resultText returns the text of the first block and how many other blocks follow. No other block may be text.
func resultText(t *testing.T, res any) (string, int) {
	t.Helper()
	data, _ := json.Marshal(res)
	var result struct {
		Content []struct{ Type, Text string }
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	first, others := "", 0
	for i, block := range result.Content {
		switch {
		case block.Type != "text":
			others++
		case i > 0:
			t.Errorf("more than one text, or not first: %s", data)
		default:
			first = block.Text
		}
	}
	return first, others
}
