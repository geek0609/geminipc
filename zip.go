package main

import (
	"archive/zip"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

var (
	maxZipFiles       = 5_000
	maxZipBytes int64 = 500 << 20
)

const maxLeftOut = 200 // names in the note

var errZipTooBig = errors.New("folder exceeds ZIP limit (5,000 files or 500 MB uncompressed)")

// folderZip is a folder download. A link in the folder must not add anything from outside it, and
// nothing blocked may get in. What is left out is listed in a note in the ZIP, because Gemini or
// the user would otherwise take the ZIP for the whole folder.
type folderZip struct {
	root    string // canonical
	policy  pathMatcher
	files   []zipFile
	size    int64
	leftOut []string
	more    int // left out, but too many to list
	blocked int // only counted, because Gemini doesn't get to see their names in other tools either
}

type zipFile struct{ path, name string }

func (z *folderZip) skip(name, why string) {
	if len(z.leftOut) == maxLeftOut {
		z.more++
		return
	}
	z.leftOut = append(z.leftOut, strings.ReplaceAll(visible(name), "\n", " ")+": "+why)
}

// allows checks where a path really leads.
func (z *folderZip) allows(path, name string) bool {
	target, err := canonicalPath(path)
	if err != nil || unusualPath(target) || z.policy.matches(target) {
		z.blocked++
		return false
	}
	if !within(target, []string{z.root}) {
		z.skip(name, "a link that leads out of this folder")
		return false
	}
	return true
}

// allowsOpened checks the file that was really opened, because the path may have led elsewhere for just that moment.
func (z *folderZip) allowsOpened(src *os.File, info os.FileInfo, f zipFile) bool {
	path, err := openedPath(src)
	if err != nil { // not every drive can tell. Then only the path that was opened can be checked again
		path = f.path
	}
	if !z.allows(path, f.name) {
		return false
	}
	if now, err := os.Stat(path); err != nil || !os.SameFile(now, info) {
		z.skip(f.name, "it was moved or replaced during the download")
		return false
	}
	return true
}

// add finds the files of a folder. prefix is the folder's name in the ZIP, with a / at the end.
func (z *folderZip) add(folder, prefix string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		z.skip(cmp.Or(prefix, "everything"), "this folder could not be read")
	}
	for _, e := range entries {
		path, name := filepath.Join(folder, e.Name()), prefix+e.Name()
		if !z.allows(path, name) {
			continue
		}
		if escapesOnWindows(name) {
			z.skip(name, "a name that Windows could take for a path to another folder")
			continue
		}
		info, err := os.Stat(path)
		switch {
		case err != nil:
			z.skip(name, "it could not be read")
		case info.IsDir() && !e.IsDir(): // following it could go in circles
			z.skip(name, "a link to a folder. What it leads to is inside this folder and handled there")
		case info.IsDir():
			if err := z.add(path, name+"/"); err != nil {
				return err
			}
		case !ordinaryFile(info):
			z.skip(name, "not an ordinary file")
		default:
			z.files = append(z.files, zipFile{path, name})
			if z.size += info.Size(); len(z.files) > maxZipFiles || z.size > maxZipBytes {
				return errZipTooBig
			}
		}
	}
	return nil
}

// ordinaryFile refuses pipes and devices, which may never end. Windows has irregular files that are fine, such as OneDrive's.
func ordinaryFile(info os.FileInfo) bool { return info.Mode()&os.ModeType&^os.ModeIrregular == 0 }

// escapesOnWindows finds names such as ..\..\x and C:x. Elsewhere they are plain file names, but
// some programs would unzip them outside the chosen folder on Windows.
func escapesOnWindows(name string) bool {
	return strings.Contains(name, `\`) || len(name) > 1 && name[1] == ':'
}

func (z *folderZip) write(w io.Writer, scrubber *secretScrubber) error {
	zw := zip.NewWriter(w)
	for _, f := range z.files {
		if err := z.copy(zw, f); err != nil {
			return err
		}
	}
	if note := z.note(); note != "" {
		dst, err := zw.Create(z.noteName())
		if err != nil {
			return err
		}
		if _, err := io.WriteString(dst, scrubber.redact(note)); err != nil {
			return err
		}
	}
	return zw.Close()
}

// copy returns only errors of the ZIP itself. One bad file must not cost the user the rest.
func (z *folderZip) copy(zw *zip.Writer, f zipFile) error {
	if !z.allows(f.path, f.name) { // again, because a link may have changed since
		return nil
	}
	src, err := os.OpenFile(f.path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		z.skip(f.name, "it could not be read")
		return nil
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !ordinaryFile(info) {
		z.skip(f.name, "it could not be read")
		return nil
	}
	if !z.allowsOpened(src, info, f) {
		return nil
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		z.skip(f.name, "it could not be read")
		return nil
	}
	header.Name, header.Method = f.name, zip.Deflate
	dst, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil { // if it was dst, the next file or the end of the ZIP fails too
		z.skip(f.name, "it could only be read in part, so the file in the ZIP is not complete")
	}
	return nil
}

// note says what is missing, or "" when nothing is.
func (z *folderZip) note() string {
	lines := z.leftOut
	if z.more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", z.more))
	}
	if z.blocked == 1 {
		lines = append(lines, "1 file or folder that geminipc blocks")
	} else if z.blocked > 1 {
		lines = append(lines, fmt.Sprintf("%d files or folders that geminipc blocks", z.blocked))
	}
	if len(lines) == 0 {
		return ""
	}
	return "Left out of this ZIP:\n\n" + strings.Join(lines, "\n") + "\n"
}

// noteName is a name that the folder doesn't use, also where capital letters don't count.
func (z *folderZip) noteName() string {
	used := map[string]bool{}
	for _, f := range z.files {
		first, _, _ := strings.Cut(f.name, "/")
		used[strings.ToLower(first)] = true
	}
	name := "LEFT OUT.txt"
	for i := 2; used[strings.ToLower(name)]; i++ {
		name = fmt.Sprintf("LEFT OUT %d.txt", i)
	}
	return name
}

func (s *server) serveZip(w http.ResponseWriter, folder string) {
	info, err := os.Stat(folder)
	if err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	if !info.IsDir() {
		http.Error(w, "This folder is no longer a folder.", 404)
		return
	}
	root, err := canonicalPath(folder)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	z := &folderZip{root: root, policy: s.currentPolicy().matcher()}
	if err := z.add(folder, ""); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	logf("SEND  %s (%d files, zip)", folder, len(z.files))
	w.Header().Set("Content-Type", "application/zip")
	asDownload(w, safeZipName(filepath.Base(folder))+".zip")
	if err := z.write(w, s.scrubber); err != nil {
		logf("The download of %s stopped: %v", folder, err)
		return
	}
	if note := z.note(); note != "" {
		logf("%s", strings.TrimSpace(note))
	}
}
