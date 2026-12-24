package main

import (
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDownloadNames(t *testing.T) {
	for _, name := range []string{"a.txt", `say "hi"; x=.html`, "résumé 日本.pdf", "back\\slash", "new\r\nX-Bad: 1", "100%.txt"} {
		w := httptest.NewRecorder()
		asDownload(w, name)
		got := w.Header().Get("Content-Disposition")
		kind, params, err := mime.ParseMediaType(got)
		if err != nil || kind != "attachment" || params["filename"] != name || strings.ContainsAny(got, "\r\n") {
			t.Errorf("%q: got %q, %v, %v", name, got, params, err)
		}
	}
}

func TestDownloadLinkAsks(t *testing.T) {
	s := startServer(t)
	var answer struct {
		Result struct {
			Tools []struct {
				Name        string
				Annotations map[string]bool
			}
		}
	}
	if err := json.Unmarshal([]byte(rpc(t, s, "tools/list", object{})), &answer); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, tool := range answer.Result.Tools {
		if tool.Name == "download_link" || tool.Name == "read_file" {
			found++
			if tool.Annotations["readOnlyHint"] != (tool.Name == "read_file") || tool.Annotations["destructiveHint"] {
				t.Errorf("%s: %v", tool.Name, tool.Annotations)
			}
		}
	}
	if found != 2 || !s.isToolReadOnly("download_link") {
		t.Errorf("found %d tools; read-only mode must still allow download links", found)
	}
}

func TestDeleteAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	status, calls := 200, 0
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/account/delete" || r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		calls++
		reply(w, status, object{})
	}))
	defer relay.Close()
	t.Setenv("GEMINIPC_API_URL", relay.URL)

	for _, tc := range []struct {
		answer    string
		status    int
		fails     bool
		signedOut bool
		calls     int
	}{
		{"delete\n", 200, false, true, 1},
		{"delete\n", 202, false, true, 1},
		{"delete\n", 401, true, false, 1},
		{"delete\n", 404, true, false, 1},
		{"delete\n", 500, true, false, 1},
		{"delete\n", 302, true, false, 1},
		{"no\n", 200, false, false, 0},
		{"", 200, false, false, 0},
	} {
		if err := (&settings{Key: "key", MachineID: "machine", Email: "a@example.com", Address: "x.example.org", RelayToken: "token", TunnelToken: "tunnel"}).save(); err != nil {
			t.Fatal(err)
		}
		status, calls = tc.status, 0
		err := deleteAccount(strings.NewReader(tc.answer))
		s, rerr := readSettings()
		if rerr != nil {
			t.Fatal(rerr)
		}
		out := s.RelayToken == "" && s.TunnelToken == "" && s.Email == "" && s.Address == ""
		if (err != nil) != tc.fails || out != tc.signedOut || calls != tc.calls || s.Key != "key" || s.MachineID != "machine" {
			t.Errorf("%q, %d: err %v, signed out %v, %d calls", tc.answer, tc.status, err, out, calls)
		}
	}
	status = 401
	if err := deleteAccount(strings.NewReader("delete\n")); err == nil || strings.Contains(err.Error(), "no longer knows") {
		t.Errorf("a page in front of the relay: %v", err)
	}
	relay.Close()
	if err := deleteAccount(strings.NewReader("delete\n")); err == nil || !strings.Contains(err.Error(), "could not confirm") {
		t.Errorf("no connection: %v", err)
	}
	if s, _ := readSettings(); s.RelayToken == "" {
		t.Error("the sign-in was removed without a connection")
	}
}
