package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// editMiss is an old_text that a file doesn't have exactly once.
type editMiss struct {
	number int // of the edit, or 0 when there is only one
	old    string
	times  int
}

func (m *editMiss) Error() string {
	which := ""
	if m.number > 0 {
		which = fmt.Sprintf("edit #%d: ", m.number)
	}
	return fmt.Sprintf("%sold_text appears %d times, not once. Copy it exactly from the file, with enough lines to be unique", which, m.times)
}

const (
	hintLines = 8   // that are shown
	hintWidth = 200 // bytes of a line
)

// withHint adds what the file has instead of old_text, so that Gemini doesn't have to read the file again.
func withHint(err error, file string, set secretSet) error {
	var miss *editMiss
	if !errors.As(err, &miss) || strings.IndexByte(file[:min(len(file), 8000)], 0) >= 0 {
		return err
	}
	h := &editHint{text: set.redact(file)} // only what Gemini may see. From here on nothing knows the secrets
	if h.text != file {
		for _, secret := range set.hiddenIn(file) {
			h.hidden = append(h.hidden, strings.Count(secret, "\n"))
		}
	}
	shown := *miss
	shown.old = set.redact(miss.old)
	return errors.New(miss.Error() + ". " + h.about(&shown))
}

type editHint struct {
	text   string // of the file, without secrets
	hidden []int  // how many line ends each placeholder in text stands for
}

func (h *editHint) about(miss *editMiss) string {
	old := miss.old
	if strings.TrimSpace(h.text) == "" {
		return "The file is empty"
	}
	if miss.times > 1 {
		return h.places(old)
	}
	if miss.number > 1 && (strings.Contains(h.text, old) || strings.Contains(h.text, crlfEnds.Replace(old))) {
		return "An edit before it in the same call changed this text"
	}
	if text := h.otherSpaces(old); text != "" {
		return text
	}
	if text := h.closest(old); text != "" {
		return text
	}
	return "Nothing in the file looks similar, so check the path, or read the file again"
}

// line gives the number of the line that the byte at is in, as read_file counts them.
func (h *editHint) line(at int) int {
	n := 1 + strings.Count(h.text[:at], "\n")
	if h.hidden != nil {
		for _, more := range h.hidden[:min(strings.Count(h.text[:at], redactPlaceholder), len(h.hidden))] {
			n += more
		}
	}
	return n
}

func (h *editHint) lineStart(at int) int { return strings.LastIndexByte(h.text[:at], '\n') + 1 }

func (h *editHint) lineEnd(at int) int {
	if n := strings.IndexByte(h.text[at:], '\n'); n >= 0 {
		return at + n
	}
	return len(h.text)
}

// places says where a text is that the file has more than once.
func (h *editHint) places(old string) string {
	if !strings.Contains(h.text, old) {
		old = crlfEnds.Replace(old)
	}
	var lines []string
	for at := 0; len(lines) < 5; {
		n := strings.Index(h.text[at:], old)
		if n < 0 {
			break
		}
		lines = append(lines, fmt.Sprint(h.line(at+n)))
		at += n + len(old)
	}
	if len(lines) == 0 {
		return "It is in the file more than once"
	}
	return "It starts in lines " + firstNames(lines, 5)
}

// onlyInk leaves out all space, also the kinds that look the same but are other characters.
func onlyInk(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		size, space := spaceAt(s, i)
		if !space {
			out = append(out, s[i:i+size]...)
		}
		i += size
	}
	return string(out)
}

func spaceAt(s string, i int) (size int, space bool) {
	if c := s[i]; c < utf8.RuneSelf {
		return 1, c == ' ' || c >= '\t' && c <= '\r'
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	return size, unicode.IsSpace(r)
}

// skipInk gives where the next n bytes that are no space end, and where the first of them is.
func skipInk(s string, at, n int) (first, end int) {
	first = -1
	for at < len(s) && n > 0 {
		size, space := spaceAt(s, at)
		if !space {
			if first < 0 {
				first = at
			}
			n -= size
		}
		at += size
	}
	return first, at
}

// otherSpaces finds old when only spaces, tabs or line ends are different.
func (h *editHint) otherSpaces(old string) string {
	want := onlyInk(old)
	if want == "" {
		return ""
	}
	inWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	firstRune, _ := utf8.DecodeRuneInString(want)
	lastRune, _ := utf8.DecodeLastRuneInString(want)
	ink := onlyInk(h.text)
	at, done := 0, 0 // the same place in text and in ink
	start, end := -1, -1
	var more []string
	for tries := 0; tries < 1000 && len(more) < 5; tries++ {
		n := strings.Index(ink[done:], want)
		if n < 0 {
			break
		}
		if n > 0 {
			_, at = skipInk(h.text, at, n)
		}
		first, last := skipInk(h.text, at, len(want))
		before, _ := utf8.DecodeLastRuneInString(h.text[:first])
		after, _ := utf8.DecodeRuneInString(h.text[last:])
		if inWord(firstRune) && inWord(before) || inWord(lastRune) && inWord(after) { // a part of a longer word
			_, size := utf8.DecodeRuneInString(ink[done+n:])
			at, done = first+size, done+n+size
			continue
		}
		if start < 0 {
			start, end = first, last
		} else if n := fmt.Sprint(h.line(first)); !slices.Contains(more, n) {
			more = append(more, n)
		}
		at, done = last, done+n+len(want)
	}
	if start < 0 {
		return ""
	}

	found, wanted := h.text[start:end], strings.TrimSpace(old)
	noReturn := strings.NewReplacer("\r", "")
	what := "Only spaces, tabs or line ends are different."
	switch {
	case found == wanted:
		what = "Only the spaces, tabs or line ends before or after it are different."
	case noReturn.Replace(found) == noReturn.Replace(wanted) && !strings.Contains(found, "\r"):
		what = `Only the line ends are different. This file has \n, not \r\n.`
	case noReturn.Replace(found) == noReturn.Replace(wanted):
		what = `Only the line ends are different. This part of the file has both \r\n and \n, so change one line per edit.`
	}
	if len(more) > 0 {
		what += " More places like it start in lines " + strings.Join(more, ", ") + "."
	}
	return what + " " + h.show("The file has this", h.lineStart(start), strings.Split(strings.Trim(old, "\r\n"), "\n"), end)
}

// show gives the lines from start on, as many as there are in old, but at least up to the one that end is in.
// When that is too many, it gives those around the first one that is different.
func (h *editHint) show(what string, start int, old []string, end int) string {
	type shown struct {
		start int
		text  string
	}
	var lines []shown
	different := -1
	for at := start; len(lines) < len(old) || at < end; {
		stop := h.lineEnd(at)
		line := strings.TrimSuffix(h.text[at:stop], "\r")
		i := len(lines)
		if different < 0 && (i >= len(old) || !sameLine(line, strings.TrimSuffix(old[i], "\r"), i == 0, i == len(old)-1)) {
			different = i
		}
		lines = append(lines, shown{at, line})
		if at = stop + 1; at >= len(h.text) || different >= 0 && len(lines) >= different+hintLines+len(old) {
			break
		}
	}
	first, last := h.line(lines[0].start), h.line(lines[len(lines)-1].start)
	where := fmt.Sprintf("%s in line %d", what, first)
	if last > first {
		where = fmt.Sprintf("%s in lines %d-%d", what, first, last)
	}
	from := 0
	if len(lines) > hintLines {
		from = min(max(different-2, 0), len(lines)-hintLines)
		lines = lines[from : from+hintLines]
		where += ", and the first difference is here"
	}
	var out strings.Builder
	out.WriteString(where + ":")
	for i, line := range lines {
		like := old[min(from+i, len(old)-1)]
		fmt.Fprintf(&out, "\n%d: %s", h.line(line.start), excerpt(line.text, like))
	}
	return out.String()
}

// sameLine compares a line of the file with one of old_text, which can start and end inside a line.
func sameLine(line, old string, first, last bool) bool {
	return line == old || first && strings.HasSuffix(line, old) || last && strings.HasPrefix(line, old) || first && last && strings.Contains(line, old)
}

// excerpt gives the part of a long line that is most like old.
func excerpt(line, old string) string {
	if len(line) <= hintWidth {
		return line
	}
	_, start, end := newGrams(old).find(line)
	start = max(min(start, len(line)-hintWidth)-max(hintWidth-(end-start), 0)/2, 0)
	for start > 0 && !utf8.RuneStart(line[start]) {
		start--
	}
	part := utf8Prefix(line[start:], hintWidth)
	if start+len(part) < len(line) {
		part += "..."
	}
	if start > 0 {
		part = "..." + part
	}
	return part
}

// closest finds the lines that are most like old, or "" when none are.
func (h *editHint) closest(old string) string {
	lines := strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	// comparing all of a very long old_text takes too long, and its start is enough to find the place
	part := lines[:min(len(lines), 100)]
	grams := make([]*grams, len(part))
	for i, line := range part {
		grams[i] = newGrams(line)
	}
	best, place := 0.0, -1
	try := func(start int) {
		if start < 0 || start == place {
			return
		}
		sum, all, at := 0.0, 0.0, start
		for _, g := range grams {
			if at < len(h.text) {
				end := h.lineEnd(at)
				alike, _, _ := g.find(h.text[at:end])
				sum += alike * float64(g.kinds)
				at = end + 1
			}
			all += float64(g.kinds)
		}
		if all > 0 && sum/all > best {
			best, place = sum/all, start
		}
	}
	try(h.sameLines(part))
	// the longest lines say the most
	tried := make([]bool, len(part))
	for range 3 {
		longest := -1
		for i, g := range grams {
			if !tried[i] && g.kinds > 0 && (longest < 0 || g.kinds > grams[longest].kinds) {
				longest = i
			}
		}
		if longest < 0 || best > 0.8 {
			break
		}
		tried[longest] = true
		if alike, at, _ := grams[longest].find(h.text); alike > 0 {
			at = h.lineStart(at)
			for range longest {
				at = h.lineStart(max(at-1, 0))
			}
			try(at)
		}
	}
	if best < 0.5 {
		return ""
	}
	return h.show("The closest text is", place, lines, 0)
}

// sameLines gives the start of the place that has the most lines of old, or -1. Rare and long lines count more.
func (h *editHint) sameLines(old []string) int {
	if len(old) < 2 {
		return -1
	}
	where := map[string][]int{}
	for i, line := range old {
		line = strings.TrimSpace(line)
		if onlyWords(line) != "" && len(where[line]) < 8 {
			where[line] = append(where[line], i)
		}
	}
	type hit struct {
		line int
		text string
	}
	var hits []hit
	times, n := map[string]int{}, 0
	for line := range strings.Lines(h.text) {
		line = strings.TrimSpace(line)
		if where[line] != nil {
			hits = append(hits, hit{n, line})
			times[line]++
		}
		n++
	}
	votes := map[int]float64{}
	best := -1
	for _, x := range hits {
		for _, i := range where[x.text] {
			start := x.line - i
			if start < 0 {
				continue
			}
			votes[start] += float64(len(x.text)) / float64(times[x.text])
			if best < 0 || votes[start] > votes[best] {
				best = start
			}
		}
	}
	if best < 0 {
		return -1
	}
	at := 0
	for range best {
		at = h.lineEnd(at) + 1
	}
	return at
}

// grams are all runs of three characters of a line, without spaces and capital letters. How many of them
// another text has says how similar it is.
type grams struct {
	number map[uint32]uint16 // of each kind, from 1
	maybe  [1024]uint64      // a quick answer for most of those that aren't in number
	kinds  int
	window int // how many characters a similar text has at most
}

func gramBit(g uint32) (int, uint64) {
	hash := g * 0x9E3779B1 >> 16
	return int(hash >> 6), 1 << (hash & 63)
}

func newGrams(line string) *grams {
	g := &grams{number: map[uint32]uint16{}}
	eachGram(utf8Prefix(line, 4000), func(gram uint32, _ int) {
		if g.number[gram] == 0 {
			g.kinds++
			g.number[gram] = uint16(g.kinds)
			i, bit := gramBit(gram)
			g.maybe[i] |= bit
		}
		g.window++
	}, func() {})
	g.window += g.window/4 + 2
	return g
}

// eachGram calls f with each run and where it ends, and newLine at the end of a line.
func eachGram(text string, f func(gram uint32, end int), newLine func()) {
	gram, have := uint32(0), 0
	for i := range len(text) {
		c := text[i]
		if c == '\n' {
			have = 0
			newLine()
		}
		if c <= ' ' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		gram, have = gram<<8&0xffffff|uint32(c), have+1
		if have >= 3 {
			f(gram, i+1)
		}
	}
}

// find gives the part of one line in text that has the most of these runs, and how many of them, from 0 to 1.
func (g *grams) find(text string) (alike float64, start, end int) {
	if g.kinds == 0 {
		return 0, 0, 0
	}
	type found struct {
		kind    uint16
		at, end int // which run of the line it is, and where it ends in the text
	}
	var recent []found
	times := make([]int, g.kinds+1)
	at, kinds, best := 0, 0, 0
	drop := func(n int) {
		for _, x := range recent[:n] {
			if times[x.kind]--; times[x.kind] == 0 {
				kinds--
			}
		}
		recent = recent[n:]
	}
	eachGram(text, func(gram uint32, stop int) {
		at++
		i, bit := gramBit(gram)
		if g.maybe[i]&bit == 0 {
			return
		}
		kind := g.number[gram]
		if kind == 0 {
			return
		}
		old := 0
		for old < len(recent) && recent[old].at <= at-g.window {
			old++
		}
		drop(old)
		recent = append(recent, found{kind, at, stop})
		if times[kind]++; times[kind] == 1 {
			kinds++
		}
		if kinds > best {
			best, start, end = kinds, max(recent[0].end-3, 0), stop
		}
	}, func() { drop(len(recent)) })
	return float64(best) / float64(g.kinds), start, end
}
