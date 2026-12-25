package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openObject opens a file, a folder or the link itself, without access to the contents.
func openObject(path string, access uint32) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

// accessList gives the access list of a file or folder, or nil where the drive has none, such as exFAT.
// Windows would call that a list that lets everyone in, which must not be copied to another drive.
func accessList(path string) (*windows.SECURITY_DESCRIPTOR, error) {
	h, err := openObject(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	return handleAccessList(h)
}

func handleAccessList(h windows.Handle) (*windows.SECURITY_DESCRIPTOR, error) {
	var flags uint32
	if windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0) == nil && flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return nil, nil
	}
	return windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
}

// differentAccess returns the access list of from if to doesn't have the same one.
func differentAccess(from, to string) (*windows.SECURITY_DESCRIPTOR, error) {
	return differentFrom(from, func() (*windows.SECURITY_DESCRIPTOR, error) { return accessList(to) })
}

func differentFrom(from string, list func() (*windows.SECURITY_DESCRIPTOR, error)) (*windows.SECURITY_DESCRIPTOR, error) {
	want, err := accessList(from)
	if err != nil || want == nil {
		return nil, err
	}
	have, err := list()
	if err != nil || have == nil || have.String() == want.String() {
		return nil, err
	}
	return want, nil
}

func setAccessList(path string, list *windows.SECURITY_DESCRIPTOR) error {
	h, err := openObject(path, windows.WRITE_DAC)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	// SetSecurityInfo would add what the folder gives now, which can be more than the file had
	return windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, list)
}

func onlyOwner() (*windows.SECURITY_DESCRIPTOR, error) {
	return windows.SecurityDescriptorFromString("D:P(A;;FA;;;OW)")
}

// createLike creates a file for the contents of another one, or for what replaces them. If the folder
// would give it other permissions, only its owner can open it until keepAccess.
func createLike(name, like string, mode os.FileMode) (*os.File, error) {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, err
	}
	remove := func(err error) (*os.File, error) {
		file.Close()
		removeStaged(name)
		return nil, err
	}
	info, err := os.Lstat(like)
	if errors.Is(err, fs.ErrNotExist) {
		return file, nil
	} else if err != nil {
		return remove(err)
	}
	var encrypted uint32
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		encrypted = data.FileAttributes & windows.FILE_ATTRIBUTE_ENCRYPTED
	}
	// through the open file, because opening it again takes long with a virus scanner
	list, err := differentFrom(like, func() (*windows.SECURITY_DESCRIPTOR, error) { return handleAccessList(windows.Handle(file.Fd())) })
	if err == nil && list == nil && encrypted == 0 {
		return file, nil
	}
	// a new one, because someone may already have opened this one
	remove(nil)
	return createPrivate(name, mode, encrypted)
}

// createPrivate creates a file that only its owner can open.
func createPrivate(name string, mode os.FileMode, encrypted uint32) (*os.File, error) {
	private, err := onlyOwner()
	if err != nil {
		return nil, err
	}
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: private}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	h, err := windows.CreateFile(path, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|encrypted, 0)
	if err != nil && encrypted == 0 { // some network drives take no access list for a new file
		return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	} else if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}

// keepAccess gives a file or folder the permissions and attributes of another one.
func keepAccess(from, to string) error {
	list, err := differentAccess(from, to)
	if err == nil && list != nil {
		if control, _, cerr := list.Control(); cerr == nil && control&windows.SE_DACL_AUTO_INHERITED != 0 {
			// Windows keeps the mark that entries came from the folder only when asked to
			list.SetControl(windows.SE_DACL_AUTO_INHERIT_REQ, windows.SE_DACL_AUTO_INHERIT_REQ)
		}
		err = setAccessList(to, list)
	}
	if err != nil {
		return fmt.Errorf("could not keep the permissions of %s: %w", from, err)
	}
	const kept = windows.FILE_ATTRIBUTE_READONLY | windows.FILE_ATTRIBUTE_HIDDEN | windows.FILE_ATTRIBUTE_SYSTEM | windows.FILE_ATTRIBUTE_NOT_CONTENT_INDEXED
	source, err := os.Lstat(from)
	if err != nil {
		return err
	}
	target, err := os.Lstat(to)
	if err != nil {
		return err
	}
	a, ok := source.Sys().(*syscall.Win32FileAttributeData)
	b, ok2 := target.Sys().(*syscall.Win32FileAttributeData)
	if ok && ok2 && (a.FileAttributes^b.FileAttributes)&kept != 0 {
		if name, err := windows.UTF16PtrFromString(to); err == nil {
			// not every drive has all of these, and the contents matter more
			_ = windows.SetFileAttributes(name, b.FileAttributes&^kept|a.FileAttributes&kept)
		}
	}
	return nil
}

func usualMode(string) {} // the folder gave it the usual permissions

// removeStaged deletes a temporary file, also when the permissions it got from keepAccess don't allow that.
func removeStaged(path string) {
	if err := os.Remove(path); err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	if private, err := onlyOwner(); err == nil && setAccessList(path, private) == nil {
		os.Remove(path)
	}
}
