package main

import (
	"fmt"
	"strings"
)

// sawHidden reports whether text from Gemini may have the placeholder because it was shown instead of a secret.
func (sc *secretScrubber) sawHidden(text string) bool {
	return sc != nil && sc.hid.Load() && strings.Contains(text, redactPlaceholder)
}

// hiddenIn gives the secrets in a text in the order in which redact replaces them.
func (set secretSet) hiddenIn(text string) (out []string) {
	parts := strings.Split(set.redact(text), redactPlaceholder)
	for _, part := range parts[:len(parts)-1] {
		text = text[len(part):]
		for _, v := range set.values {
			if strings.HasPrefix(text, v) {
				out, text = append(out, v), text[len(v):]
				break
			}
		}
	}
	return out
}

// putBack replaces each placeholder in the new text of a file with the secret that the old text has there.
// It never takes a secret from another file, and a file that has the placeholder itself is saved as it comes.
func (sc *secretScrubber) putBack(old, text string) (string, error) {
	if strings.Contains(old, redactPlaceholder) || !strings.Contains(text, redactPlaceholder) {
		return text, nil
	}
	set := sc.snapshot()
	secrets := set.hiddenIn(old)
	oldLines, from := placeholders(set.redact(old))
	newLines, to := placeholders(text)
	parts := strings.Split(text, redactPlaceholder)
	var out strings.Builder
	for i, place := range to {
		best, secret, clear := 0, "", false
		for j, p := range from[:len(secrets)] {
			if p.before != place.before {
				continue
			}
			// two entries of a file often have the same names, so the lines around them decide
			same := 1
			for a, b := p.line-1, place.line-1; a >= 0 && b >= 0 && oldLines[a] == newLines[b]; a, b = a-1, b-1 {
				same++
			}
			if p.after == place.after {
				same++
				for a, b := p.line+1, place.line+1; a < len(oldLines) && b < len(newLines) && oldLines[a] == newLines[b]; a, b = a+1, b+1 {
					same++
				}
			}
			if same > best {
				best, secret, clear = same, secrets[j], true
			} else if same == best && secrets[j] != secret {
				clear = false
			}
		}
		if !clear {
			return "", fmt.Errorf("nothing was saved. Line %d has %s, which geminipc shows you instead of a secret, and it can't tell which secret belongs there. To continue: change the file with edit_file and leave that line as it is. To make another file with the secret in it, copy the file with run_command first, then use edit_file on the copy. If the user really wants the text %s, write it with run_command", place.line+1, redactPlaceholder, redactPlaceholder)
		}
		out.WriteString(parts[i] + secret)
	}
	return out.String() + parts[len(parts)-1], nil
}

// place is where a placeholder is, with the rest of its line.
type place struct {
	line          int
	before, after string
}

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
