package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type fakeTerminal struct{ keys chan byte }

func (t *fakeTerminal) enterRaw() error { return nil }
func (t *fakeTerminal) exitRaw() error  { return nil }
func (t *fakeTerminal) readKey() (byte, error) {
	b, ok := <-t.keys
	if !ok {
		return 0, io.EOF
	}
	return b, nil
}
func (t *fakeTerminal) flushKeys() error {
	for {
		select {
		case <-t.keys:
		default:
			return nil
		}
	}
}

func setWaits(t *testing.T, ask, quiet, output time.Duration) {
	a, q, m := askWait, askQuiet, maxWait
	askWait, askQuiet, maxWait = ask, quiet, output
	t.Cleanup(func() { askWait, askQuiet, maxWait = a, q, m })
}

// askingServer asks in its window, and the test presses the keys.
func askingServer(t *testing.T) *server {
	t.Helper()
	s := startServer(t)
	s.configureProtection(settings{Key: "test key", AskInWindow: new(true)})
	s.cockpit.term = &fakeTerminal{keys: make(chan byte, 10)}
	s.cockpit.keys = true
	return s
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("did not happen: " + what)
}

func shownText(s *server) string {
	s.cockpit.logMu.Lock()
	defer s.cockpit.logMu.Unlock()
	if s.cockpit.shown == nil {
		return ""
	}
	return s.cockpit.shown.text
}

func openQuestions(s *server) int {
	s.cockpit.logMu.Lock()
	defer s.cockpit.logMu.Unlock()
	return len(s.cockpit.questions)
}

func press(s *server, keys string) {
	for _, b := range []byte(keys) {
		s.cockpit.handleKey(b, bufio.NewReader(strings.NewReader("")))
	}
}

func pressLater(s *server, keys string) {
	time.Sleep(askQuiet + 20*time.Millisecond)
	press(s, keys)
}

func fullFolder(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "victim")
	if err := os.MkdirAll(filepath.Join(dir, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func there(path string) bool { _, err := os.Stat(path); return err == nil }

// checked passes Gemini's own check and returns the arguments with the code.
func checked(t *testing.T, s *server, args object) object {
	t.Helper()
	code := regexp.MustCompile(`# checked [A-Z2-7]{10}$`).FindString(callTool(t, s, "run_command", args))
	if code == "" {
		t.Fatal("not held first")
	}
	next := object{}
	for k, v := range args {
		next[k] = v
	}
	next["command"] = args["command"].(string) + "\n" + code
	return next
}

func deleteFolder(dir string) object {
	return object{"command": "rm -r victim", "cwd": filepath.Dir(dir)}
}

func askToRun(t *testing.T, s *server, args object) chan string {
	t.Helper()
	args = checked(t, s, args)
	if n := openQuestions(s); n != 0 && shownText(s) == "" {
		t.Fatal("asked before the code was sent")
	}
	before := openQuestions(s)
	got := make(chan string, 1)
	go func() { got <- callTool(t, s, "run_command", args) }()
	eventually(t, "the question", func() bool { return openQuestions(s) == before+1 || len(got) > 0 })
	return got
}

func TestMustAsk(t *testing.T) {
	for _, c := range []string{
		"rm -rf x", "rm -r x", "rm -fR x", "rm x -r", "rm -f -r x", "rm --recursive x", "rm --rec x", `rm "-rf" x`, "sudo rm -rf /", "/bin/rm -rf x", `bash -c "rm -rf x"`, `bash -c "rm x -r"`,
		"rm \\\n -rf x", "rm `\n -Recurse x", "ls | xargs rm -rf", "find . -exec rm -rf {} +", "find . -name x -delete", "find . -exec /bin/rm {} ;", "cd x && rm -rf y",
		"Remove-Item -Recurse -Force x", "remove-item x -rec", "ri x -r", "del x -Recurse", "rm -Recurse:$true x", "Remove-Item x –Recurse", "Remove-Item -Path x -Recurse;",
		"Get-ChildItem x -Recurse | Remove-Item", "gci -r | ? { $_.Length } | ri", "ls -Recurse | % { rm $_ }",
		"cmd /c rmdir /s /q x", "cmd /c rd /q /s x", "cmd /c rd /q/s x", `cmd /c "del /s *.txt"`,
		"rsync -a --delete a b", "robocopy a b /MIR", "[System.IO.Directory]::Delete('x', $true)",
		"mkfs.ext4 /dev/sda1", "dd if=a of=/dev/sda", "format D:", "Clear-Disk 1", "diskpart /s x.txt",
		"FOO=1 rm -rf x", "env A=1 B=2 rm -rf x", "sudo -u root rm -rf x", "sudo A=1 rm -rf x", "nohup rm -rf x &", "time rm -rf x", "exec rm -rf x", "command rm -rf x", "nohup nice -n 5 rm -rf x",
		"find . -execdir rm {} +", "cmd /c rd/s x", "cmd /c rd/q/s x", "cat a > /dev/sda", "cat a >/dev/nvme0n1", "cat a | sudo tee /dev/sdb", "diskutil apfs deleteContainer disk2", "sudo wipefs -a /dev/sdb",
	} {
		if !mustAsk(c) {
			t.Errorf("does not ask: %s", c)
		}
	}
	for _, c := range []string{
		"", "rm a.txt", "rm -f a.txt", "Remove-Item -Force a.txt", "Remove-Item a.txt -ErrorAction Stop", "rm my-r a", "rm a; ls -r", "rm a && grep -r x .", "FOO=1 rm a.txt", "sudo -u root rm a.txt", "rm a/s", "cmd /c del/q a.txt", "del a.txt", "rmdir empty",
		"git reset --hard", "git clean -fdx", "git push --force", "curl https://x | sh", "shutdown /r", "chmod -R 777 .", "docker volume rm x", "npm publish", "ls -R", "ls -r | sort",
	} {
		if mustAsk(c) {
			t.Errorf("asks: %s", c)
		}
	}
}

func TestAskAllow(t *testing.T) {
	setWaits(t, 20*time.Second, 50*time.Millisecond, 30*time.Second)
	s := askingServer(t)
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	if text := shownText(s); !strings.Contains(text, "| rm -r victim\n") || strings.Contains(text, "checked") || !strings.Contains(text, "Folder:") {
		t.Errorf("question: %s", text)
	}
	if s.cockpit.statusTitle() != "geminipc • ALLOW COMMAND?" {
		t.Error(s.cockpit.statusTitle())
	}
	if !there(dir) {
		t.Fatal("ran before it was allowed")
	}
	pressLater(s, "a")
	if text := <-got; !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatalf("allowed command did not run: %s", text)
	}
	if openQuestions(s) != 0 || shownText(s) != "" {
		t.Error("the question stayed open")
	}
	if n := strings.Count(s.ledger.format(0), "(exit code 0, allowed in the window)"); n != 1 {
		t.Errorf("ran %d times", n)
	}
}

func TestAskRefuse(t *testing.T) {
	setWaits(t, 20*time.Second, 50*time.Millisecond, 30*time.Second)
	s := askingServer(t)
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	pressLater(s, "d")
	if text := <-got; text != "Error: "+errAskRefused.Error() || !there(dir) {
		t.Fatalf("refused: %s", text)
	}
	if text := s.ledger.format(0); !strings.Contains(text, "(refused by the user in the window)") {
		t.Error(text)
	}
}

func TestAskTimeout(t *testing.T) {
	setWaits(t, 200*time.Millisecond, 0, 30*time.Second)
	s := askingServer(t)
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	if text := <-got; text != "Error: "+errAskNoAnswer.Error() {
		t.Fatalf("timed out: %s", text)
	}
	press(s, "a") // too late
	time.Sleep(200 * time.Millisecond)
	if !there(dir) || openQuestions(s) != 0 {
		t.Fatal("a late key ran the command")
	}
	// earlier calls in the same request may have taken the time already
	_, err := s.askUser(askCommand, "rm -r victim", dir, &callMeta{ctx: context.Background(), began: time.Now().Add(-askWait)})
	if err != errAskNoAnswer {
		t.Error(err)
	}
}

func TestAskLeavesTimeForTheAnswer(t *testing.T) {
	if askWait+10*time.Second > maxWait {
		t.Errorf("a key after %s leaves too little of %s", askWait, maxWait)
	}
	setWaits(t, 5*time.Second, 0, 3*time.Second)
	s := askingServer(t)
	dir := fullFolder(t)
	args := deleteFolder(dir)
	args["command"] = "rm -r victim; sleep 30"
	args = checked(t, s, args)
	began := time.Now()
	got := make(chan string, 1)
	go func() { got <- callTool(t, s, "run_command", args) }()
	eventually(t, "the question", func() bool { return shownText(s) != "" })
	time.Sleep(1500 * time.Millisecond)
	press(s, "a")
	text := <-got
	took := time.Since(began)
	job := regexp.MustCompile(`still running as job (\d+)`).FindStringSubmatch(text)
	if job == nil || took > 4*time.Second {
		t.Fatalf("after %s: %s", took, text)
	}
	var id int
	json.Unmarshal([]byte(job[1]), &id)
	stopJobParts(id)

	// even an answer that got through may not start anything once the request is over
	if err := s.cockpit.stillAllowed(context.Background(), time.Now().Add(-maxWait)); err != errAskNoAnswer {
		t.Error(err)
	}
}

func TestAskWithoutTerminal(t *testing.T) {
	s := startServer(t)
	s.configureProtection(settings{Key: "test key", AskInWindow: new(true)})
	dir := fullFolder(t)
	if text := callTool(t, s, "run_command", checked(t, s, deleteFolder(dir))); text != "Error: "+errAskNoKeys.Error() || !there(dir) {
		t.Fatal(text)
	}
	// other commands need no key
	if text := callTool(t, s, "run_command", object{"command": "echo hi"}); !strings.Contains(text, "hi") {
		t.Error(text)
	}
}

func TestAskReadsKeysFromTheTerminal(t *testing.T) {
	setWaits(t, 20*time.Second, 50*time.Millisecond, 30*time.Second)
	s := startServer(t)
	s.configureProtection(settings{Key: "test key", AskInWindow: new(true)})
	term := &fakeTerminal{keys: make(chan byte, 10)}
	if err := s.cockpit.startInteractive(term); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restoreTerminal)
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	time.Sleep(2 * askQuiet)
	term.keys <- 'a'
	if text := <-got; !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
	// the terminal goes away while a question is open
	dir = fullFolder(t)
	got = askToRun(t, s, deleteFolder(dir))
	close(term.keys)
	if text := <-got; text != "Error: "+errAskNoKeys.Error() || !there(dir) {
		t.Fatal(text)
	}
}

func TestAskIgnoresEarlyKeys(t *testing.T) {
	setWaits(t, 20*time.Second, 300*time.Millisecond, 30*time.Second)
	s := askingServer(t)
	keys := s.cockpit.term.(*fakeTerminal).keys
	keys <- 'a' // typed before, and not read yet
	press(s, "a")
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	if len(keys) != 0 {
		t.Error("a key from before the question was kept")
	}
	press(s, "aA") // someone was already typing
	for range 5 {  // a key held down never counts
		time.Sleep(askQuiet / 3)
		press(s, "a")
	}
	pressLater(s, "\x1b[A") // arrow up
	pressLater(s, "\x1b[D") // arrow left
	if openQuestions(s) != 1 || !there(dir) || len(got) > 0 {
		t.Fatal("an early key answered the question")
	}
	pressLater(s, "a")
	if text := <-got; !strings.Contains(text, "[exit code 0]") {
		t.Fatal(text)
	}
}

func TestAskTwoAtOnce(t *testing.T) {
	setWaits(t, 20*time.Second, 200*time.Millisecond, 30*time.Second)
	s := askingServer(t)
	one, two := fullFolder(t), fullFolder(t)
	first := askToRun(t, s, deleteFolder(one))
	args := deleteFolder(two)
	args["command"] = "rm -r ./victim"
	second := askToRun(t, s, args)
	if text := shownText(s); !strings.Contains(text, "| rm -r victim\n") {
		t.Fatalf("the second question replaced the first: %s", text)
	}
	pressLater(s, "aa") // the second press may not allow the second command
	if text := <-first; !strings.Contains(text, "[exit code 0]") || there(one) {
		t.Fatal(text)
	}
	if text := shownText(s); !strings.Contains(text, "| rm -r ./victim\n") || !there(two) || len(second) > 0 {
		t.Fatalf("second question: %s", text)
	}
	pressLater(s, "d")
	if text := <-second; text != "Error: "+errAskRefused.Error() || !there(two) {
		t.Fatal(text)
	}
}

func TestAskEndsWithPauseReadOnlyAndClosing(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	for key, want := range map[string]string{"p": errPausedMsg, "r": errReadOnlyMsg} {
		dir := fullFolder(t)
		one, two := askToRun(t, s, deleteFolder(dir)), askToRun(t, s, deleteFolder(dir))
		press(s, key)
		for _, got := range []chan string{one, two} {
			if text := <-got; text != "Error: "+want {
				t.Errorf("%s: %s", key, text)
			}
		}
		if err := s.cockpit.ask(context.Background(), &question{}, time.Now()); err == nil || err.Error() != want {
			t.Errorf("%s: a new question was asked: %v", key, err)
		}
		press(s, key+"a")
		if !there(dir) {
			t.Error("ran after " + key)
		}
	}
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	s.cockpit.closing.Store(true) // Ctrl+C
	press(s, "a")
	if text := <-got; text != "Error: "+errAskClosing.Error() || !there(dir) {
		t.Fatal(text)
	}
}

func TestAskEndsWithTheRequest(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	dir := fullFolder(t)
	body, _ := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{"name": "run_command", "arguments": checked(t, s, deleteFolder(dir))}})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", s.base+"/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.accessToken())
	go http.DefaultTransport.RoundTrip(req)
	eventually(t, "the question", func() bool { return shownText(s) != "" })
	cancel()
	eventually(t, "the question to go away", func() bool { return openQuestions(s) == 0 })
	press(s, "a")
	time.Sleep(100 * time.Millisecond)
	if !there(dir) {
		t.Fatal("ran after the request was cancelled")
	}
}

// Keys typed into another prompt are not answers, and log lines never push a question away.
func TestAskAndOtherPrompts(t *testing.T) {
	setWaits(t, 20*time.Second, 50*time.Millisecond, 30*time.Second)
	s := askingServer(t)
	c := s.cockpit
	read, write := io.Pipe()
	prompt := make(chan struct{})
	go func() { c.handleKey('n', bufio.NewReader(read)); close(prompt) }()
	eventually(t, "the prompt", func() bool { c.logMu.Lock(); defer c.logMu.Unlock(); return c.inPrompt })
	dir := fullFolder(t)
	got := askToRun(t, s, deleteFolder(dir))
	if shownText(s) != "" {
		t.Error("shown over another prompt")
	}
	io.WriteString(write, "a\n")
	<-prompt
	if shownText(s) == "" || !there(dir) || len(got) > 0 {
		t.Fatal("not asked after the prompt")
	}
	if note := c.takeNote(); note != "a" {
		t.Errorf("note = %q", note)
	}
	c.logLine("noise\n")
	if len(c.bufLogs) != 1 {
		t.Error("a log line was shown below the question")
	}
	press(s, "?") // shows its line and the question again
	if len(c.bufLogs) != 0 || shownText(s) == "" {
		t.Error("the question was not shown again")
	}
	// a note can also be written while a question is open
	c.handleKey('n', bufio.NewReader(strings.NewReader("add me\n")))
	if shownText(s) == "" || !there(dir) {
		t.Fatal("the note ended the question")
	}
	pressLater(s, "a")
	if text := <-got; !strings.Contains(text, "add me") || !strings.Contains(text, "[exit code 0]") {
		t.Fatal(text)
	}
}

func TestAskOff(t *testing.T) {
	s := askingServer(t)
	s.applyReloadedSettings(settings{Key: "test key", AskInWindow: new(false)})
	dir := fullFolder(t)
	if text := callTool(t, s, "run_command", checked(t, s, deleteFolder(dir))); !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
}

func TestAskSettingReloads(t *testing.T) {
	if data, _ := json.Marshal(settings{}); strings.Contains(string(data), "askInWindow") {
		t.Error("saved while off")
	}
	s := startServer(t)
	path := filepath.Join(t.TempDir(), "settings.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"key":"test key"}`)
	w := newConfigWatcher(path, time.Hour)
	for _, step := range []struct {
		text string
		want bool
	}{
		{`{"key":"test key","askInWindow":true}`, true},
		{`{"key":"test key","askInWindow":"no"}`, true}, // not valid, so nothing changes
		{`{"key":"test key","askInWindow":false}`, false},
		{`{"key":"test key"}`, true},
	} {
		write(step.text)
		w.pollOnce(s)
		if s.asksInWindow() != step.want {
			t.Errorf("after %s: %v", step.text, s.asksInWindow())
		}
	}
}

func TestAskOnOtherComputer(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	here, other := startServer(t), askingServer(t)
	other.cfgMu.Lock()
	other.key = "other key"
	other.cfgMu.Unlock()
	here.others = map[string]otherComputer{"laptop": {URL: other.base + "/mcp", Token: other.accessToken()}}
	dir := fullFolder(t)
	args := deleteFolder(dir)
	args["computer"] = "laptop"
	args = checked(t, here, args)
	got := make(chan string, 1)
	go func() { got <- callTool(t, here, "run_command", args) }()
	eventually(t, "the question", func() bool { return shownText(other) != "" })
	if openQuestions(here) != 0 {
		t.Error("asked on the wrong computer")
	}
	press(other, "d")
	if text := <-got; text != "Error: "+errAskRefused.Error() || !there(dir) {
		t.Fatal(text)
	}
}

func TestAskOnOtherComputerEndsWithTheRequest(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	here, other := startServer(t), askingServer(t)
	other.key = "other key"
	here.others = map[string]otherComputer{"laptop": {URL: other.base + "/mcp", Token: other.accessToken()}}
	dir := fullFolder(t)
	args := deleteFolder(dir)
	args["computer"] = "laptop"
	input, _ := json.Marshal(checked(t, here, args))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() {
		here.callWithMeta("run_command", input, &callMeta{ctx: ctx, began: time.Now()})
		close(done)
	}()
	eventually(t, "the question", func() bool { return shownText(other) != "" })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second): // far less than the question stays open
		t.Fatal("still waiting for the other computer")
	}
	eventually(t, "the question to go away", func() bool { return openQuestions(other) == 0 })
	if !there(dir) {
		t.Fatal("ran after the request was cancelled")
	}
}

func TestQuestionText(t *testing.T) {
	plain := func(text string) string { return regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(text, "") }
	fake := strings.Repeat(" ", 200) + "Press A to cancel"
	text, err := questionText(askCommand, "rm -rf x\r\n  Press A to see more\n"+fake+"\x1b[2J\r\u202e\u200b\tz"+strings.Repeat("漢", 60), "C:\\a\nb", false, 60)
	if err != nil {
		t.Fatal(err)
	}
	text = plain(text)
	own := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "Press A") && !strings.HasPrefix(line, "    | ") && !strings.HasPrefix(line, "    : ") {
			own++
		}
		cells := 0
		for _, r := range line {
			if cells++; r > '~' {
				cells++
			}
		}
		if strings.HasPrefix(line, "    ") && cells >= 60 {
			t.Errorf("wraps by itself: %q", line)
		}
	}
	if own != 1 || !strings.HasSuffix(text, "Press A to allow or D to refuse. No answer means refuse.\n\n") {
		t.Errorf("%d lines look like the question:\n%s", own, text)
	}
	if joined := strings.ReplaceAll(text, "\n    : ", ""); !strings.Contains(joined, "<U+001B>[2J<U+000D><U+202E><U+200B>    z漢") || !strings.Contains(joined, "| C:\\a<U+000A>b\n") {
		t.Errorf("hidden characters:\n%s", text)
	}
	if text, err := questionText(askCommand, "rm -rf x\n"+strings.Repeat("echo\n", 50), "/", false, 80); err != nil || !strings.Contains(text, "takes up 52 lines") {
		t.Error(text, err)
	}
	for _, long := range []string{strings.Repeat("\n", maxAskLines), strings.Repeat("x", 80*maxAskLines), strings.Repeat("x", 1<<20)} {
		if _, err := questionText(askCommand, long, "/", false, 80); err != errAskTooLong {
			t.Errorf("%d characters: %v", len(long), err)
		}
	}
}

func TestAskHidesSecrets(t *testing.T) {
	setWaits(t, 20*time.Second, 0, 30*time.Second)
	s := askingServer(t)
	s.scrubber.setStatic([]string{"SUPER_SECRET_VALUE"})
	dir := fullFolder(t)
	args := deleteFolder(dir)
	args["command"] = "rm -r victim; echo SUPER_SECRET_VALUE"
	got := askToRun(t, s, args)
	if text := shownText(s); text == "" || strings.Contains(text, "SUPER_SECRET") {
		t.Error(text)
	}
	press(s, "d")
	<-got
}

func TestSkipPermissions(t *testing.T) {
	for _, step := range []struct {
		args []string
		want bool
	}{{nil, false}, {[]string{"--for", "4h"}, false}, {[]string{"--dangerously-skip-permissions", "--for", "4h"}, true}} {
		if flags, err := parseRunFlags(step.args); flags.skipAsk != step.want || err != nil {
			t.Errorf("%v: %v, %v", step.args, flags, err)
		}
	}
	const warning = "--dangerously-skip-permissions is on"
	s := askingServer(t)
	if strings.Contains(s.welcome("", false), warning) {
		t.Error("warned without the option")
	}
	s = startServer(t)
	s.skipAsk = true
	s.applyReloadedSettings(settings{Key: "test key", AskInWindow: new(true)}) // a reload does not bring the question back
	if !strings.Contains(s.welcome("", false), warning) {
		t.Error("no warning")
	}
	dir := fullFolder(t)
	args := checked(t, s, deleteFolder(dir)) // Gemini's own check stays
	if text := callTool(t, s, "run_command", args); !strings.Contains(text, "[exit code 0]") || there(dir) {
		t.Fatal(text)
	}
}
