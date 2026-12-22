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
	Kind     string // "write", "edit", "upload", "trash"
	Path     string // original absolute path
	Existed  bool   // false if write_file/upload created a brand-new file
	Snapshot string // temp snapshot path (write/edit/upload) OR persistent trash path (trash)
	Mode     os.FileMode
	Size     int64
	At       time.Time
	Reverted bool
	After    [sha256.Size]byte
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
}

func newUndoTape() *undoTape {
	return &undoTape{
		maxSingle: maxUndoSingleBytes,
		maxTotal:  maxUndoTotalBytes,
	}
}

// Stage bytes outside the tape lock. A stalled upload cannot block undo.
// Only publish a snapshot once the replacement has actually succeeded.
func (u *undoTape) write(kind, path string, data io.Reader, replace bool, expected []byte) (int, error) {
	h := sha256.New()
	temp, err := stageFile(path, io.TeeReader(data, h))
	if err != nil {
		return 0, err
	}
	defer os.Remove(temp)
	if u == nil {
		return 0, os.Rename(temp, path)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	entry := &undoEntry{ID: u.seq + 1, Kind: kind, Path: path, At: time.Now()}
	copy(entry.After[:], h.Sum(nil))
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if kind == "edit" {
			return 0, err
		}
	case err != nil:
		return 0, err
	case !replace:
		return 0, fs.ErrExist
	case !info.Mode().IsRegular():
		return 0, errors.New("only regular files can be replaced")
	default:
		if kind == "edit" {
			if err := verifyContents(path, sha256.Sum256(expected)); err != nil {
				return 0, err
			}
		}
		entry.Existed = true
		entry.Mode = info.Mode().Perm()
		entry.Size = info.Size()
		if err := os.Chmod(temp, entry.Mode); err != nil {
			return 0, err
		}
		if u.maxSingle <= 0 || entry.Size <= u.maxSingle {
			if u.dir == "" {
				dir, err := os.MkdirTemp("", "geminipc-undo-*")
				if err != nil {
					return 0, err
				}
				u.dir = dir
			}
			entry.Snapshot = filepath.Join(u.dir, fmt.Sprintf("u-%d.bak", entry.ID))
			if err := copyFileExact(path, entry.Snapshot, 0600); err != nil {
				os.Remove(entry.Snapshot)
				return 0, err
			}
		}
	}
	if err := os.Rename(temp, path); err != nil {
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

func verifyContents(path string, want [sha256.Size]byte) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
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

func (u *undoTape) recordTrash(origPath, trashPath string, size int64) int {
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
	case "trash":
		if _, err := os.Lstat(entry.Path); err == nil {
			return "", fmt.Errorf("cannot restore %s because something already exists there", entry.Path)
		}
		if err := os.MkdirAll(filepath.Dir(entry.Path), 0o755); err != nil {
			return "", err
		}
		if err := movePath(entry.Snapshot, entry.Path); err != nil {
			return "", err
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
			defer os.Remove(temp)
			if err := os.Chmod(temp, entry.Mode); err != nil {
				return "", err
			}
			if err := os.Rename(temp, entry.Path); err != nil {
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
		return "", 0, errors.New("this folder has files inside that are blocked by geminipc security policy")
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
	sep := string(filepath.Separator)
	if canonSrc == canonTrash || strings.HasPrefix(canonSrc, canonTrash+sep) {
		return "", 0, errors.New("refusing to trash the trash folder itself")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return "", 0, err
	}
	dst := filepath.Join(trashDir, time.Now().Format("20060102-150405")+"-"+rand.Text()[:6]+"-"+filepath.Base(abs))
	if err := movePath(abs, dst); err != nil {
		return "", 0, err
	}
	id := undo.recordTrash(abs, dst, info.Size())
	logf("TRASH %s -> %s  (#u%d)", abs, dst, id)
	return fmt.Sprintf("Moved to trash: %s (#u%d)", dst, id), id, nil
}

func copyFileExact(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// movePath uses os.Rename when possible, falling back to recursive copy+remove across volumes/drives.
func movePath(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyEntryRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyEntryRecursive(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if !info.IsDir() {
		return copyFileExact(src, dst, info.Mode().Perm())
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyEntryRecursive(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
