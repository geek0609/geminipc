package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var (
	// no quotes, wildcards, variables or separators, so the paths are exactly what is written
	plainCommand = regexp.MustCompile(`^[\p{L}\p{N}_./\\: -]+$`)
	deleteFlag   = regexp.MustCompile(`(?i)^(?:-[dfirv]+|--(?:recursive|force|verbose)|-(?:recurse|force|path|literalpath|verbose))$`)
	deleteNames  = []string{"rm", "rmdir", "rd", "del", "erase", "ri", "remove-item"}
	drivePath    = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// plainDeleteInside reports whether a command does nothing but delete paths inside a folder.
// Anything it is not sure about counts as no, and then the user is asked.
func plainDeleteInside(command, cwd, folder string) bool {
	command = strings.TrimSpace(command)
	if !plainCommand.MatchString(command) {
		return false
	}
	words := strings.Fields(command)
	if !slices.Contains(deleteNames, strings.ToLower(words[0])) {
		return false
	}
	paths := 0
	for _, word := range words[1:] {
		if strings.HasPrefix(word, "-") {
			if !deleteFlag.MatchString(word) {
				return false
			}
			continue
		}
		windows := runtime.GOOS == "windows"
		switch {
		case slices.Contains(strings.FieldsFunc(word, func(r rune) bool { return r == '/' || r == '\\' }), ".."),
			!windows && strings.ContainsAny(word, `\:`), // an escape in bash, and a drive elsewhere
			windows && !drivePath.MatchString(word) && (strings.Contains(word, ":") || strings.ContainsAny(word[:1], `\/`)):
			return false
		}
		if !filepath.IsAbs(word) {
			word = filepath.Join(cwd, word)
		}
		target, err := canonicalPath(word)
		if err != nil || target == folder || !within(target, []string{folder}) {
			return false
		}
		paths++
	}
	return paths > 0
}

// folderToAllow returns the folder that one key may allow deletes in for this session,
// or "" when the command does more than that or the folder is too much to allow at once.
func folderToAllow(command, cwd string) string {
	folder, err := canonicalPath(cwd)
	if err != nil || filepath.Dir(folder) == folder {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if home, err = canonicalPath(home); err != nil || within(home, []string{folder}) || !plainDeleteInside(command, cwd, folder) {
		return ""
	}
	return folder
}
