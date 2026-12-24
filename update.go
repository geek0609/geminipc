package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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
	if err := downloadRelease(releases+"/download/"+v, name, program+".new"); err != nil {
		return err
	}
	if err := os.Chmod(program+".new", 0o755); err != nil {
		return err
	}
	if err := replaceProgram(program); err != nil {
		return err
	}
	fmt.Println("Installed", v+". If geminipc is open, restart it.")
	return nil
}

// replaceProgram puts the downloaded version, program.new, in the place of program.
func replaceProgram(program string) error {
	// A running program cannot be overwritten on Windows, but it can be renamed.
	// An older version that is still open keeps its name, so then the next one is used.
	var old string
	var err error
	for _, old = range oldNames(program) {
		if err = os.Rename(program, old); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("could not replace geminipc. Close all geminipc windows and try again: %w", err)
	}
	if err := os.Rename(program+".new", program); err != nil {
		return errors.Join(err, os.Rename(old, program))
	}
	os.Remove(old) // not removeOldVersion, because on Linux this program's own path now ends in .old
	return nil
}

// a slow connection still gets a few MB in this time, and a stalled one does not hang forever
var downloadClient = &http.Client{Timeout: 10 * time.Minute}

const maxProgram = 200 << 20

func getRelease(address string) (io.ReadCloser, error) {
	resp, err := downloadClient.Get(address)
	if err != nil {
		return nil, fmt.Errorf("could not download: %w", err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("could not download %s: %s", address, resp.Status)
	}
	return resp.Body, nil
}

// downloadRelease saves a release file only if it matches the release's checksums.txt.
// That catches damaged downloads. It does not protect against someone who can change the release itself.
func downloadRelease(base, name, target string) error {
	list, err := getRelease(base + "/checksums.txt")
	if err != nil {
		return err
	}
	defer list.Close()
	sums, err := io.ReadAll(io.LimitReader(list, 64<<10))
	if err != nil {
		return fmt.Errorf("could not download checksums.txt: %w", err)
	}
	want := ""
	for line := range strings.Lines(string(sums)) {
		if f := strings.Fields(line); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			want = strings.ToLower(f[0])
		}
	}
	if len(want) != sha256.Size*2 {
		return fmt.Errorf("checksums.txt has no checksum for %s. Nothing was installed", name)
	}
	body, err := getRelease(base + "/" + name)
	if err != nil {
		return err
	}
	defer body.Close()
	h := sha256.New()
	temp, err := stageFile(target, io.TeeReader(io.LimitReader(body, maxProgram), h))
	if err != nil {
		return fmt.Errorf("could not download %s: %w", name, err)
	}
	defer os.Remove(temp)
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s does not match its checksum. Nothing was installed. Try again", name)
	}
	return os.Rename(temp, target)
}

func programFile() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(program)
}

func oldNames(program string) []string {
	return []string{program + ".old", program + ".old2", program + ".old3", program + ".old4", program + ".old5"}
}

// removeOldVersion deletes what an update left behind. On Windows that only works once the old version has closed.
func removeOldVersion() {
	if program, err := programFile(); err == nil {
		removeOldVersions(program)
	}
}

func removeOldVersions(program string) {
	for _, old := range oldNames(program) {
		os.Remove(old)
	}
}
