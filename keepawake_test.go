package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestKeepAwakeFlag(t *testing.T) {
	for _, step := range []struct {
		args []string
		want runFlags
	}{
		{nil, runFlags{}},
		{[]string{"--for", "4h"}, runFlags{maxFor: 4 * time.Hour}},
		{[]string{"--keep-awake"}, runFlags{keepAwake: true}},
		{[]string{"--idle", "1h", "--keep-awake", "--dangerously-skip-permissions"}, runFlags{idleFor: time.Hour, skipAsk: true, keepAwake: true}},
	} {
		if got, err := parseRunFlags(step.args); err != nil || got != step.want {
			t.Errorf("%v: %+v, %v", step.args, got, err)
		}
	}
	if _, err := parseRunFlags([]string{"--keep-awake", "2h"}); err == nil {
		t.Error("accepted a duration")
	}
	if !strings.Contains(usage, "--keep-awake") {
		t.Error("not in the help")
	}
}

func TestKeepAwakeText(t *testing.T) {
	s := startServer(t)
	if text := s.welcome("", false); strings.Contains(text, "--keep-awake") {
		t.Error("mentioned without the option:", text)
	}
	s.awakeText = awakeLines(awake{note: "A note."}, nil)
	if text := s.welcome("", false); !strings.Contains(text, "--keep-awake is on.") || !strings.Contains(text, "Closing the lid") || !strings.Contains(text, "A note.") {
		t.Error(text)
	}
	s.awakeText = awakeLines(awake{note: "A note."}, errors.New("no \x1b[2Jluck"))
	if text := s.welcome("", false); strings.Contains(text, "is on") || strings.Contains(s.awakeText, "\n") || strings.Contains(text, "\x1b[2J") || !strings.Contains(text, "This computer can still go to sleep.") {
		t.Errorf("%q", text)
	}
}
