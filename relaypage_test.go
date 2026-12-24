package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Something in front of the relay, such as a firewall, can answer in its place. That is not a refusal by the relay.
func TestPageInsteadOfTheRelay(t *testing.T) {
	const host = "pc-a.example.org"
	answers := map[string]func(w http.ResponseWriter, status int){
		"page":  func(w http.ResponseWriter, status int) { w.WriteHeader(status); w.Write([]byte("<html>Access denied")) },
		"empty": func(w http.ResponseWriter, status int) { w.WriteHeader(status) },
		"other": func(w http.ResponseWriter, status int) {
			reply(w, status, object{"title": "Access denied", "status": status})
		},
		"no error": func(w http.ResponseWriter, status int) { reply(w, status, object{"error": ""}) },
		"cut off": func(w http.ResponseWriter, status int) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(status)
			w.Write([]byte(`{"error": "revo`))
		},
	}
	defer func(start func(tunnelPlan, bool, func()) (tunnelOutcome, string, error), sleep func(time.Duration)) {
		startTunnel, reconnectSleep = start, sleep
	}(startTunnel, reconnectSleep)
	reconnectSleep = func(time.Duration) {}

	for name, page := range answers {
		for _, status := range []int{401, 403} {
			t.Run(name+" "+http.StatusText(status), func(t *testing.T) {
				var asked []string
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body := make([]byte, 200)
					n, _ := r.Body.Read(body)
					recover := strings.Contains(string(body[:n]), `"recover":true`)
					asked = append(asked, map[bool]string{false: "connect", true: "recover"}[recover])
					switch len(asked) {
					case 1:
						reply(w, 200, object{"hostname": host, "tunnel_token": "first"})
					case 2, 3:
						page(w, status)
					case 4:
						reply(w, 200, object{"hostname": host, "tunnel_token": "recovered"})
					default:
						reply(w, status, object{"error": "revoked"})
					}
				}))
				defer ts.Close()
				tempHome(t)
				t.Setenv("GEMINIPC_API_URL", ts.URL)
				set := settings{Address: host, RelayToken: "relay-token", TunnelToken: "saved", Key: "key"}
				if err := set.save(); err != nil {
					t.Fatal(err)
				}
				var tokens []string
				startTunnel = func(plan tunnelPlan, http2 bool, up func()) (tunnelOutcome, string, error) {
					tokens = append(tokens, plan.token)
					if len(tokens) == 2 { // the saved token doesn't work anymore, so a new one is needed
						return outcomeRejected, "", nil
					}
					up()
					return outcomeStopped, "", nil
				}
				err := tunnel(&set, func(string) {})
				// the page is no reason to end, and the relay's own answer after it is
				if got := strings.Join(tokens, " "); got != "first first recovered" {
					t.Errorf("tokens = %s", got)
				}
				if got := strings.Join(asked, " "); got != "connect connect recover recover connect" {
					t.Errorf("asked %s", got)
				}
				if err == nil || err.Error() != "revoked" {
					t.Errorf("err = %v", err)
				}
				if s, err := readSettings(); err != nil || s.RelayToken != "relay-token" || s.TunnelToken != "recovered" {
					t.Errorf("%+v %v", s, err)
				}
			})
		}
	}
}

// logout may only stay quiet when the relay itself no longer knows the sign-in.
func TestLogoutWarnsAboutAPage(t *testing.T) {
	for name, x := range map[string]struct {
		answer func(w http.ResponseWriter)
		warns  bool
	}{
		"relay": {func(w http.ResponseWriter) { reply(w, 401, object{"error": "invalid or revoked sign-in"}) }, false},
		"page":  {func(w http.ResponseWriter) { w.WriteHeader(401); w.Write([]byte("<html>")) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { x.answer(w) }))
			defer ts.Close()
			tempHome(t)
			t.Setenv("GEMINIPC_API_URL", ts.URL)
			if err := (settings{Address: "pc-a.example.org", RelayToken: "x", Key: "key"}).save(); err != nil {
				t.Fatal(err)
			}
			file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = file
			err = logout()
			os.Stderr = old
			file.Close()
			text, _ := os.ReadFile(file.Name())
			if err != nil || strings.Contains(string(text), "Warning") != x.warns {
				t.Errorf("%v %q", err, text)
			}
			if s, _ := readSettings(); s.RelayToken != "" {
				t.Error("still signed in")
			}
		})
	}
}

// logout may only say that the address and tunnel are gone when the relay said so.
func TestLogoutSaysWhatIsLeft(t *testing.T) {
	for name, x := range map[string]struct {
		status  int // 0 when the relay can't be reached
		body    object
		removed bool
	}{
		"removed":     {200, object{"status": "unlinked"}, true},
		"revoked":     {401, object{"error": "invalid or revoked sign-in"}, true},
		"page":        {401, object{}, false},
		"disabled":    {403, object{"error": "this Google account has been disabled"}, false},
		"failed":      {500, object{"error": "signed out locally, but cleanup on Cloudflare failed; it will be retried"}, false},
		"unreachable": {0, nil, false},
	} {
		for connection, change := range map[string]func(*settings){
			"hosted":    func(*settings) {},
			"own relay": func(*settings) { relayURL = "https://api.example.com" },
			"own domain": func(s *settings) {
				s.Connection, s.Own = own, &ownDomain{"pc.example.com", firstID, fakeToken(firstID)}
			},
		} {
			t.Run(name+" "+connection, func(t *testing.T) {
				relay := newRecordingRelay(t, "a")
				useRelays(t, relay)
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reply(w, x.status, x.body) }))
				defer ts.Close()
				relayURL = ts.URL
				s := settings{Address: "pc-a.example.org", RelayToken: "x", RelayURL: ts.URL, Key: "key"}
				change(&s)
				if x.status == 0 {
					ts.Close()
				}
				if err := s.save(); err != nil {
					t.Fatal(err)
				}
				var err error
				out := shown(t, func() { err = logout() })
				if err != nil || !strings.Contains(out, "Signed out") || strings.Contains(out, "removed.") != x.removed || !x.removed && strings.Contains(out, "login --relay "+ts.URL) != (connection == "own relay") || strings.Contains(out, "may still exist") == x.removed {
					t.Errorf("%v %s", err, out)
				}
				if s := savedSettings(t); s.RelayToken != "" || s.Address != "" {
					t.Error("still signed in")
				}
			})
		}
	}
}
