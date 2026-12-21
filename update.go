package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const releases = "https://github.com/geek0609/geminipc/releases"

// latestVersion returns the newest released version, such as v1.2.0.
func latestVersion() (string, error) {
	return releaseTag(releases, time.Now())
}

func releaseTag(base string, now time.Time) (string, error) {
	// GitHub's /latest redirect can be cached even after a release is published.
	// Give each check a fresh URL and read only the first redirect.
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Head(fmt.Sprintf("%s/latest?check=%d", base, now.UnixNano()))
	if err != nil {
		return "", fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return "", fmt.Errorf("expected a release redirect from GitHub, got %s", resp.Status)
	}
	location, err := resp.Location()
	if err != nil {
		return "", fmt.Errorf("invalid release redirect: %w", err)
	}
	tag, ok := strings.CutPrefix(location.String(), base+"/tag/")
	if !ok || !semver.IsValid(tag) {
		return "", errors.New("invalid release tag from GitHub")
	}
	return tag, nil
}

func announceUpdate() {
	if version == "dev" {
		return
	}
	if v, err := latestVersion(); err == nil && semver.Compare(v, version) > 0 {
		logf("geminipc %s is available (you have %s). To install it, run: geminipc update", v, version)
	}
}

func update() error {
	v, err := latestVersion()
	if err != nil {
		return err
	}
	if semver.Compare(v, version) < 0 {
		return fmt.Errorf("GitHub reported %s, older than installed %s. Skipping downgrade", v, version)
	}
	if semver.Compare(v, version) == 0 {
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
