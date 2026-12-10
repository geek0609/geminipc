package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const releases = "https://github.com/geek0609/geminipc/releases"

// latestVersion returns the newest released version, such as v1.2.0.
func latestVersion() (string, error) {
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Head(releases + "/latest") // redirects to the newest release
	if err != nil {
		return "", fmt.Errorf("could not reach GitHub: %w", err)
	}
	resp.Body.Close()
	if v := path.Base(resp.Request.URL.Path); resp.StatusCode == 200 && strings.HasPrefix(v, "v") {
		return v, nil
	}
	return "", errors.New("could not find the newest version on GitHub")
}

func announceUpdate() {
	if version == "dev" {
		return
	}
	if v, err := latestVersion(); err == nil && v != version {
		logf("geminipc %s is available (you have %s). To install it, run: geminipc update", v, version)
	}
}

func update() error {
	v, err := latestVersion()
	if err != nil {
		return err
	}
	if v == version {
		fmt.Println("You have the newest version,", v)
		return nil
	}
	program, err := programFile()
	if err != nil {
		return err
	}
	name := "geminipc-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	fmt.Println("Downloading", v)
	resp, err := http.Get(releases + "/download/" + v + "/" + name)
	if err != nil {
		return fmt.Errorf("could not download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("could not download %s: %s", name, resp.Status)
	}
	if err := save(program+".new", resp.Body); err != nil {
		return err
	}
	if err := os.Chmod(program+".new", 0o755); err != nil {
		return err
	}
	// a running program cannot be overwritten on Windows, but it can be renamed
	if err := os.Rename(program, program+".old"); err != nil {
		return err
	}
	if err := os.Rename(program+".new", program); err != nil {
		return errors.Join(err, os.Rename(program+".old", program))
	}
	os.Remove(program + ".old") // not removeOldVersion, because on Linux this program's own path now ends in .old
	fmt.Println("Installed", v+". If geminipc is open, restart it.")
	return nil
}

func programFile() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(program)
}

// removeOldVersion deletes what an update left behind. On Windows that only works once the old version has closed.
func removeOldVersion() {
	if program, err := programFile(); err == nil {
		os.Remove(program + ".old")
	}
}
