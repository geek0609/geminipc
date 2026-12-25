package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// How much a delete matters depends on what it hits. This table and the lists below it decide that.
// What the code below doesn't understand counts as a target that can't be told, so it asks.
var deleteLevels = [...][4]level{
	namedFile:       {inProject: atOnce, inProtected: atOnce, outside: lookTwice, inTemp: atOnce},
	rebuildable:     {inProject: atOnce, inProtected: atOnce, outside: needsKey, inTemp: atOnce},
	otherFolder:     {inProject: lookTwice, inProtected: needsKey, outside: needsKey, inTemp: atOnce},
	protectedFolder: {inProject: needsKey, inProtected: needsKey, outside: needsKey, inTemp: needsKey},
}

const (
	namedFile = iota
	rebuildable
	otherFolder     // and wildcards
	protectedFolder // the home folder, a main folder in it, a system folder, the top of a drive, the project itself, and what can't be told
)

const (
	inProject   = iota
	inProtected // in a project that is the home folder, the top of a drive or a system folder
	outside
	inTemp
)

var rebuildableNames = []string{
	"node_modules", "bower_components", "dist", "build", "out", "target", "obj", "coverage", "htmlcov", "venv", ".venv", ".cache",
	".next", ".nuxt", ".output", ".svelte-kit", ".angular", ".turbo", ".parcel-cache", ".vite", ".nyc_output", ".gradle",
	"__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".nox", "*.egg-info", "*.pyc", "*.pyo",
}

// folders in the home folder that are as important as the home folder itself
var mainFolders = []string{
	"Documents", "Desktop", "Downloads", "Pictures", "Music", "Videos", "Movies", "Public", "Library", "OneDrive",
	"OneDrive/Documents", "OneDrive/Desktop", "OneDrive/Pictures", "AppData", "AppData/Local", "AppData/Roaming", ".ssh", ".config", ".local",
}

// systemFolders are looked up once. Everything in them counts as protected, and those that a system doesn't have do no harm.
var systemFolders = sync.OnceValue(func() []string {
	return canonicalPaths(
		os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData"),
		"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/opt", "/proc", "/sbin", "/sys", "/usr", "/var", "/System", "/Library", "/Applications")
})

// places are the folders that a target is compared with. They are all canonical paths.
type places struct {
	project              string
	temp, keep, inSystem []string
	linked               bool // the project was reached through a link, so .. depends on the shell
	protected            bool // the project is the home folder, the top of a drive or a system folder
}

func canonicalPaths(paths ...string) (out []string) {
	for _, p := range paths {
		if filepath.IsAbs(p) {
			if c, err := canonicalPath(p); err == nil {
				out = append(out, c)
			}
		}
	}
	return out
}

// placesFor returns nil when it can't tell where the project or the home folder is.
func placesFor(cwd string) *places {
	home, err := os.UserHomeDir()
	homes := canonicalPaths(home)
	if cwd == "" {
		cwd = "."
	}
	project, err2 := canonicalPath(cwd)
	if err != nil || err2 != nil || len(homes) == 0 {
		return nil
	}
	direct, err := filepath.Abs(cwd)
	p := &places{project: project, linked: err != nil || normalizeCaseForFS(direct) != project, inSystem: systemFolders()}
	p.keep = append(slices.Clone(p.inSystem), homes[0])
	p.protected = p.hitsKept(project) || within(project, p.inSystem)
	for _, name := range mainFolders {
		folder := filepath.Join(home, name)
		p.keep = append(p.keep, normalizeCaseForFS(filepath.Join(homes[0], name)))
		if _, err := os.Readlink(folder); err == nil {
			p.keep = append(p.keep, canonicalPaths(folder)...)
		}
	}
	temp := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		temp = append(temp, "/tmp", "/var/tmp")
	}
	for _, t := range canonicalPaths(temp...) {
		if !p.hitsKept(t) {
			p.temp = append(p.temp, t)
		}
	}
	return p
}

// hitsKept reports whether deleting a folder deletes one that has to be kept.
func (p *places) hitsKept(path string) bool {
	parent := filepath.Dir(path)
	return parent == path || slices.Contains([]string{"/mnt", "/media", "/Volumes", "/volumes"}, parent) ||
		slices.ContainsFunc(p.keep, func(k string) bool { return within(k, []string{path}) })
}

// target is what a delete hits. With names, it is what has these names in the folder.
type target struct {
	path  string // "" when it can't be told
	names []string
	file  bool
}

func (p *places) level(t target) level {
	if p == nil || t.path == "" {
		return needsKey
	}
	insideTemp := slices.ContainsFunc(p.temp, func(temp string) bool { return within(t.path, []string{temp}) && (t.path != temp || t.names != nil) })
	if slices.ContainsFunc(t.names, func(name string) bool { return !specificName.MatchString(name) }) {
		t.names = nil // everything in the folder, so the folder itself
	}
	where := outside
	switch {
	case insideTemp:
		where = inTemp
	case within(t.path, []string{p.project}) && (within(p.project, p.inSystem) || !within(t.path, p.inSystem)):
		where = inProject
		if p.protected {
			where = inProtected
		}
	}
	what := otherFolder
	switch {
	case t.file:
		what = namedFile
	case p.hitsKept(t.path) && (t.path != p.project || t.names == nil || p.protected), t.path == p.project && t.names == nil && !insideTemp:
		what = protectedFolder
	case p.canRebuild(t):
		what = rebuildable
	}
	return deleteLevels[what][where]
}

// specificName leaves out wildcards for everything, such as * and *.* and [!a]*
var specificName = regexp.MustCompile(`^[^\[]*[\p{L}\p{N}_][^\[]*$`)

func (p *places) canRebuild(t target) bool {
	known := func(name string) bool {
		return slices.ContainsFunc(rebuildableNames, func(pattern string) bool {
			ok, _ := filepath.Match(pattern, normalizeCaseForFS(name))
			return ok
		})
	}
	if t.names != nil && !slices.ContainsFunc(t.names, func(name string) bool { return !known(name) }) {
		return true
	}
	rest, inside := strings.CutPrefix(t.path, p.project)
	return inside && slices.ContainsFunc(strings.Split(filepath.ToSlash(rest), "/"), known)
}

// The rest of this file finds the targets of a command.

type deletes struct {
	places *places
	loops  bool // a cd in a loop can go anywhere
	reset  bool // the command changes a variable such as HOME
	level  level
}

var (
	loopWords    = risk(`\b(?:for|while|until|foreach|foreach-object|do)\b|%\s*\{`)
	changesNames = risk(`\b(?:home|userprofile|te?mp|tmpdir|pwd|cd)\}?\s*[+?]?=|\b(?:read|unset|set|export|set-item|si|set-variable|sv|for|foreach)\s+(?:-\S+\s+)*[("'$]*(?:env:)?(?:home|userprofile|te?mp|tmpdir|pwd)\b`)
	makesLink    = risk(`^(?:sudo\s+)?(?:ln|mklink|subst|mount)\s|\bmklink\b|\b(?:junction|symboliclink)\b`)
	// filters that pass on some of the lines or files they get
	lineFilter = regexp.MustCompile(`^(?:[ef]?grep(?:\s+-[viEFwz]+)*\s+(?:"[^"]*"|'[^']*'|[^\s"'-]\S*)|sort(?:\s+-[a-np-z]+)*|(?:head|tail)(?:\s+-n?\s*\d+)?)$`)
	fileFilter = risk(`^(?:where-object|where|\?|sort-object|sort|select-object|select)(?:\s|$)`)
	eachBlock  = risk(`^(?:%|foreach-object|foreach)$`)
	pipedItem  = risk(`^["']?\$(?:_|psitem)(?:\.(?:fullname|pspath))?["']?$`)
)

// judgeDeletes returns how much the deletes in a command matter, and the command without the ones it understood
// and without harmless changes to permissions. What the patterns still find in that was not understood.
func judgeDeletes(command string, where *places) (level, string) {
	d := &deletes{places: where, loops: loopWords.MatchString(command), reset: changesNames.MatchString(command)}
	shell, folder := bashShell, ""
	if runtime.GOOS == "windows" {
		shell = powerShell
	}
	if d.places != nil {
		folder = d.places.project
	}
	rest := d.run(command, shell, []string{folder})
	return d.level, rest
}

// run goes through a command. folders are those it may run in, because a cd can fail or be skipped.
func (d *deletes) run(command string, shell shellKind, folders []string) string {
	parts, ok := splitCommand(command, shell)
	if !ok {
		return command
	}
	seen := slices.Clone(folders)
	var out strings.Builder
	var blocks []string // what is in front of each open ( and {
	var piped []target  // what the pipeline passes on; nil when that can't be told
	linked := false
	for i, p := range parts {
		text := strings.TrimSpace(p.text)
		if shell == powerShell {
			text = powerAssignment.ReplaceAllString(text, "")
		}
		if last := len(blocks) - 1; last >= 0 && (p.before == "}" || p.before == ")") {
			if p.before == "}" && eachBlock.MatchString(blocks[last]) {
				piped = nil // what it passes on is made in the block
			}
			blocks = blocks[:last]
		}
		inEach := len(blocks) == 1 && eachBlock.MatchString(blocks[0])
		closed := i > 0 && text == "" && (p.before == "}" || p.before == ")")
		words, clear := shell.words(text, d.lookup(shell, folders))
		words = withoutPrefix(words)
		hit, understood := []target(nil), false
		isCd, name := false, ""
		if clear && len(words) > 0 {
			name = words[0].program()
			switch {
			case slices.Contains([]string{"cd", "chdir", "pushd", "popd", "set-location", "sl", "push-location", "pop-location"}, name):
				isCd = true
				if folders = d.changeFolder(words, shell, folders, seen); p.after == "(" {
					folders = []string{""}
				}
				seen = append(seen, folders...)
			case linked || p.after == "(" || p.after == "{":
			case shell.runs(name) != anyShell:
				if inner, ok := innerCommand(words, text, shell, shell.runs(name)); ok {
					left := withoutText(d.run(inner, shell.runs(name), folders))
					understood = !risks[deleteRisk].pattern.MatchString(left) && !risks[permissionRisk].pattern.MatchString(left)
				}
			case name == "chmod", name == "chown", name == "icacls", name == "takeown":
				understood = d.harmlessPermissions(words, folders)
			case name == "xargs":
				if flags := xargsRm.FindString(text); flags != "" && shell == bashShell && len(blocks) == 0 && piped != nil {
					if rest, _ := shell.words("rm "+text[len(flags):], d.lookup(shell, folders)); len(rest) > 0 {
						rest = slices.DeleteFunc(rest, func(w word) bool { return w.text == "{}" })
						hit, understood = deleteTargets(rest, shell, folders, true)
						hit = append(hit, piped...)
					}
				}
			default:
				item := func(w word) bool { return pipedItem.MatchString(w.raw) }
				if piped != nil && (inEach && p.before == "{" && slices.ContainsFunc(words, item) || len(blocks) == 0 && strings.HasPrefix(p.before, "|")) {
					hit, understood = deleteTargets(slices.DeleteFunc(slices.Clone(words), item), shell, folders, true)
					hit = append(hit, piped...)
				} else {
					hit, understood = deleteTargets(words, shell, folders, false)
				}
			}
		}
		if understood {
			for _, t := range hit {
				d.level = max(d.level, d.places.level(t))
			}
			p.text = " text "
		}
		out.WriteString(p.text + p.after)
		linked = linked || makesLink.MatchString(text)

		if len(blocks) == 0 && !closed {
			isPipe := p.before == "|" || p.before == "|&"
			switch {
			case !isPipe && clear:
				piped = listedTargets(words, shell, folders)
			case !isPipe, shell == bashShell && !lineFilter.MatchString(text),
				shell != bashShell && !fileFilter.MatchString(text) && !(p.after == "{" && eachBlock.MatchString(text)):
				piped = nil
			}
		}
		switch p.after {
		case "(", "{":
			blocks = append(blocks, text)
		case "&&":
			if isCd && p.before != "||" {
				break // the next command only runs if it worked
			}
			if isCd {
				folders = seen
			}
		default:
			folders = seen
		}
	}
	return out.String()
}

func (d *deletes) changeFolder(words []word, shell shellKind, folders, seen []string) []string {
	args := slices.DeleteFunc(slices.Clone(words[1:]), func(w word) bool {
		return slices.Contains([]string{"--", "/d", "-path", "-literalpath"}, strings.ToLower(w.text))
	})
	switch {
	case strings.HasPrefix(words[0].program(), "pop"), len(args) == 1 && args[0].text == "-":
		return seen
	case len(args) == 0 && shell != bashShell:
		return folders
	case len(args) == 0:
		args = []word{{text: "~"}}
	case len(args) > 1:
		return []string{""}
	}
	var out []string
	for _, t := range args[0].targets(shell, folders, true) {
		if t.names != nil || d.loops && !filepath.IsAbs(expandHome(args[0].text)) || d.places != nil && d.places.linked && strings.Contains(args[0].text, "..") {
			t.path = ""
		}
		out = append(out, t.path)
	}
	return out
}

// lookup returns the values of the few variables that are the same in the command as here.
func (d *deletes) lookup(shell shellKind, folders []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		name = strings.ToUpper(name)
		variable, env := strings.CutPrefix(name, "ENV:")
		switch {
		case d.reset, shell == bashShell && runtime.GOOS == "windows", shell == powerShell && !env && name != "HOME" && name != "PWD":
			return "", false
		case !env && (name == "PWD" || name == "CD"):
			return folders[0], len(folders) == 1 && folders[0] != ""
		case shell == powerShell && name == "HOME":
			home, err := os.UserHomeDir()
			return home, err == nil
		}
		return os.Getenv(variable), slices.Contains([]string{"HOME", "USERPROFILE", "TEMP", "TMP", "TMPDIR"}, variable)
	}
}

type word struct {
	text, raw string
	start     int
	quoted    bool // all of it
	listed    bool // after a comma in PowerShell
	unknown   bool
}

func (w word) program() string {
	name := strings.ToLower(w.text[strings.LastIndexAny(w.text, `/\`)+1:])
	return strings.TrimSuffix(name, ".exe")
}

var (
	bashName  = regexp.MustCompile(`^\$(?:\{(\w+)\}|([A-Za-z_]\w*))`)
	powerName = regexp.MustCompile(`(?i)^\$(?:\{((?:env:)?\w+)\}|((?:env:)?[a-z_]\w*))`)
	cmdName   = regexp.MustCompile(`^%()(\w+)%`)
)

// words splits a simple command and fills in the variables. It reports false when it isn't sure.
func (shell shellKind) words(text string, lookup func(string) (string, bool)) (words []word, ok bool) {
	var w word
	var value strings.Builder
	in, quote, comma := false, byte(0), false
	end := func(i int) {
		if in {
			w.text, w.raw = value.String(), text[w.start:i]
			w.quoted = len(w.raw) > 1 && (w.raw[0] == '"' || w.raw[0] == '\'') && strings.Count(w.raw, w.raw[:1]) == 2 && w.raw[len(w.raw)-1] == w.raw[0]
			if strings.HasPrefix(w.text, "~") {
				_, known := lookup("HOME")
				w.unknown = w.unknown || !known
			}
			words = append(words, w)
		}
		in, w = false, word{}
		value.Reset()
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote == 0 && (c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ',' && shell == powerShell) {
			end(i)
			comma = comma || c == ','
			continue
		}
		if quote == 0 && (c == '>' || c == '<' || c == '&') {
			m := nowhere.FindString(text[i:])
			if in && len(text[w.start:i]) == 1 { // 2>
				in = false
				value.Reset()
			}
			end(i)
			if c == '&' {
				continue
			}
			if m == "" {
				return nil, false
			}
			i += len(strings.TrimRight(m, " \t\r\n;&|")) - 1
			continue
		}
		if !in {
			in, w, comma = true, word{start: i, listed: comma}, false
		}
		names := map[shellKind]*regexp.Regexp{bashShell: bashName, powerShell: powerName, cmdShell: cmdName}[shell]
		switch {
		case c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\'' && shell != cmdShell):
			quote = c
		case c == '$' && shell != cmdShell || c == '%' && shell == cmdShell:
			m := names.FindStringSubmatch(text[i:])
			if quote == '\'' || m == nil {
				w.unknown = true
				value.WriteByte(c)
				continue
			}
			found, known := lookup(m[1] + m[2])
			i += len(m[0]) - 1
			after := text[i+1:]
			w.unknown = w.unknown || !known || shell == bashShell && quote == 0 && strings.ContainsAny(found, " \t\n*?[") ||
				shell == powerShell && after != "" && strings.IndexByte(".[:", after[0]) >= 0
			value.WriteString(found)
		case c == '\\' && shell == bashShell && quote != '\'':
			if quote == '"' {
				w.unknown = true
			}
			if i++; i < len(text) {
				value.WriteByte(text[i])
			}
		case c == '^' && shell == cmdShell, c == '@' && shell == powerShell && value.Len() == 0:
			w.unknown = true
			value.WriteByte(c)
		default:
			value.WriteByte(c)
		}
	}
	end(len(text))
	return words, quote == 0
}

var powerAssignment = regexp.MustCompile(`^\$[\w:]+\s*=\s*`)

var assignment = regexp.MustCompile(`^\w+=`)

// withoutPrefix skips words in front of a command that don't change what it deletes.
func withoutPrefix(words []word) []word {
	for len(words) > 1 {
		name := strings.ToLower(words[0].raw)
		if !slices.Contains([]string{"sudo", "doas", "nohup", "time", "command", "exec", "env", "if", "then", "do", "else", "!", "."}, name) && !assignment.MatchString(name) {
			break
		}
		if words = words[1:]; words[0].raw == "-n" && name == "sudo" && len(words) > 1 {
			words = words[1:]
		}
	}
	return words
}

// runs returns the shell that a program starts, or anyShell.
func (shell shellKind) runs(name string) shellKind {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh":
		return bashShell
	case "powershell", "pwsh":
		return powerShell
	case "cmd":
		return cmdShell
	}
	return anyShell
}

var (
	shellOption = map[shellKind]*regexp.Regexp{
		bashShell: regexp.MustCompile(`^-[a-z]*$`), powerShell: risk(`^-(?:noprofile|nop|noninteractive|nologo|executionpolicy|ep|bypass|c|command)$|^bypass$`), cmdShell: risk(`^/[a-z]$`)}
	shellStart = map[shellKind]*regexp.Regexp{
		bashShell: regexp.MustCompile(`^-[a-z]*c$`), powerShell: risk(`^-c(?:ommand)?$`), cmdShell: risk(`^/[ck]$`)}
)

// innerCommand returns what a shell is told to run, such as rm x for bash -c "rm x".
func innerCommand(words []word, text string, outer, inner shellKind) (string, bool) {
	for i := 1; i+1 < len(words); i++ {
		if !shellStart[inner].MatchString(words[i].raw) {
			if !shellOption[inner].MatchString(words[i].raw) {
				return "", false
			}
			continue
		}
		rest := words[i+1:]
		command := text[rest[0].start:]
		if len(rest) == 1 && rest[0].quoted {
			quote := command[0]
			command = strings.TrimSpace(command)
			command = command[1 : len(command)-1]
			// the outer shell changes these first
			return command, quote == '\'' || !strings.Contains(command, "$") && (outer != bashShell || !strings.Contains(command, `\`))
		}
		return command, inner != bashShell && !strings.ContainsAny(command, "$'")
	}
	return "", false
}

// targets returns what a path means in each of the folders. A wildcard gives the folder with the names in it.
func (w word) targets(shell shellKind, folders []string, recursive bool) (out []target) {
	windows := runtime.GOOS == "windows"
	path := w.text
	if path == "~" || strings.HasPrefix(path, "~/") || windows && strings.HasPrefix(path, `~\`) {
		path = expandHome(path)
	}
	volume := filepath.VolumeName(path)
	split := func(r rune) bool { return r == '/' || windows && r == '\\' }
	pieces := strings.FieldsFunc(path[len(volume):], split)
	rooted := path != "" && len(path) > len(volume) && split(rune(path[len(volume)]))
	var names []string
	for i, piece := range pieces {
		if piece == ".." && i > 0 && pieces[i-1] != ".." { // after a link, this leads somewhere else
			w.unknown = true
		}
		if names == nil && strings.ContainsAny(piece, "*?[") {
			w.unknown = w.unknown || slices.Contains(pieces[i:], "..")
			names, pieces = pieces[len(pieces)-1:], pieces[:i]
			break
		}
	}
	for _, folder := range folders {
		bad := w.unknown || path == "" || strings.HasPrefix(path, "~") ||
			windows && (volume != "" && !rooted || strings.Contains(path[len(volume):], ":") || shell == bashShell && rooted) ||
			!windows && shell != bashShell && strings.Contains(path, `\`)
		full := filepath.Join(pieces...)
		switch {
		case rooted && volume == "":
			full = filepath.VolumeName(folder) + string(filepath.Separator) + full
			bad = bad || windows && folder == ""
		case rooted:
			full = volume + string(filepath.Separator) + full
		default:
			bad = bad || folder == ""
			full = filepath.Join(folder, full)
		}
		canonical, err := canonicalPath(full)
		if bad || err != nil {
			out = append(out, target{})
			continue
		}
		t := target{path: canonical, names: names}
		if names == nil {
			info, err := os.Stat(full)
			t.file = err == nil && !info.IsDir() || err != nil && !recursive && !split(rune(path[len(path)-1]))
		}
		out = append(out, t)
	}
	return out
}

var (
	deleteNames   = []string{"rm", "rmdir", "rd", "del", "erase", "ri", "remove-item", "unlink", "shred", "clear-content"}
	recurseOption = risk(`^-(?:[dfiprvwx]*r[dfiprvwx]*|-recursive|r(?:e(?:c(?:u(?:r(?:se?)?)?)?)?)?(?::\$?\w+)?)$`)
	deleteOption  = risk(`^-(?:[dfiprvwxuz]+|-(?:force|verbose|dir|one-file-system|preserve-root)|fo(?:rce?)?|verbose|path|literalpath|(?:force|verbose|confirm|whatif):\$?\w+|whatif)$`)
	valueOption   = risk(`^-(?:filter|include|exclude|erroraction|ea)$`)
	slashOption   = risk(`^(?:/[a-z])+$`)
	copyOption    = regexp.MustCompile(`^/[^/]+$`)
	xargsRm       = regexp.MustCompile(`^(?:sudo\s+)?xargs(?:\s+(?:-[0rt]+|-[nP]\s*\d+|-I\s*(?:\{\}|'\{\}'|"\{\}")|--null|--no-run-if-empty))*\s+(?:sudo\s+)?(?:/(?:usr/)?bin/)?rm(?:\s+|$)`)
)

// deleteTargets returns what a simple command deletes, and whether it understood all of it.
// more says that the targets come from somewhere else, such as a pipeline.
func deleteTargets(words []word, shell shellKind, folders []string, more bool) (out []target, ok bool) {
	if len(words) == 0 || words[0].unknown {
		return nil, false
	}
	name, args := words[0].program(), words[1:]
	switch {
	case name == "find" && shell != cmdShell:
		t, deletes, ok := findTargets(args, shell, folders)
		return t, deletes && ok
	case name == "rsync", name == "robocopy":
		return copyTargets(name, args, shell, folders)
	case !slices.Contains(deleteNames, name):
		return nil, false
	}
	recursive, onlyPaths := false, false
	var paths []word
	for i := 0; i < len(args); i++ {
		w := args[i]
		slashes := shell == cmdShell || shell == powerShell && slices.Contains([]string{"rmdir", "rd", "del", "erase"}, name)
		switch {
		case onlyPaths, w.raw == "":
			paths = append(paths, w)
		case w.text == "--" && shell == bashShell:
			onlyPaths = true
		case slashes && slashOption.MatchString(w.text):
			recursive = recursive || strings.Contains(strings.ToLower(w.text), "/s")
		case recurseOption.MatchString(w.text), recurseOption.MatchString(w.raw):
			recursive = true
		case name == "shred" && (w.text == "-n" || w.text == "-s") && i+1 < len(args), valueOption.MatchString(w.text) && i+1 < len(args) && shell == powerShell:
			for i++; i+1 < len(args) && args[i+1].listed; i++ {
			}
		case deleteOption.MatchString(w.text), deleteOption.MatchString(w.raw):
		case strings.HasPrefix(w.text, "-"), strings.HasPrefix(w.text, "–"), strings.HasPrefix(w.text, "—"), strings.HasPrefix(w.text, "―"):
			return nil, false
		default:
			paths = append(paths, w)
		}
	}
	for _, w := range paths {
		for _, t := range w.targets(shell, folders, recursive) {
			switch {
			case (name == "rmdir" || name == "rd") && !recursive && t.path != "" && t.names == nil:
				t.file = true // it only deletes empty folders
			case shell == cmdShell && recursive && name != "rmdir" && name != "rd" && t.path != "" && t.names == nil && t.file:
				t = target{path: filepath.Dir(t.path), names: []string{filepath.Base(t.path)}} // del /s goes into every folder
			}
			out = append(out, t)
		}
	}
	return out, len(out) > 0 || more
}

// copyTargets returns the folder that a copy with deleting makes equal to another one.
func copyTargets(name string, args []word, shell shellKind, folders []string) (out []target, ok bool) {
	var paths []word
	mixed := false // an option after the paths may have a value that looks like a path
	for _, w := range args {
		if strings.HasPrefix(w.text, "-") || name == "robocopy" && copyOption.MatchString(w.text) {
			mixed = mixed || len(paths) > 0 && name == "rsync"
			continue
		}
		paths = append(paths, w)
	}
	if len(paths) < 2 {
		return nil, false
	}
	switch {
	case name == "robocopy":
		paths = paths[1:2]
	case !mixed:
		paths = paths[len(paths)-1:]
	}
	for _, w := range paths {
		if strings.Contains(w.text, ":") && name == "rsync" {
			w.unknown = true // on another computer
		}
		for _, t := range w.targets(shell, folders, true) {
			t.file = false
			out = append(out, t)
		}
	}
	return out, true
}

// findTargets returns where find looks and for which names, and whether it deletes what it finds.
func findTargets(args []word, shell shellKind, folders []string) (out []target, deletes, ok bool) {
	i := 0
	for i < len(args) && !strings.HasPrefix(args[i].text, "-") && args[i].text != "!" {
		i++
	}
	where := args[:i]
	if i == 0 {
		if len(args) > 0 && !strings.HasPrefix(args[0].text, "-") || len(args) > 0 && slices.Contains([]string{"-L", "-H", "-P"}, args[0].text) {
			return nil, false, false
		}
		where = []word{{text: "."}}
	}
	names := []string{}
	for ; i < len(args); i++ {
		switch text := args[i].text; text {
		case "-o", "-or", "!", "-not", ",":
			names = nil
		case "-name", "-iname":
			if i++; i < len(args) && names != nil && !deletes {
				if args[i].unknown {
					return nil, deletes, false
				}
				names = []string{args[i].text}
			}
		case "-delete":
			deletes = true
		case "-exec", "-execdir", "-ok", "-okdir":
			if i++; i >= len(args) || args[i].program() != "rm" || args[i].unknown {
				return nil, true, false
			}
			for i++; i < len(args) && args[i].text != ";" && args[i].text != "+"; i++ {
				if args[i].text != "{}" && args[i].text != "--" && !deleteOption.MatchString(args[i].text) {
					return nil, true, false
				}
			}
			deletes = true
		}
	}
	if len(names) == 0 {
		names = []string{"*"}
	}
	return inFolders(where, names, shell, folders), deletes, true
}

func inFolders(where []word, names []string, shell shellKind, folders []string) (out []target) {
	for _, w := range where {
		for _, t := range w.targets(shell, folders, true) {
			if !t.file && (t.names == nil || names[0] != "*") {
				t.names = names
			}
			out = append(out, t)
		}
	}
	return out
}

// listedTargets returns what a command that lists files passes to a pipeline, or nil when that can't be told.
func listedTargets(words []word, shell shellKind, folders []string) []target {
	if len(words) == 0 || words[0].unknown {
		return nil
	}
	name, args := words[0].program(), words[1:]
	if shell == bashShell {
		if name != "find" {
			return nil
		}
		out, deletes, ok := findTargets(args, shell, folders)
		if !ok || deletes || slices.ContainsFunc(args, func(w word) bool { return strings.HasPrefix(w.text, "-printf") || strings.HasPrefix(w.text, "-fprint") }) {
			return nil
		}
		return out
	}
	if shell != powerShell || !slices.Contains([]string{"get-childitem", "gci", "dir", "ls"}, name) {
		return nil
	}
	var where []word
	names := []string{}
	for i := 0; i < len(args); i++ {
		w := args[i]
		option := strings.ToLower(w.raw)
		switch {
		case recurseOption.MatchString(option), slices.Contains([]string{"-force", "-file", "-directory", "-hidden", "-path", "-literalpath"}, option):
		case slices.Contains([]string{"-filter", "-include", "-exclude", "-depth", "-erroraction", "-ea"}, option) && i+1 < len(args):
			var values []string
			for i++; ; i++ {
				if args[i].unknown {
					return nil
				}
				values = append(values, args[i].text)
				if i+1 == len(args) || !args[i+1].listed {
					break
				}
			}
			if option == "-filter" || option == "-include" {
				names = values
			}
		case strings.HasPrefix(option, "-"):
			return nil
		case len(where) == 0, w.listed:
			where = append(where, w)
		case len(names) == 0 && !w.unknown:
			names = []string{w.text}
		default:
			return nil
		}
	}
	if len(where) == 0 {
		where = []word{{text: "."}}
	}
	if len(names) == 0 {
		names = []string{"*"}
	}
	return inFolders(where, names, shell, folders)
}

// harmlessPermissions reports whether a command only changes permissions inside the project or the temporary folder.
func (d *deletes) harmlessPermissions(words []word, folders []string) bool {
	if d.places == nil {
		return false
	}
	var paths []word
	skip := words[0].program() == "chmod" || words[0].program() == "chown" // the mode or the owner
	for i, w := range words[1:] {
		switch {
		case strings.HasPrefix(w.text, "-"):
			if strings.Contains(w.text, "=") {
				return false
			}
		case skip:
			skip = false
		case words[0].program() == "chmod", words[0].program() == "chown",
			words[0].program() == "icacls" && i == 0, words[0].program() == "takeown" && strings.EqualFold(words[i].text, "/f"):
			paths = append(paths, w)
		}
	}
	for _, w := range paths {
		for _, t := range w.targets(powerShellOr(bashShell), folders, true) {
			in := func(folder string) bool { return within(t.path, []string{folder}) }
			if t.path == "" || !(in(d.places.project) && !d.places.protected && !slices.ContainsFunc(d.places.inSystem, in)) && !slices.ContainsFunc(d.places.temp, in) {
				return false
			}
		}
	}
	return len(paths) > 0
}

func powerShellOr(shell shellKind) shellKind {
	if runtime.GOOS == "windows" {
		return powerShell
	}
	return shell
}
