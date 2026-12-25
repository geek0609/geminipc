package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

var computer = map[string]string{"windows": "Windows PC", "darwin": "Mac", "linux": "Linux PC"}[runtime.GOOS]

type textEdit struct {
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

type arguments struct {
	Check          string     `json:"check"`
	Command        string     `json:"command"`
	Cwd            string     `json:"cwd"`
	Job            float64    `json:"job"`
	Path           string     `json:"path"`
	Offset         float64    `json:"offset"`
	Limit          float64    `json:"limit"`
	Content        string     `json:"content"`
	OldText        string     `json:"old_text"`
	NewText        string     `json:"new_text"`
	Edits          []textEdit `json:"edits"`
	Moves          []fileMove `json:"moves"`
	Overwrite      bool       `json:"overwrite"`
	Project        string     `json:"project"`
	Pattern        string     `json:"pattern"`
	Ext            string     `json:"ext"`
	ModifiedWithin string     `json:"modified_within"`
	MaxResults     float64    `json:"max_results"`
	IncludeIgnored bool       `json:"include_ignored"`
	Query          string     `json:"query"`
	Glob           string     `json:"glob"`
	Regex          bool       `json:"regex"`
	IgnoreCase     *bool      `json:"ignore_case"`
	Context        float64    `json:"context"`
	EnvVar         string     `json:"env_var"`
	Reason         string     `json:"reason"`
	TTLMinutes     float64    `json:"ttl_minutes"`
	WaitSeconds    *float64   `json:"wait_seconds"` // nil from clients with an old tool list

	Computer string `json:"computer"` // main, or the name of another computer
}

type tool struct {
	name, about string
	readOnly    bool // changes and runs nothing, so read-only mode allows it
	asks        bool // Gemini should still ask the user first
	required    []string
	expected    []string // listed as required, but calls without it work, because clients cache definitions
	properties  object
	run         func(a arguments) (string, error)
}

func (t tool) describe() object {
	t.required = append(t.required, t.expected...)
	// Clients cache schemas. Always advertise an explicit target, with no
	// enum that could go stale. Legacy single-computer calls still work.
	if t.name != "list_computers" {
		t.properties["computer"] = text("Use main or a name from list_computers. Keep the same target for follow-up calls.")
		t.required = append(t.required, "computer")
	}
	return object{
		"name": t.name, "description": t.about,
		"inputSchema": object{"type": "object", "properties": t.properties, "required": append([]string{}, t.required...)},
		"annotations": object{"readOnlyHint": t.readOnly && !t.asks, "destructiveHint": !t.readOnly},
	}
}

// wait is how long to wait for output: what Gemini asked for, but never longer than the limit.
func (a arguments) wait(limit time.Duration) time.Duration {
	if a.WaitSeconds == nil || *a.WaitSeconds >= limit.Seconds() {
		return limit
	}
	return time.Duration(max(*a.WaitSeconds, 0) * float64(time.Second))
}

func text(about string) object    { return object{"type": "string", "description": about} }
func number(about string) object  { return object{"type": "number", "description": about} }
func boolean(about string) object { return object{"type": "boolean", "description": about} }

func (s *server) formatEphemeral(out string) string {
	res, _ := s.formatEphemeralMeta(out)
	return res
}

func (s *server) formatEphemeralMeta(out string) (res, spillPath string) {
	if s.scrubber != nil {
		out = s.scrubber.redact(out)
	}
	return shortenWithSpillover(out, s.spillover)
}

// reportJob waits for a job and returns its output.
func (s *server) reportJob(ctx context.Context, j *job, wait time.Duration, meta *callMeta) (string, error) {
	out, err := j.report(ctx, wait)
	if err != nil {
		if s.cockpit != nil {
			s.cockpit.updateTitle()
		}
		logf("#%d The request ended first. The output is kept", j.id)
		if meta != nil {
			meta.status = fmt.Sprintf("result of job %d not delivered", j.id)
		}
		return "", err
	}
	return s.jobResult(j, out, meta), nil
}

func (s *server) jobResult(j *job, out jobOutput, meta *callMeta) string {
	if s.cockpit != nil {
		s.cockpit.updateTitle()
	}
	j.delivered() // putBack changes it again when that fails
	text := out.text
	if out.missing > 0 {
		text = fmt.Sprintf("[%d bytes at the start are missing, because geminipc keeps only the newest output. To get all of it, send the output to a file.]\n%s", out.missing, text)
	}
	formatted, spill := s.formatEphemeralMeta(text)
	if out.missing > 0 && spill != "" {
		formatted = strings.Replace(formatted, spillHintSuffixStart+spill, "\n[output without the missing start saved to "+spill, 1)
	}
	if meta != nil {
		meta.status = out.state
		meta.spillPath = spill
		if meta.lost != nil {
			*meta.lost = append(*meta.lost, func() { j.putBack(out) })
		}
	}
	return formatted + "\n[" + out.state + "]"
}

func (s *server) isToolReadOnly(name string) bool {
	for _, t := range s.tools() {
		if t.name == name {
			return t.readOnly
		}
	}
	return false
}

func (s *server) hasTool(name string) bool {
	return slices.ContainsFunc(s.tools(), func(t tool) bool { return t.name == name })
}

func (s *server) tools() []tool {
	return s.toolsWithMeta(nil)
}

func (s *server) toolsWithMeta(meta *callMeta) []tool {
	folder, _ := os.Getwd()
	path := text("Full path on the selected computer, ~/..., or relative to " + inOneLine(folder) + " on main")
	// with other computers each call picks one, so the descriptions name no system or shell
	computer, shellName, shellNote := computer, shellName, shellNote
	others := s.snapshotOthers()
	if len(others) > 0 {
		computer, shellName, shellNote = "chosen computer", "shell", ""
	}
	pol := s.currentPolicy()
	command := "Shell command for the selected computer"
	if len(others) > 0 { // else shellNote says it
		command += ". On Windows it runs in PowerShell 5.1, where && and || are errors: join commands with ; or if ($?) {}"
	}
	waitSeconds := number(fmt.Sprintf("Seconds to wait for the command to end (default and maximum %d). Use about 5 for servers and other programs that keep running", int(maxWait.Seconds())))
	return []tool{
		{
			name: "list_computers", about: "List configured computer names and shells. Use before choosing a target if unsure.", readOnly: true,
			properties: object{},
			run:        func(arguments) (string, error) { return s.listComputers(), nil },
		}, {
			name: "run_command", about: "Run a " + shellName + " command on the " + computer + "." + shellNote + " If a call ends without a result, use list_jobs before you run the command again.",
			required: []string{"command"}, expected: []string{"check"}, properties: object{
				"check":   text("Write this first, in one or two sentences: what the user asked for, what this command changes, and what could go wrong. If the user did not ask for the change, ask them instead of calling. Risky commands are sent back once so you can check them again, or wait for the user. To delete files, use trash_file, and to move or rename them, move_file. Those need neither and can be undone."),
				"command": text(command), "cwd": text("Working folder"), "wait_seconds": waitSeconds,
			},
			run: func(a arguments) (string, error) {
				if id, forget, err := alreadyRan(heldCode.ReplaceAllString(a.Command, ""), a.Cwd); err != nil {
					if id > 0 {
						logf("#%d SENT AGAIN, not run again", id)
					}
					if meta != nil {
						meta.status = "not run"
						if meta.lost != nil && forget != nil {
							*meta.lost = append(*meta.lost, forget)
						}
					}
					return "", err
				}
				command, wait, err := s.checkCommand(a, meta)
				if err != nil {
					return "", err
				}
				j, err := startJobWithEnv(command, a.Cwd, s.secrets.snapshotEnv())
				if err != nil {
					return "", err
				}
				if s.cockpit != nil {
					s.cockpit.updateTitle()
				}
				return s.reportJob(meta.context(), j, a.wait(wait), meta)
			},
		}, {
			name: "check_command", about: "Get more output from a command that was still running, or the result of one whose call ended without it.", readOnly: true,
			required: []string{"job"}, properties: object{"job": number("Job number"), "wait_seconds": waitSeconds},
			run: func(a arguments) (string, error) {
				j := findJob(int(a.Job))
				if j == nil {
					return "", errors.New(noJob())
				}
				return s.reportJob(meta.context(), j, a.wait(maxWait), meta)
			},
		}, {
			name: "stop_command", about: "Stop a running command and its child processes.",
			required: []string{"job"}, properties: object{"job": number("Job number")},
			run: func(a arguments) (string, error) {
				j, out, err := stopJobParts(int(a.Job))
				if err != nil {
					return "", err
				}
				return s.jobResult(j, out, meta), nil
			},
		}, {
			name: "list_jobs", about: "List open commands (running or finished with uncollected output).", readOnly: true,
			properties: object{},
			run:        func(arguments) (string, error) { return listJobs(), nil },
		}, {
			name: "list_files", about: "List a folder. Folders end with /, files show their size in bytes.", readOnly: true,
			properties: object{"path": path},
			run: func(a arguments) (string, error) {
				out, err := listFilesRaw(a.Path, pol)
				if err != nil {
					return "", err
				}
				formatted, spill := s.formatEphemeralMeta(out)
				if meta != nil {
					meta.spillPath = spill
				}
				return formatted, nil
			},
		}, {
			name: "search_files", about: "Find files by name, extension, or recent modification time (newest first). Skips build/dependency folders by default.", readOnly: true,
			properties: object{
				"path":            path,
				"pattern":         text("Substring or glob matched case-insensitively against filename and relative path"),
				"ext":             text("File extension filter, e.g. pdf or .go"),
				"modified_within": text("Only files modified within this window, e.g. 30m, 24h, 7d"),
				"max_results":     number("Maximum matches to return (default 100, max 500)"),
				"include_ignored": boolean("Include .git, node_modules, .venv, target, etc."),
			},
			run: func(a arguments) (string, error) {
				out, err := searchFiles(a.Path, a, pol)
				if err != nil {
					return "", err
				}
				formatted, spill := s.formatEphemeralMeta(out)
				if meta != nil {
					meta.spillPath = spill
				}
				return formatted, nil
			},
		}, {
			name: "grep_files", about: "Search text inside a file or folder. A file over 5 MB is only searched when path is that file.", readOnly: true,
			required: []string{"query"},
			properties: object{
				"query":           text("Literal text or regex to search for"),
				"path":            path,
				"glob":            text("Filename filter, e.g. *.go"),
				"regex":           boolean("Treat query as a Go RE2 regular expression"),
				"ignore_case":     boolean("Case-insensitive search (default true)"),
				"context":         number("Context lines before and after each match (0-5)"),
				"max_results":     number("Maximum matches to return (default 100, max 500)"),
				"include_ignored": boolean("Include .git, node_modules, .venv, target, etc."),
			},
			run: func(a arguments) (string, error) {
				out, err := grepFiles(a.Path, a, pol)
				if err != nil {
					return "", err
				}
				formatted, spill := s.formatEphemeralMeta(out)
				if meta != nil {
					meta.spillPath = spill
				}
				return formatted, nil
			},
		}, {
			name: "read_file", about: "Read a text file (or extract text from .docx, .xlsx, .pptx). Page through a long file with offset. Use a negative offset to tail the end.", readOnly: true,
			required: []string{"path"}, properties: object{"path": path, "offset": number("First line from 1, or negative to read from the end"), "limit": number("Number of lines")},
			run: func(a arguments) (string, error) {
				if err := pol.checkPath(a.Path); err != nil {
					return "", err
				}
				return readFile(a.Path, int(a.Offset), int(a.Limit), pol)
			},
		}, {
			name: "download_link", about: "Get a link, valid for 15 minutes, to download any file (or folder as ZIP) from the " + computer + ", such as a PDF. Anyone with the link can open it. A ZIP can have up to 5,000 files and 500 MB before compression, so for more, pick a smaller folder.", readOnly: true, asks: true,
			required: []string{"path"}, properties: object{"path": path},
			run: func(a arguments) (string, error) {
				if err := pol.checkPath(a.Path); err != nil {
					return "", err
				}
				info, err := os.Stat(a.Path)
				if err != nil {
					return "", err
				}
				if info.IsDir() {
					logf("LINK to download (zip)  %s", a.Path)
					return s.newLinkWithKind(a.Path, "GET", "zip"), nil
				}
				if !ordinaryFile(info) {
					return "", errNotOrdinary
				}
				logf("LINK to download  %s", a.Path)
				return s.newLink(a.Path, "GET"), nil
			},
		}, {
			name: "upload_link", about: `Get a link, valid for 15 minutes, to upload a file to the ` + computer + ` with: curl -T FILE "LINK". Cloudflare refuses uploads over 100 MB.`,
			required: []string{"path"}, properties: object{"path": text("Full path of the new file")},
			run: func(a arguments) (string, error) {
				if err := pol.checkPath(a.Path); err != nil {
					return "", err
				}
				logf("LINK to upload  %s", a.Path)
				return s.newLink(a.Path, "PUT"), nil
			},
		}, {
			name: "write_file", about: "Create or replace a text file.",
			required: []string{"path", "content"}, properties: object{"path": path, "content": text("Full new content")},
			run: func(a arguments) (string, error) {
				target, err := pol.writeTarget(a.Path)
				if err != nil {
					return "", err
				}
				note := ""
				if strings.Contains(a.Content, redactPlaceholder) {
					old := currentText(target, pol)
					if a.Content, err = s.scrubber.putBack(old, a.Content); err != nil {
						return "", err
					}
					note = placeholderNote(old, a.Content)
				}
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return "", err
				}
				undoID, err := s.undo.write("write", target, strings.NewReader(a.Content), true, nil)
				if err != nil {
					return "", err
				}
				logf("WRITE %s  (#u%d)", target, undoID)
				if meta != nil {
					meta.undoID = undoID
				}
				return savedIn(a.Path, target) + note, nil
			},
		}, {
			name: "edit_file", about: "Replace one exact piece of text in a file, or apply multiple edits atomically via edits.",
			required: []string{"path"},
			properties: object{
				"path":     path,
				"old_text": text("Must appear exactly once"),
				"new_text": text("Replacement"),
				"edits": object{
					"type":        "array",
					"description": "List of {old_text, new_text} replacements applied atomically in order",
					"items": object{
						"type": "object",
						"properties": object{
							"old_text": text("Must appear exactly once"),
							"new_text": text("Replacement"),
						},
						"required": []string{"old_text", "new_text"},
					},
				},
			},
			run: func(a arguments) (string, error) {
				path := a.Path
				var err error
				if a.Path, err = pol.writeTarget(path); err != nil {
					return "", err
				}
				note, err := editFileWithUndo(a, s.undo, s.scrubber, meta)
				if err != nil {
					return "", err
				}
				return savedIn(path, a.Path) + note, nil
			},
		}, {
			name: "trash_file", about: "Move a file or folder to ~/.geminipc-trash instead of permanently deleting it.",
			required: []string{"path"}, properties: object{"path": path},
			run: func(a arguments) (string, error) {
				msg, undoID, err := trashFile(a.Path, pol, s.undo)
				if meta != nil {
					meta.undoID = undoID // also with an error, when only part could be deleted
				}
				return msg, err
			},
		}, {
			name: "move_file", about: "Move or rename files and folders, one or thousands in one call. Use this instead of mv or Move-Item, because the user can undo it. Creates missing folders. Goes on when a move fails, and says which ones did.",
			required: []string{"moves"}, properties: object{
				"path": text("Folder that relative paths in moves start in, which keeps a long list short"),
				"moves": object{
					"type":        "array",
					"description": "List of moves, made in this order",
					"items": object{
						"type": "object",
						"properties": object{
							"from": text("File or folder to move"),
							"to":   text("New path. If it ends in / or is an existing folder, the file goes into that folder and keeps its name"),
						},
						"required": []string{"from", "to"},
					},
				},
				"overwrite": boolean("Replace files that are already there, and keep the old ones in ~/.geminipc-trash. Default false: such files are not moved"),
			},
			run: func(a arguments) (string, error) { return s.moveFiles(a, pol, meta) },
		}, {
			name: "recent_activity", about: "Show the last 25 actions performed in this geminipc session and any open jobs.", readOnly: true,
			properties: object{"limit": number("Maximum entries to show (default 25, max 25)")},
			run: func(a arguments) (string, error) {
				return s.ledger.format(int(a.Limit)), nil
			},
		}, {
			name: "request_secret", about: "Get a single-use 5-minute secure form link so the user can submit a secret straight into geminipc's RAM without pasting it into chat.",
			required: []string{"env_var", "reason"},
			properties: object{
				"env_var":     text("Environment variable name to set (uppercase letters, digits, _, e.g. API_KEY)"),
				"reason":      text("Short explanation shown to the user on the secure form"),
				"ttl_minutes": number("Minutes to keep the secret in memory (1-60, default 15)"),
			},
			run: func(a arguments) (string, error) {
				return s.requestSecretLink(a.EnvVar, a.Reason, int(a.TTLMinutes))
			},
		}, {
			name: "open_project", about: "Get a saved project's folder and its AGENTS.md rules. Without a project, list the projects.", readOnly: true,
			properties: object{"project": text("Project name")},
			run:        func(a arguments) (string, error) { return s.openProject(a.Project) },
		},
	}
}

func savedIn(path, target string) string {
	if path == target {
		return "Saved"
	}
	return "Saved in " + target + ", which this link leads to"
}

var crlfEnds = strings.NewReplacer("\r\n", "\r\n", "\n", "\r\n") // leaves \r\n that is already there

// applyEdits tells replacing about each change right before it is made, if that isn't nil.
func applyEdits(content string, edits []textEdit, multi bool, replacing func(before, oldText, newText, after string) error) (string, error) {
	for i, e := range edits {
		oldText, newText := e.OldText, e.NewText
		n := strings.Count(content, oldText)
		// git for Windows checks files out with \r\n, but old_text usually comes with \n
		if strings.Contains(content, "\r\n") && (n == 0 || !strings.Contains(oldText, "\n")) {
			oldText, newText = crlfEnds.Replace(oldText), crlfEnds.Replace(newText)
			n = strings.Count(content, oldText)
		}
		if n != 1 {
			miss := &editMiss{old: e.OldText, times: n}
			if multi {
				miss.number = i + 1
			}
			return "", miss
		}
		before, after, _ := strings.Cut(content, oldText)
		if replacing != nil {
			if err := replacing(before, oldText, newText, after); err != nil {
				return "", err
			}
		}
		content = before + newText + after
	}
	return content, nil
}

// currentText gives the text of a file, or "" if there is none that can be read.
func currentText(path string, pol *pathPolicy) string {
	file, _, err := openChecked(path, pol.matcher().check)
	if err != nil {
		return ""
	}
	defer file.Close()
	r, _, err := textReader(file)
	if err != nil {
		return ""
	}
	text, _ := io.ReadAll(io.LimitReader(r, maxRead))
	return string(text)
}

func editFile(a arguments) (string, error) {
	note, err := editFileWithUndo(a, nil, nil, nil)
	if err != nil {
		return "", err
	}
	return "Saved" + note, nil
}

func editFileWithUndo(a arguments, undo *undoTape, scrubber *secretScrubber, meta *callMeta) (note string, err error) {
	multi := len(a.Edits) > 0
	edits := a.Edits
	if !multi {
		edits = []textEdit{{OldText: a.OldText, NewText: a.NewText}}
	}
	for i, e := range edits {
		if e.OldText == "" {
			return "", fmt.Errorf("edit #%d: old_text must not be empty", i+1)
		}
	}
	file, _, err := openChecked(a.Path, undo.currentPolicy().matcher().check)
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		return "", err
	}
	updated, err := changeText(data, func(text string) (changed string, err error) {
		defer func() { err = withHint(err, text, scrubber.snapshot()) }()
		if !slices.ContainsFunc(edits, func(e textEdit) bool {
			return strings.Contains(e.OldText, redactPlaceholder) || strings.Contains(e.NewText, redactPlaceholder)
		}) {
			return applyEdits(text, edits, multi, nil)
		}
		changed, err = scrubber.editAndPutBack(text, edits, multi)
		if err == nil {
			note = placeholderNote(text, changed)
		}
		return changed, err
	})
	if err != nil {
		return "", err
	}
	undoID, err := undo.write("edit", a.Path, strings.NewReader(updated), true, data)
	if err != nil {
		return "", err
	}
	logf("EDIT %s  (#u%d)", a.Path, undoID)
	if meta != nil {
		meta.undoID = undoID
	}
	return note, nil
}

func callSummary(name string, a arguments) string {
	switch {
	case len(a.Moves) > 0:
		return movesSummary(a.Moves)
	case a.Command != "":
		return a.Command
	case a.Path != "":
		if a.Pattern != "" {
			return a.Path + " " + a.Pattern
		}
		if a.Query != "" {
			return a.Path + " " + a.Query
		}
		return a.Path
	case a.Query != "":
		return a.Query
	case a.EnvVar != "":
		return "$" + a.EnvVar
	case a.Project != "":
		return a.Project
	case a.Job != 0 || name == "check_command" || name == "stop_command":
		return fmt.Sprintf("#%d", int(a.Job))
	default:
		return ""
	}
}

func (s *server) call(name string, input json.RawMessage) (string, error) {
	return s.callWithMeta(name, input, nil)
}

func (s *server) callWithMeta(name string, input json.RawMessage, meta *callMeta) (string, error) {
	var a arguments
	given := map[string]json.RawMessage{}
	if input != nil {
		if err := errors.Join(json.Unmarshal(input, &a), json.Unmarshal(input, &given)); err != nil {
			return "", err
		}
	}
	// Discovery is always local, even if the client supplies a target.
	if name == "list_computers" {
		a.Computer = "main"
	}
	if meta != nil {
		if a.Computer != "" {
			meta.computer = a.Computer
		}
		meta.summary = callSummary(name, a)
	}
	// "" and null too: job numbers start at 1 on every computer, so a guess could reach the wrong job
	others := s.snapshotOthers()
	if a.Computer == "" && len(others) > 0 {
		return "", fmt.Errorf("computer is missing. Use one of: %s", strings.Join(s.names(), ", "))
	}
	// before filepath.Abs, which would turn C:\Users into /home/x/C:\Users
	if a.Computer != "" && a.Computer != "main" {
		if _, ok := others[a.Computer]; !ok {
			return "", fmt.Errorf("there is no computer named %s. Use one of: %s", a.Computer, strings.Join(s.names(), ", "))
		}
		ctx := context.Background()
		if meta != nil && meta.ctx != nil {
			ctx = meta.ctx
		}
		return s.forward(ctx, name, a, given)
	}
	for _, t := range s.toolsWithMeta(meta) {
		if t.name != name {
			continue
		}
		for _, field := range t.required {
			if given[field] == nil {
				return "", errors.New(field + " is missing")
			}
		}
		if name == "edit_file" {
			if given["edits"] != nil {
				if given["old_text"] != nil || given["new_text"] != nil {
					return "", errors.New("use either edits or old_text/new_text, not both")
				}
				if len(a.Edits) == 0 {
					return "", errors.New("edits must contain at least one edit")
				}
			} else if given["old_text"] == nil || given["new_text"] == nil {
				if given["old_text"] == nil {
					return "", errors.New("old_text is missing")
				}
				return "", errors.New("new_text is missing")
			}
		}
		if name == "trash_file" && a.Path == "" { // or it would be the folder that geminipc started in
			return "", errors.New("path is missing")
		}
		// Go does not expand ~, so ~/a.txt would make a folder named ~
		a.Path = expandHome(a.Path)
		if a.Cwd != "" {
			a.Cwd = expandHome(a.Cwd)
		}
		path, err := filepath.Abs(a.Path)
		if err != nil {
			return "", err
		}
		a.Path = path
		return t.run(a)
	}
	return "", errors.New("unknown tool")
}

func listFilesRaw(path string, policy ...*pathPolicy) (string, error) {
	var pol *pathPolicy
	if len(policy) > 0 {
		pol = policy[0]
	}
	m := pol.matcher()
	if err := m.check(path); err != nil {
		return "", err
	}
	logf("LIST  %s", path)
	place, err := canonicalPath(path)
	if err != nil {
		return "", err
	}
	in, err := m.list(path, place)
	if err != nil {
		return "", err
	}
	lines := make([]string, len(in.entries))
	together(len(lines), func(i int) {
		e := in.entries[i]
		if _, blocked := m.entry(in, e); blocked {
			return
		}
		info, err := e.Info()
		if err != nil {
			return
		}
		// a link, or a junction on Windows, is listed as what it points to
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if target, err := os.Stat(filepath.Join(path, e.Name())); err == nil {
				info = target
			}
		}
		if info.IsDir() {
			lines[i] = e.Name() + "/\n"
		} else {
			lines[i] = fmt.Sprintf("%s\t%d\n", e.Name(), info.Size())
		}
	})
	return cmp.Or(strings.Join(lines, ""), "(empty)"), nil
}

func listFiles(path string, policy ...*pathPolicy) (string, error) {
	out, err := listFilesRaw(path, policy...)
	if err != nil {
		return "", err
	}
	return shorten(out), nil
}

// shortcut: bigger files are refused, not paged; read lines as a stream if Gemini needs to page through them
const maxRead = 20 << 20

func readFile(path string, offset, limit int, pol *pathPolicy) (string, error) {
	logf("READ  %s", path)
	file, info, err := openChecked(path, pol.matcher().check)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var text string
	if ext, ok := isOfficeDoc(path); ok {
		text, err = extractOfficeText(file, info.Size(), ext)
		if err != nil {
			return "", err
		}
	} else {
		// one byte past the limit shows a file is too big; the size from Stat is 0 for /proc files
		data, err := io.ReadAll(io.LimitReader(file, maxRead+1))
		if err != nil {
			return "", err
		}
		r, binaryFile, err := textReader(bytes.NewReader(data))
		if err != nil {
			return "", err
		}
		if binaryFile {
			return "This is a binary file. Use download_link to get it.", nil
		}
		if len(data) > maxRead {
			return "", fmt.Errorf("this file is over %d MB, so use run_command to search it or read part of it", maxRead>>20)
		}
		if data, err = io.ReadAll(r); err != nil {
			return "", err
		}
		text = string(data)
	}
	if offset == 0 && limit <= 0 && len(text) <= shortenLimit {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" { // after the last line, not one of its own
		lines = lines[:len(lines)-1]
	}
	start := max(offset-1, 0)
	if offset < 0 {
		start = max(len(lines)+offset, 0)
	}
	if offset > 0 || limit > 0 {
		return readPage(lines, start, limit), nil
	}
	text = strings.Join(lines[start:], "\n")
	cut := shorten(text)
	// paging is by line, so say where the cut part starts, unless it starts inside the first line
	if n := strings.Count(utf8Prefix(text, shortenHalf), "\n"); cut != text && n > 0 {
		cut += fmt.Sprintf("\n[to read the cut part, use offset %d]", start+1+n)
	}
	return cut, nil
}

// readPage gives whole lines from start on, as many as fit, and says which ones they are.
func readPage(lines []string, start, limit int) string {
	switch {
	case len(lines) == 0:
		return "[this file is empty]"
	case start >= len(lines):
		return fmt.Sprintf("[offset %d is past the end. The last line is %d]", start+1, len(lines))
	}
	rest := lines[start:]
	if limit > 0 {
		rest = rest[:min(limit, len(rest))]
	}
	n, size := 1, len(rest[0])
	for n < len(rest) && size+1+len(rest[n]) <= shortenLimit {
		size += 1 + len(rest[n])
		n++
	}
	page, end := strings.Join(rest[:n], "\n"), start+n
	where := fmt.Sprintf("lines %d-%d of %d", start+1, end, len(lines))
	if n == 1 {
		where = fmt.Sprintf("line %d of %d", end, len(lines))
	}
	if end < len(lines) {
		where += fmt.Sprintf(". Use offset %d to go on", end+1)
	}
	// only a single line can be that long
	if whole := strings.TrimSuffix(page, "\r"); size > shortenLimit && len(whole) > shortenLimit {
		page = utf8Prefix(whole, shortenLimit)
		where += fmt.Sprintf(". Only the first %d of its %d bytes fit here, so use run_command for the rest of it", len(page), len(whole))
	}
	return page + "\n[" + where + "]"
}
