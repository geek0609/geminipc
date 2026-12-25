package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
)

// This is not a shell parser. It splits the commands that Gemini usually writes and gives up on the rest.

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
	if unclearQuotes.MatchString(command) || shell != anyShell && hereString.MatchString(command) || shell == cmdShell && strings.ContainsAny(command, "';") {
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
			if next == '<' || shell == anyShell { // a file with the text could be run
				return nil, false
			}
		case '\\':
			if shell == bashShell && next != 0 && next != '\n' {
				i++
			} else if shell <= bashShell && next != '\\' && next != '.' && next != '*' && next != '_' && !isLetterOrDigit(next) {
				return nil, false // not just part of a path
			}
		case '>':
			if shell == anyShell && !harmless.MatchString(command[i:]) {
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

var (
	// PowerShell also takes curly quotes. A quote after \ or a lone carriage return depends on the shell.
	unclearQuotes = regexp.MustCompile("[\u2018-\u201f]|\\\\[\"']|\r(?:[^\n]|$)|--%")
	hereString    = regexp.MustCompile("@[\"']\\s*\n")
	bracedName    = regexp.MustCompile(`(?i)^\$\{(?:env:)?\w+\}`)
	harmless      = regexp.MustCompile(`^>>?\s*(?:/dev/null|\$null|&[12]|` + textFile + `)(?:[\s;&|]|$)`)
)

var braces = regexp.MustCompile(`([^\s{}();|&]*)\{([^\s{}();|&]*,[^\s{}();|&]*)\}([^\s{}();|&]*)`)

// expandBraces writes dist/{a,b} as dist/a dist/b, like bash. Quotes and variables would change what it means.
func expandBraces(command string) string {
	if strings.ContainsAny(command, "\"'\\$`") {
		return command
	}
	return braces.ReplaceAllStringFunc(command, func(text string) string {
		m := braces.FindStringSubmatch(text)
		return m[1] + strings.ReplaceAll(m[2], ",", m[3]+" "+m[1]) + m[3]
	})
}

type word struct {
	text    string
	unknown bool
}

func (w word) program() string {
	return strings.TrimSuffix(strings.ToLower(w.text[strings.LastIndexAny(w.text, `/\`)+1:]), ".exe")
}

var (
	quiet  = regexp.MustCompile(`(?:(?:^|\s)[12*])?&?>>?\s*(?:(?:/dev/null|nul)\b|\$null\b|&[12]\b)`)
	commas = regexp.MustCompile(`\s*,\s*`)
	tokens = map[shellKind]*regexp.Regexp{
		bashShell:  regexp.MustCompile(`\s+|"[^"]*"|'[^']*'|\\.|[^\s"'\\]+`),
		powerShell: regexp.MustCompile(`\s+|"[^"]*"|'[^']*'|[^\s"']+`),
		cmdShell:   regexp.MustCompile(`[\s,=]+|"[^"]*"|[^\s",=]+`),
	}
	variables = map[shellKind]*regexp.Regexp{
		bashShell:  regexp.MustCompile(`\$(?:\{\w+\}|\w+)`),
		powerShell: risk(`\$(?:\{(?:env:)?\w+\}|(?:env:)?\w+)[.:\[]?`),
		cmdShell:   regexp.MustCompile(`%\w+%`),
	}
)

// words splits a simple command and fills in the variables. It reports false when it isn't sure.
func (d *deletes) words(text string, shell shellKind, folders []string) (words []word, ok bool) {
	text = quiet.ReplaceAllString(text, " ")
	if shell == powerShell { // a list stays one word
		text = commas.ReplaceAllString(text, ",")
	}
	length, fresh := 0, true
	for _, token := range tokens[shell].FindAllString(text, -1) {
		length += len(token)
		if strings.TrimSpace(token) == "" || shell == cmdShell && strings.Trim(token, " \t\r\n,=") == "" {
			fresh = true
			continue
		}
		if fresh {
			words, fresh = append(words, word{}), false
		}
		w := &words[len(words)-1]
		piece, quote := token, token[0]
		switch {
		case quote == '"' || quote == '\'':
			piece = token[1 : len(token)-1]
			w.unknown = w.unknown || shell == bashShell && quote == '"' && strings.Contains(piece, `\`)
		case quote == '\\' && shell == bashShell:
			piece = token[1:]
		case strings.ContainsAny(piece, "<>&"):
			return nil, false
		case piece[0] == '@' && shell == powerShell:
			w.unknown = true
		}
		if quote != '\'' {
			piece = variables[shell].ReplaceAllStringFunc(piece, func(name string) string {
				value, known := d.variable(name, shell, folders)
				if !known || shell == bashShell && quote != '"' && strings.ContainsAny(value, " \t\n*?[") {
					return name
				}
				return value
			})
		}
		w.unknown = w.unknown || strings.Contains(piece, "$") || shell == cmdShell && strings.ContainsAny(piece, "%^")
		w.text += piece
	}
	return words, length == len(text) // it is shorter when a quote is open
}

// variable returns the value of the few variables that are the same in the command as here.
func (d *deletes) variable(name string, shell shellKind, folders []string) (string, bool) {
	name = strings.Trim(name, "${}%")
	if shell != bashShell {
		name = strings.ToUpper(name)
	}
	name, env := strings.CutPrefix(name, "ENV:")
	if name == "HOME" && shell == powerShell && !env {
		name, env = "USERPROFILE", true
	}
	if name == "PWD" && !env {
		return folders[0], !d.reset && len(folders) == 1 && folders[0] != ""
	}
	return os.Getenv(name), !d.reset && (env || shell != powerShell) && slices.Contains([]string{"HOME", "USERPROFILE", "TEMP", "TMP", "TMPDIR"}, name)
}

// innerShells are commands that another shell is told to run, such as rm x in bash -c "rm x".
// The patterns leave out variables and quotes that the outer shell would change first.
var innerShells = []struct {
	outer, inner shellKind
	pattern      *regexp.Regexp
}{
	{bashShell, bashShell, regexp.MustCompile(`^(?:\S*/)?(?:ba|z|da|k)?sh\s+(?:-\w+\s+)*-\w*c\s+("[^"$\\]*"|'[^']*')$`)},
	{powerShell, bashShell, risk(`^(?:wsl(?:\.exe)?\s+(?:(?:-e|--)\s+)?(?:bash\s+-l?c\s+)?|bash\s+-l?c\s+)("[^"'$~\\]*"|'[^"'~]*'|[^"'$~\\]+)$`)},
	{powerShell, cmdShell, risk(`^cmd(?:\.exe)?\s+(?:/\w\s+)*/[ck]\s+("[^"'$]*"|'[^"'$]*'|[^"'$][^'$]*)$`)},
	{powerShell, powerShell, risk(`^(?:powershell|pwsh)(?:\.exe)?\s+(?:-(?:noprofile|nop|noninteractive|nologo|(?:executionpolicy|ep)\s+\w+)\s+)*-c(?:ommand)?\s+("[^"$]*"|'[^"']*'|[^"'$]*)$`)},
}
