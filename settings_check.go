package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
)

// parseSettings also accepts the byte order marks that Windows PowerShell and Notepad add.
// Its errors name the line, but never quote the file, because it is full of secrets.
func parseSettings(data []byte) (s settings, err error) {
	data = settingsText(data)
	err = json.Unmarshal(data, &s)
	if err == nil {
		return s, nil
	}
	file := homeFile(".geminipc.json")
	line := func(offset int64) int {
		return 1 + bytes.Count(data[:min(max(int(offset), 0), len(data))], []byte("\n"))
	}
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax) && strings.Contains(err.Error(), "escape"):
		err = fmt.Errorf(`could not read %s: line %d has a single \ in a text. Write every \ twice, such as "C:\\Users\\me"`, file, line(syntax.Offset))
	case errors.As(err, &syntax):
		err = fmt.Errorf("could not read %s: line %d is not valid JSON. Look for a missing or extra comma, quote mark or bracket there or in the line before", file, line(syntax.Offset))
	case errors.As(err, &kind) && kind.Field != "":
		err = fmt.Errorf("could not read %s: line %d has the wrong kind of value for %q. The README shows how to write it", file, line(kind.Offset), kind.Field)
	default:
		err = fmt.Errorf("could not read %s: it has to be one JSON object, which starts with { on line 1", file)
	}
	return s, err
}

func settingsText(data []byte) []byte {
	if isUTF16(data) {
		if r, _, err := textReader(bytes.NewReader(data)); err == nil {
			data, _ = io.ReadAll(r)
		}
	}
	return bytes.TrimPrefix(data, []byte("\ufeff"))
}

// settingsWarnings finds mistakes that are valid JSON, but would leave a path unprotected without a word.
func settingsWarnings(data []byte, s settings) (warnings []string) {
	file := homeFile(".geminipc.json")
	if names := unknownNames(settingsText(data), reflect.TypeFor[settings](), ""); len(names) > 0 {
		warnings = append(warnings, fmt.Sprintf(`WARNING: this version of geminipc doesn't know these names in %s, so they do nothing: "%s". Check the spelling, or run geminipc update if a newer version wrote them. They are deleted the next time geminipc saves the settings`,
			file, strings.Join(names, `", "`)))
	}
	for name, paths := range map[string][]string{"denyPaths": s.DenyPaths, "allowPaths": s.AllowPaths, "projects": slices.Collect(maps.Values(s.Projects))} {
		if slices.ContainsFunc(paths, func(p string) bool { return strings.ContainsFunc(p, unicode.IsControl) }) {
			warnings = append(warnings, fmt.Sprintf(`WARNING: a path in %s in %s has a tab or a new line in it, so it doesn't work. Write every \ twice, such as "C:\\temp"`, name, file))
		}
	}
	return warnings
}

// unknownNames compares the names in data with the ones that a settings type has, like encoding/json without case.
func unknownNames(data []byte, t reflect.Type, at string) (unknown []string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var values map[string]json.RawMessage
	if t.Kind() != reflect.Struct && t.Kind() != reflect.Map || json.Unmarshal(data, &values) != nil {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		var next reflect.Type
		if t.Kind() == reflect.Map {
			next = t.Elem()
		} else {
			for i := range t.NumField() {
				if known, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); strings.EqualFold(known, name) {
					next = t.Field(i).Type
				}
			}
		}
		if next == nil {
			unknown = append(unknown, at+name)
		} else {
			unknown = append(unknown, unknownNames(values[name], next, at+name+".")...)
		}
	}
	return unknown
}

var lastWarnings atomic.Value

// warnOnce is for reading the settings, which happens again before every change.
func warnOnce(warnings []string) {
	slices.Sort(warnings)
	all := strings.Join(warnings, "\n")
	if lastWarnings.Swap(all) != all && all != "" {
		logf("%s", all)
	}
}
