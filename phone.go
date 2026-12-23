package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// A paired phone can answer questions too. The notification goes to the phone through ntfy and not
// through the chat, and its link is not enough to answer: the page also needs the cookie that the phone
// got when it was paired with a code from this window. So what Gemini and ntfy get to see is not enough to answer.

//go:embed phone.html
var phoneHTML string

var phonePage = template.Must(template.New("phone").Parse(phoneHTML))

const (
	phoneCookie = "__Host-geminipc_phone" // this prefix keeps other computers under the same domain from setting it
	pairFor     = 10 * time.Minute
	pairTries   = 5
)

type phoneSettings struct {
	Push string `json:"push"`           // ntfy topic that the phone listens to, such as https://ntfy.sh/geminipc-abc
	Key  string `json:"key"`            // SHA-256 of the phone's cookie, so reading the settings is not enough to answer
	Host string `json:"host,omitempty"` // where it was paired. Browsers send the cookie only there. Missing if it was paired before this was saved, when there were only hosted addresses
}

type pairing struct {
	id, code, push string
	until          time.Time
	tries          int
}

// currentPhone returns the phone that can answer, or nil. One that was paired at another address can't.
func (s *server) currentPhone() *phoneSettings {
	phone := s.pairedAnywhere()
	if phone == nil || phone.Host == "" && s.mode != hosted || phone.Host != "" && !strings.EqualFold(phone.Host, s.host()) {
		return nil
	}
	return phone
}

// pairedAnywhere also returns a phone that was paired at another address. It stays in the settings,
// because it can answer again when the computer gets that address back.
func (s *server) pairedAnywhere() *phoneSettings {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.phone
}

func (s *server) host() string {
	u, err := url.Parse(s.base)
	if err != nil {
		return ""
	}
	return u.Hostname() // without the port, like cookies
}

func hashOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// pushClient does not follow redirects, like the client for other computers.
var pushClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: client.CheckRedirect}

// push never includes the command, because the ntfy server can read it.
func push(address, text, link string) error {
	req, err := http.NewRequest("POST", address, strings.NewReader(text))
	if err != nil {
		return errors.New("the ntfy address is not valid")
	}
	req.Header.Set("Title", "geminipc")
	req.Header.Set("Priority", "high")
	req.Header.Set("Click", link)
	resp, err := pushClient.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // without the address, which has the topic in it
		}
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("the ntfy server answered %d", resp.StatusCode)
	}
	return nil
}

func (s *server) tellPhone(id string) {
	phone := s.currentPhone()
	if phone == nil {
		return
	}
	if err := push(phone.Push, "Gemini is waiting for your answer. Tap to see what it wants to do.", s.base+"/link/approve/"+id); err != nil {
		logf("Could not notify your phone: %v", err)
	}
}

// savePhone reads the settings again first, so it can't undo changes made since the start.
func (s *server) savePhone(phone *phoneSettings) error {
	save := func() error {
		s.phoneFileMu.Lock() // or the settings watcher could take this for a change from outside
		defer s.phoneFileMu.Unlock()
		set, err := readSettings()
		if err != nil {
			return err
		}
		set.Phone = phone
		if err := set.save(); err != nil {
			return err
		}
		s.setPhone(phone)
		s.ignoredPhone = nil
		return nil
	}
	if err := save(); err != nil {
		return err
	}
	s.cockpit.dropLate() // what the phone before it allowed no longer counts
	return nil
}

func (s *server) setPhone(phone *phoneSettings) {
	s.cfgMu.Lock()
	s.phone = phone
	s.cfgMu.Unlock()
}

// reloadPhone compares the phone in the settings file with the one in use. A command from Gemini can change
// the file, so while geminipc runs only the m key adds a phone. Removing one is always safe.
// The caller holds phoneFileMu.
func (s *server) reloadPhone(next *phoneSettings) (removed, ignored bool) {
	now := s.pairedAnywhere()
	switch {
	case next == nil:
		s.ignoredPhone = nil
		if now != nil {
			s.setPhone(nil)
			return true, false
		}
	case now != nil && *now == *next:
		s.ignoredPhone = nil
	case s.ignoredPhone == nil || *s.ignoredPhone != *next: // said once
		s.ignoredPhone = next
		return false, true
	}
	return false, false
}

// setupPhone runs in the window, after the m key.
func (s *server) setupPhone(r *bufio.Reader) {
	c := s.cockpit
	c.promptMu.Lock()
	defer c.promptMu.Unlock()
	c.beginPrompt()
	defer c.endPrompt()
	say := func(text string) { writeStdout(text + "\n") }
	if phone := s.pairedAnywhere(); phone != nil {
		here := s.currentPhone() != nil
		question := "\n  Your phone can answer questions. Type off to stop that, new to pair again, or press Enter to keep it: "
		if !here {
			at := visible(phone.Host)
			if at == "" {
				at = "the address from your Google sign-in"
			}
			question = "\n  A phone is paired with " + at + ", so it can't answer here. Type off to remove it, new to pair a phone here instead, or press Enter to keep it: "
		}
		switch strings.ToLower(c.readPromptLine(question, r)) {
		case "off":
			s.phoneMu.Lock()
			s.pairing = nil // a code that is still open could turn it on again
			s.phoneMu.Unlock()
			if err := s.savePhone(nil); err != nil {
				say("  Could not save: " + err.Error())
				return
			}
			if !here {
				say("  The phone was removed.")
				return
			}
			say("  Your phone can no longer answer.")
			return
		case "new":
		default:
			return
		}
	}
	say("\n  Answer questions from your phone\n\n" +
		"  geminipc sends a notification through ntfy, a free app, and you answer on a page from this computer.\n" +
		"  The ntfy server can see that a question is waiting, but not the command, and it can't answer.\n")
	host := c.readPromptLine("  Press Enter to use ntfy.sh, type the address of your own ntfy server, or c to cancel: ", r)
	if strings.EqualFold(host, "c") {
		return
	}
	if host == "" {
		host = "https://ntfy.sh"
	}
	host = strings.TrimRight(host, "/")
	if u, err := url.Parse(host); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		say("  The address must start with https://")
		return
	}
	topic := "geminipc-" + strings.ToLower(rand.Text()[:12])
	say("\n  1. Install the ntfy app on your phone and subscribe to this topic:\n\n       " + topic + "\n")
	if host != "https://ntfy.sh" {
		say("     Choose \"use another server\" there and enter " + visible(host) + "\n")
	}
	if strings.EqualFold(c.readPromptLine("  2. Press Enter here when that is done, or type c to cancel: ", r), "c") {
		return
	}
	p := &pairing{id: rand.Text(), code: rand.Text()[:8], push: host + "/" + topic, until: time.Now().Add(pairFor)}
	s.phoneMu.Lock()
	s.pairing = p
	s.phoneMu.Unlock()
	if err := push(p.push, "Tap to pair this phone with geminipc.", s.base+"/link/phone/"+p.id); err != nil {
		say("  Could not send the notification: " + err.Error())
		return
	}
	// whoever knows the topic can send a notification that opens a copy of the page and pass the code on
	say("\n  3. Tap the notification on your phone. Check that the page's address starts with\n\n       " + s.base + "/\n\n" +
		"     and then enter this code there within 10 minutes. Never enter it anywhere else:\n\n       " + p.code[:4] + "-" + p.code[4:] + "\n")
}

// computerName tells the user's computers apart. Only the paired phone may see it: the ntfy server
// knows the pairing link, so the page that asks for the code does not have it.
func computerName() string {
	host, _ := os.Hostname()
	if host = visible(host); host == "" {
		return computer
	}
	return computer + " " + host
}

type phoneView struct {
	Title, Message           string
	Pair                     bool
	ID, CSRF                 string
	Note, What, Body, Folder string
	Computer                 string
}

func showPhonePage(w http.ResponseWriter, status int, view phoneView) {
	setSecretHeaders(w)
	w.WriteHeader(status)
	_ = phonePage.Execute(w, view)
}

func setPhoneCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: phoneCookie, Value: value, Path: "/", MaxAge: 400 * 24 * 60 * 60, // the longest that browsers keep one
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, // the link comes from another app
	})
}

// The link opens the form for the code in the window. The code is what proves that it is the user's phone.
func (s *server) pairPhone(w http.ResponseWriter, r *http.Request) {
	code := ""
	if r.Method == "POST" {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(r.PostFormValue("code")))
	}
	// Only checkPairing takes phoneMu. Holding it while a slow client sends or receives would block the m key.
	push, status, view := s.checkPairing(r.PathValue("id"), r.Method == "POST", code)
	if push == "" {
		showPhonePage(w, status, view)
		return
	}
	token := rand.Text() + rand.Text()
	if err := s.savePhone(&phoneSettings{Push: push, Key: hashOf(token), Host: s.host()}); err != nil {
		logf("Could not save the phone: %v", err)
		showPhonePage(w, 500, phoneView{Title: "Could not save", Message: "See the geminipc window on your computer."})
		return
	}
	s.scrubber.addDynamic(push)
	logf("A phone was paired. It can now answer questions. Press m to change that")
	setPhoneCookie(w, token)
	showPhonePage(w, 200, phoneView{Title: "Paired", Message: "This phone can now answer for your " + computerName() + ". You get a notification when Gemini needs your answer. You can close this page."})
}

// checkPairing returns where to send notifications when the code is right, or else the page to show.
func (s *server) checkPairing(id string, sent bool, code string) (push string, status int, view phoneView) {
	gone := phoneView{Title: "Link expired", Message: "Press m in the geminipc window to start again."}
	s.phoneMu.Lock()
	defer s.phoneMu.Unlock()
	p := s.pairing
	if p == nil || !same(id, p.id) || time.Now().After(p.until) {
		return "", 403, gone
	}
	form := phoneView{Title: "Pair this phone", Pair: true, Computer: computer}
	if !sent {
		return "", 200, form
	}
	if !same(code, p.code) {
		if p.tries++; p.tries >= pairTries {
			s.pairing = nil
			return "", 403, gone
		}
		form.Message = "That is not the code in the geminipc window. Try again."
		return "", 403, form
	}
	s.pairing = nil
	return p.push, 0, phoneView{}
}

// pairedPhone returns the phone's cookie, or "" for anyone else.
func (s *server) pairedPhone(r *http.Request) string {
	phone := s.currentPhone()
	cookie, err := r.Cookie(phoneCookie)
	if phone == nil || err != nil || cookie.Value == "" || !same(hashOf(cookie.Value), phone.Key) {
		return ""
	}
	return cookie.Value
}

func (s *server) approvePage(w http.ResponseWriter, r *http.Request) {
	token := s.pairedPhone(r)
	if token == "" {
		showPhonePage(w, 403, phoneView{Title: "Not paired", Message: "Only the paired phone can answer, in the browser it was paired in. To pair it, press m in the geminipc window."})
		return
	}
	s.touchActivity()
	setPhoneCookie(w, token) // starts its lifetime again
	id := r.PathValue("id")
	gone := phoneView{Title: "Nothing to answer", Message: "This was already answered, or it expired."}
	// other computers under the same domain count as the same site, so the cookie alone is not enough
	csrf := hashOf("approve " + id + " " + token)
	if r.Method != "POST" {
		q := s.cockpit.questionFor(id)
		if q == nil {
			showPhonePage(w, 404, gone)
			return
		}
		showPhonePage(w, 200, phoneView{Title: q.kind.title, ID: id, CSRF: csrf, Computer: computerName(), Note: q.kind.note, What: q.kind.what, Body: spellOut(q.command), Folder: spellOut(q.cwd)})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	answer := r.PostFormValue("answer")
	if !hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(csrf)) || answer != "allow" && answer != "refuse" {
		showPhonePage(w, 403, phoneView{Title: "Not answered", Message: "Open the notification again."})
		return
	}
	q := s.cockpit.questionFor(id)
	found, late := s.cockpit.answerFromPhone(id, answer == "allow")
	if late && q != nil { // nothing is waiting that would log it
		said := "REFUSED"
		if answer == "allow" {
			said = "ALLOWED"
		}
		logf("%s on your phone, after Gemini stopped waiting\n%s", said, truncateRunes(q.command, maxCheck))
	}
	switch {
	case !found:
		showPhonePage(w, 404, gone)
	case answer == "refuse":
		showPhonePage(w, 200, phoneView{Title: "Refused", Message: "It does not run."})
	case late:
		showPhonePage(w, 200, phoneView{Title: "Allowed", Message: "Gemini stopped waiting, so tell it to try again within 5 minutes. It can then do exactly this once."})
	default:
		showPhonePage(w, 200, phoneView{Title: "Allowed", Message: "Gemini continues now."})
	}
}

// spellOut writes hidden characters as codes, like the window does.
func spellOut(text string) string {
	var out strings.Builder
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") {
		if visible(string(r)) == "" {
			fmt.Fprintf(&out, "<U+%04X>", r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
