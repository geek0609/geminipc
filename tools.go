package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var computer = map[string]string{"windows": "Windows PC", "darwin": "Mac", "linux": "Linux PC"}[runtime.GOOS]

type arguments struct {
	Command string  `json:"command"`
	Cwd     string  `json:"cwd"`
	Job     float64 `json:"job"`
	Path    string  `json:"path"`
	Offset  float64 `json:"offset"`
	Limit   float64 `json:"limit"`
	Content string  `json:"content"`
	OldText string  `json:"old_text"`
	NewText string  `json:"new_text"`
	Project string  `json:"project"`

	Computer string `json:"computer"` // main, or the name of another computer
}

type tool struct {
	name, about string
	readOnly    bool
	required    []string
	properties  object
	run         func(a arguments) (string, error)
}

func (t tool) describe() object {
	// Clients cache schemas. Always advertise an explicit target, with no
	// enum that could go stale. Legacy single-computer calls still work.
	if t.name != "list_computers" {
		t.properties["computer"] = text("Use main or a name from list_computers. Keep the same target for follow-up calls.")
		t.required = append(t.required, "computer")
	}
	return object{
		"name": t.name, "description": t.about,
		"inputSchema": object{"type": "object", "properties": t.properties, "required": append([]string{}, t.required...)},
		"annotations": object{"readOnlyHint": t.readOnly, "destructiveHint": !t.readOnly},
	}
}

func text(about string) object   { return object{"type": "string", "description": about} }
func number(about string) object { return object{"type": "number", "description": about} }

func (s *server) tools() []tool {
	folder, _ := os.Getwd()
	path := text("Full path on the selected computer, or relative to " + folder + " on main")
	// with other computers each call picks one, so the descriptions name no system or shell
	computer, shellName := computer, shellName
	if len(s.others) > 0 {
		computer, shellName = "chosen computer", "shell"
	}
	return []tool{
		{
			name: "list_computers", about: "List configured computer names and shells. Use before choosing a target if unsure.", readOnly: true,
			properties: object{},
			run:        func(arguments) (string, error) { return s.listComputers(), nil },
		}, {
			name: "run_command", about: "Run a " + shellName + " command on the " + computer + ".",
			required: []string{"command"}, properties: object{"command": text("Shell command for the selected computer"), "cwd": text("Working folder")},
			run: func(a arguments) (string, error) {
				j, err := startJob(a.Command, a.Cwd)
				if err != nil {
					return "", err
				}
				return j.report(), nil
			},
		}, {
			name: "check_command", about: "Get more output from a command that was still running.", readOnly: true,
			required: []string{"job"}, properties: object{"job": number("Job number")},
			run: func(a arguments) (string, error) {
				j := findJob(int(a.Job))
				if j == nil {
					return "", errors.New(noJob())
				}
				return j.report(), nil
			},
		}, {
			name: "list_files", about: "List a folder. Folders end with /, files show their size in bytes.", readOnly: true,
			properties: object{"path": path},
			run:        func(a arguments) (string, error) { return listFiles(a.Path, s.policy) },
		}, {
			name: "read_file", about: "Read a text file.", readOnly: true,
			required: []string{"path"}, properties: object{"path": path, "offset": number("First line, from 1"), "limit": number("Number of lines")},
			run: func(a arguments) (string, error) {
				if err := s.policy.checkPath(a.Path); err != nil {
					return "", err
				}
				return readFile(a.Path, int(a.Offset), int(a.Limit))
			},
		}, {
			name: "download_link", about: "Get a link, valid for 15 minutes, to download any file from the " + computer + ", such as a PDF.", readOnly: true,
			required: []string{"path"}, properties: object{"path": path},
			run: func(a arguments) (string, error) {
				if err := s.policy.checkPath(a.Path); err != nil {
					return "", err
				}
				info, err := os.Stat(a.Path)
				if err != nil {
					return "", err
				}
				if info.IsDir() {
					return "", errors.New("this is a folder, so compress it to a file first")
				}
				logf("LINK to download  %s", a.Path)
				return s.newLink(a.Path, "GET"), nil
			},
		}, {
			name: "upload_link", about: `Get a link, valid for 15 minutes, to upload a file to the ` + computer + ` with: curl -T FILE "LINK"`,
			required: []string{"path"}, properties: object{"path": text("Full path of the new file")},
			run: func(a arguments) (string, error) {
				if err := s.policy.checkPath(a.Path); err != nil {
					return "", err
				}
				logf("LINK to upload  %s", a.Path)
				return s.newLink(a.Path, "PUT"), nil
			},
		}, {
			name: "write_file", about: "Create or replace a text file.",
			required: []string{"path", "content"}, properties: object{"path": path, "content": text("Full new content")},
			run: func(a arguments) (string, error) {
				if err := s.policy.checkPath(a.Path); err != nil {
					return "", err
				}
				logf("WRITE %s", a.Path)
				if err := os.MkdirAll(filepath.Dir(a.Path), 0o755); err != nil {
					return "", err
				}
				return "Saved", os.WriteFile(a.Path, []byte(a.Content), 0o644)
			},
		}, {
			name: "edit_file", about: "Replace one exact piece of text in a file.",
			required: []string{"path", "old_text", "new_text"}, properties: object{"path": path, "old_text": text("Must appear exactly once"), "new_text": text("Replacement")},
			run: func(a arguments) (string, error) {
				if err := s.policy.checkPath(a.Path); err != nil {
					return "", err
				}
				logf("EDIT  %s", a.Path)
				data, err := os.ReadFile(a.Path)
				if err != nil {
					return "", err
				}
				content := string(data)
				n := strings.Count(content, a.OldText)
				// git for Windows checks files out with \r\n, but old_text usually comes with \n
				if strings.Contains(content, "\r\n") && (n == 0 || !strings.Contains(a.OldText, "\n")) {
					crlf := strings.NewReplacer("\r\n", "\r\n", "\n", "\r\n") // leaves \r\n that is already there
					a.OldText, a.NewText = crlf.Replace(a.OldText), crlf.Replace(a.NewText)
					n = strings.Count(content, a.OldText)
				}
				if n != 1 {
					return "", fmt.Errorf("old_text appears %d times, not once. Copy it exactly from the file, with enough lines to be unique", n)
				}
				return "Saved", os.WriteFile(a.Path, []byte(strings.Replace(content, a.OldText, a.NewText, 1)), 0o644)
			},
		}, {
			name: "open_project", about: "Get a saved project's folder and its AGENTS.md rules. Without a project, list the projects.", readOnly: true,
			properties: object{"project": text("Project name")},
			run:        func(a arguments) (string, error) { return s.openProject(a.Project) },
		},
	}
}

func (s *server) call(name string, input json.RawMessage) (string, error) {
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
	// "" and null too: job numbers start at 1 on every computer, so a guess could reach the wrong job
	if a.Computer == "" && len(s.others) > 0 {
		return "", fmt.Errorf("computer is missing. Use one of: %s", strings.Join(s.names(), ", "))
	}
	// before filepath.Abs, which would turn C:\Users into /home/x/C:\Users
	if a.Computer != "" && a.Computer != "main" {
		if _, ok := s.others[a.Computer]; !ok {
			return "", fmt.Errorf("there is no computer named %s. Use one of: %s", a.Computer, strings.Join(s.names(), ", "))
		}
		return s.forward(name, a, given)
	}
	for _, t := range s.tools() {
		if t.name != name {
			continue
		}
		for _, field := range t.required {
			if given[field] == nil {
				return "", errors.New(field + " is missing")
			}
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

func listFiles(path string, policy ...*pathPolicy) (string, error) {
	var pol *pathPolicy
	if len(policy) > 0 {
		pol = policy[0]
	}
	m := pol.matcher()
	if m.isDenied(path) {
		return "", errPathBlocked
	}
	logf("LIST  %s", path)
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, e := range entries {
		full := filepath.Join(path, e.Name())
		if m.isDenied(full) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// a link, or a junction on Windows, is listed as what it points to
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if target, err := os.Stat(full); err == nil {
				info = target
			}
		}
		if info.IsDir() {
			fmt.Fprintf(&out, "%s/\n", e.Name())
		} else {
			fmt.Fprintf(&out, "%s\t%d\n", e.Name(), info.Size())
		}
	}
	if out.Len() == 0 {
		return "(empty)", nil
	}
	return shorten(out.String()), nil
}

// shortcut: bigger files are refused, not paged; read lines as a stream if Gemini needs to page through them
const maxRead = 20 << 20

func readFile(path string, offset, limit int) (string, error) {
	logf("READ  %s", path)
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	// one byte past the limit shows a file is too big; the size from Stat is 0 for devices and /proc files
	data, err := io.ReadAll(io.LimitReader(file, maxRead+1))
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return "This is a binary file. Use download_link to get it.", nil
	}
	if len(data) > maxRead {
		return "", fmt.Errorf("this file is over %d MB, so use run_command to search it or read part of it", maxRead>>20)
	}
	text := string(data)
	if offset > 1 || limit > 0 {
		lines := strings.Split(text, "\n")
		lines = lines[min(max(offset-1, 0), len(lines)):]
		if limit > 0 {
			lines = lines[:min(limit, len(lines))]
		}
		text = strings.Join(lines, "\n")
	}
	cut := shorten(text)
	// paging is by line, so say where the cut part starts, unless it starts inside the first line
	if n := strings.Count(text[:min(len(text), 12000)], "\n"); cut != text && n > 0 {
		cut += fmt.Sprintf("\n[to read the cut part, use offset %d]", max(offset, 1)+n)
	}
	return cut, nil
}

// shorten keeps the start and end of long output: about 6,000 tokens, so one result never fills a free plan's 32k
func shorten(s string) string {
	if len(s) <= 24000 {
		return s
	}
	return fmt.Sprintf("%s\n[... %d bytes cut ...]\n%s", s[:12000], len(s)-24000, s[len(s)-12000:])
}
