package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// answer runs a command and types a line at each prompt. before runs while the command waits at the last one.
func answer(t *testing.T, run func() error, before func(), prompts ...[2]string) error {
	t.Helper()
	in, typed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	screen, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer typed.Close()
		text := ""
		for r := bufio.NewReader(screen); ; {
			b, err := r.ReadByte()
			if err != nil {
				break
			}
			text += string(b)
			if len(prompts) > 0 && strings.HasSuffix(text, prompts[0][0]) {
				if len(prompts) == 1 {
					before()
				}
				typed.WriteString(prompts[0][1] + "\n")
				text, prompts = "", prompts[1:]
			}
		}
		if len(prompts) > 0 {
			t.Errorf("never asked %q, last: %q", prompts[0][0], text)
		}
	}()
	err = run()
	out.Close()
	<-done
	in.Close()
	screen.Close()
	return err
}

// Another window, or the running geminipc, may save something while a command waits for an answer.
func TestPromptsKeepOtherChanges(t *testing.T) {
	laptop := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"result": object{"tools": []object{{"name": "run_command", "description": "Run a command."}}}})
	}))
	defer laptop.Close()
	defer func(old http.RoundTripper) { client.Transport = old }(client.Transport)
	client.Transport = laptop.Client().Transport

	start := settings{
		Key: "old key", Phone: &phoneSettings{Push: "https://push.example.com/x"}, TunnelToken: "old",
		Computers: map[string]otherComputer{"desktop": {URL: "https://desktop.example.com/mcp"}, "server": {URL: "https://server.example.com/mcp"}},
		Projects:  map[string]string{"gone": "/gone"},
	}
	for name, tc := range map[string]struct {
		run     func() error
		prompts [][2]string
		check   func(settings) bool
	}{
		"add": {add, [][2]string{{"other computer: ", laptop.URL + "/mcp token"}, {"such as laptop: ", "laptop"}},
			func(s settings) bool {
				return len(s.Computers) == 3 && s.Computers["laptop"].Token == "token" && s.Computers["desktop"].URL != ""
			}},
		"remove": {remove, [][2]string{{"Name to remove: ", "desktop"}},
			func(s settings) bool { return len(s.Computers) == 1 }},
		"project": {func() error { return addProject(bufio.NewScanner(os.Stdin)) }, [][2]string{{"]: ", "work"}},
			func(s settings) bool { return s.Projects["work"] != "" && len(s.Computers) == 2 }},
	} {
		t.Run(name, func(t *testing.T) {
			tempHome(t)
			if err := start.save(); err != nil {
				t.Fatal(err)
			}
			err := answer(t, tc.run, func() {
				s, _ := readSettings()
				s.Key, s.Phone, s.TunnelToken = "new key", nil, "new"
				s.Projects = map[string]string{"new": "/new"}
				delete(s.Computers, "server")
				s.Computers["tablet"] = otherComputer{URL: "https://tablet.example.com/mcp"}
				if err := s.save(); err != nil {
					t.Error(err)
				}
			}, tc.prompts...)
			s, rerr := readSettings()
			if err != nil || rerr != nil {
				t.Fatal(err, rerr)
			}
			if s.Key != "new key" || s.Phone != nil || s.TunnelToken != "new" || s.Projects["new"] == "" || s.Projects["gone"] != "" ||
				s.Computers["tablet"].URL == "" || s.Computers["server"].URL != "" {
				t.Errorf("a change was lost: %+v", s)
			}
			if !tc.check(s) {
				t.Errorf("not saved: %+v", s)
			}
		})
	}

	t.Run("already removed", func(t *testing.T) {
		tempHome(t)
		if err := start.save(); err != nil {
			t.Fatal(err)
		}
		err := answer(t, remove, func() { settings{Key: "new key"}.save() }, [2]string{"Name to remove: ", "desktop"})
		if s, _ := readSettings(); err == nil || !strings.Contains(err.Error(), "no computer named desktop") || s.Key != "new key" || s.Computers != nil {
			t.Errorf("%v, %+v", err, s)
		}
	})

	t.Run("already added", func(t *testing.T) {
		tempHome(t)
		if err := start.save(); err != nil {
			t.Fatal(err)
		}
		err := answer(t, add, func() {
			s, _ := readSettings()
			s.Computers["laptop"] = otherComputer{URL: "https://old.example.com/mcp", Token: "old"}
			s.save()
		}, [2]string{"other computer: ", laptop.URL + "/mcp token"}, [2]string{"such as laptop: ", "laptop"})
		if s, _ := readSettings(); err != nil || len(s.Computers) != 3 || s.Computers["laptop"].Token != "token" {
			t.Errorf("%v, %+v", err, s)
		}
	})

	// The user may be editing the file. It must stay as it is, so that nothing in it is lost.
	for name, tc := range map[string]struct {
		run     func() error
		prompts [][2]string
	}{
		"add":     {add, [][2]string{{"other computer: ", laptop.URL + "/mcp token"}, {"such as laptop: ", "laptop"}}},
		"remove":  {remove, [][2]string{{"Name to remove: ", "desktop"}}},
		"project": {func() error { return addProject(bufio.NewScanner(os.Stdin)) }, [][2]string{{"]: ", "work"}}},
	} {
		t.Run("invalid file, "+name, func(t *testing.T) {
			file := filepath.Join(tempHome(t), ".geminipc.json")
			if err := start.save(); err != nil {
				t.Fatal(err)
			}
			err := answer(t, tc.run, func() { put(t, file, `{"key": "k",`) }, tc.prompts...)
			if data, _ := os.ReadFile(file); err == nil || !strings.Contains(err.Error(), "could not read") || string(data) != `{"key": "k",` {
				t.Errorf("%v: %s", err, data)
			}
		})
	}
}
