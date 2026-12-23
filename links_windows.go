package main

import (
	"errors"
	"io/fs"
	"path/filepath"

	"golang.org/x/sys/windows"
)

const errOtherDrive = windows.ERROR_NOT_SAME_DEVICE // a move between two drives, which only a copy can do

// evalLinks is filepath.EvalSymlinks, but asks Windows where a path leads. EvalSymlinks does not follow
// junctions or subst drives, and stops with an error at a symlink that leads through a junction.
// When it cannot tell, it says fs.ErrNotExist, so the caller goes on with the parent folder.
func evalLinks(path string) (string, error) {
	name, err := finalPath(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return name, err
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
