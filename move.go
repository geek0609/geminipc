package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type fileMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// movedItem is a move that was made. All paths are the real ones.
type movedItem struct {
	from, to string // from is "" when undo has put it back, but not yet what is in old
	old      string // where the file is now that was at to before, in the trash
	sameFile bool   // only capital letters changed
	partial  bool   // a folder on another drive that could not be deleted completely, so to is only a copy
}

// mover makes the moves of one call, in order.
type mover struct {
	match     pathMatcher
	base      string // relative paths start here
	overwrite bool
	all       []fileMove
	now       int            // the one of all that is being made
	leaves    map[string]int // which move of all takes each canonical path away, for the last one that does

	moved   []movedItem
	folders []string        // that were created, each after the one it is in
	taken   map[string]bool // canonical paths that this call moved something to
	stuck   map[string]bool // canonical paths that this call could not move away
	notes   []string        // about moves that were made, but not completely
}

// full is filepath.Abs, but relative to the folder of the call.
func (m *mover) full(path string) string {
	path = expandHome(path)
	if !filepath.IsAbs(path) && filepath.VolumeName(path) == "" && !os.IsPathSeparator(path[0]) {
		path = filepath.Join(m.base, path)
	}
	if abs, err := filepath.Abs(path); err == nil { // on Windows, a. is another name for a
		return abs
	}
	return filepath.Clean(path)
}

// holds reports whether a path or a folder that it is in is one of these.
func holds(places map[string]bool, path string) bool {
	for ; !places[path]; path = filepath.Dir(path) {
		if filepath.Dir(path) == path {
			return false
		}
	}
	return true
}

// leavesLater finds moves in the wrong order, such as a to b, then b to c. Made like that, they would
// move a to c.
func (m *mover) leavesLater(path string) error {
	if m.leaves == nil {
		m.leaves = map[string]int{}
		for i, x := range m.all {
			if real, err := m.place(longName(m.full(x.From))); err == nil {
				m.leaves[normalizeCaseForFS(real)] = i
			}
		}
	}
	if i := m.leaves[normalizeCaseForFS(path)]; i > m.now {
		return fmt.Errorf("#%d moves %s away only after this. Put that one first, and to swap two, move one to a temporary name first", i+1, path)
	}
	return nil
}

// isLink also finds junctions on Windows, but not files in OneDrive, which look similar.
func isLink(path string, info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 && !info.IsDir() && !regularFile(path, info)
}

// place is where a file or link itself is, without following it when it is a link.
func (m *mover) place(path string) (string, error) {
	dir, err := m.match.resolve(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	path = filepath.Join(dir, filepath.Base(path))
	if m.match.matches(normalizeCaseForFS(path)) {
		return "", errPathBlocked
	}
	return path, nil
}

// source checks what is to be moved and gives its real path, so that undo brings back the real name too.
func (m *mover) source(path string) (string, os.FileInfo, error) {
	real, err := m.match.resolve(path) // for a link, what it leads to
	if err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", nil, err
	}
	link := isLink(path, info)
	if link {
		if real, err = m.place(longName(path)); err != nil {
			return "", nil, err
		}
	}
	if filepath.Dir(real) == real {
		return "", nil, errors.New("this is a whole drive, which can't be moved")
	}
	// somewhere else its contents would have a new path, which the policy does not block
	if (link || info.IsDir()) && m.match.holdsDenied(path) {
		return "", nil, errors.New("this folder has something inside that geminipc blocks, such as keys or settings, so it can't be moved as a whole. Move only what the user wants moved")
	}
	return real, info, nil
}

// bringsDenied reports whether a folder has something inside that would get a blocked path. to is canonical.
func (m pathMatcher) bringsDenied(from, to string) bool {
	return slices.ContainsFunc(slices.Concat(m.denied, m.sensitive), func(d string) bool {
		rest, inside := strings.CutPrefix(d, to+string(filepath.Separator))
		if !inside || !m.matches(d) {
			return false
		}
		_, err := lstat(filepath.Join(from, rest))
		return !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
	})
}

// sameName reports whether two paths are the same entry of a folder, such as a.txt and A.txt on Windows, and
// not two hard links to one file. Which names are the same depends on the drive, so the folder has to tell.
func sameName(from, to string) bool {
	if a, err := os.Stat(filepath.Dir(from)); err != nil {
		return false
	} else if b, err := os.Stat(filepath.Dir(to)); err != nil || !os.SameFile(a, b) {
		return false
	}
	entries, err := os.ReadDir(filepath.Dir(to))
	return err == nil && !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == filepath.Base(to) })
}

func (m *mover) move(x fileMove) error {
	src, info, err := m.source(m.full(x.From))
	if err != nil {
		return err
	}
	to := m.full(x.To)
	dst, err := m.match.resolve(to)
	if err != nil {
		return err
	}
	into := os.IsPathSeparator(x.To[len(x.To)-1])
	if now, err := os.Stat(to); !into && err == nil {
		into = now.IsDir() && !os.SameFile(now, info) // the same one when only capital letters change
		if there, err := os.Lstat(to); err == nil && os.SameFile(there, info) {
			into = false // a link to a folder
		}
		if into && info.IsDir() {
			if err := m.leavesLater(dst); err != nil {
				return err
			}
		}
	}
	if into {
		to = filepath.Join(to, filepath.Base(src))
		if dst, err = m.match.resolve(to); err != nil {
			return err
		}
	}

	replaces := false
	if there, err := os.Lstat(to); err == nil {
		if dst, err = m.place(to); err != nil {
			return err
		}
		if os.SameFile(there, info) && dst == src {
			return errors.New("it is already there")
		}
		if os.SameFile(there, info) && sameName(src, dst) {
			if err := os.Rename(src, dst); err != nil {
				return err
			}
			m.done(movedItem{from: src, to: dst, sameFile: true})
			return nil
		}
		later := m.leavesLater(dst)
		switch place := normalizeCaseForFS(dst); {
		case there.IsDir():
			return fmt.Errorf("there is already a folder %s. To merge them, move what is inside", dst)
		case holds(m.taken, place):
			return fmt.Errorf("this call already moved another file to %s. Give this one another name. If that should be a folder, end to with /", dst)
		case later != nil:
			return later
		case !m.overwrite || info.IsDir():
			return alreadyThere(dst)
		case holds(m.stuck, place):
			return fmt.Errorf("%s should have been moved away first, but that failed", dst)
		}
		replaces = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if info.IsDir() {
		target := normalizeCaseForFS(dst)
		if within(target, []string{normalizeCaseForFS(src)}) {
			return errors.New("a folder can't be moved into itself")
		}
	}
	if m.match.bringsDenied(src, normalizeCaseForFS(dst)) { // a link to a folder can do that too
		return errPathBlocked
	}

	created, err := m.createFolder(filepath.Dir(dst))
	if err != nil {
		return err
	}
	item := movedItem{from: src, to: dst}
	if replaces {
		if item.old, err = trashPlace(dst); err == nil {
			_, err = moveWhole(dst, item.old)
		}
		if err != nil {
			return fmt.Errorf("the file that is there could not be moved to the trash (%w)", err)
		}
	}
	left, err := moveWhole(src, dst)
	if err != nil {
		removeFolders(created)
		if errors.Is(err, fs.ErrExist) {
			err = alreadyThere(dst)
		}
		if replaces {
			if _, back := moveWhole(item.old, dst); back != nil {
				return fmt.Errorf("%w. The file that was at %s is now in %s", err, dst, item.old)
			}
		}
		return err
	}
	if left != nil {
		item.partial = true
		m.notes = append(m.notes, fmt.Sprintf("%s was copied to %s, but not all of the old folder could be deleted: %s", inOneLine(src), inOneLine(dst), plain(left)))
	}
	m.folders = append(m.folders, created...)
	m.done(item)
	return nil
}

func (m *mover) done(item movedItem) {
	m.moved = append(m.moved, item)
	m.taken[normalizeCaseForFS(item.to)] = true
}

func alreadyThere(path string) error {
	return fmt.Errorf("there is already a file %s. Use another name, or overwrite if the user wants to replace it", path)
}

// createFolder returns the folders that it had to create, each after the one it is in.
func (m *mover) createFolder(dir string) (created []string, err error) {
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(at); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(at) == at {
			break
		}
		created = append(created, at)
	}
	if len(created) == 0 {
		return nil, nil
	}
	slices.Reverse(created)
	err = os.MkdirAll(dir, 0o755)
	if err == nil {
		// again, because a folder in the path may have become a link
		var now string
		if now, err = m.match.resolve(dir); err == nil && normalizeCaseForFS(now) != normalizeCaseForFS(dir) {
			err = errMoved
		}
	}
	if err != nil {
		removeFolders(created)
	}
	return created, err
}

// removeFolders deletes the folders that are empty.
func removeFolders(folders []string) {
	for _, dir := range slices.Backward(folders) {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			os.Remove(dir) // refuses a folder that isn't empty
		}
	}
}

// moveWhole is movePath, but a file is never left in both places. So left can only be about a folder.
func moveWhole(src, dst string) (left, err error) {
	left, err = movePath(src, dst)
	if err != nil || left == nil {
		return nil, err
	}
	if info, err := os.Lstat(src); err != nil || info.IsDir() {
		return left, nil
	}
	removeStaged(dst)
	return nil, fmt.Errorf("it could not be deleted from its old place (%w)", left)
}

// back undoes one move. What is left to do stays in the item.
func (x *movedItem) back() (note string, err error) {
	for _, path := range []string{cmp.Or(x.from, x.to), x.to} {
		dir := filepath.Dir(path)
		if now, err := realPath(dir); err != nil || normalizeCaseForFS(now) != normalizeCaseForFS(dir) {
			return "", fmt.Errorf("%s has become a link to another folder", dir)
		}
	}
	if x.from != "" {
		if _, err := os.Lstat(x.to); err != nil {
			if x.old != "" {
				err = fmt.Errorf("%w. The file that was there before is in %s", err, x.old)
			}
			return "", err
		}
		switch {
		case x.sameFile:
			if there, err := os.Lstat(x.from); err == nil {
				if now, err := os.Lstat(x.to); err != nil || !os.SameFile(there, now) {
					return "", fmt.Errorf("something else is at %s now", x.from)
				}
			}
			err = os.Rename(x.to, x.from)
		case x.partial:
			if _, err = restoreMissing(x.to, x.from); err == nil {
				note = "The copy stays in " + x.to
			}
		default:
			if err = os.MkdirAll(filepath.Dir(x.from), 0o755); err != nil {
				return "", err
			}
			var left error
			if left, err = moveWhole(x.to, x.from); errors.Is(err, fs.ErrExist) {
				err = fmt.Errorf("something else is at %s now", x.from)
			} else if left != nil {
				note = fmt.Sprintf("Not all of %s could be deleted: %s", x.to, plain(left))
			}
		}
		if err != nil {
			return "", err
		}
		x.from = ""
	}
	if x.old != "" {
		if _, err := moveWhole(x.old, x.to); err != nil {
			return "", fmt.Errorf("the file that was at %s before is still in %s (%w)", x.to, x.old, err)
		}
	}
	return note, nil
}

func (u *undoTape) recordMoves(moved []movedItem, folders []string) int {
	if u == nil || len(moved) == 0 {
		return 0
	}
	about := moved[0].from + " -> " + moved[0].to
	if n := len(moved) - 1; n > 0 {
		about += fmt.Sprintf(" and %d more", n)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seq++
	u.entries = append(u.entries, &undoEntry{ID: u.seq, Kind: "move", Path: about, At: time.Now(), moves: slices.Clone(moved), folders: folders})
	return u.seq
}

// revertMoves goes backwards, because a later move can depend on an earlier one. What can't be moved
// back now stays in the entry, so the user can try it again.
func revertMoves(e *undoEntry) (string, error) {
	var notes, problems []string
	var rest []movedItem
	all := len(e.moves)
	var same, inside []string // canonical places that something still has to go back to
	for _, x := range slices.Backward(e.moves) {
		from, to := cmp.Or(x.from, x.to), normalizeCaseForFS(x.to)
		var note string
		var err error
		if slices.Contains(same, to) || slices.ContainsFunc(inside, func(p string) bool { return within(p, []string{to}) }) {
			// what is there now is something else, or would leave without it
			err = fmt.Errorf("something from %s has to go back first", x.to)
		} else {
			note, err = x.back()
		}
		if err != nil {
			if x.from != "" {
				same = append(same, normalizeCaseForFS(x.from))
				if _, gone := os.Lstat(x.to); !errors.Is(gone, fs.ErrNotExist) { // or the folder could never go back
					inside = append(inside, normalizeCaseForFS(x.from))
				}
			}
			rest = append(rest, x)
			problems = append(problems, from+": "+plain(err))
		} else if note != "" {
			notes = append(notes, note)
		}
	}
	slices.Reverse(rest)
	e.moves = rest
	removeFolders(e.folders)
	if len(rest) > 0 {
		return "", fmt.Errorf("moved back %d of %d (#u%d). To try the rest again, undo #u%d once more. Not moved back:\n%s", all-len(rest), all, e.ID, e.ID, firstLines(append(problems, notes...), 10))
	}
	return strings.TrimSpace(fmt.Sprintf("moved back %s (#u%d)\n%s", count(all, "file or folder", "files and folders"), e.ID, firstLines(notes, 10))), nil
}

func firstLines(lines []string, most int) string {
	text := strings.Join(lines[:min(len(lines), most)], "\n")
	if more := len(lines) - most; more > 0 {
		text += fmt.Sprintf("\nand %d more", more)
	}
	return text
}

func movesSummary(moves []fileMove) string {
	if len(moves) == 0 {
		return ""
	}
	text := moves[0].From + " -> " + moves[0].To
	if n := len(moves) - 1; n > 0 {
		text += fmt.Sprintf(" and %d more", n)
	}
	return text
}

type moveResult struct {
	text   string
	err    error
	status string
	undoID int
}

// moveFiles answers in time even when the moves take longer, as for a big folder to another drive.
// They then go on, because half of a move is no use to anyone.
func (s *server) moveFiles(a arguments, pol *pathPolicy, meta *callMeta) (string, error) {
	if len(a.Moves) == 0 {
		return "", errors.New("moves is empty. Give it a list of {from, to}")
	}
	for i, x := range a.Moves {
		if x.From == "" || x.To == "" {
			return "", fmt.Errorf("nothing was moved, because #%d in moves has no from or no to", i+1)
		}
	}
	if meta == nil {
		meta = &callMeta{}
	}
	wait := maxWait
	if !meta.began.IsZero() {
		wait = max(maxWait-elapsed(meta.began), 0)
	}
	var tried atomic.Int64
	result := make(chan moveResult, 1)
	go func() { result <- s.makeMoves(a, pol, &tried) }()
	late := time.NewTimer(wait)
	defer late.Stop()
	select {
	case r := <-result:
		meta.undoID, meta.status = r.undoID, r.status
		return r.text, r.err
	case <-late.C:
	}
	summary := movesSummary(a.Moves)
	go func() {
		r := <-result
		done := strings.ReplaceAll(cmp.Or(r.text, fmt.Sprint(r.err)), "\n", "; ")
		s.ledger.record(activityEntry{Tool: "move_file", Summary: summary, Status: "done now: " + truncateRunes(done, 2000), UndoID: r.undoID}, s.scrubber)
	}()
	meta.status = "still moving"
	return fmt.Sprintf("[still moving, %d of %d done. It goes on by itself, so don't send it again. recent_activity shows the result when it is done]", tried.Load(), len(a.Moves)), nil
}

func (s *server) makeMoves(a arguments, pol *pathPolicy, tried *atomic.Int64) moveResult {
	m := &mover{match: pol.matcher(), base: a.Path, overwrite: a.Overwrite, all: a.Moves, taken: map[string]bool{}, stuck: map[string]bool{}}
	var failed []int
	var reasons []string
	stopped := ""
	for i, x := range a.Moves {
		if s.cockpit != nil && (s.cockpit.paused.Load() || s.cockpit.readOnly.Load()) {
			stopped = fmt.Sprintf("The user paused geminipc or made it read-only, so nothing from #%d on was moved.", i+1)
			break
		}
		m.now = i
		if err := m.move(x); err != nil {
			failed, reasons = append(failed, i), append(reasons, plain(err))
			if real, err := m.place(longName(m.full(x.From))); err == nil {
				m.stuck[normalizeCaseForFS(real)] = true
			}
		}
		tried.Store(int64(i + 1))
	}
	id := s.undo.recordMoves(m.moved, m.folders)
	m.log(id, len(a.Moves))

	r := moveResult{undoID: id}
	all, n := len(a.Moves), len(m.moved)
	if len(failed) == 0 && stopped == "" && len(m.notes) == 0 {
		r.text = m.summary(id)
		return r
	}
	parts := []string{fmt.Sprintf("moved %d of %d (#u%d).", n, all, id)}
	if n == 0 {
		parts[0] = "nothing was moved."
	}
	if all == 1 && len(failed) == 1 {
		parts[0] = "nothing was moved: " + reasons[0]
	} else if len(failed) > 0 {
		if n > 0 {
			parts[0] += " Only these were not moved:"
		}
		shown := min(len(failed), 30)
		for i, at := range failed[:shown] {
			parts = append(parts, fmt.Sprintf("#%d %s: %s", at+1, inOneLine(a.Moves[at].From), reasons[i]))
		}
		if more := failed[shown:]; len(more) > 0 {
			parts = append(parts, fmt.Sprintf("and %d more: %s. To see why, send those again", len(more), numberRanges(more)))
		}
	}
	if stopped != "" {
		parts = append(parts, stopped)
	}
	r.status = fmt.Sprintf("moved %d of %d", n, all)
	r.err = errors.New(s.formatEphemeral(strings.Join(append(parts, m.notes...), "\n")))
	return r
}

// numberRanges gives positions as #1-3, #5.
func numberRanges(at []int) string {
	var out []string
	for i := 0; i < len(at); {
		n := 1
		for i+n < len(at) && at[i+n] == at[i]+n {
			n++
		}
		text := fmt.Sprintf("#%d", at[i]+1)
		if n > 1 {
			text += fmt.Sprintf("-%d", at[i]+n)
		}
		out = append(out, text)
		i += n
	}
	return strings.Join(out, ", ")
}

// summary is for a call that moved everything.
func (m *mover) summary(id int) string {
	text := fmt.Sprintf("Moved all %d (#u%d)", len(m.moved), id)
	if len(m.moved) == 1 {
		text = fmt.Sprintf("Moved to %s (#u%d)", m.moved[0].to, id)
	}
	if len(m.folders) > 0 {
		base, err := realPath(m.base) // m.folders are real paths too
		if err != nil {
			base = m.base
		}
		names := make([]string, len(m.folders))
		for i, dir := range m.folders {
			names[i] = inOneLine(dir)
			if rel, err := filepath.Rel(base, dir); err == nil && filepath.IsLocal(rel) {
				names[i] = inOneLine(rel)
			}
		}
		text += ". New folders: " + firstNames(names, 20)
	}
	var old []string
	for _, x := range m.moved {
		if x.old != "" {
			old = append(old, x.old)
		}
	}
	if len(old) == 1 {
		text += ". The file that was there is now " + old[0]
	} else if len(old) > 1 {
		text += fmt.Sprintf(". The %d files that were there are now in ~/.geminipc-trash", len(old))
	}
	return text
}

// log puts every move into the log file, but only some into the window, where 1,000 lines would hide the rest.
func (m *mover) log(id, all int) {
	if len(m.moved) == 0 {
		return
	}
	lines := make([]string, len(m.moved))
	for i, x := range m.moved {
		lines[i] = x.from + " -> " + x.to
		if x.old != "" {
			lines[i] += "  (the file that was there: " + x.old + ")"
		}
	}
	if all == 1 {
		logf("MOVE  %s  (#u%d)", lines[0], id)
		return
	}
	head := fmt.Sprintf("MOVE  %d of %d  (#u%d)\n", len(m.moved), all, id)
	logBoth(head+firstLines(lines, 5), head+strings.Join(lines, "\n"))
}
