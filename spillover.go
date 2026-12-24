package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

const (
	shortenLimit         = 24000
	shortenHalf          = 12000
	maxSpillFileBytes    = 20 << 20
	maxSpillTotalBytes   = 100 << 20
	spillHintSuffixStart = "\n[full output saved to "
)

// utf8Prefix returns a prefix of s of at most maxBytes without splitting a UTF-8 rune.
func utf8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// utf8Suffix returns a suffix of s of at most maxBytes without splitting a UTF-8 rune.
func utf8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := len(s) - maxBytes
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// shorten keeps the start and end of long output on UTF-8 rune boundaries:
// about 6,000 tokens, so one result never fills a free plan's 32k context.
func shorten(s string) string {
	if len(s) <= shortenLimit {
		return s
	}
	head := utf8Prefix(s, shortenHalf)
	tail := utf8Suffix(s, shortenHalf)
	return fmt.Sprintf("%s\n[... %d bytes cut ...]\n%s", head, len(s)-len(head)-len(tail), tail)
}

type spillFile struct {
	path string
	size int64
}

// spilloverStore persists already-redacted truncated tool outputs for the current session,
// bounded by a FIFO total byte limit, and removes everything on shutdown.
type spilloverStore struct {
	mu       sync.Mutex
	dir      string
	seq      int
	files    []spillFile
	total    int64
	maxFile  int64
	maxTotal int64
}

func newSpilloverStore() *spilloverStore {
	return &spilloverStore{
		maxFile:  maxSpillFileBytes,
		maxTotal: maxSpillTotalBytes,
	}
}

// needTempFolder creates a folder for the session, again if the system deleted it.
// The new one gets a new name, because someone else could have created the old one again.
func needTempFolder(dir *string, name string) error {
	if *dir != "" {
		if _, err := os.Lstat(*dir); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	created, err := os.MkdirTemp("", name)
	if err == nil {
		*dir = created
	}
	return err
}

func (st *spilloverStore) save(redacted string) (string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := needTempFolder(&st.dir, "geminipc-out-*"); err != nil {
		return "", err
	}
	data := redacted
	if st.maxFile > 0 && int64(len(data)) > st.maxFile {
		data = utf8Prefix(data, int(st.maxFile))
	}
	st.seq++
	path := filepath.Join(st.dir, fmt.Sprintf("out-%d.txt", st.seq))
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		return "", err
	}
	size := int64(len(data))
	st.files = append(st.files, spillFile{path: path, size: size})
	st.total += size
	for st.maxTotal > 0 && st.total > st.maxTotal && len(st.files) > 1 {
		old := st.files[0]
		st.files = st.files[1:]
		_ = os.Remove(old.path)
		st.total -= old.size
	}
	return path, nil
}

func (st *spilloverStore) cleanup() {
	if st == nil {
		return
	}
	st.mu.Lock()
	dir := st.dir
	st.dir = ""
	st.files = nil
	st.total = 0
	st.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// shortenWithSpillover preserves shorten()'s middle cut marker and appends a spillover
// hint at the end when store saves the full (already redacted) output.
func shortenWithSpillover(s string, store *spilloverStore) (out, spillPath string) {
	if len(s) <= shortenLimit {
		return s, ""
	}
	cut := shorten(s)
	if store != nil {
		if path, err := store.save(s); err == nil && path != "" {
			return cut + spillHintSuffixStart + path + "; use read_file or grep_files to inspect]", path
		}
	}
	return cut, ""
}
