package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func useHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestPlainErrors(t *testing.T) {
	home := useHome(t)
	t.Chdir(t.TempDir()) // a path that is handled wrong may not reach the source code
	s := startServer(t)
	put(t, filepath.Join(home, "file.txt"), "x")
	missing, file := filepath.Join(home, "missing"), filepath.Join(home, "file.txt")
	for _, x := range []struct {
		tool string
		args object
		want string
	}{
		{"read_file", object{"path": missing}, "there is no such file or folder: " + missing + "."},
		{"list_files", object{"path": missing}, "there is no such file or folder: " + missing + "."},
		{"list_files", object{"path": file}, "is a file and not a folder: " + file},
		{"edit_file", object{"path": missing, "old_text": "a", "new_text": "b"}, "there is no such file or folder: " + missing + "."},
		{"trash_file", object{"path": missing}, "there is no such file or folder: " + missing + "."},
		{"download_link", object{"path": missing}, "there is no such file or folder: " + missing + "."},
		{"search_files", object{"path": missing}, "there is no such file or folder: " + missing + "."},
		{"grep_files", object{"path": missing, "query": "x"}, "there is no such file or folder: " + missing + "."},
		{"write_file", object{"path": filepath.Join(file, "a.txt"), "content": "x"}, "is a file and not a folder: " + file},
		{"run_command", object{"command": "echo x", "cwd": missing}, "there is no such file or folder: " + missing + "."},
		{"run_command", object{"command": "echo x", "cwd": file}, "commands can't start in " + file},
		{"read_file", object{"path": filepath.Join(home, ".ssh", "id")}, "allowPaths in ~/.geminipc.json"},
		{"read_file", object{"path": filepath.Join(missing, "a", "b.txt")}, "there is no such file or folder: " + filepath.Join(missing, "a", "b.txt") + "."},
		{"read_file", object{"path": filepath.Join(home, strings.Repeat("n", 300))}, badName},
		{"trash_file", object{"path": ""}, "path is missing"},
		{"check_command", object{"job": "one"}, "job has to be a number"},
	} {
		if got := callTool(t, s, x.tool, x.args); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, x.want) {
			t.Errorf("%s %v: %s", x.tool, x.args, got)
		}
	}

	at := func(err error) error {
		return &fs.PathError{Op: "write", Path: filepath.Join("d", "a.txt.ABCDEFG2.part"), Err: err}
	}
	name := filepath.Join("d", "a.txt")
	_, noProgram := exec.LookPath("no-such-program-here")
	for want, err := range map[string]error{
		"the disk is full: " + name + ". Free some space, then try again":                                    at(errsDiskFull[0]),
		"could not save (another program is using this: " + name + ". Close it there, then try again). More": fmt.Errorf("could not save (%w). More", at(errsInUse[0])),
		"no permission: " + name:                                                        at(fs.ErrPermission),
		"write " + at(nil).(*fs.PathError).Path + ": strange":                           at(errors.New("strange")),
		"the program no-such-program-here was not found. Check its name, or install it": noProgram,
		"could not reach https://x (no answer from x. Check the internet connection and the address, then try again)": fmt.Errorf("could not reach https://x (%w)",
			&url.Error{Op: "Post", URL: "https://x/v1", Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "x"}}}),
		"this drive or network folder can't be reached: " + name: at(errsOffline[0]),
		"the value has to be an object":                          fmt.Errorf("%w", json.Unmarshal([]byte("[]"), &struct{}{})),
		errsOffline[2].Error():                                   fmt.Errorf("%w", errsOffline[2]), // a connection, not a drive
		"something else":                                         errors.New("something else"),
	} {
		if got := plain(err); !strings.HasPrefix(got, want) {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	// it never answers, while a closed port can refuse before the time is up
	_, err = (&http.Client{Timeout: time.Millisecond}).Get("http://" + taken.Addr().String())
	if got := plain(err); !strings.HasPrefix(got, "no answer from "+taken.Addr().String()+".") {
		t.Error(got)
	}
	if _, err := net.Listen("tcp", taken.Addr().String()); !errors.Is(err, errPortInUse) {
		t.Errorf("a port in use is not recognized: %v", err)
	}
	log := logged(t)
	logf("Undo failed: %v", at(errsDiskFull[0]))
	if !strings.Contains(log(), "Undo failed: the disk is full") {
		t.Error(log())
	}
}
