package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	searchTimeout    = 20 * time.Second
	maxSearchEntries = 2_000_000 // keeps the list of folders small enough for memory. Usually the time runs out first
)

const searchWorkers = 8

// ignoredFolders are only searched with include_ignored.
var ignoredFolders = map[string]bool{
	".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	"target": true, ".next": true, "vendor": true,
}

// programFolders are full of files that people rarely look for, so they are searched last. Names that start
// with a dot are too. A / means that the folder has to be in that one, or at the top of the drive, because
// people also have their own folders with names such as bin and dev.
var programFolders = map[string]bool{
	"appdata": true, "library": runtime.GOOS == "darwin", "cache": true, "caches": true, "go/pkg": true, "snap": true,
	"site-packages": true, "anaconda3": true, "miniconda3": true,
	"program files": true, "program files (x86)": true, "programdata": true, "$recycle.bin": true,
	"/windows": true, "c/windows": true, // the second one is for WSL
	"/applications": true, "/system": true, "/private": true, "/bin": true, "/sbin": true, "/lib": true, "/lib64": true,
	"/usr": true, "/var": true, "/opt": true, "/etc": true, "/proc": true, "/sys": true, "/dev": true, "/run": true, "/boot": true,
}

func searchLast(folder, name string) bool {
	in := strings.ToLower(filepath.Base(folder))
	if filepath.Dir(folder) == folder {
		in = ""
	}
	low := strings.ToLower(name)
	return name[0] == '.' || ignoredFolders[name] || programFolders[low] || programFolders[in+"/"+low]
}

// listing is an open folder's entries. Asking the system where a path really leads is slow, most of all on
// Windows, so it is asked once for the folder and again only for links in it.
type listing struct {
	path    string
	real    string // where the folder was when it was read, or "" when the drive can't tell
	place   string // the same as canonicalPath gives it, or "" when every entry has to be resolved
	entries []fs.DirEntry
}

// list reads a folder. place is its canonical path if it is known.
func (m pathMatcher) list(path, place string) (listing, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return listing{}, err
	}
	defer f.Close()
	l := listing{path: path, place: place}
	if l.real, err = openedPath(f); err != nil {
		l.real = ""
	}
	if place == "" || l.real == "" || normalizeReal(l.real) != place {
		// It became a link or was moved, or the drive can't tell. What is in it could be anywhere.
		l.place = ""
		if m.isDenied(path) || l.real != "" && m.isDenied(l.real) {
			return listing{}, errPathBlocked
		}
	} else if unusualPath(place) || m.matches(place) {
		return listing{}, errPathBlocked
	}
	l.entries, err = f.ReadDir(-1)
	slices.SortFunc(l.entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return l, err
}

// entry reports whether an entry of a listing is blocked, and its canonical path, or "" when that isn't certain.
func (m pathMatcher) entry(l listing, d fs.DirEntry) (place string, blocked bool) {
	if l.place == "" {
		return "", m.isDenied(filepath.Join(l.path, d.Name())) || l.real != "" && m.isDenied(filepath.Join(l.real, d.Name()))
	}
	if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		var err error
		if place, err = canonicalPath(filepath.Join(l.path, d.Name())); err != nil {
			return "", true
		}
	} else {
		sep := string(filepath.Separator)
		place = normalizeReal(strings.TrimSuffix(l.real, sep) + sep + d.Name())
	}
	return place, unusualPath(place) || m.matches(place)
}

// openFound is openChecked for a file that entry allowed, and place is what entry returned. When the opened
// file is still there, nothing else has to be asked.
func (m pathMatcher) openFound(path, place string, check func(path string) error) (*os.File, os.FileInfo, error) {
	if place != "" {
		if f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0); err == nil {
			real, pathErr := openedPath(f)
			info, err := f.Stat()
			if pathErr == nil && normalizeReal(real) == place && err == nil && ordinaryFile(info) {
				return f, info, nil
			}
			f.Close()
		}
	}
	return openChecked(path, check)
}

// walk goes through a folder and the folders in it, without following links.
type walk struct {
	policy     pathMatcher
	all        bool // also ignoredFolders
	deadline   time.Time
	entries    int
	ignored    int
	unreadable []string
	stopped    string   // why, if it stopped early
	left       []string // the folders it did not finish
}

type foundFile struct {
	fs.DirEntry
	path, rel string // rel has / between names
	in        listing
}

type folderToRead struct{ path, rel, place string }

func (f folderToRead) join(name string) (path, rel string) {
	return filepath.Join(f.path, name), strings.TrimPrefix(f.rel+"/"+name, "/")
}

// files calls look for everything that is not a folder, several at once, and then the functions that look
// returned, one by one and in order, until one returns false. look has to ask entry whether f is blocked.
// Folders at the top come first, and those of programs last, because the time may not be enough for all.
func (w *walk) files(root string, look func(f foundFile) (then func() bool)) error {
	real, err := realPath(root)
	if err != nil {
		return err
	}
	now, later := []folderToRead{{real, "", normalizeCaseForFS(real)}}, []folderToRead(nil)
	stop := func(done int) error {
		for _, f := range slices.Concat(now[done:], later) {
			w.left = append(w.left, f.rel)
		}
		return nil
	}
	for len(now)+len(later) > 0 {
		if len(now) == 0 {
			now, later = later, nil
		}
		if w.timeUp() {
			return stop(0)
		}
		folders := now[:min(len(now), 32)]
		lists, errs := make([]listing, len(folders)), make([]error, len(folders))
		together(len(folders), func(i int) {
			if !w.late() {
				lists[i], errs[i] = w.policy.list(folders[i].path, folders[i].place)
			}
		})
		if w.timeUp() {
			return stop(0) // some were not read
		}

		type fileIn struct { // small, because a folder can have a million files
			fs.DirEntry
			folder int
		}
		var files []fileIn
		for i, at := range folders {
			if err := errs[i]; err != nil && at.rel == "" {
				return err
			} else if err != nil && !errors.Is(err, errPathBlocked) {
				w.unreadable = append(w.unreadable, at.rel)
			}
			for _, d := range lists[i].entries {
				w.entries++
				if !d.IsDir() {
					files = append(files, fileIn{d, i})
					continue
				}
				path, rel := at.join(d.Name())
				place, blocked := w.policy.entry(lists[i], d)
				switch {
				case blocked:
				case ignoredFolders[d.Name()] && !w.all:
					w.ignored++
				case searchLast(at.path, d.Name()):
					later = append(later, folderToRead{path, rel, place})
				default:
					now = append(now, folderToRead{path, rel, place})
				}
			}
		}
		for part := range slices.Chunk(files, 64) {
			if w.timeUp() {
				return stop(part[0].folder)
			}
			then := make([]func() bool, len(part))
			together(len(part), func(i int) {
				if w.late() { // opening files on a slow drive can take long too
					then[i] = func() bool { return !w.timeUp() }
					return
				}
				d := part[i]
				path, rel := folders[d.folder].join(d.Name())
				then[i] = look(foundFile{d.DirEntry, path, rel, lists[d.folder]})
			})
			for i, use := range then {
				if use != nil && !use() {
					return stop(part[i].folder)
				}
			}
		}
		now = now[len(folders):]
	}
	return nil
}

// together calls f with 0 to n-1, several at once, because most of the time goes into waiting for the drive.
func together(n int, f func(i int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, searchWorkers) {
		wg.Go(func() {
			for i := int(next.Add(1)); i <= n; i = int(next.Add(1)) {
				f(i - 1)
			}
		})
	}
	wg.Wait()
}

func (w *walk) late() bool { return time.Now().After(w.deadline) }

func (w *walk) timeUp() bool {
	if w.late() {
		w.stopped = fmt.Sprintf("after %v", searchTimeout)
	} else if w.entries > maxSearchEntries {
		w.stopped = fmt.Sprintf("after %d files and folders", maxSearchEntries)
	}
	return w.stopped != ""
}

// unfinished says what was not searched and what to do about it, or "" when the walk was not stopped.
func (w *walk) unfinished(root string) string {
	if w.stopped == "" {
		return ""
	}
	var names []string
	listed := map[string]bool{"": true}
	for _, rel := range w.left {
		if name, _, _ := strings.Cut(rel, "/"); !listed[name] {
			listed[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return fmt.Sprintf("The search stopped %s, before all files in %s were searched, so search again with a narrower file name filter.", w.stopped, root)
	}
	return fmt.Sprintf("The search stopped %s, before it finished these folders in %s: %s. Search again with path set to the most likely one.", w.stopped, root, firstNames(names, 8))
}

func firstNames(names []string, most int) string {
	list := strings.Join(names[:min(len(names), most)], ", ")
	if more := len(names) - most; more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return list
}
