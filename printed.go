package main

import (
	"regexp"
	"strings"
)

// Searching for "rm -rf" or writing it in a commit message deletes nothing. withoutText takes such text out
// before the patterns in check.go look at a command. It is not a shell parser: it only knows quotes, pipes and
// a few programs, and returns the command unchanged when it finds anything that bash and PowerShell read
// differently or that could run the text. So a mistake here asks once too often instead of not at all.

const (
	optionalExe = `(?:\.exe)?(?:\s|$)`
	textFile    = `[\w./\\-]+\.(?:md|txt|log)`
	sedText     = `(?:[^/"'\\]|\\[^"'])*`
)

var (
	// programs that only search, print or save what they are given
	textCommand = risk(`^(?:(?:if|then|else|do)\s+)*(?:sudo\s+)?(?:` +
		`(?:xargs\s+(?:-(?:[0rt]+|[nPL]\s*\d+)\s+)*)?[ef]?grep` + optionalExe +
		`|(?:rg|findstr|select-string|sls|echo|write-output|write-host|get-help|get-command)` + optionalExe +
		`|(?:add|set)-content\s+(?:-path\s+)?["']?` + textFile + `["']?\s` +
		`|sed(?:\s+-[nEri]+)*\s+["'](?:s/` + sedText + `/` + sedText + `/[gIip\d]*|/` + sedText + `/[pd])["'](?:\s+[^\s-]\S*)*$` +
		`|printf\s+["'][^-"']` + // printf -v saves it in a variable
		`|git(?:\.exe)?\s+(?:-C\s+(?:"[^"]*"|'[^']*'|[^\s"']+)\s+)?(?:commit|tag|log|grep|stash\s+(?:push|save))(?:\s|$)` +
		`|gh(?:\.exe)?\s+(?:pr|issue)\s+(?:create|comment|edit)\s)`)

	// what may come after a | without running or saving the text
	outputReader = risk(`^(?:(?:tee(?:\s+-a)?|add-content|set-content)\s+` + textFile + `$|(?:cat|head|tail|wc|select-object|select|measure-object|measure|out-string|out-host|out-null)` + optionalExe +
		`|sort(?:-object)?(?:\s+-(?:[bdfghnru]+|k\s*[\d,.]+|unique|descending))*$|uniq(?:\s+-[cdiu]+)*$)`)

	// options that run a program or keep the text for later
	textOption = regexp.MustCompile(`(?s)^(?i:sudo\s+)?(?:(?i:rg)\b.*--(?:pre|hostname-bin)\b|(?i:git)\b.*\s(?:grep\s(?:.*\s)?(?:-\w*O|--op)|log\s.*--ou))` +
		`|(?i:\s[-–—―](?:[oi]v|outv\w*|informationv\w*)(?:[\s:]|$))`)

	// commands that can run text from an earlier one, or give another program one of the names above
	textRunner = risk(`^(?:(?:if|then|else|do|sudo|env|nohup|time|exec|command)\s+)*(?:(?:\.|source|eval|xargs|iex|invoke-expression|(?:\S*/)?(?:ba|z|da|k)?sh|hash|sal|nal)(?:\s|$)|\S*alias)|\bpath\s*\+?=`)

	withoutQuotes = strings.NewReplacer(`"`, "", "'", "", `\`, "")
)

func withoutText(command string) string {
	command = withoutSavedText(command)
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

var hereDocument = regexp.MustCompile(`(?:^|[\n;&]\s*)cat\s*(?:>>?\s*([\w./~-]+)\s*<<\s*(["']?\w+["']?)|<<\s*(["']?\w+["']?)\s*>>?\s*([\w./~-]+))[ \t]*\n`)

// withoutSavedText takes out what cat > file <<'EOF' writes, unless the rest of the command uses the file.
func withoutSavedText(command string) string {
	m := hereDocument.FindStringSubmatchIndex(command)
	if m == nil {
		return command
	}
	group := func(i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return command[m[2*i]:m[2*i+1]]
	}
	file, end := group(1)+group(4), group(2)+group(3)
	name := strings.Trim(end, `"'`)
	text, rest, ok := strings.Cut("\n"+command[m[1]:]+"\n", "\n"+name+"\n")
	if !ok || strings.ContainsAny(rest, "*?") || strings.Contains(rest, file[strings.LastIndex(file, "/")+1:]) || name == end && strings.ContainsAny(text, "$`") {
		return command
	}
	return command[:m[0]] + "\n" + withoutSavedText(rest)
}
