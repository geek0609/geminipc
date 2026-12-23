package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shownFor gives what fn shows in the window.
func shownFor(t *testing.T, fn func()) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log")
	old := activityFile.Swap(&fileLog{path: path, max: 1 << 20, on: true})
	defer activityFile.Store(old)
	fn()
	activityFile.Load().close()
	data, _ := os.ReadFile(path)
	return string(data)
}

func TestSettingsWithMarks(t *testing.T) {
	file := filepath.Join(tempHome(t), ".geminipc.json")
	text := `{"key": "k", "denyPaths": ["C:\\é"]}`
	for name, data := range map[string]string{"UTF-8": "\ufeff" + text, "UTF-16": utf16File(binary.LittleEndian, text)} {
		put(t, file, data)
		if s, err := readSettings(); err != nil || len(s.DenyPaths) != 1 || s.DenyPaths[0] != `C:\é` {
			t.Errorf("%s: %+v %v", name, s.DenyPaths, err)
		}
		s := startServer(t)
		w := &configWatcher{path: file, interval: time.Hour}
		if changed, err := w.pollOnce(s); !changed || err != nil {
			t.Errorf("%s reload: %v %v", name, changed, err)
		}
	}
}

func TestSettingsMistakesNameTheLine(t *testing.T) {
	file := filepath.Join(tempHome(t), ".geminipc.json")
	const secret = "ZZseCRET"
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"backslash":     {"{\n \"key\": \"" + secret + "\",\n \"denyPaths\": [\"C:\\Users\\me\"]\n}", []string{"line 3", `\\`}},
		"bad unicode":   {"{\n \"key\": \"\\u" + secret + "\"}", []string{"line 2", `\\`}},
		"missing comma": {"{\n \"key\": \"a\"\n \"" + secret + "\": 1}", []string{"line 3", "comma"}},
		"no quotes":     {"{\"key\": " + secret + "}", []string{"line 1"}},
		"cut off":       {"{\n\"key\": \"" + secret + "\"\n", []string{"line 3"}},
		"wrong kind":    {"{\n\"denyPaths\":\n\"" + secret + "\"}", []string{"line 3", "denyPaths"}},
		"number":        {"{\n\"computers\": {\"laptop\": {\"token\": 987654321}}}", []string{"line 2", "token"}},
		"empty":         {"", []string{"line 1"}},
	} {
		put(t, file, c.text)
		_, err := readSettings()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		s := startServer(t)
		w := &configWatcher{path: file, interval: time.Hour}
		reload := shownFor(t, func() { w.pollOnce(s) })
		for _, message := range []string{err.Error(), reload} {
			for _, want := range append(c.want, ".geminipc.json") {
				if !strings.Contains(message, want) {
					t.Errorf("%s: no %q in %s", name, want, message)
				}
			}
			for _, bad := range []string{"ZZ", "CRET", "987654321"} {
				if strings.Contains(message, bad) {
					t.Errorf("%s: shows a part of the value: %s", name, message)
				}
			}
		}
	}
}

func TestUnknownSettingsWarn(t *testing.T) {
	file := filepath.Join(tempHome(t), ".geminipc.json")
	const secret = "a-secret-value"
	put(t, file, `{"key": "k", "DenyPaths": [], "denyPath": ["`+secret+`"], "projects": {"anything": "/x"}, "phone": null,
		"mcpServers": {"files": {"command": "x", "env": {"ANY": "y"}, "askInWindows": true}}, "own": {"adress": "x"}}`)
	check := func(got string) {
		t.Helper()
		for _, want := range []string{`"denyPath"`, `"mcpServers.files.askInWindows"`, `"own.adress"`, "geminipc update", "spelling"} {
			if !strings.Contains(got, want) {
				t.Errorf("no %s in %s", want, got)
			}
		}
		for _, bad := range []string{`"DenyPaths"`, "projects.", "ANY", "phone", secret} {
			if strings.Contains(got, bad) {
				t.Errorf("%s in %s", bad, got)
			}
		}
	}
	check(shownFor(t, func() {
		if s, err := readSettings(); err != nil || s.Key != "k" {
			t.Errorf("refused: %v", err)
		}
	}))
	if again := shownFor(t, func() { readSettings() }); again != "" {
		t.Errorf("warns again: %s", again)
	}
	s := startServer(t)
	w := &configWatcher{path: file, interval: time.Hour}
	lastWarnings.Store("")
	check(shownFor(t, func() {
		if changed, err := w.pollOnce(s); !changed || err != nil {
			t.Error(changed, err)
		}
		// the server that can't start says so in the background, which must not land in what the next steps show
		s.mcpMgr.stopAll()
		s.mcpMgr.wg.Wait()
	}))

	// valid JSON, but \t and \n are a tab and a new line
	put(t, file, `{"key": "k", "denyPaths": ["C:\temp\new"]}`)
	if got := shownFor(t, func() { readSettings() }); !strings.Contains(got, "denyPaths") || !strings.Contains(got, `\\`) {
		t.Errorf("no warning: %s", got)
	}
	put(t, file, `{"key": "k", "denyPaths": ["C:\\temp"]}`)
	if got := shownFor(t, func() { readSettings() }); got != "" {
		t.Errorf("warns about good settings: %s", got)
	}
}

func TestSavingKeepsUnknownSettings(t *testing.T) {
	file := filepath.Join(tempHome(t), ".geminipc.json")
	put(t, file, "\ufeff"+`{"key": "k", "newer": {"n": 12345678901234567890, "text": "<&>"}, "denyPath": ["/x"], "": 1,
		"phone": {"push": "https://ntfy.sh/old", "newerPhone": 1},
		"own": {"address": "pc.example.com", "newerOwn": true},
		"computers": {"laptop": {"token": "t", "color": "red"}, "old": {"token": "t", "color": "blue"}},
		"mcpServers": {"files": {"command": "x", "headrs": {"a": "b"}}}}`)
	s, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.Key = "changed"
	s.Phone = &phoneSettings{Push: "https://ntfy.sh/new"}
	delete(s.Computers, "old")
	s.Computers["added"] = otherComputer{Token: "t2"}
	s.DenyPaths = []string{"/y"}
	for range 2 { // and again from what was saved
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		if s, err = readSettings(); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(file)
	for _, want := range []string{`"n": 12345678901234567890`, `"denyPath": [`, `"": 1`, `"newerOwn": true`, `"color": "red"`, `"headrs": {`, `"key": "changed"`, "ntfy.sh/new", `"added": {`, `"denyPaths": [`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("no %s in %s", want, data)
		}
	}
	for _, bad := range []string{"blue", "newerPhone", "ntfy.sh/old", `"k"`} {
		if strings.Contains(string(data), bad) {
			t.Errorf("%s in %s", bad, data)
		}
	}
	var newer struct{ Newer struct{ Text string } }
	if err := json.Unmarshal(data, &newer); err != nil || newer.Newer.Text != "<&>" {
		t.Errorf("%+v %v", newer, err)
	}
}

func TestSettingsMessagesHideMisplacedSecrets(t *testing.T) {
	file := filepath.Join(tempHome(t), ".geminipc.json")
	secret := newKey()
	for _, text := range []string{`{"` + secret + `": "key"}`, `{"own": {"` + secret + `": 1}}`, `{"computers": {"` + secret + `": 5}}`, `{"computers": {"` + secret + `": {"token": 5}}}`} {
		put(t, file, text)
		var err error
		got := shownFor(t, func() { _, err = readSettings() })
		if err != nil {
			got += err.Error()
		}
		if got == "" || strings.Contains(got, secret) {
			t.Errorf("%s: %s", text, got)
		}
	}
}
