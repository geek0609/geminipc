package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

const errOtherDrive = windows.ERROR_NOT_SAME_DEVICE // a move between two drives, which only a copy can do

// renameNew is os.Rename that never replaces anything.
func renameNew(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err == nil {
		var to *uint16
		if to, err = windows.UTF16PtrFromString(dst); err == nil {
			err = windows.MoveFileEx(from, to, 0)
		}
	}
	if err != nil {
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: err}
	}
	return nil
}

// copySymlink keeps whether a link is for a folder. os.Symlink looks at the target to find out,
// but a relative target may not be there yet, or never in the trash.
func copySymlink(target, dst string, info os.FileInfo) error {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return os.Symlink(target, dst)
	}
	from, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	const allowUnprivileged = 2 // SYMBOLIC_LINK_FLAG_ALLOW_UNPRIVILEGED_CREATE
	return windows.CreateSymbolicLink(from, to, windows.SYMBOLIC_LINK_FLAG_DIRECTORY|allowUnprivileged)
}

// evalLinks is filepath.EvalSymlinks, but asks Windows where a path leads. EvalSymlinks does not follow
// junctions or subst drives, and stops with an error at a symlink that leads through a junction.
// When it cannot tell, it says fs.ErrNotExist, so the caller goes on with the parent folder.
func evalLinks(path string) (string, error) {
	name, err := finalPath(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return name, err
	}
	if errors.Is(err, windows.ERROR_CANT_RESOLVE_FILENAME) {
		return "", fs.ErrNotExist // links in a circle, which EvalSymlinks would follow 255 times
	}
	// a file that nobody may open now, such as pagefile.sys, or a drive that cannot give names
	name, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", fs.ErrNotExist
	}
	if parent := filepath.Dir(name); parent != name {
		if parent, err := evalLinks(parent); err == nil {
			return filepath.Join(parent, filepath.Base(name)), nil
		}
	}
	return name, nil
}

// finalPath gives the real name of an existing file or folder. It asks for no access to the contents,
// so it does not download OneDrive files or fail when another program has the file open.
func finalPath(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return handlePath(h)
}

const openNoWait = 0 // opening never waits here

// openedPath tells where an open file really is.
func openedPath(f *os.File) (string, error) { return handlePath(windows.Handle(f.Fd())) }

func handlePath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
}

// longName replaces short names such as RUNNER~1 in a path that exists, without following links.
func longName(path string) string {
	from, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, 32768)
	if n, err := windows.GetLongPathName(from, &buf[0], uint32(len(buf))); err == nil && n > 0 && int(n) < len(buf) {
		return windows.UTF16ToString(buf[:n])
	}
	return path
}
