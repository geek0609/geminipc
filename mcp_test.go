package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// webMCP is an MCP server over HTTP whose answers a test can change. Each initialize starts a new session.
type webMCP struct {
	mu       sync.Mutex
	session  string // the only one it knows
	starts   int    // how often it was initialized
	calls    int    // how often a tool ran
	stuck    string // the method it doesn't answer
	sessions bool
	gone     bool   // every request gets a 404
	unknown  string // the answer to an unknown session, with status 400 instead of 404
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
	stuck := f.stuck == m.Method
	f.mu.Unlock()
	if stuck {
		<-r.Context().Done()
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone || f.sessions && m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != f.session {
		if f.unknown != "" {
			http.Error(w, f.unknown, 400)
			return
		}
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

// Starting a server again counts toward the wait, whichever step takes too long, for the call that starts it and for others.
func TestMCPRestartCountsTowardTheWait(t *testing.T) {
	for _, step := range []string{"initialize", "notifications/initialized", "tools/list", "tools/call"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			f := &webMCP{sessions: true}
			s := startWebMCP(t, f)
			f.set(func() { f.session = "restarted" })
			callTool(t, s, "mcp_web_do", nil)
			f.set(func() { f.stuck = step })

			tool, _ := s.lookupMCPTool("mcp_web_do")
			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					began := time.Now()
					res := tool.call(nil, time.Second)
					// the old limits of single steps were 5 seconds and more
					if took := time.Since(began); took > 4*time.Second || !mcpResultIsError(res) {
						t.Errorf("after %s: %s", took, res)
					}
				})
			}
			wg.Wait()
			if _, calls := f.count(); calls != 0 {
				t.Errorf("the tool ran %d times", calls)
			}
			f.set(func() { f.stuck = "" })
			if got := callTool(t, s, "mcp_web_do", nil); got != "done" {
				t.Errorf("once it answers again: %q", got)
			}

			// no time left, such as after a long question
			if res := tool.call(nil, 0); !mcpResultIsError(res) {
				t.Errorf("with no time: %s", res)
			}
			f.set(func() { f.session = "restarted" })
			callTool(t, s, "mcp_web_do", nil)
			starts, before := f.count()
			if res := tool.call(nil, 0); !mcpResultIsError(res) {
				t.Errorf("with no time to start: %s", res)
			}
			time.Sleep(50 * time.Millisecond)
			if now, calls := f.count(); calls != before || now != starts {
				t.Error("the server was started or the tool ran with no time left")
			}
		})
	}
}

// Servers made after the example of the TypeScript SDK answer 400 to a session they don't know.
func TestWebMCPRestartWith400(t *testing.T) {
	for body, again := range map[string]bool{
		`{"error":{"message":"Bad Request: No valid session ID provided"}}`: true,
		`{"error":{"message":"Bad Request: Server not initialized"}}`:       true,
		`{"error":{"message":"Bad Request: text is missing"}}`:              false,
	} {
		f := &webMCP{sessions: true, unknown: body}
		s := startWebMCP(t, f)
		f.set(func() { f.session = "restarted" })
		first, second := callTool(t, s, "mcp_web_do", nil), callTool(t, s, "mcp_web_do", nil)
		starts, calls := f.count()
		if strings.Contains(first, "not repeated") != again || (second == "done") != again || (starts == 2) != again || (calls == 1) != again {
			t.Errorf("%s: %q, then %q, %d starts, %d calls", body, first, second, starts, calls)
		}
	}
}

// Whatever happens to the connection, no call may run twice, and one that says it worked ran.
func TestWebMCPCallsRunOnce(t *testing.T) {
	var mu sync.Mutex
	session, starts, seen := 0, 0, 0
	ran := map[string]int{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct{ Arguments struct{ Call string } }
		}
		json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		defer mu.Unlock()
		if m.Method == "initialize" {
			session++
			starts++
			w.Header().Set("Mcp-Session-Id", fmt.Sprint(session))
			reply(w, 200, object{"jsonrpc": "2.0", "id": m.ID, "result": object{}})
			return
		}
		if r.Header.Get("Mcp-Session-Id") != fmt.Sprint(session) {
			http.Error(w, "Session not found", 404)
			return
		}
		switch m.Method {
		case "tools/list":
			reply(w, 200, object{"jsonrpc": "2.0", "id": m.ID, "result": json.RawMessage(`{"tools":[{"name":"do"}]}`)})
		case "tools/call":
			seen++
			if seen == 40 || seen == 80 { // the server is restarted
				session++
				http.Error(w, "Session not found", 404)
				return
			}
			ran[m.Params.Arguments.Call]++
			if seen%5 == 0 { // the connection breaks after the tool ran
				panic(http.ErrAbortHandler)
			}
			result := object{"jsonrpc": "2.0", "id": m.ID, "result": object{"content": []object{{"type": "text", "text": "done"}}}}
			if seen%7 == 0 { // the answer arrives, but the stream never ends properly
				data, _ := json.Marshal(result)
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Content-Length", "100000")
				fmt.Fprintf(w, "data: %s\n\n", data)
				return
			}
			reply(w, 200, result)
		}
	}))
	defer ts.Close()
	s := startServer(t)
	<-s.mcpMgr.startAsync(map[string]mcpServer{"web": {URL: ts.URL}})
	defer s.mcpMgr.stopAll()

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			for j := range 20 {
				call := fmt.Sprintf("%d-%d", i, j)
				got := callTool(t, s, "mcp_web_do", object{"call": call})
				mu.Lock()
				times := ran[call]
				mu.Unlock()
				switch {
				case got == "done" && times == 1:
				case strings.Contains(got, "may have done part of the work") && times == 1:
				case strings.Contains(got, "not repeated") && times == 0:
				case strings.Contains(got, "was not called") && times == 0:
				default:
					t.Errorf("call %s ran %d times: %q", call, times, got)
				}
			}
		})
	}
	wg.Wait()
	if starts != 3 {
		t.Errorf("connected %d times", starts)
	}
}

// The address can have a key in it, so errors leave it out.
func TestWebMCPErrorsHideTheAddress(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	ts.Close()
	c, err := newHTTPMCPClient("web", mcpServer{URL: ts.URL + "/?key=abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.call("tools/call", nil, 10*time.Second); err == nil || strings.Contains(err.Error(), "abcdef") || !strings.Contains(err.Error(), "web is not reachable") {
		t.Errorf("got %v", err)
	}
}

// A late error from the old connection is not another crash, or the server would soon not be started any more.
func TestMCPOldCrashNotCountedAgain(t *testing.T) {
	a, b := &httpMCPClient{}, &httpMCPClient{}
	h := &mcpHandle{transport: a}
	h.recordCrashLocked(a, time.Now())
	h.transport = b
	h.recordCrashLocked(b, time.Now())
	h.recordCrashLocked(a, time.Now())
	h.recordCrashLocked(b, time.Now())
	if len(h.crashes) != 2 {
		t.Errorf("counted %d crashes", len(h.crashes))
	}
}

// A program that doesn't read its input fills the pipe, which must not hold up the start for ever.
func TestStdioMCPNotifyIsNotBlocked(t *testing.T) {
	r, w := io.Pipe() // nobody reads it
	defer r.Close()
	c := &mcpClient{stdin: w, out: &job{done: make(chan struct{})}}
	done := make(chan struct{})
	go func() {
		c.notify("notifications/initialized", nil, 10*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("still waiting")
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
		"content is a text":         {`{"content":"a hunter2hunter2"}`, "a " + redactPlaceholder, 0},
		"content is one block":      {`{"content":` + text("a") + `}`, "a", 0},
		"content isn't blocks":      {`{"content":[null,"a",{"x":1},["hunter2hunter2"]]}`, "null\na\n[\"" + redactPlaceholder + "\"]", 1},
		"two secrets in a row":      {`{"content":[` + text("hunter2") + `,` + text("hunter2hunter2") + `,` + text("hunter2") + `]}`, redactPlaceholder + redactPlaceholder, 0},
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

func TestMCPSchemaRefs(t *testing.T) {
	for name, step := range map[string][2]string{
		"plain":              {fakeSchema, fakeSchema},
		"null":               {`null`, `{"type":"object"}`},
		"not an object":      {`true`, `{"type":"object"}`},
		"wrong type":         {`{"type":["object","null"]}`, `{"type":"object"}`},
		"loop with types":    {`{"properties":{"n":{"$ref":"#/$defs/N"}},"$defs":{"N":{"type":["object","null"],"properties":{"next":{"$ref":"#/$defs/N"}}}}}`, `{"type":"object","properties":{"n":{"type":["object","null"],"properties":{"next":{"type":["object","null"]}}}}}`},
		"defs in defs":       {`{"properties":{"a":{"$ref":"#/$defs/A/$defs/B"}},"$defs":{"A":{"$defs":{"B":{"type":"string"}}}}}`, `{"type":"object","properties":{"a":{"type":"string"}}}`},
		"Pydantic's union":   {`{"properties":{"p":{"discriminator":{"mapping":{"cat":"#/$defs/Cat"},"propertyName":"kind"},"oneOf":[{"$ref":"#/$defs/Cat"}]},"discriminator":{"type":"string"}},"$defs":{"Cat":{"type":"object","properties":{"kind":{"const":"cat"}}}}}`, `{"type":"object","properties":{"p":{"oneOf":[{"type":"object","properties":{"kind":{"const":"cat"}}}]},"discriminator":{"type":"string"}}}`},
		"no type":            {`{"$schema":"x"}`, `{"type":"object"}`},
		"definition":         {`{"type":"object","properties":{"a":{"$ref":"#/$defs/A"}},"$defs":{"A":{"type":"string"}}}`, `{"type":"object","properties":{"a":{"type":"string"}}}`},
		"at the top":         {`{"$ref":"#/definitions/A","definitions":{"A":{"type":"object","required":["x"]}}}`, `{"type":"object","required":["x"]}`},
		"in lists":           {`{"type":"object","anyOf":[{"$ref":"#/$defs/A"}],"properties":{"l":{"items":{"$ref":"#/$defs/A"}}},"$defs":{"A":{"const":1}}}`, `{"type":"object","anyOf":[{"const":1}],"properties":{"l":{"items":{"const":1}}}}`},
		"one after another":  {`{"type":"object","not":{"$ref":"#/$defs/A"},"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"type":"null"}}}`, `{"type":"object","not":{"type":"null"}}`},
		"to a property":      {`{"type":"object","properties":{"a":{"enum":[1]},"b":{"$ref":"#/properties/a"}}}`, `{"type":"object","properties":{"a":{"enum":[1]},"b":{"enum":[1]}}}`},
		"into a list":        {`{"type":"object","anyOf":[{"enum":[1]},{"$ref":"#/anyOf/0"}]}`, `{"type":"object","anyOf":[{"enum":[1]},{"enum":[1]}]}`},
		"names with slashes": {`{"type":"object","properties":{"a/b":{"enum":[1]},"m~n":{"enum":[2]},"x":{"$ref":"#/properties/a~1b"},"y":{"$ref":"#/properties/m~0n"}, "z":{"$ref":"#/properties/a%7E1b"}}}`, `{"type":"object","properties":{"a/b":{"enum":[1]},"m~n":{"enum":[2]},"x":{"enum":[1]},"y":{"enum":[2]},"z":{"enum":[1]}}}`},
		"named like keys":    {`{"type":"object","properties":{"$ref":{"type":"string"},"$defs":{"$ref":"#/properties/$ref"},"definitions":{}}}`, `{"type":"object","properties":{"$ref":{"type":"string"},"$defs":{"type":"string"},"definitions":{}}}`},
		"in values":          {`{"type":"object","default":{"$ref":"#/x"},"enum":[{"$ref":"#/x","$defs":1}]}`, `{"type":"object","default":{"$ref":"#/x"},"enum":[{"$ref":"#/x","$defs":1}]}`},
		"with a description": {`{"type":"object","properties":{"a":{"$ref":"#/$defs/A","description":"mine","default":1}},"$defs":{"A":{"type":"string","description":"its"}}}`, `{"type":"object","properties":{"a":{"type":"string","description":"mine","default":1}}}`},
		"with other rules":   {`{"type":"object","properties":{"a":{"$ref":"#/$defs/A","required":["y"],"title":"t"}},"$defs":{"A":{"type":"object","required":["x"]}}}`, `{"type":"object","properties":{"a":{"allOf":[{"type":"object","required":["x"]}],"required":["y"],"title":"t"}}}`},
		"with its own allOf": {`{"type":"object","properties":{"a":{"$ref":"#/$defs/A","allOf":[{"minLength":2}]}},"$defs":{"A":{"allOf":[{"maxLength":3}]}}}`, `{"type":"object","properties":{"a":{"allOf":[{"allOf":[{"maxLength":3}]},{"minLength":2}]}}}`},
		"loop":               {`{"type":"object","properties":{"n":{"$ref":"#/$defs/N"}},"$defs":{"N":{"type":"object","properties":{"next":{"$ref":"#/$defs/N","description":"d"}}}}}`, `{"type":"object","properties":{"n":{"type":"object","properties":{"next":{"type":"object","description":"d"}}}}}`},
		"loop to the top":    {`{"type":"object","properties":{"a":{"$ref":"#"}}}`, `{"type":"object","properties":{"a":{"type":"object"}}}`},
		"loop with itself":   {`{"$ref":"#/$defs/A","$defs":{"A":{"$ref":"#/$defs/A"}}}`, `{"type":"object"}`},
		"missing":            {`{"type":"object","properties":{"a":{"$ref":"#/$defs/A","title":"t"},"b":{"$ref":"#/type/x"},"c":{"$ref":"#/required/7"}},"required":[]}`, `{"type":"object","properties":{"a":{"title":"t"},"b":{},"c":{}},"required":[]}`},
		"other document":     {`{"type":"object","properties":{"a":{"$ref":"https://example.com/x#/$defs/A"},"b":{"$ref":"other.json"},"c":{"$ref":7}},"$defs":{"A":{"type":"string"}}}`, `{"type":"object","properties":{"a":{},"b":{},"c":{}}}`},
		"true and false":     {`{"type":"object","properties":{"a":{"$ref":"#/$defs/T"},"b":{"$ref":"#/$defs/F"},"c":true},"$defs":{"T":true,"F":false}}`, `{"type":"object","properties":{"a":{},"b":{"not":{}},"c":true}}`},
	} {
		var got, want any
		data, err := json.Marshal(toolSchema(json.RawMessage(step[0])))
		if err != nil || json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(step[1]), &want) != nil {
			t.Fatalf("%s: %s %v", name, data, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %s, want %s", name, data, step[1])
		}
	}
	if data, _ := json.Marshal(toolSchema(json.RawMessage(fakeSchema))); string(data) != fakeSchema {
		t.Errorf("a large number was changed: %s", data)
	}
	// without references, everything below the top stays as the server wrote it
	const plain = `{"properties":{"z":{"type":"string","description":"d"},"a":{"type":["integer","null"]}},"type":"object"}`
	if data, _ := json.Marshal(toolSchema(json.RawMessage(plain))); string(data) != plain {
		t.Errorf("changed without a reference: %s", data)
	}
}

// Schemas that grow without end are cut, and always in the same way, because Gemini caches them.
func TestMCPSchemaLimits(t *testing.T) {
	defs, all := object{}, object{}
	for i := range 12 { // each refers to all
		all[fmt.Sprint(i)] = object{"$ref": fmt.Sprintf("#/$defs/%d", i)}
	}
	for i := range 12 {
		defs[fmt.Sprint(i)] = object{"type": "object", "properties": all}
	}
	many := object{}
	for i := range 2000 {
		many[fmt.Sprint(i)] = object{"$ref": "#/$defs/N"}
	}
	big := object{"type": "string", "description": strings.Repeat("d", 3*maxRefBytes)}
	for name, step := range map[string]struct {
		schema object
		want   string
	}{
		"many loops": {object{"type": "object", "properties": all, "$defs": defs}, `"11":{"`},
		"long type":  {object{"properties": many, "$defs": object{"N": object{"type": strings.Repeat("k", 20000), "properties": many}}}, `"0":{`},
		"used once":  {object{"type": "object", "properties": object{"a": object{"$ref": "#/$defs/B"}}, "$defs": object{"B": big}}, `"dddd`},
	} {
		raw, _ := json.Marshal(step.schema)
		began := time.Now()
		got, _ := json.Marshal(toolSchema(raw))
		if took := time.Since(began); took > 10*time.Second || len(got) > 2*len(raw)+maxRefBytes || strings.Contains(string(got), `"$ref"`) || !strings.Contains(string(got), step.want) {
			t.Errorf("%s: %d bytes from %d after %s", name, len(got), len(raw), took)
		}
		for range 5 {
			if again, _ := json.Marshal(toolSchema(raw)); string(again) != string(got) {
				t.Errorf("%s: another result the second time", name)
			}
		}
	}
}

// MCP requires an input schema, so null could make Gemini refuse the whole list.
func TestMCPToolWithoutSchema(t *testing.T) {
	s := startWebMCP(t, &webMCP{tools: `[{"name":"none"},{"name":"null","inputSchema":null,"outputSchema":null},
		{"name":"ref","inputSchema":{"type":"object","properties":{"a":{"$ref":"#/$defs/A"}},"$defs":{"A":{"type":"string"}}},"outputSchema":{"$ref":"#/$defs/O","$defs":{"O":{"type":"object"}}}}]`})
	got := rpc(t, s, "tools/list", object{})
	if strings.Contains(got, `chema":null`) || strings.Contains(got, "$ref") || strings.Count(got, `"inputSchema":{"type":"object"}`) != 2 || strings.Count(got, `"outputSchema":{"type":"object"}`) != 1 {
		t.Errorf("got %s", got[strings.LastIndex(got, "recent_activity"):])
	}
}

// Joining many short texts has to stay fast, also with long secrets that nearly match.
func TestMCPManyTexts(t *testing.T) {
	var values []string
	for i := range 30 {
		values = append(values, strings.Repeat("a", 3000)+fmt.Sprint(i))
	}
	texts := slices.Repeat([]string{"a"}, 100000)
	began := time.Now()
	got := joinTexts(texts, secretSet{values: values})
	if took := time.Since(began); took > 10*time.Second || len(got) != 2*len(texts)-1 { // it took over 30 seconds
		t.Errorf("%d bytes after %s", len(got), took)
	}
}

// Schemas can be long, so ten of them may not fill the chat.
func TestFindMCPToolsIsShort(t *testing.T) {
	schema := fmt.Sprintf(`{"type":"object","description":"%s"}`, strings.Repeat("d", shortenLimit/2))
	var tools []string
	for i := range 6 {
		tools = append(tools, fmt.Sprintf(`{"name":"t%d","inputSchema":%s}`, i, schema))
	}
	s := startWebMCP(t, &webMCP{tools: "[" + strings.Join(tools, ",") + "]"})
	got, err := s.findMCPTools(json.RawMessage(`{"query":"web"}`))
	if err != nil || len(got) > 2*shortenLimit || !strings.Contains(got, "mcp_web_t1 ") || !strings.HasSuffix(got, "of 6 matches; narrow query or server]") {
		t.Errorf("%d bytes, %v: %s", len(got), err, got[max(0, len(got)-100):])
	}
}
