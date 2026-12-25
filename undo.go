package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxUndoSingleBytes = 10 << 20
	maxUndoTotalBytes  = 50 << 20
)

type undoEntry struct {
	ID       int
	Kind     string // "write", "edit", "upload", "trash", "move"
	Path     string // original absolute path
	Existed  bool   // false if write_file/upload created a brand-new file
	Snapshot string // temp snapshot path (write/edit/upload) OR persistent trash path (trash)
	Size     int64
	At       time.Time
	Reverted bool
	Partial  bool // trash: some of the original could not be deleted, so Snapshot is only a copy
	After    [sha256.Size]byte

	moves   []movedItem // move: what is still to be undone
	folders []string    // move: that were created for it
}

// undoTape records reversible pre-edit snapshots (session temp dir) and persistent trash moves.
// cleanup() removes ONLY the temporary snapshot dir, never ~/.geminipc-trash.
type undoTape struct {
	mu        sync.Mutex
	dir       string
	seq       int
	entries   []*undoEntry
	total     int64
	maxSingle int64
	maxTotal  int64
	policy    func() *pathPolicy
}

func newUndoTape() *undoTape {
	return &undoTape{
		maxSingle: maxUndoSingleBytes,
		maxTotal:  maxUndoTotalBytes,
	}
}

func (u *undoTape) currentPolicy() *pathPolicy {
	if u == nil || u.policy == nil {
		return nil // which still blocks what is always blocked
	}
	return u.policy()
}

// Stage bytes outside the tape lock. A stalled upload cannot block undo.
// Only publish a snapshot once the replacement has actually succeeded.
func (u *undoTape) write(kind, path string, data io.Reader, replace bool, expected []byte) (int, error) {
	h := sha256.New()
	temp, err := stageFile(path, io.TeeReader(data, h))
	if err != nil {
		return 0, err
	}
	defer removeStaged(temp)
	// again, because a folder in the path may have become a link. From here on only the folder
	// that the new file is really in counts.
	shown := path
	path = filepath.Join(filepath.Dir(temp), filepath.Base(path))
	if err := u.currentPolicy().checkPath(path); err != nil {
		return 0, err
	}
	if u == nil {
		return 0, os.Rename(temp, path)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	entry := &undoEntry{ID: u.seq + 1, Kind: kind, Path: shown, At: time.Now()}
	copy(entry.After[:], h.Sum(nil))
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if kind == "edit" {
			return 0, err
		}
		usualMode(temp)
	case err != nil:
		return 0, err
	case !replace:
		return 0, fs.ErrExist
	case !regularFile(path, info):
		return 0, errors.New("only regular files can be replaced")
	default:
		if kind == "edit" {
			if err := verifyContents(path, sha256.Sum256(expected)); err != nil {
				return 0, err
			}
		}
		entry.Existed = true
		entry.Size = info.Size()
		if u.maxSingle <= 0 || entry.Size <= u.maxSingle {
			if err := needTempFolder(&u.dir, "geminipc-undo-*"); err != nil {
				return 0, err
			}
			entry.Snapshot = filepath.Join(u.dir, fmt.Sprintf("u-%d.bak", entry.ID))
			if err := copyFileExact(path, entry.Snapshot, 0600); err != nil {
				os.Remove(entry.Snapshot)
				return 0, err
			}
		}
	}
	put := os.Rename
	if entry.Existed {
		put = u.replace
	}
	if err := put(temp, path); err != nil {
		if entry.Snapshot != "" && errors.Is(err, errPartlyWritten) {
			return 0, fmt.Errorf("%w. The old contents are in %s until geminipc closes", err, entry.Snapshot)
		}
		if entry.Snapshot != "" {
			os.Remove(entry.Snapshot)
		}
		return 0, err
	}
	if entry.Snapshot != "" {
		u.total += entry.Size
	} else if entry.Existed {
		logf("(too large for undo snapshot: %s)", path)
	}
	u.seq++
	u.entries = append(u.entries, entry)
	u.evictLocked()
	return entry.ID, nil
}

var keep = keepAccess

// replace puts a new file in the place of another one, with the same permissions. Where those can't be
// copied, as on some network drives, it writes into the old file, which keeps them too.
func (u *undoTape) replace(temp, path string) error {
	if keep(path, temp) == nil {
		return os.Rename(temp, path)
	}
	from, err := os.Open(temp)
	if err != nil {
		return err
	}
	defer from.Close()
	file, err := os.OpenFile(path, os.O_WRONLY|openNoWait, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := checkOpened(file, path, u.currentPolicy().matcher().check)
	if err != nil {
		return err
	}
	staged, err := from.Stat()
	if err != nil {
		return err
	}
	began, err := overwrite(file, info.Size(), from, staged.Size())
	if err == nil {
		err = file.Close() // a network drive can tell only now that it failed
	}
	if err == nil || !began {
		return err
	}
	// the old contents are damaged, so the new ones must stay. Renaming needs no space
	from.Close()
	safe := strings.TrimSuffix(temp, ".part") + ".new"
	if os.Rename(temp, safe) != nil {
		return fmt.Errorf("%w: %s: %w", errPartlyWritten, path, err)
	}
	return fmt.Errorf("%w: %s: %w. All of the new contents are in %s", errPartlyWritten, path, err, safe)
}

var errPartlyWritten = errors.New("this file could only be written in part")

// overwrite writes what is longer than the old contents first. If the drive is full, that fails
// before anything of the old contents is gone. began says whether some of it may be.
func overwrite(file interface {
	io.WriterAt
	Truncate(size int64) error
}, oldSize int64, from io.ReaderAt, newSize int64) (began bool, err error) {
	if newSize > oldSize {
		if _, err := io.Copy(io.NewOffsetWriter(file, oldSize), io.NewSectionReader(from, oldSize, newSize-oldSize)); err != nil {
			return file.Truncate(oldSize) != nil, err
		}
	}
	if _, err := io.Copy(io.NewOffsetWriter(file, 0), io.NewSectionReader(from, 0, min(oldSize, newSize))); err != nil {
		return true, err
	}
	return true, file.Truncate(newSize)
}

// copyAccess is for a copy on another drive. If it can't get the permissions of the original,
// createLike has left it to its owner alone.
func copyAccess(from, to string) {
	if err := keep(from, to); err != nil {
		logf("%v", err)
	}
}

// regularFile is Mode().IsRegular() that also accepts files in OneDrive. info is from Lstat, where they look
// the same as junctions, but os.Readlink says about them that there is no link.
func regularFile(path string, info os.FileInfo) bool {
	if info.Mode()&os.ModeType != os.ModeIrregular {
		return info.Mode().IsRegular()
	}
	_, err := os.Readlink(path)
	return errors.Is(err, fs.ErrNotExist)
}

func verifyContents(path string, want [sha256.Size]byte) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !regularFile(path, info) {
		return errors.New("file is no longer a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if [sha256.Size]byte(h.Sum(nil)) != want {
		return fmt.Errorf("%s changed since the operation; refusing to overwrite or remove it", path)
	}
	return nil
}

func (u *undoTape) evictLocked() {
	if u.maxTotal <= 0 || u.total <= u.maxTotal {
		return
	}
	for _, e := range u.entries {
		if u.total <= u.maxTotal {
			break
		}
		if e.Kind == "trash" || e.Snapshot == "" || e.Reverted {
			continue
		}
		_ = os.Remove(e.Snapshot)
		e.Snapshot = ""
		u.total -= e.Size
	}
}

func (u *undoTape) recordTrash(origPath, trashPath string, size int64, partial bool) int {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seq++
	u.entries = append(u.entries, &undoEntry{
		ID:       u.seq,
		Kind:     "trash",
		Path:     origPath,
		Existed:  true,
		Snapshot: trashPath,
		Size:     size,
		At:       time.Now(),
		Partial:  partial,
	})
	return u.seq
}

func (u *undoTape) list() []undoEntry {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []undoEntry
	for i := len(u.entries) - 1; i >= 0; i-- {
		if !u.entries[i].Reverted {
			out = append(out, *u.entries[i])
		}
	}
	return out
}

func (u *undoTape) revert(id int) (string, error) {
	if u == nil {
		return "", errors.New("undo is unavailable")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	var target *undoEntry
	for _, e := range u.entries {
		if e.ID == id {
			target = e
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("no undo entry #u%d", id)
	}
	if target.Reverted {
		return "", fmt.Errorf("#u%d was already undone", id)
	}
	entry := *target

	switch entry.Kind {
	case "move":
		msg, err := revertMoves(target)
		target.Reverted = err == nil
		return msg, err
	case "trash":
		if entry.Partial {
			kept, err := restoreMissing(entry.Snapshot, entry.Path)
			if err != nil {
				return "", fmt.Errorf("%w. The copy is still in %s", err, entry.Snapshot)
			}
			target.Reverted = true
			return fmt.Sprintf("put back what was missing in %s and left %d files there as they were. The copy stays in %s (#u%d)", entry.Path, kept, entry.Snapshot, entry.ID), nil
		}
		if _, err := os.Lstat(entry.Path); !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("cannot restore %s because something already exists there", entry.Path)
		}
		if err := os.MkdirAll(filepath.Dir(entry.Path), 0o755); err != nil {
			return "", err
		}
		left, err := movePath(entry.Snapshot, entry.Path)
		if err != nil {
			return "", err
		}
		if left != nil {
			logf("Could not delete all of %s: %v", entry.Snapshot, left)
		}
	default:
		if err := verifyContents(entry.Path, entry.After); err != nil {
			return "", err
		}
		if !entry.Existed {
			if err := os.Remove(entry.Path); err != nil {
				return "", err
			}
		} else {
			if entry.Snapshot == "" {
				return "", fmt.Errorf("no snapshot available for #u%d (file was too large or evicted)", id)
			}
			in, err := os.Open(entry.Snapshot)
			if err != nil {
				return "", err
			}
			temp, err := stageFile(entry.Path, in)
			in.Close()
			if err != nil {
				return "", err
			}
			defer removeStaged(temp)
			if err := u.replace(temp, entry.Path); err != nil {
				return "", err
			}
			os.Remove(entry.Snapshot)
			u.total -= entry.Size
			target.Snapshot = ""
		}
	}
	target.Reverted = true
	return fmt.Sprintf("reverted %s %s (#u%d)", entry.Kind, entry.Path, entry.ID), nil
}

// cleanup removes only the temporary pre-edit snapshot directory, never ~/.geminipc-trash.
func (u *undoTape) cleanup() {
	if u == nil {
		return
	}
	u.mu.Lock()
	dir := u.dir
	u.dir = ""
	u.total = 0
	for _, e := range u.entries {
		if e.Kind != "trash" {
			e.Snapshot = ""
		}
	}
	u.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func trashFile(src string, pol *pathPolicy, undo *undoTape) (msg string, undoID int, err error) {
	if err := pol.checkPath(src); err != nil {
		return "", 0, err
	}
	abs, err := filepath.Abs(expandHome(src))
	if err != nil {
		return "", 0, err
	}
	abs = filepath.Clean(abs)
	if filepath.Dir(abs) == abs {
		return "", 0, errors.New("refusing to trash the filesystem root")
	}
	// in the trash its contents would have a new path, which the policy does not block
	if pol.matcher().holdsDenied(abs) {
		return "", 0, errors.New("this folder has something inside that geminipc blocks, such as keys or settings, so it can't go to the trash as a whole. Move only what the user wants gone, or ask them to delete the folder")
	}
	trashDir := homeFile(".geminipc-trash")
	canonSrc, err := canonicalPath(abs)
	if err != nil {
		return "", 0, err
	}
	canonTrash, err := canonicalPath(trashDir)
	if err != nil {
		return "", 0, err
	}
	if within(canonSrc, []string{canonTrash}) {
		return "", 0, errors.New("refusing to trash the trash folder itself")
	}
	if within(canonTrash, []string{canonSrc}) { // copying it into itself would not end
		return "", 0, errors.New("refusing to trash a folder that has the trash folder inside")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", 0, err
	}
	dst, err := trashPlace(abs)
	if err != nil {
		return "", 0, err
	}
	left, err := movePath(abs, dst)
	if err != nil {
		return "", 0, fmt.Errorf("could not move this to the trash. Nothing was changed (%w)", err)
	}
	id := undo.recordTrash(abs, dst, info.Size(), left != nil)
	if left != nil {
		logf("TRASH %s -> %s  (#u%d), but not all of it was deleted: %v", abs, dst, id, left)
		return "", id, fmt.Errorf("everything was copied to %s (#u%d), but not all of %s was deleted, so part of it may be left there. Undo puts back what is missing (%w)", dst, id, abs, left)
	}
	logf("TRASH %s -> %s  (#u%d)", abs, dst, id)
	return fmt.Sprintf("Moved to trash: %s (#u%d)", dst, id), id, nil
}

// trashPlace gives a new path in the trash for a file or folder.
func trashPlace(path string) (string, error) {
	dir := homeFile(".geminipc-trash")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, time.Now().Format("20060102-150405")+"-"+rand.Text()[:6]+"-"+filepath.Base(path)), nil
}

// copyFileExact never replaces a file, and leaves none behind when it fails.
func copyFileExact(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := createLike(dst, src, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// rename never replaces anything, so nothing is lost that was created at the last moment.
var rename = renameNew

// renameChecked is for drives and systems that can't do both in one step.
func renameChecked(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(src, dst)
}

// movePath renames, and copies and deletes only when dst is on another drive. Any other error, such
// as a folder in use, has to stop it: deleting would stop halfway too. After err nothing has changed.
// left says why part of src was not deleted after everything was copied.
func movePath(src, dst string) (left, err error) {
	if err := rename(src, dst); !errors.Is(err, errOtherDrive) {
		return nil, err
	}
	// under another name first, so dst is either missing or complete
	temp := dst + "." + rand.Text()[:8] + ".part"
	var copied []copiedEntry
	if err = copyEntryRecursive(src, temp, &copied); err == nil {
		// copying can take minutes, and renaming a file would replace one that was created meanwhile
		if _, err = os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
			err = rename(temp, dst)
		} else if err == nil {
			err = fmt.Errorf("something was created at %s in the meantime", dst)
		}
	}
	if err != nil {
		filepath.WalkDir(temp, func(path string, d fs.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				os.Chmod(path, 0o700) // a read-only folder can't be emptied
			}
			return nil
		})
		os.RemoveAll(temp)
		return nil, err
	}
	return deleteCopied(copied), nil
}

// copiedEntry is a file, folder or link as it was right before it was copied.
type copiedEntry struct {
	path string
	info os.FileInfo
}

// deleteCopied deletes what was copied, but nothing that a program created or changed since then,
// because no copy has that. It returns the first reason why something is left.
func deleteCopied(entries []copiedEntry) (left error) {
	for _, e := range entries { // the contents of a folder come before the folder
		now, err := os.Lstat(e.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && (now.Mode() != e.info.Mode() || !now.IsDir() && (now.Size() != e.info.Size() || !now.ModTime().Equal(e.info.ModTime()))) {
			err = fmt.Errorf("%s was changed while it was copied", e.path)
		}
		if err == nil {
			err = os.Remove(e.path) // refuses a folder that isn't empty
		}
		if left == nil {
			left = err
		}
	}
	return left
}

func copyEntryRecursive(src, dst string, copied *[]copiedEntry) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := copySymlink(target, dst, info); err != nil {
			return err
		}
	case info.IsDir():
		if err := os.MkdirAll(dst, 0o700); err != nil { // its own mode can forbid adding files, so that comes last
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyEntryRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), copied); err != nil {
				return err
			}
		}
		_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
		copyAccess(src, dst)
	case regularFile(src, info):
		if err := copyFileExact(src, dst, info.Mode().Perm()); err != nil {
			return err
		}
		_ = os.Chtimes(dst, info.ModTime(), info.ModTime()) // not every drive can keep it, and the contents matter more
		copyAccess(src, dst)
	default: // opening a pipe would wait forever
		return fmt.Errorf("%s is not a regular file, so it can't be copied to another drive", src)
	}
	if copied != nil {
		*copied = append(*copied, copiedEntry{src, info})
	}
	return nil
}

// restoreMissing copies what dst doesn't have from src. It changes nothing that is there,
// follows no links, and counts the files that it left alone.
func restoreMissing(src, dst string) (kept int, err error) {
	from, err := os.Lstat(src)
	if err != nil {
		return 0, err
	}
	to, err := os.Lstat(dst)
	created := errors.Is(err, fs.ErrNotExist)
	if created {
		if !from.IsDir() {
			return 0, copyEntryRecursive(src, dst, nil)
		}
		if err := os.MkdirAll(dst, 0o700); err != nil { // as in copyEntryRecursive
			return 0, err
		}
	} else if err != nil {
		return 0, err
	} else if !from.IsDir() || !to.IsDir() {
		return 1, nil
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		n, err := restoreMissing(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()))
		if err != nil {
			return 0, err
		}
		kept += n
	}
	if created {
		copyAccess(src, dst)
	}
	return kept, nil
}
