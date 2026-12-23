package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type pushed struct{ path, text, link string }

func fakeNtfy(t *testing.T) (string, chan pushed) {
	t.Helper()
	got := make(chan pushed, 20)
	ntfy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- pushed{r.URL.Path, string(body), r.Header.Get("Click")}
	}))
	old := pushClient
	pushClient = ntfy.Client()
	t.Cleanup(func() { pushClient = old; ntfy.Close() })
	return ntfy.URL, got
}

func nextPush(t *testing.T, got chan pushed) pushed {
	t.Helper()
	select {
	case p := <-got:
		return p
	case <-time.After(10 * time.Second):
		t.Fatal("nothing was sent to the phone")
		return pushed{}
	}
}

// browse is a phone's browser: it sends the cookie only when it is given one.
func browse(t *testing.T, address, cookie string, form url.Values) (int, string, string) {
	t.Helper()
	method, body := "GET", io.Reader(nil)
	if form != nil {
		method, body = "POST", strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != "" {
		req.Header.Set("Cookie", phoneCookie+"="+cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	set := ""
	for _, c := range resp.Cookies() {
		if c.Name == phoneCookie {
			if !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" {
				t.Errorf("cookie: %v", c)
			}
			set = c.Value
		}
	}
	return resp.StatusCode, string(page), set
}

func csrfOf(page string) string {
	m := regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return m[1]
}

// withPhone returns a server with a paired phone and the phone's cookie.
func withPhone(t *testing.T) (*server, string, chan pushed) {
	t.Helper()
	address, got := fakeNtfy(t)
	s := askingServer(t)
	s.phone = &phoneSettings{Push: address + "/topic", Key: hashOf("phone cookie")}
	return s, "phone cookie", got
}

func answerOnPhone(t *testing.T, link, cookie, answer string) string {
	t.Helper()
	status, page, _ := browse(t, link, cookie, nil)
	if status != 200 {
		t.Fatalf("%d %s", status, page)
	}
	_, page, _ = browse(t, link, cookie, url.Values{"csrf": {csrfOf(page)}, "answer": {answer}})
	return page
}

func TestPairPhone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	address, got := fakeNtfy(t)
	s := askingServer(t)
	if err := (settings{Key: "test key", Projects: map[string]string{"x": "/x"}}).save(); err != nil {
		t.Fatal(err)
	}
	start := func(input string) { s.setupPhone(bufio.NewReader(strings.NewReader(input))) }
	start("http://ntfy.example.com\n")
	start("c\n")
	start(address + "\nc\n")
	if s.pairing != nil || len(got) != 0 {
		t.Fatal("started pairing without being asked to")
	}

	screen, err := os.Create(filepath.Join(home, "screen"))
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	outMu.Lock()
	os.Stdout = screen
	outMu.Unlock()
	start(address + "\n\n")
	outMu.Lock()
	os.Stdout = stdout
	outMu.Unlock()
	screen.Close()
	if text, _ := os.ReadFile(screen.Name()); !strings.Contains(string(text), "address starts with\n\n       "+s.base+"/\n") {
		t.Errorf("does not say how to recognize a forged page: %s", text)
	}
	p := nextPush(t, got)
	if !strings.HasPrefix(p.path, "/geminipc-") || !strings.HasPrefix(p.link, s.base+"/link/phone/") || strings.Contains(p.text+p.link, s.pairing.code) {
		t.Fatalf("%+v", p)
	}
	if status, _, _ := browse(t, s.base+"/link/phone/x", "", nil); status != 403 {
		t.Error("another link works")
	}
	if status, page, set := browse(t, p.link, "", nil); status != 200 || !strings.Contains(page, `name="code"`) || set != "" {
		t.Fatalf("%d %s", status, page)
	}
	for range pairTries {
		if status, _, set := browse(t, p.link, "", url.Values{"code": {"WRONG"}}); status != 403 || set != "" {
			t.Fatal("a wrong code was accepted")
		}
	}
	if status, _, set := browse(t, p.link, "", nil); status != 403 || set != "" || s.pairing != nil {
		t.Fatal("codes can be guessed forever")
	}

	start(address + "\n\n")
	p = nextPush(t, got)
	code := strings.ToLower(s.pairing.code[:4] + " - " + s.pairing.code[4:])
	status, _, cookie := browse(t, p.link, "", url.Values{"code": {code}})
	if status != 200 || cookie == "" {
		t.Fatalf("%d", status)
	}
	if status, _, _ := browse(t, p.link, "", url.Values{"code": {code}}); status != 403 {
		t.Error("the code works twice")
	}
	saved, err := readSettings()
	if err != nil || saved.Phone == nil || saved.Phone.Key != hashOf(cookie) || strings.Contains(saved.Phone.Key+saved.Phone.Push, cookie) || saved.Projects["x"] != "/x" {
		t.Fatalf("%+v %v", saved, err)
	}

	start("\n")
	if s.currentPhone() == nil {
		t.Error("Enter turned it off")
	}
	start("off\n")
	if saved, _ := readSettings(); s.currentPhone() != nil || saved.Phone != nil {
		t.Error("not turned off")
	}
}

func TestPairingExpires(t *testing.T) {
	s := askingServer(t)
	s.pairing = &pairing{id: "id", code: "AAAAAAAA", until: time.Now().Add(-time.Second)}
	if status, _, cookie := browse(t, s.base+"/link/phone/id", "", url.Values{"code": {"AAAAAAAA"}}); status != 403 || cookie != "" {
		t.Error("an old code works")
	}
}

// Anyone who can read the notification can open the form, so a slow one may not block the m key.
func TestPairingDoesNotBlock(t *testing.T) {
	s := askingServer(t)
	s.pairing = &pairing{id: "id", code: "AAAAAAAA", until: time.Now().Add(time.Minute)}
	read, write := io.Pipe()
	reading := make(chan bool)
	r := httptest.NewRequest("POST", "/link/phone/id", read)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	done := make(chan bool)
	go func() { s.handler().ServeHTTP(httptest.NewRecorder(), r); close(done) }()
	go func() { io.WriteString(write, "code="); close(reading) }()
	<-reading // so the form is being read now
	free := s.phoneMu.TryLock()
	if free {
		s.phoneMu.Unlock()
	}
	write.Close()
	<-done
	if !free {
		t.Error("the pairing is locked while the form is read")
	}
}

func TestNewPhoneEndsOldAnswers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s, _, sent := withPhone(t)
	address := strings.TrimSuffix(s.phone.Push, "/topic")
	c := s.cockpit
	pair := func() pushed {
		t.Helper()
		s.setupPhone(bufio.NewReader(strings.NewReader("new\n" + address + "\n\n")))
		return nextPush(t, sent)
	}
	p := pair()
	c.late, c.grants = map[string]*question{"id": {until: time.Now().Add(time.Hour)}}, map[string]time.Time{"key": time.Now().Add(time.Hour)}
	if status, _, _ := browse(t, p.link, "", url.Values{"code": {s.pairing.code}}); status != 200 {
		t.Fatal(status)
	}
	if c.hasGrant("key") || c.questionFor("id") != nil {
		t.Error("what the old phone allowed still counts")
	}

	// off also ends a pairing that is not finished
	p = pair()
	code := s.pairing.code
	s.setupPhone(bufio.NewReader(strings.NewReader("off\n")))
	if status, _, cookie := browse(t, p.link, "", url.Values{"code": {code}}); status != 403 || cookie != "" || s.currentPhone() != nil {
		t.Error("a phone was paired after turning it off")
	}
}

func TestAskOnPhone(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	for answer, want := range map[string]string{"allow": "[exit code 0]", "refuse": errAskRefused.Error()} {
		dir := fullFolder(t)
		got := askToRun(t, s, deleteFolder(dir))
		p := nextPush(t, sent)
		if strings.Contains(p.text, "victim") || p.path != "/topic" {
			t.Errorf("sent to ntfy: %+v", p)
		}
		// the link alone is not enough, and neither is what the settings file holds
		for _, wrong := range []string{"", "x", s.phone.Key} {
			status, page, _ := browse(t, p.link, wrong, nil)
			if status != 403 || strings.Contains(page, "victim") {
				t.Errorf("%q: %d %s", wrong, status, page)
			}
			if status, _, _ := browse(t, p.link, wrong, url.Values{"answer": {"allow"}, "csrf": {hashOf("x")}}); status != 403 {
				t.Errorf("%q answered", wrong)
			}
		}
		_, page, _ := browse(t, p.link, cookie, nil)
		if !strings.Contains(page, "<pre>rm -r victim</pre>") || strings.Contains(page, "checked") {
			t.Errorf("page: %s", page)
		}
		for _, form := range []url.Values{{"answer": {"allow"}}, {"answer": {"allow"}, "csrf": {hashOf("x")}}, {"csrf": {csrfOf(page)}}} {
			if status, _, _ := browse(t, p.link, cookie, form); status != 403 {
				t.Errorf("%v answered", form)
			}
		}
		if !there(dir) || openQuestions(s) != 1 {
			t.Fatal("answered without the form")
		}
		answerOnPhone(t, p.link, cookie, answer)
		if text := <-got; !strings.Contains(text, want) || there(dir) != (answer == "refuse") {
			t.Errorf("%s: %s", answer, text)
		}
		if status, _, _ := browse(t, p.link, cookie, nil); status != 404 {
			t.Error("still open")
		}
	}
}

func TestAskOnPhoneLate(t *testing.T) {
	setWaits(t, 300*time.Millisecond, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	dir := fullFolder(t)
	ask := func() string {
		t.Helper()
		if text := callTool(t, s, "run_command", checked(t, s, deleteFolder(dir))); text != "Error: "+errAskLate.Error() {
			t.Fatal(text)
		}
		return nextPush(t, sent).link
	}
	first := ask()
	link := ask()
	if status, _, _ := browse(t, first, cookie, nil); status != 404 {
		t.Error("the replaced question is still open")
	}
	if page := answerOnPhone(t, link, cookie, "allow"); !strings.Contains(page, "try again") || !there(dir) {
		t.Fatalf("ran by itself: %s", page)
	}
	// only the same command in the same folder, and only once
	other := deleteFolder(dir)
	other["command"] = "rm -r ./victim"
	if text := callTool(t, s, "run_command", other); !strings.Contains(text, "not run yet") {
		t.Fatal(text)
	}
	if text := callTool(t, s, "run_command", deleteFolder(fullFolder(t))); !strings.Contains(text, "not run yet") {
		t.Fatal(text)
	}
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "not run yet") {
		t.Fatalf("ran twice: %s", text)
	}

	// pausing takes a late answer back
	dir = fullFolder(t)
	answerOnPhone(t, ask(), cookie, "allow")
	press(s, "pp")
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "not run yet") || !there(dir) {
		t.Fatal(text)
	}

	// refused late, or allowed too long ago
	answerOnPhone(t, ask(), cookie, "refuse")
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "not run yet") || !there(dir) {
		t.Fatal(text)
	}
	answerOnPhone(t, ask(), cookie, "allow")
	s.cockpit.logMu.Lock()
	for key := range s.cockpit.grants {
		s.cockpit.grants[key] = time.Now().Add(-time.Second)
	}
	s.cockpit.logMu.Unlock()
	if text := callTool(t, s, "run_command", deleteFolder(dir)); !strings.Contains(text, "not run yet") || !there(dir) {
		t.Fatal(text)
	}
}

func TestAskOnPhoneWithoutTerminal(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	s.cockpit.keys, s.cockpit.term = false, nil
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	answerOnPhone(t, nextPush(t, sent).link, cookie, "allow")
	if text := <-got; !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
}

func TestPhoneIsRemovedByReload(t *testing.T) {
	s, cookie, _ := withPhone(t)
	s.applyReloadedSettings(settings{Key: "test key"})
	if status, page, _ := browse(t, s.base+"/link/approve/x", cookie, nil); status != 403 || !strings.Contains(page, "Not paired") {
		t.Errorf("%d", status)
	}
}

func TestPhonePageEscapes(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s, cookie, sent := withPhone(t)
	args := deleteFolder(fullFolder(t))
	args["command"] = "rm -r victim; echo '</pre><b>\u202e'"
	got := askToRun(t, s, args)
	_, page, _ := browse(t, nextPush(t, sent).link, cookie, nil)
	if strings.Contains(page, "<b>") || !strings.Contains(page, "&lt;U&#43;202E&gt;") {
		t.Error(page)
	}
	press(s, "d")
	<-got
}
