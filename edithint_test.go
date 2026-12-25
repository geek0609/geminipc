package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEditHints(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	s.scrubber.addDynamic("sk-VERY-secret-1234")
	s.scrubber.addDynamic("-----BEGIN KEY-----\nabcdefgh\nijklmnop\n-----END KEY-----")
	file := filepath.Join(t.TempDir(), "a.go")
	code := "package main\n\nfunc add(a, b int) int {\n\tsum := a + b\n\treturn sum\n}\n\nfunc sub(a, b int) int {\n\tdifference := a - b\n\treturn difference\n}\n"
	var long strings.Builder
	for i := range 40 {
		fmt.Fprintf(&long, "step %d does thing number %d\n", i+1, i*i)
	}
	for name, x := range map[string]struct {
		content, old string
		want         []string
		not          string
	}{
		"spaces":            {code, "    sum := a + b\n    return sum", []string{"Only spaces, tabs or line ends are different. The file has this in lines 4-5:\n4: \tsum := a + b\n5: \treturn sum"}, "6:"},
		"spaces in between": {code, "difference := a-b", []string{"Only spaces", "line 9:\n9: \tdifference := a - b"}, "10:"},
		"space at the end":  {code, "return sum  ", []string{"before or after it", "5: \treturn sum"}, ""},
		"no-break space":    {"a\u00a0= 1\n", "a = 1", []string{"Only spaces", "1: a\u00a0= 1"}, ""},
		"part of a word":    {"undone\n", "un do", []string{"1: undone"}, "Only"},
		"twice with spaces": {"if  x {\n}\nif  x {\n", "if x {", []string{"More places like it start in lines 3.", "1: if  x {"}, ""},
		"line ends":         {"one\ntwo\n", "one\r\ntwo", []string{`This file has \n, not \r\n.`, "1: one\n2: two"}, ""},
		"mixed line ends":   {"one\ntwo\r\nthree\n", "one\ntwo\nthree", []string{"one line per edit", "2: two\n3: three"}, ""},
		"other word":        {code, "\tdiff := a - b\n\treturn difference", []string{"The closest text is in lines 9-10:\n9: \tdifference := a - b\n10: \treturn difference"}, "11:"},
		"one line":          {code, "func sub(a, b int64) int64 {", []string{"line 8:\n8: func sub(a, b int) int {"}, "9:"},
		"long old_text":     {long.String(), strings.Replace(long.String(), "thing number 625", "thing 625", 1), []string{"lines 1-40, and the first difference is here:\n24: ", "\n26: step 26 does thing number 625\n"}, "\n1: "},
		"long line":         {strings.Repeat("filler,", 9000) + `"color":"dark red","size":12,` + strings.Repeat("filler,", 9000), `"color": "dark blue","size":12`, []string{"line 1:\n1: ...", `"color":"dark red"`}, strings.Repeat("filler,", 40)},
		"nothing":           {code, "completely unrelated words 12345", []string{"Nothing in the file looks similar"}, "1:"},
		"empty":             {"", "x", []string{"The file is empty"}, ""},
		"more than once":    {code, "a, b int", []string{"appears 2 times", "It starts in lines 3, 8"}, ""},
		"more, other ends":  {"a\r\nb\r\na\r\nb\r\n", "a\nb", []string{"It starts in lines 1, 3"}, ""},
		"binary":            {"\x00abc def", "abc deg", []string{"to be unique"}, "similar"},
		"secret":            {"name = x\ntoken = sk-VERY-secret-1234\n", "name = z\ntoken = sk-VERY-secret-9999", []string{"Nothing in the file looks similar"}, "1234"},
		"half a secret":     {strings.Repeat("x", 95) + " token = sk-VERY-secret-1234 " + strings.Repeat("y", 300), "token = sk-VERY-secre", []string{"1 times"}, ""},
		"secret and spaces": {"token =  sk-VERY-secret-1234\n", "token = sk-VERY-secret-1234", []string{"Only spaces", "1: token =  [REDACTED]"}, "1234"},
		"lines of a secret": {"-----BEGIN KEY-----\nabcdefgh\nijklmnop\n-----END KEY-----\nname:  me\n", "name: me", []string{"line 5:\n5: name:  me"}, "abcdefgh"},
		"placeholder":       {"a\ntoken:   sk-VERY-secret-1234 # old\n", "token: [REDACTED] # old", []string{"Only spaces", "2: token:   [REDACTED] # old"}, "1234"},
	} {
		put(t, file, x.content)
		got := callTool(t, s, "edit_file", object{"path": file, "old_text": x.old, "new_text": "new"})
		if name == "half a secret" { // this is no miss, but shows that the case above is one
			if got != "Saved" {
				t.Errorf("%s: %s", name, got)
			}
			continue
		}
		for _, want := range x.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%s", name, want, got)
			}
		}
		if x.not != "" && strings.Contains(got, x.not) {
			t.Errorf("%s: %q in\n%s", name, x.not, got)
		}
		if len(got) > 2500 {
			t.Errorf("%s: %d bytes", name, len(got))
		}
		if data, _ := os.ReadFile(file); string(data) != x.content {
			t.Errorf("%s: the file changed", name)
		}
	}

	put(t, file, code)
	edit := func(second string) string {
		return callTool(t, s, "edit_file", object{"path": file, "edits": []object{{"old_text": "sum := a + b", "new_text": "// one\n\t// two\n\tsum := b + a"}, {"old_text": second, "new_text": ""}}})
	}
	if got := edit("sum := a + b"); !strings.Contains(got, "edit #2: ") || !strings.Contains(got, "An edit before it") {
		t.Error(got)
	}
	if got := edit("return  difference"); !strings.Contains(got, "10: \treturn difference") { // as in the file, not after the first edit
		t.Error(got)
	}
}

// 5 MB of the kinds of text that take the longest.
func TestEditHintIsFast(t *testing.T) {
	const size = 5 << 20
	var code strings.Builder
	for i := 0; code.Len() < size; i++ {
		fmt.Fprintf(&code, "\tif value%d := compute(value, %d); value%d != nil {\n\t\treturn value\n\t}\n", i, i, i)
	}
	old := "\tif value777 := compute(value, 778); value777 != nil {\n\t\treturn value\n\t}"
	for name, x := range map[string][2]string{
		"code":      {code.String(), old},
		"long old":  {code.String(), strings.Replace(code.String()[:200_000], "value500 ", "value5000 ", 1)},
		"one line":  {strings.ReplaceAll(code.String(), "\n", ""), old},
		"same":      {strings.Repeat("a", size), "a a a b"},
		"same line": {strings.Repeat("return nil\n", size/11), strings.Repeat("return nil\n", 50) + "return x"},
		"spaces":    {strings.Repeat("ab ", size/3), "a b a b"},
	} {
		began := time.Now()
		err := withHint(&editMiss{old: x[1]}, x[0], secretSet{})
		took := time.Since(began)
		t.Logf("%s: %v, %.300s", name, took.Round(time.Millisecond), err)
		if took > 20*time.Second { // at most about 0.5 s, but 5 s with -race on the Macs of GitHub
			t.Errorf("%s took %v", name, took)
		}
	}
}
