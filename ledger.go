package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	maxLedgerEntries = 25
	maxLedgerSummary = 120
)

type activityEntry struct {
	At        time.Time
	Computer  string
	Tool      string
	Summary   string
	Status    string
	UndoID    int
	SpillPath string
}

// activityLedger keeps a bounded ring buffer of the last 25 sanitized tool actions.
type activityLedger struct {
	mu      sync.Mutex
	entries []activityEntry
}

func newActivityLedger() *activityLedger {
	return &activityLedger{}
}

func (l *activityLedger) record(e activityEntry, scrubber *secretScrubber) {
	if l == nil {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	e.Summary = visible(e.Summary)
	if scrubber != nil {
		e.Summary = scrubber.redact(e.Summary)
		e.Status = scrubber.redact(e.Status)
	}
	e.Summary = truncateRunes(strings.ReplaceAll(e.Summary, "\n", " "), maxLedgerSummary)
	l.mu.Lock()
	l.entries = append(l.entries, e)
	if len(l.entries) > maxLedgerEntries {
		l.entries = append([]activityEntry(nil), l.entries[len(l.entries)-maxLedgerEntries:]...)
	}
	l.mu.Unlock()
}

func (l *activityLedger) format(limit int) string {
	if limit <= 0 || limit > maxLedgerEntries {
		limit = maxLedgerEntries
	}
	var snap []activityEntry
	if l != nil {
		l.mu.Lock()
		n := min(limit, len(l.entries))
		snap = make([]activityEntry, n)
		for i := 0; i < n; i++ {
			snap[i] = l.entries[len(l.entries)-1-i]
		}
		l.mu.Unlock()
	}
	openJobs := listJobs()
	if len(snap) == 0 && openJobs == "No open jobs." {
		return "No recent activity in this session."
	}
	var out strings.Builder
	for _, e := range snap {
		comp := e.Computer
		if comp == "" {
			comp = "main"
		}
		line := fmt.Sprintf("%s  [%s] %s", e.At.Format("15:04:05"), comp, e.Tool)
		if e.Summary != "" {
			line += "  " + e.Summary
		}
		line += "  (" + e.Status + ")"
		if e.UndoID > 0 {
			line += fmt.Sprintf("  #u%d", e.UndoID)
		}
		if e.SpillPath != "" {
			line += "  [spill: " + e.SpillPath + "]"
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	if openJobs != "No open jobs." {
		out.WriteString("Open jobs:\n")
		out.WriteString(openJobs)
		out.WriteByte('\n')
	}
	return strings.TrimRight(out.String(), "\n")
}
