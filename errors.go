package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

// plain says the most common system errors in simple words and what to do next. All others stay as they are,
// because the cause may help. It replaces only the system's part of a message, not the words around it.
func plain(err error) string {
	raw, said := explained(err)
	if said == "" {
		return err.Error()
	}
	return strings.Replace(err.Error(), raw, said, 1)
}

// explained returns the system's part of the message and what to say instead, or "".
func explained(err error) (raw, said string) {
	var (
		file    *fs.PathError
		link    *os.LinkError
		number  syscall.Errno
		program *exec.Error
		dns     *net.DNSError
		web     *url.Error
		kind    *json.UnmarshalTypeError
	)
	switch {
	case errors.As(err, &file):
		if strings.HasPrefix(file.Op, "fork/exec") {
			return "", "" // the path is the program's, but the problem can be the folder it starts in
		}
		return file.Error(), explainFile(file.Err, file.Path)
	case errors.As(err, &link):
		path := link.Old
		if _, err := os.Lstat(path); err == nil && errors.Is(link.Err, fs.ErrNotExist) || strings.Contains(path, ".geminipc-trash") {
			path = link.New // the folder it goes to is missing, or it comes back from the trash
		}
		return link.Error(), explainFile(link.Err, path)
	case errors.As(err, &program) && errors.Is(program.Err, exec.ErrNotFound):
		return program.Error(), fmt.Sprintf("the program %s was not found. Check its name, or install it", program.Name)
	case errors.As(err, &dns), errors.As(err, &web) && web.Timeout():
		// all of what the system said, from the outermost part on
		var dial *net.OpError
		host := ""
		if dns != nil {
			host = dns.Name
		}
		switch {
		case errors.As(err, &web):
			raw = web.Error()
			if u, err := url.Parse(web.URL); err == nil { // only the host, because the rest can have a key in it
				host = u.Host
			}
		case errors.As(err, &dial):
			raw = dial.Error()
		default:
			raw = dns.Error()
		}
		return raw, "no answer from " + host + ". Check the internet connection and the address, then try again"
	case errors.As(err, &number):
		return number.Error(), explainFile(number, "")
	case errors.As(err, &kind):
		return kind.Error(), fmt.Sprintf("%s has to be %s", cmp.Or(kind.Field, "the value"), jsonKind(kind.Type))
	}
	return "", ""
}

// stagedName is the end of the temporary names from stageFile and settings.save. The user knows the file without it.
var stagedName = regexp.MustCompile(`\.[A-Z2-7]{8}\.(part|tmp)$`)

func explainFile(cause error, path string) string {
	about := ""
	if path != "" {
		about = ": " + stagedName.ReplaceAllString(path, "")
	}
	is := func(kinds []error) bool {
		return slices.ContainsFunc(kinds, func(kind error) bool { return errors.Is(cause, kind) })
	}
	missing := errors.Is(cause, fs.ErrNotExist)
	switch {
	case path != "" && (is(errsOffline) || missing && noDrive(path)): // without a path it is a connection, not a drive
		return "this drive or network folder can't be reached" + about + ". Check the path, and that it is connected"
	case path != "" && is(errsBadName):
		return badName + about
	case is(errsNotFolder), missing && leadsThroughFile(path):
		return "this path, or a part of it, is a file and not a folder" + about
	case missing:
		return "there is no such file or folder" + about + ". Check the path"
	case is(errsInUse):
		return "another program is using this" + about + ". Close it there, then try again"
	case is(errsDiskFull):
		return "the disk is full" + about + ". Free some space, then try again"
	case errors.Is(cause, fs.ErrPermission):
		next := ". Check who may use it"
		switch runtime.GOOS {
		case "windows":
			next = ". It may be read-only, open in another program, or only for administrators"
		case "darwin":
			next += ". On a Mac, the terminal app may also need access under System Settings > Privacy & Security > Files and Folders"
		}
		return "no permission" + about + next
	}
	return ""
}

// leadsThroughFile finds a file that is used as a folder. Windows says then that the path doesn't exist.
func leadsThroughFile(path string) bool {
	for ; path != "" && filepath.Dir(path) != path; path = filepath.Dir(path) {
		if info, err := os.Stat(path); err == nil {
			return !info.IsDir()
		}
	}
	return false
}

// noDrive finds a drive letter that isn't there.
func noDrive(path string) bool {
	drive := filepath.VolumeName(path)
	if len(drive) != 2 {
		return false
	}
	_, err := os.Stat(drive + `\`)
	return errors.Is(err, fs.ErrNotExist)
}

func jsonKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "true or false"
	case reflect.Float64, reflect.Int:
		return "a number"
	case reflect.Slice:
		return "a list"
	}
	return "an object"
}
