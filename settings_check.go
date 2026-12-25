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
		s.file = data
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
		err = fmt.Errorf("could not read %s: line %d has the wrong kind of value for %q. To see how to write it, open https://github.com/geek0609/geminipc/blob/main/docs/add-more.md#settings", file, line(kind.Offset), shownName(kind.Field))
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
		warnings = append(warnings, fmt.Sprintf(`WARNING: this version of geminipc doesn't know these names in %s, so they do nothing: "%s". Check the spelling, or run geminipc update if a newer version wrote them`,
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
		if _, next := settingNamed(t, name); next == nil {
			unknown = append(unknown, at+shownName(name))
		} else {
			unknown = append(unknown, unknownNames(values[name], next, at+shownName(name)+".")...)
		}
	}
	return unknown
}

// settingNamed gives the exact name and the type of a setting in t, or nil when t has none.
func settingNamed(t reflect.Type, name string) (string, reflect.Type) {
	if t.Kind() == reflect.Map {
		return name, t.Elem()
	}
	for i := range t.NumField() {
		if known, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); known != "" && strings.EqualFold(known, name) {
			return known, t.Field(i).Type
		}
	}
	return "", nil
}

// shownName hides names that are too long for a setting, because a secret may be in the wrong place.
func shownName(name string) string {
	parts := strings.Split(visible(name), ".")
	for i, part := range parts {
		if len(part) > 30 {
			parts[i] = fmt.Sprintf("(a name with %d letters)", len(part))
		}
	}
	return strings.Join(parts, ".")
}

// keepUnknown adds what file has under names that this version doesn't know to the saved settings.
// Inside an entry that changed, such as another phone, they are left out, because they belonged to the old one.
func keepUnknown(saved, file []byte, t reflect.Type) []byte {
	var before, now map[string]json.RawMessage
	if json.Unmarshal(file, &before) != nil || json.Unmarshal(saved, &now) != nil || now == nil {
		return saved
	}
	for name, value := range before {
		known, next := settingNamed(t, name)
		if next == nil {
			now[name] = value
			continue
		}
		current, ok := now[known]
		if !ok {
			continue // removed, or empty
		}
		typed := reflect.New(next)
		if json.Unmarshal(value, typed.Interface()) != nil {
			continue
		}
		if same, err := json.Marshal(typed.Interface()); err == nil && bytes.Equal(same, current) {
			now[known] = value
		} else if next.Kind() == reflect.Map {
			now[known] = keepUnknown(current, value, next)
		}
	}
	merged, err := json.Marshal(now)
	if err != nil {
		return saved
	}
	return merged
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
