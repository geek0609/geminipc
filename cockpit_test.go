package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestCockpitPauseReadOnlyAndSteerNote(t *testing.T) {
	here, remote := startServer(t), startServer(t)
	remote.key = "remote key"
	remoteReached := false
	remote.others = nil
	here.others = map[string]otherComputer{
		"laptop": {URL: remote.base + "/mcp", Token: remote.accessToken()},
	}
	t.Cleanup(here.undo.cleanup)
	t.Cleanup(remote.undo.cleanup)

	file := filepath.Join(t.TempDir(), "test.txt")
	if err := os.WriteFile(file, []byte("initial"), 0o644); err != nil {
		t.Fatal(err)
	}
	up := callTool(t, here, "upload_link", object{"computer": "main", "path": file})
	down := callTool(t, here, "download_link", object{"computer": "main", "path": file})

	// 1. Pause mode refuses tools/call immediately and returns 503 on GET/PUT /link/.
	here.cockpit.paused.Store(true)
	if got := callTool(t, here, "read_file", object{"computer": "main", "path": file}); got != "Error: "+errPausedMsg {
		t.Errorf("paused read_file = %q", got)
	}
	if resp, _ := send(t, "GET", down, ""); resp.StatusCode != 503 {
		t.Errorf("paused GET /link = %d, want 503", resp.StatusCode)
	}
	if resp, _ := send(t, "PUT", up, "x", "X-Replace", "yes"); resp.StatusCode != 503 {
		t.Errorf("paused PUT /link = %d, want 503", resp.StatusCode)
	}
	here.cockpit.paused.Store(false)
	if got := callTool(t, here, "read_file", object{"computer": "main", "path": file}); got != "initial" {
		t.Errorf("resumed read_file = %q", got)
	}

	// 2. Read-only mode allows read-only tools & GET /link/, blocks destructive tools, PUT /link/, non-RO MCP, and forwarded destructive tools!
	here.cockpit.readOnly.Store(true)
	for _, tc := range []struct {
		tool string
		args object
	}{
		{"read_file", object{"computer": "main", "path": file}},
		{"list_files", object{"computer": "main", "path": filepath.Dir(file)}},
		{"search_files", object{"computer": "main", "path": filepath.Dir(file)}},
		{"list_jobs", object{"computer": "main"}},
		{"recent_activity", object{"computer": "main"}},
	} {
		if got := callTool(t, here, tc.tool, tc.args); strings.HasPrefix(got, "Error: ") {
			t.Errorf("read-only rejected %s: %q", tc.tool, got)
		}
	}
	if resp, _ := send(t, "GET", down, ""); resp.StatusCode != 200 {
		t.Errorf("read-only GET /link = %d, want 200", resp.StatusCode)
	}

	// Attach a fake non-readOnly MCP tool directly.
	here.mcpTools = map[string]mcpTool{
		"mcp_fake_mut": {about: object{"name": "mcp_fake_mut", "annotations": object{"readOnlyHint": false, "destructiveHint": true}}},
	}
	for _, tc := range []struct {
		tool string
		args object
	}{
		{"run_command", object{"computer": "main", "command": "echo hi"}},
		{"write_file", object{"computer": "main", "path": file, "content": "x"}},
		{"edit_file", object{"computer": "main", "path": file, "old_text": "initial", "new_text": "x"}},
		{"stop_command", object{"computer": "main", "job": 1}},
		{"trash_file", object{"computer": "main", "path": file}},
		{"mcp_fake_mut", object{}},
		{"run_command", object{"computer": "laptop", "command": "echo hi"}},
	} {
		if got := callTool(t, here, tc.tool, tc.args); got != "Error: "+errReadOnlyMsg {
			t.Errorf("read-only allowed %s (%v): %q", tc.tool, tc.args, got)
		}
	}
	if resp, _ := send(t, "PUT", up, "x", "X-Replace", "yes"); resp.StatusCode != 403 {
		t.Errorf("read-only PUT /link = %d, want 403", resp.StatusCode)
	}
	if remoteReached {
		t.Error("remote should not be reached in read-only mode")
	}
	// Verify remote laptop's file was untouched.
	if got := remote.ledger.format(10); got != "No recent activity in this session." {
		t.Errorf("remote ledger unexpectedly recorded activity: %s", got)
	}
	here.cockpit.readOnly.Store(false)

	// 3. Steer note prepends once to built-in tool result, and once to MCP tool result.
	here.cockpit.setNote("check the logs first\u200b")
	got := callTool(t, here, "read_file", object{"computer": "main", "path": file})
	wantPrefix := "[Note from user at terminal: check the logs first]\n\n"
	if got != wantPrefix+"initial" {
		t.Errorf("steer note built-in = %q, want %q", got, wantPrefix+"initial")
	}
	// Next call must NOT repeat the note.
	if got := callTool(t, here, "read_file", object{"computer": "main", "path": file}); got != "initial" {
		t.Errorf("steer note repeated: %q", got)
	}

	// MCP prepend helper works on both json.RawMessage and object results.
	rawMCP := json.RawMessage(`{"content":[{"type":"text","text":"mcp body"}]}`)
	rawWithNote := prependMCPNote(rawMCP, "focus on tests").(json.RawMessage)
	if !strings.Contains(string(rawWithNote), `[Note from user at terminal: focus on tests]\n\nmcp body`) {
		t.Errorf("prependMCPNote(raw) = %s", rawWithNote)
	}
	objMCP := object{"content": []object{{"type": "text", "text": "err"}}}
	objWithNote := prependMCPNote(objMCP, "stop soon").(object)
	if objWithNote["content"].([]object)[0]["text"] != "[Note from user at terminal: stop soon]\n\nerr" {
		t.Errorf("prependMCPNote(object) = %+v", objWithNote)
	}

	// Single-keystroke handlers toggle pause/readOnly and queue note via handleKey.
	here.cockpit.handleKey('p', bufio.NewReader(strings.NewReader("")))
	if !here.cockpit.paused.Load() {
		t.Error("handleKey('p') did not enable pause")
	}
	here.cockpit.handleKey('r', bufio.NewReader(strings.NewReader("")))
	if !here.cockpit.readOnly.Load() {
		t.Error("handleKey('r') did not enable read-only")
	}
	here.cockpit.handleKey('n', bufio.NewReader(strings.NewReader("slow down\n")))
	if note := here.cockpit.takeNote(); note != "slow down" {
		t.Errorf("handleKey('n') note = %q", note)
	}
}

func TestUndoTapeAndTrashFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	s := startServer(t)
	dir := t.TempDir()

	// 1. New file created by write_file -> undo removes it.
	newFile := filepath.Join(dir, "new.txt")
	callTool(t, s, "write_file", object{"path": newFile, "content": "brand new"})
	entries := s.undo.list()
	if len(entries) != 1 || entries[0].Existed {
		t.Fatalf("expected 1 new-file undo entry, got %+v", entries)
	}
	if _, err := s.undo.revert(entries[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Errorf("undo did not remove newly created file")
	}

	// 2. Existing file overwritten by write_file -> undo restores original bytes.
	existing := filepath.Join(dir, "exist.txt")
	os.WriteFile(existing, []byte("v1"), 0o644)
	callTool(t, s, "write_file", object{"path": existing, "content": "v2"})
	idWrite := s.undo.list()[0].ID

	// 3. edit_file -> undo restores pre-edit bytes.
	callTool(t, s, "edit_file", object{"path": existing, "old_text": "v2", "new_text": "v3"})
	idEdit := s.undo.list()[0].ID

	// 4. PUT /link/ with X-Replace: yes -> undo restores prior bytes.
	up := callTool(t, s, "upload_link", object{"path": existing})
	if resp, _ := send(t, "PUT", up, "v4", "X-Replace", "yes"); resp.StatusCode != 201 {
		t.Fatalf("upload replace status = %d", resp.StatusCode)
	}
	idUpload := s.undo.list()[0].ID

	for _, step := range []struct {
		id   int
		want string
	}{
		{idUpload, "v3"},
		{idEdit, "v2"},
		{idWrite, "v1"},
	} {
		if _, err := s.undo.revert(step.id); err != nil {
			t.Fatalf("revert(%d): %v", step.id, err)
		}
		if data, _ := os.ReadFile(existing); string(data) != step.want {
			t.Errorf("after revert(%d) got %q, want %q", step.id, data, step.want)
		}
	}

	// 5. Eviction cap removes oldest snapshots.
	capped := &undoTape{maxSingle: 100, maxTotal: 50}
	fA := filepath.Join(dir, "capA.txt")
	fB := filepath.Join(dir, "capB.txt")
	os.WriteFile(fA, []byte(strings.Repeat("a", 40)), 0o644)
	os.WriteFile(fB, []byte(strings.Repeat("b", 40)), 0o644)
	idA, err := capped.write("write", fA, strings.NewReader("new"), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capped.write("write", fB, strings.NewReader("new"), true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := capped.revert(idA); err == nil || !strings.Contains(err.Error(), "no snapshot") {
		t.Errorf("evicted snapshot revert = %v, want no snapshot error", err)
	}
	capped.cleanup()

	// 6. trash_file moves file & folder into persistent ~/.geminipc-trash/, refuses denied paths,
	//    restores on undo, refuses to clobber recreated path, and survives undo.cleanup().
	cfg := filepath.Join(home, ".geminipc.json")
	os.WriteFile(cfg, []byte(`{"key":"k"}`), 0o600)
	if got := callTool(t, s, "trash_file", object{"path": cfg}); got != "Error: "+errPathBlocked.Error() {
		t.Errorf("trash_file denied = %q", got)
	}

	trashTarget := filepath.Join(dir, "bye.txt")
	os.WriteFile(trashTarget, []byte("precious"), 0o644)
	res := callTool(t, s, "trash_file", object{"path": trashTarget})
	if !strings.Contains(res, ".geminipc-trash") {
		t.Fatalf("trash_file = %q", res)
	}
	trashEntry := s.undo.list()[0]
	if _, err := os.Stat(trashTarget); !os.IsNotExist(err) {
		t.Fatal("trashed file still exists at original location")
	}
	if _, err := os.Stat(trashEntry.Snapshot); err != nil {
		t.Fatalf("trashed file missing from persistent trash: %v", err)
	}

	// Refuse to clobber if a new file was recreated at the original path.
	os.WriteFile(trashTarget, []byte("replacement"), 0o644)
	if _, err := s.undo.revert(trashEntry.ID); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("trash revert clobbered existing file: %v", err)
	}
	os.Remove(trashTarget)
	if _, err := s.undo.revert(trashEntry.ID); err != nil {
		t.Fatalf("trash revert failed: %v", err)
	}
	if data, _ := os.ReadFile(trashTarget); string(data) != "precious" {
		t.Errorf("restored trash file = %q, want precious", data)
	}

	// Trash a directory, then run undo.cleanup() -> persistent ~/.geminipc-trash MUST remain intact!
	trashSub := filepath.Join(dir, "folder")
	os.MkdirAll(trashSub, 0o755)
	os.WriteFile(filepath.Join(trashSub, "inside.txt"), []byte("keep"), 0o644)
	callTool(t, s, "trash_file", object{"path": trashSub})
	dirEntry := s.undo.list()[0]
	s.undo.cleanup()
	if data, err := os.ReadFile(filepath.Join(dirEntry.Snapshot, "inside.txt")); err != nil || string(data) != "keep" {
		t.Fatalf("undo.cleanup() damaged persistent trash dir: %q %v", data, err)
	}
}

func TestRecentActivityLedger(t *testing.T) {
	s := startServer(t)
	secret := "LEDGER_SECRET_TOKEN_999"
	s.scrubber.setStatic([]string{secret})

	if got := callTool(t, s, "recent_activity", object{}); got != "No recent activity in this session." {
		t.Errorf("empty ledger = %q", got)
	}

	// Starting a shell is slow on Windows. A file that isn't there is recorded the same way, so one command is enough.
	folder := t.TempDir()
	for i := 1; i < 30; i++ {
		callTool(t, s, "read_file", object{"path": filepath.Join(folder, fmt.Sprintf("item-%d %s", i, secret))})
	}
	callTool(t, s, "run_command", object{"command": "echo item-30 " + secret})
	got := callTool(t, s, "recent_activity", object{})
	if strings.Contains(got, secret) {
		t.Fatalf("recent_activity leaked secret:\n%s", got)
	}
	if strings.Contains(got, "recent_activity") {
		t.Errorf("recent_activity recorded itself:\n%s", got)
	}
	if strings.Contains(got, "item-5 ") || !strings.Contains(got, "item-30") || !strings.Contains(got, "item-6") {
		t.Errorf("ledger ring cap (25) incorrect:\n%s", got)
	}
}

func TestAutoShutdownTimersAndFlags(t *testing.T) {
	now := time.Now()
	started := now.Add(-2 * time.Hour)
	lastAct := now.Add(-90 * time.Minute)

	if done, _ := shouldShutdownTimer(now, started, lastAct, time.Hour, 0, 1); done {
		t.Error("--idle must not fire while a job is active")
	}
	if done, msg := shouldShutdownTimer(now, started, lastAct, time.Hour, 0, 0); !done || !strings.Contains(msg, "Idle timeout") {
		t.Errorf("--idle with 0 jobs = (%v, %q)", done, msg)
	}
	if done, msg := shouldShutdownTimer(now, started, now, 0, 2*time.Hour, 2); !done || !strings.Contains(msg, "time limit") {
		t.Errorf("--for did not fire at deadline = (%v, %q)", done, msg)
	}
	if done, _ := shouldShutdownTimer(now, now.Add(-30*time.Minute), now.Add(-10*time.Minute), time.Hour, 2*time.Hour, 0); done {
		t.Error("timer fired before deadline")
	}

	idle, total, skip, err := parseRunFlags([]string{"--idle", "30m", "--for", "4h"})
	if err != nil || skip || idle != 30*time.Minute || total != 4*time.Hour {
		t.Errorf("parseRunFlags valid = (%v, %v, %v)", idle, total, err)
	}
	for _, bad := range [][]string{
		{"--unknown"},
		{"--idle", "0s"},
		{"--for", "-5m"},
		{"--idle", "notaduration"},
		{"extra"},
	} {
		if _, _, _, err := parseRunFlags(bad); err == nil {
			t.Errorf("parseRunFlags(%v) unexpectedly succeeded", bad)
		}
	}
}

func TestUndoRejectsLaterChanges(t *testing.T) {
	for _, existing := range []bool{false, true} {
		tape := newUndoTape()
		t.Cleanup(tape.cleanup)
		path := filepath.Join(t.TempDir(), "user.txt")
		if existing {
			if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		id, err := tape.write("write", path, strings.NewReader("saved"), true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("later"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := tape.revert(id); err == nil {
			t.Fatal("undo accepted changed file")
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "later" {
			t.Fatal("lost subsequent edits", err)
		}
	}
}

func TestFailedUploadLeavesNoUndo(t *testing.T) {
	tape := newUndoTape()
	t.Cleanup(tape.cleanup)
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []io.Reader{iotest.ErrReader(io.ErrUnexpectedEOF), strings.NewReader("conflict")} {
		if _, err := tape.write("upload", path, reader, false, nil); err == nil {
			t.Fatal("failed upload accepted")
		}
		if len(tape.list()) != 0 {
			t.Fatal("failed upload created an undo entry")
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
			t.Fatal("upload changed file", err)
		}
	}
}
