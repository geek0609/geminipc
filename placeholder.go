package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// hiddenIn gives the secrets in a text in the order in which redact replaces them. Where the text
// has the placeholder itself, it gives that.
func (set secretSet) hiddenIn(text string) (out []string) {
	parts := strings.Split(set.redact(text), redactPlaceholder)
	for _, part := range parts[:len(parts)-1] {
		text = text[len(part):]
		found := redactPlaceholder
		if i := slices.IndexFunc(set.values, func(v string) bool { return strings.HasPrefix(text, v) }); i >= 0 {
			found = set.values[i]
		}
		out, text = append(out, found), text[len(found):]
	}
	return out
}

func anyReal(secrets []string) bool {
	return slices.ContainsFunc(secrets, func(s string) bool { return s != redactPlaceholder })
}

// putBack replaces each placeholder in the new text of a file with the secret that the old text has there.
// It never takes a secret from another file. If the file has none, nothing can be lost and the text stays as it is.
func (sc *secretScrubber) putBack(old, text string) (string, error) {
	set := sc.snapshot()
	secrets := set.hiddenIn(old)
	if !strings.Contains(text, redactPlaceholder) {
		return text, nil
	}
	if !anyReal(secrets) {
		return text, overwritesUnknown(old, text)
	}
	found, err := matchPlaces(set.redact(old), text, secrets, 0)
	if err != nil {
		return "", err
	}
	return fillIn(text, found), nil
}

// editAndPutBack makes the edits in what Gemini saw of a text. It knows where each edit is,
// so only a placeholder in new_text can be unclear.
func (sc *secretScrubber) editAndPutBack(old string, edits []textEdit, multi bool) (string, error) {
	set := sc.snapshot()
	secrets := set.hiddenIn(old)
	changed, err := applyEdits(set.redact(old), edits, multi, func(before, oldText, newText, after string) error {
		first, last := strings.Count(before, redactPlaceholder), strings.Count(after, redactPlaceholder)
		line := strings.Count(before, "\n")
		if first+strings.Count(oldText, redactPlaceholder)+last != len(secrets) || // cuts one in half
			first+strings.Count(newText, redactPlaceholder)+last != strings.Count(before+newText+after, redactPlaceholder) {
			return cannotPutBack(line)
		}
		if !anyReal(secrets) {
			secrets = slices.Repeat([]string{redactPlaceholder}, first+strings.Count(newText, redactPlaceholder)+last)
			return nil
		}
		found, err := matchPlaces(oldText, newText, secrets[first:len(secrets)-last], line)
		if err == nil {
			secrets = slices.Concat(secrets[:first], found, secrets[len(secrets)-last:])
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return fillIn(changed, secrets), nil
}

func fillIn(text string, secrets []string) string {
	parts := strings.Split(text, redactPlaceholder)
	var out strings.Builder
	for i, secret := range secrets {
		out.WriteString(parts[i] + secret)
	}
	return out.String() + parts[len(parts)-1]
}

func cannotPutBack(line int) error {
	return fmt.Errorf("nothing was saved. Line %d has %s, which geminipc shows you instead of a secret, and it can't tell which secret belongs there. To continue: use edit_file for only the part that changes, if possible with old_text and new_text that don't have %s. To move or copy a secret, use run_command", line+1, redactPlaceholder, redactPlaceholder)
}

// overwritesUnknown finds a line that gets the placeholder in place of a value that geminipc doesn't hide, such as
// a key that the user changed after Gemini read the file.
func overwritesUnknown(old, text string) error {
	if strings.Contains(old, redactPlaceholder) {
		return nil
	}
	oldLines, _ := placeholders(old)
	newLines, to := placeholders(text)
	kept := map[string]bool{}
	for _, line := range newLines {
		kept[line] = true
	}
	for _, p := range to {
		if onlyWords(p.before) != "" && slices.ContainsFunc(oldLines, func(line string) bool {
			return strings.HasPrefix(line, p.before) && len(line) > len(p.before)+len(p.after) && !kept[line]
		}) {
			return cannotPutBack(p.line)
		}
	}
	return nil
}

// placeholderNote tells Gemini that a file now has the placeholder itself, which can be what the user wants.
func placeholderNote(old, text string) string {
	if !strings.Contains(text, redactPlaceholder) || strings.Contains(old, redactPlaceholder) {
		return ""
	}
	_, found := placeholders(text)
	return fmt.Sprintf(". Line %d now has the text %s, because this file had no secret to put there. If it needs the real one, copy it from its file with run_command", found[0].line+1, redactPlaceholder)
}

// matchPlaces gives the secret for each placeholder of the new text. secrets are those of the old text, which
// has placeholders too. A name with only one secret is clear. Entries that have different secrets under
// the same name look alike, so there it needs lines that are only once in the file, in the same order as before.
func matchPlaces(old, text string, secrets []string, firstLine int) (found []string, err error) {
	oldLines, from := placeholders(old)
	newLines, to := placeholders(text)
	oldGap, newGap, inOrder := gaps(oldLines, newLines)
	type group struct {
		gap  int
		name string
	}
	named, nearby, wanted := map[string][]int{}, map[group][]int{}, map[group]int{}
	oldIn, newIn := map[int][]int{}, map[int]int{} // by gap
	for j, p := range from {
		name := onlyWords(p.before)
		here := group{oldGap[p.line], name}
		oldIn[here.gap] = append(oldIn[here.gap], j)
		named[name], nearby[here] = append(named[name], j), append(nearby[here], j)
	}
	for _, p := range to {
		wanted[group{newGap[p.line], onlyWords(p.before)}]++
		newIn[newGap[p.line]]++
	}
	used := map[group]int{}
	for _, p := range to {
		name := onlyWords(p.before)
		here := group{newGap[p.line], name}
		candidates := named[name]
		if len(candidates) == 0 && inOrder && len(oldIn[here.gap]) == 1 && newIn[here.gap] == 1 {
			candidates = oldIn[here.gap] // it has a new name
		}
		if len(candidates) == 0 {
			return nil, cannotPutBack(firstLine + p.line)
		}
		secret := secrets[candidates[0]]
		if slices.ContainsFunc(candidates, func(j int) bool { return secrets[j] != secret }) {
			if !inOrder || len(nearby[here]) != wanted[here] {
				return nil, cannotPutBack(firstLine + p.line)
			}
			secret = secrets[nearby[here][used[here]]]
			used[here]++
		}
		found = append(found, secret)
	}
	return found, nil
}

// gaps gives for each line how many lines up to there are only once in both texts,
// and whether those are in the same order in both.
func gaps(oldLines, newLines []string) (oldGap, newGap []int, inOrder bool) {
	where := func(lines []string) map[string]int {
		at := map[string]int{}
		for i, line := range lines {
			if _, twice := at[line]; twice || onlyWords(line) == "" { // a bracket says nothing
				i = -1
			}
			at[line] = i
		}
		return at
	}
	inOld, inNew := where(oldLines), where(newLines)
	count := func(lines []string, other map[string]int, own map[string]int) (gap, order []int) {
		n := 0
		for i, line := range lines {
			if at, ok := other[line]; ok && at >= 0 && own[line] == i {
				n++
				order = append(order, at)
			}
			gap = append(gap, n)
		}
		return gap, order
	}
	oldGap, _ = count(oldLines, inNew, inOld)
	newGap, order := count(newLines, inOld, inNew)
	return oldGap, newGap, slices.IsSorted(order)
}

// place is where a placeholder is, with the rest of its line.
type place struct {
	line          int
	before, after string
}

var notWord = regexp.MustCompile(`[^\pL\pN_]+`)

// onlyWords leaves out quotes, commas and comment signs, which change more often than names.
func onlyWords(s string) string { return notWord.ReplaceAllString(s, "") }

// placeholders gives the lines of a text, without the space around them, and where it has the placeholder.
func placeholders(text string) (lines []string, found []place) {
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		lines = append(lines, line)
		for at := 0; ; {
			n := strings.Index(line[at:], redactPlaceholder)
			if n < 0 {
				break
			}
			end := at + n + len(redactPlaceholder)
			found = append(found, place{i, line[:at+n], line[end:]})
			at = end
		}
	}
	return lines, found
}
