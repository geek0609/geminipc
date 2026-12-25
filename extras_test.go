package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// linkFolder makes a symlink, or a junction on Windows, where symlinks need a permission.
func linkFolder(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestAskNotifies(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	told := make(chan bool, 5)
	s.cockpit.notify = func(string) { told <- true }
	got := askToRun(t, s, deleteFolder(fullFolder(t)))
	select {
	case <-told:
	case <-time.After(5 * time.Second):
		t.Error("no notification")
	}
	press(s, "d")
	<-got
	if len(told) != 0 {
		t.Error("notified twice")
	}
}

func TestAskForMCPTools(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	s.applyReloadedSettings(settings{Key: "test key", AskInWindow: new(false)}) // the two settings are separate
	s.mcpTools = map[string]mcpTool{
		"mcp_x_send": {serverName: "x", name: "send", asks: true, about: object{"name": "mcp_x_send"}},
		"mcp_x_look": {serverName: "x", name: "look", about: object{"name": "mcp_x_look"}},
	}
	for _, step := range []struct {
		tool string
		args object
	}{{"mcp_x_send", object{"to": "bob"}}, {"call_mcp_tool", object{"name": "mcp_x_send", "arguments": object{"to": "bob"}}}} {
		for key, want := range map[string]string{"d": errAskRefused.Error(), "a": "MCP server is unavailable"} { // it has no server, so this error means it was called
			got := make(chan string, 1)
			go func() { got <- callTool(t, s, step.tool, step.args) }()
			eventually(t, "the question", func() bool { return shownText(s) != "" || len(got) > 0 })
			if text := shownText(s); !strings.Contains(text, `mcp_x_send {"to":"bob"}`) || strings.Contains(text, "folder:") {
				t.Errorf("question: %s", text)
			}
			press(s, key)
			if text := <-got; !strings.Contains(text, want) {
				t.Errorf("%s %s: %s", step.tool, key, text)
			}
		}
	}
	if text := callTool(t, s, "mcp_x_look", object{}); !strings.Contains(text, "unavailable") {
		t.Error(text)
	}
	s.skipAsk = true
	if text := callTool(t, s, "mcp_x_send", object{}); !strings.Contains(text, "unavailable") {
		t.Error(text)
	}
	if data, _ := json.Marshal(mcpServer{}); string(data) != "{}" {
		t.Errorf("%s", data)
	}
}

func TestActivityLog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s := startServer(t)
	path := filepath.Join(home, activityLogName)
	l := &fileLog{path: path, max: 2000, on: true}
	scrubber := newSecretScrubber()
	scrubber.setStatic([]string{"SUPER_SECRET_VALUE"})
	logScrubber.Store(scrubber)
	activityFile.Store(l)
	t.Cleanup(func() { logScrubber.Store(nil); activityFile.Store(nil); l.set(false) })
	read := func(name string) string { data, _ := os.ReadFile(name); return string(data) }

	callTool(t, s, "run_command", object{"command": "echo SUPER_SECRET_VALUE"})
	if text := read(path); !strings.Contains(text, "RUN  echo ") || strings.Contains(text, "SUPER_SECRET") {
		t.Errorf("log: %s", text)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	for _, p := range []string{path, path + ".1"} {
		if text := callTool(t, s, "read_file", object{"path": p}); text != "Error: "+errPathBlocked.Error() {
			t.Errorf("%s: %s", p, text)
		}
	}
	for range 100 {
		logf("%s", strings.Repeat("x", 100))
	}
	if now, old := len(read(path)), len(read(path+".1")); now == 0 || old == 0 || now > 2000 || old > 2000 {
		t.Errorf("sizes: %d and %d", now, old)
	}

	// a secret can be cut in half, or be split by a character that is removed later
	mcpTool{about: object{"name": "mcp_x_send"}}.call(json.RawMessage(`{"a":"`+strings.Repeat("x", 180)+`SUPER_SECRET_VALUE"}`), time.Second)
	logf("SUPER_\u200bSECRET_VALUE")
	if text := read(path) + read(path+".1"); strings.Contains(text, "SUPER") || !strings.Contains(text, "TOOL  mcp_x_send") {
		t.Errorf("part of a secret was kept: %s", text)
	}
	s.askUser(askTool, "mcp_x_delete {}", "", nil)
	if !strings.Contains(read(path), "in a terminal or to run the command themselves  mcp_x_delete\n") {
		t.Errorf("does not say which tool was not called: %s", read(path))
	}
	logf("%s", strings.Repeat("é\n", 5000))
	if now := read(path); len(now) > 2000 || !strings.HasSuffix(now, "[cut]\n") || !utf8.ValidString(now) {
		t.Errorf("a long entry takes %d bytes", len(now))
	}

	s.applyReloadedSettings(settings{Key: "test key", ActivityLog: new(false)})
	if !strings.Contains(read(path), "The activity log is off") {
		t.Error("turning it off is not in the log")
	}
	s.cockpit.inPrompt = true // keeps the lines for this test
	activeCockpit.Store(s.cockpit)
	s.applyReloadedSettings(settings{Key: "test key", ActivityLog: new(false), MCPMode: "search"})
	activeCockpit.Store(nil)
	if lines := strings.Join(s.cockpit.bufLogs, ""); strings.Contains(lines, "activity log") {
		t.Errorf("said again after another change: %s", lines)
	}
	before := read(path)
	logf("not kept")
	if read(path) != before {
		t.Error("written while off")
	}
	s.applyReloadedSettings(settings{Key: "test key"})
	logf("kept")
	if !strings.Contains(read(path), "kept") {
		t.Error("not turned on again")
	}
}

func TestImportMCPKeepsQuestions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := (settings{Key: "test key", MCPServers: map[string]mcpServer{
		"x":     {Command: "old", AskInWindow: true, ReadOnlyTools: []string{"look"}},
		"same":  {Command: "npx", Args: []string{"files"}, ReadOnlyTools: []string{"look"}},
		"args":  {Command: "npx", Args: []string{"files"}, ReadOnlyTools: []string{"look"}},
		"web":   {URL: "https://example.com/mcp", ReadOnlyTools: []string{"look"}},
		"moved": {URL: "https://example.com/mcp", ReadOnlyTools: []string{"look"}},
	}}).save(); err != nil {
		t.Fatal(err)
	}
	from := filepath.Join(home, "from.json")
	if err := os.WriteFile(from, []byte(`{"mcpServers":{"x":{"command":"new"},"y":{"command":"other"},
		"same":{"command":"npx","args":["files"],"env":{"A":"b"}},"args":{"command":"npx","args":["other"]},
		"web":{"httpUrl":"https://example.com/mcp"},"moved":{"url":"https://example.org/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	answer := filepath.Join(home, "answer")
	if err := os.WriteFile(answer, []byte(from+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(answer)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	stdin := os.Stdin
	os.Stdin = input
	defer func() { os.Stdin = stdin }()
	if err := importMCP(); err != nil {
		t.Fatal(err)
	}
	saved, err := readSettings()
	if x := saved.MCPServers["x"]; err != nil || x.Command != "new" || !x.AskInWindow || saved.MCPServers["y"].AskInWindow {
		t.Errorf("%+v %v", saved.MCPServers, err)
	}
	// Another program with the same name may not run tools without asking.
	for name, keep := range map[string]bool{"x": false, "same": true, "args": false, "web": true, "moved": false} {
		if got := saved.MCPServers[name].ReadOnlyTools; (len(got) == 1) != keep {
			t.Errorf("readOnlyTools of %s: %v", name, got)
		}
	}
}

// Copying a server again may not give Gemini more than before.
func TestMergeMCP(t *testing.T) {
	list := func(s string) []string { return strings.Fields(s) }
	web := "https://example.com/mcp"
	for name, step := range map[string]struct {
		old, file, want mcpServer
		notes           string // a part of what it says; nothing when empty
	}{
		"nothing changed":        {mcpServer{Command: "a", Env: map[string]string{"A": "1"}, IncludeTools: list("x"), ExcludeTools: list("y")}, mcpServer{Command: "a", Env: map[string]string{"A": "1"}, IncludeTools: list("x"), ExcludeTools: list("y")}, mcpServer{Command: "a", Env: map[string]string{"A": "1"}, IncludeTools: list("x"), ExcludeTools: list("y")}, ""},
		"excluded by the user":   {mcpServer{Command: "a", ExcludeTools: list("x y")}, mcpServer{Command: "a", ExcludeTools: list("y z")}, mcpServer{Command: "a", ExcludeTools: list("y z x")}, "kept the limits"},
		"included by the user":   {mcpServer{Command: "a", IncludeTools: list("x")}, mcpServer{Command: "a"}, mcpServer{Command: "a", IncludeTools: list("x")}, "kept the limits"},
		"both include":           {mcpServer{Command: "a", IncludeTools: list("x y")}, mcpServer{Command: "a", IncludeTools: list("y z")}, mcpServer{Command: "a", IncludeTools: list("y")}, "kept the limits"},
		"include others":         {mcpServer{Command: "a", IncludeTools: list("x")}, mcpServer{Command: "a", IncludeTools: list("z")}, mcpServer{Command: "a", IncludeTools: list("x")}, "kept the limits"},
		"the file includes less": {mcpServer{Command: "a", IncludeTools: list("x y")}, mcpServer{Command: "a", IncludeTools: list("y")}, mcpServer{Command: "a", IncludeTools: list("y")}, ""},
		"limits of another":      {mcpServer{Command: "a", ExcludeTools: list("x"), AskInWindow: true}, mcpServer{Command: "b"}, mcpServer{Command: "b", ExcludeTools: list("x"), AskInWindow: true}, "kept the limits"},
		"own env":                {mcpServer{Command: "a", Env: map[string]string{"READ_ONLY": "1", "TOKEN": "old"}}, mcpServer{Command: "a", Args: list("new"), Env: map[string]string{"TOKEN": "new"}}, mcpServer{Command: "a", Args: list("new"), Env: map[string]string{"READ_ONLY": "1", "TOKEN": "new"}}, "replaced TOKEN"},
		"only own env":           {mcpServer{Command: "a", Env: map[string]string{"READ_ONLY": "1"}}, mcpServer{Command: "a"}, mcpServer{Command: "a", Env: map[string]string{"READ_ONLY": "1"}}, "kept READ_ONLY"},
		"own headers":            {mcpServer{URL: web, Headers: map[string]string{"X-MCP-Readonly": "true", "authorization": "old"}}, mcpServer{URL: web, Headers: map[string]string{"Authorization": "new"}}, mcpServer{URL: web, Headers: map[string]string{"X-MCP-Readonly": "true", "Authorization": "new"}}, "kept X-MCP-Readonly"},
		"headers elsewhere":      {mcpServer{URL: web, Headers: map[string]string{"Authorization": "secret"}}, mcpServer{URL: "https://example.org"}, mcpServer{URL: "https://example.org"}, "removed Authorization"},
		"own folder":             {mcpServer{Command: "a", Cwd: "b", ReadOnlyTools: list("x")}, mcpServer{Command: "a"}, mcpServer{Command: "a", Cwd: "b", ReadOnlyTools: list("x")}, ""},
		"another folder":         {mcpServer{Command: "a", Cwd: "b", ReadOnlyTools: list("x")}, mcpServer{Command: "a", Cwd: "c"}, mcpServer{Command: "a", Cwd: "c"}, "removed its readOnlyTools"},
		"the file adds readOnly": {mcpServer{Command: "a", ReadOnlyTools: list("x")}, mcpServer{Command: "a", ReadOnlyTools: list("x wipe")}, mcpServer{Command: "a", ReadOnlyTools: list("x")}, "didn't copy"},
	} {
		got, notes := mergeMCP(step.old, step.file)
		said := strings.Join(notes, "\n")
		if !reflect.DeepEqual(got, step.want) || (step.notes == "") != (said == "") || !strings.Contains(said, step.notes) {
			t.Errorf("%s: %+v, said %q", name, got, said)
		}
		if strings.Contains(said, "secret") {
			t.Errorf("%s: a value was shown: %s", name, said)
		}
	}
}
