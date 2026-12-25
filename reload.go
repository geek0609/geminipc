package main

import (
	"context"
	"crypto/sha256"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

const defaultReloadInterval = 2 * time.Second

type configWatcher struct {
	path     string
	interval time.Duration

	seeded   bool
	lastMod  time.Time
	lastSize int64
	lastHash [32]byte

	hasBad  bool
	badMod  time.Time
	badSize int64
}

func newConfigWatcher(path string, interval time.Duration) *configWatcher {
	if interval <= 0 {
		interval = defaultReloadInterval
	}
	w := &configWatcher{path: path, interval: interval}
	w.seed()
	return w
}

func (w *configWatcher) seed() {
	info, err := os.Stat(w.path)
	if err != nil {
		return
	}
	data, err := os.ReadFile(w.path)
	if err != nil {
		return
	}
	w.seeded = true
	w.lastMod = info.ModTime()
	w.lastSize = info.Size()
	w.lastHash = sha256.Sum256(data)
}

func (w *configWatcher) start(ctx context.Context, s *server) {
	go func() {
		tick := time.NewTicker(w.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_, _ = w.pollOnce(s)
			}
		}
	}()
}

// pollOnce inspects the config file and applies hot-reloadable fields if changed and valid.
// Invalid JSON or transient read errors log once per file state and keep the previous valid config.
func (w *configWatcher) pollOnce(s *server) (bool, error) {
	info, err := os.Stat(w.path)
	if err != nil {
		return false, err
	}
	if w.seeded && info.ModTime().Equal(w.lastMod) && info.Size() == w.lastSize {
		return false, nil
	}
	data, err := w.readFile(s)
	if err != nil {
		if !w.hasBad || !info.ModTime().Equal(w.badMod) || info.Size() != w.badSize {
			logf("Config reload skipped: could not read %s (%v); keeping previous settings", w.path, err)
			w.hasBad, w.badMod, w.badSize = true, info.ModTime(), info.Size()
		}
		return false, err
	}
	sum := sha256.Sum256(data)
	if w.seeded && sum == w.lastHash {
		w.lastMod = info.ModTime()
		w.lastSize = info.Size()
		return false, nil
	}
	next, err := parseSettings(data)
	if err != nil {
		if !w.hasBad || !info.ModTime().Equal(w.badMod) || info.Size() != w.badSize {
			logf("Settings not reloaded, the previous ones stay in use: %v", err)
			w.hasBad, w.badMod, w.badSize = true, info.ModTime(), info.Size()
		}
		return false, err
	}
	w.hasBad = false
	w.seeded = true
	w.lastMod = info.ModTime()
	w.lastSize = info.Size()
	w.lastHash = sum

	s.applyReloadedSettings(next)
	warnOnce(settingsWarnings(data, next))
	return true, nil
}

// readFile also applies the phone, in one step with reading it, so that it can't undo what the m key saves at that moment.
func (w *configWatcher) readFile(s *server) ([]byte, error) {
	s.phoneFileMu.Lock()
	data, err := os.ReadFile(w.path)
	removed, ignored := false, false
	if err == nil {
		if next, err := parseSettings(data); err == nil {
			removed, ignored = s.reloadPhone(next.Phone)
		}
	}
	s.phoneFileMu.Unlock()
	if removed {
		s.cockpit.dropLate()
		logf("The phone was removed from the settings. It can no longer answer questions")
	}
	if ignored {
		if phone := s.pairedAnywhere(); phone != nil {
			s.scrubber.addDynamic(phone.Push) // still in use, but no longer in the settings
		}
		logf("The phone in %s was changed outside this window. The change is ignored until geminipc starts again. If you did not do that, delete \"phone\" from that file now", w.path)
	}
	return data, err
}

func diffMapKeys[V any](oldMap, newMap map[string]V) (added, removed []string) {
	for k := range newMap {
		if _, ok := oldMap[k]; !ok {
			added = append(added, k)
		}
	}
	for k := range oldMap {
		if _, ok := newMap[k]; !ok {
			removed = append(removed, k)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func (s *server) applyReloadedSettings(next settings) {
	newPol := newPathPolicy(next.DenyPaths, next.AllowPaths)

	s.cfgMu.Lock()
	compAdded, compRemoved := diffMapKeys(s.others, next.Computers)
	projAdded, projRemoved := diffMapKeys(s.projects, next.Projects)
	keyChanged := next.Key != "" && next.Key != s.key
	if keyChanged {
		s.key = next.Key
	}
	effectiveKey := s.key
	s.others = maps.Clone(next.Computers)
	s.projects = maps.Clone(next.Projects)
	s.policy = newPol
	s.mcpMode = strings.TrimSpace(next.MCPMode)
	asks := onByDefault(next.AskInWindow)
	askChanged := s.askInWindow != asks
	s.askInWindow = asks
	connectionChanged := s.connection != next.connectionID()
	s.connection = next.connectionID()
	s.cfgMu.Unlock()

	if len(compAdded) > 0 {
		logf("Reloaded computers added: %s", strings.Join(compAdded, ", "))
	}
	if len(compRemoved) > 0 {
		logf("Reloaded computers removed: %s", strings.Join(compRemoved, ", "))
	}
	if len(projAdded) > 0 {
		logf("Reloaded projects added: %s", strings.Join(projAdded, ", "))
	}
	if len(projRemoved) > 0 {
		logf("Reloaded projects removed: %s", strings.Join(projRemoved, ", "))
	}
	if askChanged && asks && s.skipAsk {
		logf("askInWindow is on, but geminipc was started with --dangerously-skip-permissions, so no command waits for a key")
	} else if askChanged && asks {
		logf("askInWindow is on: deletes outside the project and commands that change a disk wait for a key in this window")
	} else if askChanged {
		logf("askInWindow is OFF: no command waits for a key in this window anymore")
	}
	if l := activityFile.Load(); l != nil {
		on := onByDefault(next.ActivityLog)
		if !on && l.isOn() {
			logf("The activity log is off")
		}
		l.set(on)
	}
	if connectionChanged {
		logf("The connection setting changed. Restart geminipc to use it")
	}
	s.secretPending.Store(next.SecretPending)
	if keyChanged {
		logf("The client secret was replaced, so Gemini is disconnected. Enter the new one there. If you don't see it anywhere, restart geminipc")
	}

	next.Key = effectiveKey
	s.syncSecrets(next)
	if s.mcpMgr != nil {
		s.mcpMgr.reconcile(next.MCPServers)
	}
}
