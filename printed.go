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
		`(?:xargs\s+(?:-(?:[0rt]+|[nPL]\s*\d+)\s+)*)?[ef]?grep` + optionalExe +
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

	hereString = regexp.MustCompile("@[\"']\\s*\n")
	bracedName = regexp.MustCompile(`(?i)^\$\{(?:env:)?\w+\}`)

	nowhere = regexp.MustCompile(`^>>?\s*(?:/dev/null|\$null|&[12])(?:[\s;&|]|$)`)

	withoutQuotes = strings.NewReplacer(`"`, "", "'", "", `\`, "")
)

func withoutText(command string) string {
	parts, ok := splitCommand(command, anyShell)
	if !ok {
		return command
	}
	var out strings.Builder
	for _, p := range parts {
		trimmed := strings.TrimSpace(p.text)
		plain := withoutQuotes.Replace(trimmed)
		isText, piped := textCommand.MatchString(trimmed), strings.HasPrefix(p.before, "|") && p.before != "||"
		switch {
		case isText || piped:
			if !isText && !outputReader.MatchString(trimmed) || textOption.MatchString(plain) {
				return command
			}
		case textRunner.MatchString(plain):
			return command
		}
		if isText {
			p.text = " text "
		}
		out.WriteString(p.text + p.after)
	}
	return out.String()
}

type shellKind int

const (
	anyShell shellKind = iota // gives up on what the shells read differently, and on groups and redirections
	bashShell
	powerShell
	cmdShell
)

// part is a simple command with the separators around it, such as | or ;
type part struct{ before, text, after string }

// splitCommand splits a command at the separators outside quotes. It reports false when it isn't sure where they are.
func splitCommand(command string, shell shellKind) (parts []part, ok bool) {
	if unclearQuotes.MatchString(command) || shell != anyShell && hereString.MatchString(command) || shell == cmdShell && strings.Contains(command, "'") {
		return nil, false
	}
	start, before, quote := 0, "", byte(0)
	end := func(stop, next int) {
		parts = append(parts, part{before, command[start:stop], command[stop:next]})
		start, before = next, strings.TrimSpace(command[stop:next])
	}
	for i := 0; i < len(command); i++ {
		c, next, last := command[i], byte(0), byte(' ')
		if i+1 < len(command) {
			next = command[i+1]
		}
		if i > 0 {
			last = command[i-1]
		}
		if quote == '\'' {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '`' {
			return nil, false // runs something in bash and escapes the next character in PowerShell, also between double quotes
		}
		if c == '$' && shell != cmdShell {
			switch {
			case shell == anyShell && next != 0 && strings.IndexByte("({_", next) >= 0, // $_ is the last argument in bash
				quote == '"' && next == '(':
				return nil, false
			case next == '{':
				name := bracedName.FindString(command[i:])
				if name == "" {
					return nil, false
				}
				i += len(name) - 1
				continue
			}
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
		case '(', ')', '{', '}':
			switch {
			case shell == anyShell:
				return nil, false
			case c == '{' && next == '}': // in find -exec
				i++
			default:
				end(i, i+1)
			}
		case '#':
			if shell == anyShell || last == '<' {
				return nil, false
			}
			if shell != cmdShell && strings.IndexByte(" \t\r\n;&|(){}", last) >= 0 { // a comment
				stop := strings.IndexByte(command[i:]+"\n", '\n') + i
				end(i, i)
				start, i = stop, stop-1
			}
		case '<':
			if next == '<' {
				return nil, false
			}
		case '\\':
			if shell == bashShell && next == ';' {
				i++
			} else if shell <= bashShell && next != '\\' && next != '.' && next != '*' && next != '_' && !isLetterOrDigit(next) {
				return nil, false // not just part of a path
			}
		case '>':
			if shell == anyShell && !nowhere.MatchString(command[i:]) {
				return nil, false
			}
		case ';', '\n', '&', '|':
			if last == '>' && c != ';' && c != '\n' || c == '&' && next == '>' { // part of a redirection
				continue
			}
			if c == '\n' && before != "" && before[0] == '|' && strings.TrimSpace(command[start:i]) == "" {
				continue // the pipeline goes on in the next line
			}
			stop := i
			if next == c && c != ';' && c != '\n' || c == '|' && next == '&' { // |& is a pipe too
				i++
			}
			end(stop, i+1)
		}
	}
	if quote != 0 {
		return nil, false
	}
	end(len(command), len(command))
	return parts, true
}

func isLetterOrDigit(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}
