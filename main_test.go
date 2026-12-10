package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const googleRedirect = "https://oauth-redirect.googleusercontent.com/r/project"

var verifier = strings.Repeat("v", 50)

func startServer(t *testing.T) *server {
	s := newServer("", "test key")
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.handler().ServeHTTP(w, r) }))
	s.base = web.URL
	t.Cleanup(web.Close)
	return s
}

func send(t *testing.T, method, address, body string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, address, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // does not follow redirects
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(data)
}

func authorizeAs(t *testing.T, s *server, client, redirect string) (status int, code string) {
	t.Helper()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {redirect}, "state": {"a b&c"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	resp, _ := send(t, "GET", s.base+"/oauth/authorize?"+q.Encode(), "")
	to, _ := resp.Location()
	if to == nil {
		return resp.StatusCode, ""
	}
	if !strings.HasPrefix(to.String(), redirect+"?") || to.Query().Get("state") != "a b&c" {
		t.Errorf("wrong redirect: %s", to)
	}
	return resp.StatusCode, to.Query().Get("code")
}

func askToken(t *testing.T, s *server, form url.Values) (int, map[string]any) {
	t.Helper()
	for key, value := range map[string]string{"client_id": clientID, "client_secret": s.sign("client secret")} {
		if !form.Has(key) {
			form.Set(key, value)
		}
	}
	resp, body := send(t, "POST", s.base+"/oauth/token", form.Encode(), "Content-Type", "application/x-www-form-urlencoded")
	var data map[string]any
	if err := json.Unmarshal([]byte(body), &data); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

func TestSignIn(t *testing.T) {
	s := startServer(t)
	for _, bad := range [][2]string{
		{"other", googleRedirect},
		{clientID, "https://evil.example/r/project"},
		{clientID, "https://oauth-redirect.googleusercontent.com.evil.example/r/project"},
	} {
		if status, _ := authorizeAs(t, s, bad[0], bad[1]); status != 400 {
			t.Errorf("%v: got %d, want 400", bad, status)
		}
	}

	form := func(changes ...string) url.Values {
		_, code := authorizeAs(t, s, clientID, googleRedirect)
		f := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {googleRedirect}, "code_verifier": {verifier}}
		for i := 0; i < len(changes); i += 2 {
			f.Set(changes[i], changes[i+1])
		}
		return f
	}
	for _, bad := range []url.Values{form("client_secret", "wrong"), form("client_secret", ""), form("code_verifier", "wrong"), form("code", "wrong"), form("redirect_uri", "https://other.example")} {
		if status, _ := askToken(t, s, bad); status == 200 {
			t.Errorf("accepted %v", bad)
		}
	}

	good := form()
	status, token := askToken(t, s, good)
	if status != 200 {
		t.Fatalf("got %d %v", status, token)
	}
	if status, _ := askToken(t, s, good); status != 400 {
		t.Error("a code worked twice")
	}
	status, token = askToken(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token["refresh_token"].(string)}})
	if status != 200 {
		t.Fatalf("refresh: got %d %v", status, token)
	}

	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for header, want := range map[string]int{"Bearer " + token["access_token"].(string): 200, "Bearer 99999999999.forged": 401, "Bearer 99999999999": 401, "": 401} {
		if resp, _ := send(t, "POST", s.base+"/mcp", ping, "Authorization", header); resp.StatusCode != want {
			t.Errorf("%q: got %d, want %d", header, resp.StatusCode, want)
		}
	}
}

func rpc(t *testing.T, s *server, method string, params object) string {
	t.Helper()
	body, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp, answer := send(t, "POST", s.base+"/mcp", string(body), "Authorization", "Bearer "+s.accessToken())
	if resp.StatusCode != 200 {
		t.Fatalf("%s: got %d %s", method, resp.StatusCode, answer)
	}
	return answer
}

func callTool(t *testing.T, s *server, name string, args object) string {
	t.Helper()
	var answer struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal([]byte(rpc(t, s, "tools/call", object{"name": name, "arguments": args})), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Result.Content[0].Text
}

func TestTools(t *testing.T) {
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "new folder", "a b.txt")
	big := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(big, []byte(strings.Repeat("line\n", 5<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		tool string
		args object
		want string
	}{
		{"run_command", object{"command": "echo hello"}, "hello"},
		{"run_command", object{"command": "exit 3"}, "[exit code 3]"},
		{"run_command", object{}, "command is missing"},
		{"write_file", object{"path": file, "content": "one\ntwo\nthree"}, "Saved"},
		{"edit_file", object{"path": file, "old_text": "two", "new_text": "2"}, "Saved"},
		{"edit_file", object{"path": file, "old_text": "two", "new_text": "2"}, "appears 0 times"},
		{"read_file", object{"path": file, "offset": 2.0, "limit": 1.0}, "2"},
		{"list_files", object{"path": filepath.Dir(file)}, "a b.txt\t11"},
		{"read_file", object{"path": big}, "over 20 MB"},
		{"check_command", object{"job": 99}, "no such job"},
		{"other", object{}, "unknown tool"},
	} {
		if got := callTool(t, s, step.tool, step.args); !strings.Contains(got, step.want) {
			t.Errorf("%s %v: got %q, want %q", step.tool, step.args, got, step.want)
		}
	}
	if list := rpc(t, s, "tools/list", object{}); strings.Contains(list, "null") {
		t.Errorf("the tool list has an empty value: %s", list)
	}
}

func TestLeftRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses bash")
	}
	s := startServer(t)
	began := time.Now()
	// sleep keeps the output pipe open after the command has ended
	got := callTool(t, s, "run_command", object{"command": "echo hi; sleep 5 &"})
	if !strings.Contains(got, "hi") || !strings.Contains(got, "[exit code 0]") || time.Since(began) > 3*time.Second {
		t.Errorf("got %q after %s", got, time.Since(began))
	}
}

func TestLinks(t *testing.T) {
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "a b.txt")
	up := callTool(t, s, "upload_link", object{"path": file})
	if resp, body := send(t, "PUT", up, "hello"); resp.StatusCode != 201 {
		t.Fatalf("upload: got %d %s", resp.StatusCode, body)
	}
	if resp, _ := send(t, "PUT", up, "again"); resp.StatusCode != 409 {
		t.Errorf("an upload replaced a file without being asked to")
	}
	down := callTool(t, s, "download_link", object{"path": file})
	if resp, body := send(t, "GET", down, ""); resp.StatusCode != 200 || body != "hello" {
		t.Errorf("download: got %d %q", resp.StatusCode, body)
	}
	for method, address := range map[string]string{"PUT": down, "GET": strings.Replace(down, "/link/", "/link/A", 1)} {
		if resp, _ := send(t, method, address, "x"); resp.StatusCode != 403 {
			t.Errorf("%s %s: got %d, want 403", method, address, resp.StatusCode)
		}
	}
	if data, _ := os.ReadFile(file); string(data) != "hello" {
		t.Errorf("the file was changed to %q", data)
	}
}
