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

// throughLink reports whether a path goes through a link. A short name on Windows, such as RUNNER~1, is none.
func throughLink(path, canonical string) bool {
	path = filepath.Clean(path)
	return normalizeCaseForFS(path) != canonical && normalizeCaseForFS(longName(path)) != canonical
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
	p := &places{project: project, linked: err != nil || throughLink(direct, project), inSystem: systemFolders()}
	p.keep = append(slices.Clone(p.inSystem), homes[0])
	p.protected = p.hitsKept(project) || within(project, p.inSystem)
	for _, name := range mainFolders {
		p.keep = append(p.keep, normalizeCaseForFS(filepath.Join(homes[0], name)))
		if _, err := os.Readlink(filepath.Join(home, name)); err == nil { // looking up all of them takes too long
			p.keep = append(p.keep, canonicalPaths(filepath.Join(home, name))...)
		}
	}
	for _, t := range canonicalPaths(os.TempDir(), "/tmp", "/var/tmp") {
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
	link  bool // the path goes through a link
}

func (p *places) level(t target) level {
	if p == nil || t.path == "" {
		return needsKey
	}
	where := p.where(t)
	if slices.ContainsFunc(t.names, func(name string) bool { return !specificName.MatchString(name) }) {
		t.names = nil // everything in the folder, so the folder itself
	}
	what := otherFolder
	switch {
	case t.file:
		what = namedFile
	case p.hitsKept(t.path) && (t.path != p.project || t.names == nil || p.protected), t.path == p.project && t.names == nil && where != inTemp:
		what = protectedFolder
	case p.canRebuild(t):
		what = rebuildable
	}
	return deleteLevels[what][where]
}

func (p *places) where(t target) int {
	switch {
	case slices.ContainsFunc(p.temp, func(temp string) bool { return within(t.path, []string{temp}) && (t.path != temp || t.names != nil) }):
		return inTemp
	case !within(t.path, []string{p.project}) || within(t.path, p.inSystem) && !within(p.project, p.inSystem):
		return outside
	case p.protected:
		return inProtected
	}
	return inProject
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

// deletes finds the targets of a command.
type deletes struct {
	places    *places
	reset     bool // the command changes a variable such as HOME
	linked    bool // the folder was reached through a link, so .. depends on the shell
	makesLink bool
	level     level
}

var (
	loopsDir     = risk(`(?s)(?:\b(?:for|while|until|foreach|foreach-object|do)\b|%\s*\{).*\b(?:cd|chdir|pushd|popd|set-location|sl|push-location|pop-location)\b`)
	changesNames = risk(`\b(?:home|userprofile|te?mp|tmpdir|pwd|cd)\}?\s*[+?]?=|\b(?:read|unset|set|export|set-item|si|set-variable|sv|for|foreach)\s+(?:-\S+\s+)*[("'$]*(?:env:)?(?:home|userprofile|te?mp|tmpdir|pwd)\b`)
	// both blocks are written without braces first. A condition can't run anything without the characters that are left out
	whereBlock = risk(`(\|\s*(?:where-object|where|\?)\s*)\{\s*\$_[^{}();|&\n]*\}`)
	eachBlock  = risk(`(\|\s*)(?:%|foreach-object|foreach)\s*\{\s*([^{}();|&\n]*?)\s*\}`)
	makesLink  = risk(`^(?:ln|mklink|subst|mount)\s|\bmklink\b|\b(?:junction|symboliclink)\b`)
	changesDir = regexp.MustCompile(`^(?:cd|chdir|pushd|popd|set-location|sl|push-location|pop-location)$`)

	// words in front of a command that don't change what it deletes
	prefix = map[shellKind]*regexp.Regexp{
		bashShell:  regexp.MustCompile(`^(?:(?:sudo(?:\s+-(?:[nEH]|u\s+\w+))*|doas|nohup|time|command|exec|env|if|elif|while|until|then|do|else|!|timeout\s+\d\w*|\w+=[^\s"']*)\s+)+`),
		powerShell: risk(`^(?:\$[\w:]+\s*=\s*|(?:sudo|if|do|else)\s+)+`),
		cmdShell:   risk(`^(?:@|else\s+|if\s+(?:not\s+)?exist\s+(?:"[^"]*"|[^\s"]+)\s+)+`),
	}

	// what passes on some of the files that it gets, what stands for one of them, and what deletes them
	passesOn  = risk(`^(?:[ef]?grep(?:\s+-[viEFwz]+)*\s+(?:"[^"]*"|'[^']*'|[^\s"'-]\S*)|(?:where-object|where|\?|sort-object|sort)(?:\s[^{]*)?)$`)
	pipedItem = risk(`\s["']?(?:\{\}|\$(?:_|psitem)(?:\.(?:fullname|pspath))?)["']?(?:\s|$)`)
	xargsRm   = regexp.MustCompile(`^xargs(?:\s+(?:-[0rt]+|-[nP]\s*\d+|-I\s*(?:\{\}|'\{\}'|"\{\}")|--null|--no-run-if-empty))*\s+(?:sudo\s+)?(?:/(?:usr/)?bin/)?rm(?:\s|$)`)
)

// judgeDeletes returns how much the deletes in a command matter, and the command without the ones it understood
// and without harmless changes to permissions. What the patterns still find in that was not understood.
func judgeDeletes(command string, where *places) (level, string) {
	d := &deletes{places: where, reset: changesNames.MatchString(command)}
	shell, folder := bashShell, ""
	if runtime.GOOS == "windows" {
		shell = powerShell
		command = eachBlock.ReplaceAllString(whereBlock.ReplaceAllString(command, "$1"), "$1$2")
	} else {
		command = expandBraces(command)
	}
	if where != nil && !loopsDir.MatchString(command) { // a cd in a loop can go anywhere
		folder, d.linked = where.project, where.linked
	}
	rest := d.run(command, shell, []string{folder})
	return d.level, rest
}

// run goes through a command and leaves out what it understood. folders are those it may run in, because a cd can fail or be skipped.
func (d *deletes) run(command string, shell shellKind, folders []string) string {
	parts, ok := splitCommand(command, shell)
	if !ok {
		return command
	}
	seen := slices.Clone(folders)
	var out strings.Builder
	var piped []target // what the pipeline passes on; nil when that can't be told
	for i, p := range parts {
		text := prefix[shell].ReplaceAllString(strings.TrimSpace(p.text), "")
		pipe := p.before == "|" || p.before == "|&"
		getsPiped := pipe && piped != nil && (shell == powerShell || xargsRm.MatchString(text))
		if getsPiped {
			text = pipedItem.ReplaceAllString(xargsRm.ReplaceAllString(text, "rm ")+" ", " ")
		}
		words, clear := d.words(text, shell, folders)
		name, understood, isCd := "", false, false
		if clear && len(words) > 0 && !words[0].unknown {
			name = words[0].program()
		}
		var hit []target
		switch {
		case name == "":
		case changesDir.MatchString(name):
			isCd = true
			if folders = d.changeFolder(words, shell, folders); p.after == "(" || strings.Contains(p.text, "sudo") {
				folders = []string{""} // sudo cd changes nothing here
			}
			if info, err := os.Stat(folders[0]); i == 0 && shell != cmdShell && slices.Contains([]string{"", ";", "\n", "&&", "||"}, p.after) && err == nil && info.IsDir() {
				seen = nil // nothing before it could make it fail
			}
			seen = append(seen, folders...)
		case d.makesLink || p.after == "(" || p.after == "{":
		case name == "chmod", name == "chown", name == "icacls", name == "takeown":
			understood = d.harmlessPermissions(words, shell, folders)
		case slices.Contains(deleteNames, name):
			if hit, understood = d.deleteTargets(words, shell, folders); getsPiped {
				hit = append(hit, piped...)
			}
			understood = understood && len(hit) > 0
		case name == "find" && shell == bashShell:
			hit, understood = d.findTargets(words[1:], folders, true)
		default:
			for _, s := range innerShells {
				if m := s.pattern.FindStringSubmatch(text); m != nil && s.outer == shell {
					left := withoutText(d.run(strings.Trim(m[1], `"'`), s.inner, folders))
					understood = !risks[deleteRisk].pattern.MatchString(left) && !risks[permissionRisk].pattern.MatchString(left)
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
		d.makesLink = d.makesLink || makesLink.MatchString(text)

		if !pipe && clear {
			piped = d.listedTargets(words, shell, folders)
		} else if !pipe || !passesOn.MatchString(text) {
			piped = nil
		}
		if p.after != "&&" || isCd && (p.before == "||" || shell == cmdShell) {
			folders = seen // after && the next command only runs if this one worked, but in cmd a cd to another drive does nothing
		}
	}
	return out.String()
}

func (d *deletes) changeFolder(words []word, shell shellKind, folders []string) (out []string) {
	args, _, _, ok := shell.arguments(words)
	if !ok || len(args) != 1 { // it goes to the home folder or back
		return []string{""}
	}
	for _, t := range d.targets(args[0], shell, folders, true) {
		if t.names != nil {
			t.path = ""
		}
		d.linked = d.linked || t.link
		out = append(out, t.path)
	}
	return out
}

// targets returns what a path means in each of the folders. A wildcard gives the folder with the names in it.
func (d *deletes) targets(w word, shell shellKind, folders []string, recursive bool) (out []target) {
	const separator = string(filepath.Separator)
	paths := []string{w.text}
	if shell == powerShell {
		paths = strings.Split(w.text, ",")
	}
	for _, path := range paths {
		path = filepath.FromSlash(path)
		unknown := w.unknown || path == "" || d.linked && strings.Contains(path, "..")
		if path == "~" || strings.HasPrefix(path, "~"+separator) {
			unknown = unknown || d.reset
			path = expandHome(path)
		}
		direct := filepath.IsAbs(path)
		unknown = unknown || path[0] == '~' ||
			strings.Contains(leadingDots.ReplaceAllString(path, ""), "..") || // after a link, this leads somewhere else
			runtime.GOOS == "windows" && (path[0] == '\\' || !direct && strings.Contains(path, ":") || strings.LastIndex(path, ":") > 1)
		if unknown {
			out = append(out, target{})
			continue
		}
		path = filepath.Clean(path) + path[len(strings.TrimRight(path, separator)):] // keeps a separator at the end
		folderPart, names := path, []string(nil)
		if i := strings.IndexAny(path, "*?["); i >= 0 {
			folderPart = path[:strings.LastIndex(path[:i], separator)+1]
			names = []string{filepath.Base(path)}
		}
		for _, folder := range folders {
			full := folderPart
			if !direct {
				full = filepath.Join(folder, folderPart)
			}
			canonical, err := canonicalPath(full)
			t := target{path: canonical, names: names, link: throughLink(full, canonical)}
			if err != nil || !direct && folder == "" {
				t = target{}
			} else if names == nil {
				info, err := os.Stat(full)
				t.file = err == nil && !info.IsDir() || err != nil && !recursive && !strings.HasSuffix(path, separator)
			}
			out = append(out, t)
		}
	}
	return out
}

var (
	deleteNames   = []string{"rm", "rmdir", "rd", "del", "erase", "ri", "remove-item", "unlink", "clear-content"}
	recurseOption = risk(`^-(?:[dfiprvwx]*r[dfiprvwx]*|-recursive|r(?:e(?:c(?:u(?:r(?:se?)?)?)?)?)?(?::\$?\w+)?)$`)
	otherOption   = risk(`^-(?:[dfiprvwx]+|-(?:force|verbose|dir|one-file-system|preserve-root)|fo(?:rce?)?|path|literalpath|file|directory|hidden|(?:force|verbose|confirm|whatif)(?::\$?\w+)?)$`)
	valueOption   = risk(`^-(?:filter|include|exclude|erroraction|ea)$`)
	slashOption   = risk(`^(?:/[a-z])+$`)
	leadingDots   = regexp.MustCompile(`^(?:\.\.?(?:[/\\]|$))+`)
	dash          = regexp.MustCompile(`^[-–—―]`)
)

// arguments returns the paths after a command, and the names that -Filter or -Include want. ok is false when it doesn't know an option.
func (shell shellKind) arguments(words []word) (paths []word, names []string, recursive, ok bool) {
	names = []string{"*"}
	onlyPaths := false
	for i := 1; i < len(words); i++ {
		switch option := strings.ToLower(words[i].text); {
		case onlyPaths:
			paths = append(paths, words[i])
		case option == "--" && shell == bashShell:
			onlyPaths = true
		case shell != bashShell && slashOption.MatchString(option):
			recursive = recursive || strings.Contains(option, "/s")
		case recurseOption.MatchString(option):
			recursive = true
		case valueOption.MatchString(option) && i+1 < len(words):
			if i++; (option == "-filter" || option == "-include") && !words[i].unknown {
				names = strings.Split(words[i].text, ",")
			}
		case otherOption.MatchString(option):
		case dash.MatchString(option):
			return nil, nil, false, false
		default:
			paths = append(paths, words[i])
		}
	}
	return paths, names, recursive, true
}

// deleteTargets returns what a simple command deletes, and whether it understood its options.
func (d *deletes) deleteTargets(words []word, shell shellKind, folders []string) (out []target, ok bool) {
	paths, _, recursive, ok := shell.arguments(words)
	isDir := words[0].program() == "rmdir" || words[0].program() == "rd"
	for _, w := range paths {
		for _, t := range d.targets(w, shell, folders, recursive) {
			switch {
			case t.path == "" || t.names != nil:
			case isDir && !recursive:
				t.file = true // it only deletes empty folders
			case shell == cmdShell && recursive && !isDir && t.file:
				t = target{path: filepath.Dir(t.path), names: []string{filepath.Base(t.path)}} // del /s goes into every folder
			}
			out = append(out, t)
		}
	}
	return out, ok
}

// findTargets returns where find looks and for which names. ok is false when it isn't sure, also about whether find deletes them itself.
func (d *deletes) findTargets(args []word, folders []string, shouldDelete bool) (out []target, ok bool) {
	var where []word
	var names []string
	named, all, deletes := false, false, false // named is since the last -o
	for i := 0; i < len(args); i++ {
		switch text := args[i].text; {
		case args[i].unknown, deletes && !dash.MatchString(text) && !slices.Contains([]string{"{}", ";", "+", ")"}, text),
			text == "-L", text == "-H", text == "-follow", strings.HasPrefix(text, "-printf"), strings.HasPrefix(text, "-fprint"):
			return nil, false
		case text == "-o" || text == "-or":
			all, named = all || !named, false
		case text == "!" || text == "-not" || text == ",":
			all = true
		case (text == "-name" || text == "-iname") && i+1 < len(args) && !args[i+1].unknown:
			i++
			names, named = append(names, args[i].text), true
		case strings.HasPrefix(text, "-exec"), strings.HasPrefix(text, "-ok"), text == "-delete":
			if i+1 < len(args) && args[i+1].program() == "rm" {
				i++
			} else if text != "-delete" {
				return nil, false
			}
			all, deletes = all || !named, true
		case len(where) == i && !dash.MatchString(text) && text != "(":
			where = append(where, args[i])
		}
	}
	if all || !named {
		names = []string{"*"}
	}
	return d.inFolders(where, names, bashShell, folders), deletes == shouldDelete
}

// inFolders returns what has the names in the folders, or in the current one without any.
func (d *deletes) inFolders(where []word, names []string, shell shellKind, folders []string) (out []target) {
	if len(where) == 0 {
		where = []word{{text: "."}}
	}
	for _, w := range where {
		for _, t := range d.targets(w, shell, folders, true) {
			if t.file && shell == powerShell { // with -Recurse it looks for the name in every folder
				t = target{path: filepath.Dir(t.path), names: []string{filepath.Base(t.path)}}
			}
			if t.names != nil && names[0] != "*" {
				t.path = "" // a wildcard can lead through a link
			} else if t.names == nil && !t.file {
				t.names = names
			}
			out = append(out, t)
		}
	}
	return out
}

// listedTargets returns what a command that lists files passes to a pipeline, or nil when that can't be told.
func (d *deletes) listedTargets(words []word, shell shellKind, folders []string) []target {
	if len(words) == 0 || words[0].unknown {
		return nil
	}
	switch name := words[0].program(); {
	case name == "find" && shell == bashShell:
		if out, ok := d.findTargets(words[1:], folders, false); ok {
			return out
		}
	case slices.Contains([]string{"get-childitem", "gci", "dir", "ls"}, name) && shell == powerShell:
		if where, names, _, ok := shell.arguments(words); ok && len(where) < 2 {
			return d.inFolders(where, names, shell, folders)
		}
	}
	return nil
}

// harmlessPermissions reports whether a command only changes permissions inside the project or the temporary folder.
func (d *deletes) harmlessPermissions(words []word, shell shellKind, folders []string) bool {
	args := slices.DeleteFunc(slices.Clone(words[1:]), func(w word) bool {
		return strings.HasPrefix(w.text, "-") || shell != bashShell && slashOption.MatchString(w.text)
	})
	switch name := words[0].program(); {
	case d.places == nil || len(args) == 0:
		return false
	case name == "chmod", name == "chown":
		args = args[1:] // the mode or the owner
	case name == "icacls":
		args = args[:1]
	}
	return len(args) > 0 && !slices.ContainsFunc(args, func(w word) bool {
		return slices.ContainsFunc(d.targets(w, shell, folders, true), func(t target) bool {
			where := d.places.where(t)
			return t.path == "" || where != inProject && where != inTemp
		})
	})
}
