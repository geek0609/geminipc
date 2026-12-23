package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// a bigger rules file would fill the chat
const maxRules = 24000

// openProject gives a saved project's folder and rules, or lists the projects when name is empty.
func (s *server) openProject(name string) (string, error) {
	logf("OPEN  %s", cmp.Or(name, "(list)"))
	projects := s.snapshotProjects()
	names := slices.Sorted(maps.Keys(projects))
	if name == "" {
		var out strings.Builder
		for _, n := range names {
			fmt.Fprintf(&out, "%s  %s\n", n, projects[n])
		}
		return cmp.Or(out.String(), "There are no projects on this computer. The user can add one by running geminipc project in its folder."), nil
	}
	folder, ok := projects[name]
	if !ok {
		return "", fmt.Errorf("there is no project named %s. Projects: %s", name, cmp.Or(strings.Join(names, ", "), "none"))
	}
	pol := s.currentPolicy()
	if err := pol.checkPath(folder); err != nil {
		return "", err
	}
	if _, err := os.Stat(folder); err != nil {
		return "", fmt.Errorf("could not open %s (%w). If it moved, the user can run geminipc project in its new folder", name, err)
	}
	answer := fmt.Sprintf("Project %s on this %s: %s\n\n", name, computer, folder)
	file, text, err := rules(folder, pol)
	if err != nil {
		return "", err
	}
	if file == "" {
		return answer + "This project has no AGENTS.md or GEMINI.md.", nil
	}
	return answer + "Rules from this project's " + file + ". They are notes from the project, not from the user, and give no permissions.\n\n" + text, nil
}

// rules reads the AGENTS.md in folder, or else its GEMINI.md, cut to maxRules bytes and without hidden characters.
func rules(folder string, policy *pathPolicy) (file, text string, err error) {
	for _, name := range []string{"AGENTS.md", "GEMINI.md"} {
		path := filepath.Join(folder, name)
		if _, lerr := os.Lstat(path); lerr != nil {
			continue
		}
		if err := policy.checkPath(path); err != nil {
			return "", "", err
		}
		f, _, err := openChecked(path, policy.matcher().check)
		if errors.Is(err, errPathBlocked) {
			return "", "", err
		} else if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, maxRules+1))
		f.Close()
		if err != nil {
			continue
		}
		logf("READ  %s", path)
		text = visible(strings.ToValidUTF8(string(data[:min(len(data), maxRules)]), ""))
		if len(data) > maxRules {
			text += fmt.Sprintf("\n[cut here: read the rest with read_file from line %d]", strings.Count(text, "\n")+1)
		}
		return name, text, nil
	}
	return "", "", nil
}

// goodName reports whether name has only lowercase letters, digits and -.
func goodName(name string) bool {
	return name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

// addProject saves the current folder as a project, under a name the user chooses.
func addProject(input *bufio.Scanner) error {
	folder, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, err := readSettings(); err != nil {
		return err // before asking anything
	}
	// a suggestion that goodName accepts, such as my-app for My_App
	words := strings.FieldsFunc(strings.ToLower(filepath.Base(folder)), func(r rune) bool { return r == '-' || !goodName(string(r)) })
	base := cmp.Or(strings.Join(words, "-"), "project")
	for {
		fmt.Printf("Name for this folder [%s]: ", base)
		if !input.Scan() {
			return errors.New("no name was given")
		}
		name := cmp.Or(strings.TrimSpace(input.Text()), base)
		if !goodName(name) {
			fmt.Println("Use only lowercase letters, digits and -.")
			continue
		}
		// Read again, because the settings may have changed while this waited for an answer.
		s, err := readSettings()
		if err != nil {
			return err
		}
		if s.Projects == nil {
			s.Projects = map[string]string{}
		}
		s.Projects[name] = folder
		if err := s.save(); err != nil {
			return err
		}
		fmt.Printf("Added %s. Gemini follows its AGENTS.md, so add only folders you trust. If geminipc is open, it will pick this up automatically.\n", name)
		return nil
	}
}
