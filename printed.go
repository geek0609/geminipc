package main

import (
	"regexp"
	"strings"
)

// Searching for "rm -rf" or writing it in a commit message deletes nothing. withoutText takes such text out
// before the patterns in check.go look at a command. It is not a shell parser: it only knows quotes, pipes and
// a few programs, and returns the command unchanged when it finds anything that bash and PowerShell read
// differently or that could run the text. So a mistake here asks once too often instead of not at all.

const optionalExe = `(?:\.exe)?(?:\s|$)`

var (
	// PowerShell also takes curly quotes. A quote after \ or a lone carriage return depends on the shell.
	unclearQuotes = regexp.MustCompile("[\u2018-\u201f]|\\\\[\"']|\r(?:[^\n]|$)|--%")

	// programs that only search, print or save what they are given
	textCommand = risk(`^(?:(?:if|then|else|do)\s+)*(?:sudo\s+)?(?:` +
		`(?:xargs\s+(?:-[0r]+\s+)*)?[ef]?grep` + optionalExe +
		`|(?:rg|findstr|select-string|sls|echo|write-output|write-host|get-help|get-command)` + optionalExe +
		`|printf\s+["'][^-"']` + // printf -v saves it in a variable
		`|git(?:\.exe)?\s+(?:-C\s+(?:"[^"]*"|'[^']*'|[^\s"']+)\s+)?(?:commit|tag|log|grep|stash\s+(?:push|save))(?:\s|$)` +
		`|gh(?:\.exe)?\s+(?:pr|issue)\s+(?:create|comment|edit)\s)`)

	// what may come after a | without running or saving the text
	outputReader = risk(`^(?:(?:cat|head|tail|wc|select-object|select|measure-object|measure|out-string|out-host|out-null)` + optionalExe +
		`|sort(?:-object)?(?:\s+-(?:[bdfghnru]+|k\s*[\d,.]+|unique|descending))*$|uniq(?:\s+-[cdiu]+)*$)`)

	// options that run a program or keep the text for later
	textOption = regexp.MustCompile(`(?s)^(?i:sudo\s+)?(?:(?i:rg)\b.*--(?:pre|hostname-bin)\b|(?i:git)\b.*\s(?:grep\s(?:.*\s)?(?:-\w*O|--op)|log\s.*--ou))` +
		`|(?i:\s[-–—―](?:[oi]v|outv\w*|informationv\w*)(?:[\s:]|$))`)

	// commands that can run text from an earlier one, or give another program one of the names above
	textRunner = risk(`^(?:(?:if|then|else|do)\s+)*(?:(?:\.|source|eval|iex|invoke-expression|(?:\S*/)?(?:ba|z|da|k)?sh|hash|sal|nal)(?:\s|$)|\S*alias)|\bpath\s*\+?=`)

	nowhere = regexp.MustCompile(`^>>?\s*(?:/dev/null|\$null|&[12])(?:[\s;&|]|$)`)

	withoutQuotes = strings.NewReplacer(`"`, "", "'", "", `\`, "")
)

func withoutText(command string) string {
	if unclearQuotes.MatchString(command) {
		return command
	}
	var out strings.Builder
	start, piped, quote := 0, false, byte(0)
	// end finishes the simple command that began at start, and reports false when nothing may be taken out
	end := func(stop int) bool {
		part := command[start:stop]
		trimmed := strings.TrimSpace(part)
		plain := withoutQuotes.Replace(trimmed)
		isText := textCommand.MatchString(trimmed)
		switch {
		case isText || piped:
			if !isText && !outputReader.MatchString(trimmed) || textOption.MatchString(plain) {
				return false
			}
		case textRunner.MatchString(plain):
			return false
		}
		if isText {
			part = " text "
		}
		out.WriteString(part)
		return true
	}
	for i := 0; i < len(command); i++ {
		c, next := command[i], byte(0)
		if i+1 < len(command) {
			next = command[i+1]
		}
		if quote == '\'' {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '`' || c == '$' && next != 0 && strings.IndexByte("({_", next) >= 0 {
			return command // it can run something, also between double quotes. $_ is the last argument in bash
		}
		if quote == '"' {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(', ')', '{', '}', '#':
			return command
		case '<':
			if next == '<' {
				return command
			}
		case '\\': // in a path, but not in front of a space, separator or line end
			if next != '\\' && next != '.' && next != '*' && next != '_' && !isLetterOrDigit(next) {
				return command
			}
		case '>':
			m := nowhere.FindString(command[i:])
			if m == "" {
				return command
			}
			i += len(strings.TrimRight(m, " \t\r\n;&|")) - 1
		case ';', '\n', '&', '|':
			if c == '&' && next == '>' {
				continue
			}
			if c == '\n' && piped && strings.TrimSpace(command[start:i]) == "" {
				continue // the pipeline goes on in the next line
			}
			if !end(i) {
				return command
			}
			from := i
			piped = c == '|' && next != '|'
			if c == '|' && (next == '|' || next == '&') { // |& is a pipe too
				i++
			}
			out.WriteString(command[from : i+1])
			start = i + 1
		}
	}
	if quote != 0 || !end(len(command)) {
		return command
	}
	return out.String()
}

func isLetterOrDigit(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}
