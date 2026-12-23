package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSearchFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	write := func(rel, content string, age time.Duration) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}

	write("old-invoice.pdf", "old", 10*24*time.Hour)
	write("sub/2026-INVOICE.PDF", "new", 2*time.Hour)
	write("sub/report.txt", "txt", 1*time.Hour)
	write("node_modules/invoice-pkg/index.js", "ignored", 30*time.Minute)
	write(".git/config", "git", 10*time.Minute)
	secretDir := write("secret/invoice-secret.pdf", "denied", 5*time.Minute)

	s := startServer(t)
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{filepath.Dir(secretDir)}})
	t.Cleanup(s.spillover.cleanup)

	// Substring match + ext + newest first + skips node_modules and denied dir.
	got := callTool(t, s, "search_files", object{"path": root, "pattern": "invoice", "ext": "pdf"})
	lines := strings.Split(got, "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "sub/2026-INVOICE.PDF\t") || !strings.HasPrefix(lines[1], "old-invoice.pdf\t") {
		t.Fatalf("search_files substring+ext+order:\n%s", got)
	}

	// Glob match.
	got = callTool(t, s, "search_files", object{"path": root, "pattern": "*.txt"})
	if !strings.HasPrefix(got, "sub/report.txt\t") || strings.Contains(got, "pdf") {
		t.Errorf("search_files glob:\n%s", got)
	}

	// modified_within with day suffix.
	got = callTool(t, s, "search_files", object{"path": root, "ext": ".pdf", "modified_within": "2d"})
	if !strings.Contains(got, "2026-INVOICE.PDF") || strings.Contains(got, "old-invoice.pdf") || strings.Contains(got, "invoice-secret.pdf") {
		t.Errorf("search_files modified_within:\n%s", got)
	}

	// include_ignored includes node_modules, NEVER denied paths.
	got = callTool(t, s, "search_files", object{"path": root, "pattern": "invoice", "include_ignored": true})
	if !strings.Contains(got, "node_modules/invoice-pkg/index.js") || strings.Contains(got, "invoice-secret.pdf") {
		t.Errorf("search_files include_ignored:\n%s", got)
	}

	// max_results cap.
	got = callTool(t, s, "search_files", object{"path": root, "max_results": 1})
	if !strings.Contains(got, "showing newest 1 of") {
		t.Errorf("search_files max_results:\n%s", got)
	}
}

func TestGrepFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	write := func(rel string, data []byte) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	goFile := write("app.go", []byte("line1\nHello World\nline3\nline4\nline5\nHELLO again\n"))
	write("note.txt", []byte("hello text\n"))
	write("bin.dat", []byte("hello\x00world"))
	write("long.txt", []byte("needle " + strings.Repeat("a", 800)))
	secretPath := write("secret/leak.go", []byte("hello secret\n"))

	s := startServer(t)
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{filepath.Dir(secretPath)}})
	t.Cleanup(s.spillover.cleanup)

	// Default ignore_case is true; binary & denied files skipped.
	got := callTool(t, s, "grep_files", object{"path": root, "query": "hello"})
	if !strings.Contains(got, "app.go:2: Hello World") || !strings.Contains(got, "app.go:6: HELLO again") || !strings.Contains(got, "note.txt:1: hello text") {
		t.Errorf("grep default ignore_case:\n%s", got)
	}
	if strings.Contains(got, "bin.dat") || strings.Contains(got, "secret") {
		t.Errorf("grep exposed binary or denied file:\n%s", got)
	}

	// Explicit ignore_case: false + glob + context.
	got = callTool(t, s, "grep_files", object{"path": root, "query": "Hello", "ignore_case": false, "glob": "*.go", "context": 1})
	if !strings.Contains(got, "app.go-1- line1\napp.go:2: Hello World\napp.go-3- line3") || strings.Contains(got, "HELLO again") || strings.Contains(got, "note.txt") {
		t.Errorf("grep case-sensitive + glob + context:\n%s", got)
	}

	// Regex on a single file.
	got = callTool(t, s, "grep_files", object{"path": goFile, "query": `line[35]`, "regex": true})
	if !strings.Contains(got, "app.go:3: line3") || !strings.Contains(got, "app.go:5: line5") {
		t.Errorf("grep regex single file:\n%s", got)
	}

	// Long-line truncation.
	got = callTool(t, s, "grep_files", object{"path": filepath.Join(root, "long.txt"), "query": "needle"})
	if !strings.HasSuffix(got, "...") || len(got) > 550 {
		t.Errorf("grep long line not truncated (len=%d): %.100q", len(got), got)
	}
}

func TestStopCommandAndListJobs(t *testing.T) {
	defer func(old time.Duration) { maxWait = old }(maxWait)
	maxWait = 250 * time.Millisecond

	s := startServer(t)
	t.Cleanup(s.spillover.cleanup)

	if got := callTool(t, s, "list_jobs", object{}); got != "No open jobs." {
		t.Errorf("empty list_jobs = %q", got)
	}

	// Start a command that spawns a child sleep and holds stdout open.
	var cmd string
	if runtime.GOOS == "windows" {
		cmd = `Start-Process -NoNewWindow -FilePath powershell.exe -ArgumentList '-NoProfile','-Command','Start-Sleep -Seconds 30' -Wait`
	} else {
		cmd = `sleep 30`
	}
	res := callTool(t, s, "run_command", object{"command": cmd})
	m := stillRunning.FindStringSubmatch(res)
	if m == nil {
		t.Fatalf("expected still running job, got %q", res)
	}
	id := m[1]

	list := callTool(t, s, "list_jobs", object{})
	if !strings.Contains(list, "#"+id+"  running") {
		t.Errorf("list_jobs missing #%s:\n%s", id, list)
	}

	began := time.Now()
	stopped := callTool(t, s, "stop_command", object{"job": json.Number(id)})
	if !strings.Contains(stopped, "[stopped]") {
		t.Errorf("stop_command = %q, want [stopped]", stopped)
	}
	if time.Since(began) > 5*time.Second {
		t.Errorf("stop_command hung for %s", time.Since(began))
	}

	if got := callTool(t, s, "list_jobs", object{}); strings.Contains(got, "#"+id) {
		t.Errorf("stopped job still listed:\n%s", got)
	}
	if got := callTool(t, s, "stop_command", object{"job": 99999}); !strings.Contains(got, "no such job") {
		t.Errorf("stop unknown job = %q", got)
	}
}

func TestReadFileNegativeOffset(t *testing.T) {
	s := startServer(t)
	dir := t.TempDir()
	withNL := filepath.Join(dir, "with_nl.txt")
	noNL := filepath.Join(dir, "no_nl.txt")
	os.WriteFile(withNL, []byte("l1\nl2\nl3\nl4\nl5\n"), 0o644)
	os.WriteFile(noNL, []byte("l1\nl2\nl3\nl4\nl5"), 0o644)

	if got := callTool(t, s, "read_file", object{"path": withNL, "offset": -2}); got != "l4\nl5" {
		t.Errorf("tail with trailing newline = %q, want %q", got, "l4\nl5")
	}
	if got := callTool(t, s, "read_file", object{"path": noNL, "offset": -2}); got != "l4\nl5" {
		t.Errorf("tail without trailing newline = %q, want %q", got, "l4\nl5")
	}
	if got := callTool(t, s, "read_file", object{"path": withNL, "offset": -3, "limit": 2}); got != "l3\nl4\n[lines 3-4 of 5. Use offset 5 to go on]" {
		t.Errorf("tail with limit = %q, want %q", got, "l3\nl4")
	}
	if got := callTool(t, s, "read_file", object{"path": withNL, "offset": -100}); got != "l1\nl2\nl3\nl4\nl5" {
		t.Errorf("tail larger than line count = %q", got)
	}
}

func makeZipFile(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOfficeDocExtraction(t *testing.T) {
	s := startServer(t)
	dir := t.TempDir()

	// .docx
	docxPath := filepath.Join(dir, "sample.docx")
	makeZipFile(t, docxPath, map[string]string{
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
			`<w:p><w:r><w:t>Hello</w:t></w:r><w:r><w:tab/><w:t>World</w:t></w:r></w:p>` +
			`<w:p><w:r><w:t>LineA</w:t><w:br/><w:t>LineB</w:t></w:r></w:p>` +
			`</w:body></w:document>`,
	})
	if got := callTool(t, s, "read_file", object{"path": docxPath}); got != "Hello\tWorld\nLineA\nLineB" {
		t.Errorf("docx = %q", got)
	}

	// .xlsx with sharedStrings, inlineStr, numeric value, and named sheets.
	xlsxPath := filepath.Join(dir, "sample.xlsx")
	makeZipFile(t, xlsxPath, map[string]string{
		"xl/sharedStrings.xml": `<sst><si><t>Name</t></si><si><r><t>Ali</t></r><r><t>ce</t></r></si></sst>`,
		"xl/workbook.xml":      `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sales" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>` +
			`<row><c t="s"><v>0</v></c><c t="inlineStr"><is><t>Total</t></is></c></row>` +
			`<row><c t="s"><v>1</v></c><c><v>42</v></c></row>` +
			`</sheetData></worksheet>`,
	})
	if got := callTool(t, s, "read_file", object{"path": xlsxPath}); got != "=== Sheet: Sales ===\nName\tTotal\nAlice\t42" {
		t.Errorf("xlsx = %q", got)
	}

	// .pptx verifying numeric sorting (slide2 before slide10!).
	pptxPath := filepath.Join(dir, "sample.pptx")
	makeZipFile(t, pptxPath, map[string]string{
		"ppt/slides/slide10.xml": `<p:sld><a:p><a:r><a:t>Ten</a:t></a:r></a:p></p:sld>`,
		"ppt/slides/slide2.xml":  `<p:sld><a:p><a:r><a:t>Two</a:t></a:r></a:p></p:sld>`,
		"ppt/slides/slide1.xml":  `<p:sld><a:p><a:r><a:t>One</a:t></a:r></a:p></p:sld>`,
	})
	if got := callTool(t, s, "read_file", object{"path": pptxPath}); got != "=== Slide 1 ===\nOne\n\n=== Slide 2 ===\nTwo\n\n=== Slide 10 ===\nTen" {
		t.Errorf("pptx = %q", got)
	}

	// Zip bomb rejection (> 10 MB single entry).
	bombPath := filepath.Join(dir, "bomb.docx")
	makeZipFile(t, bombPath, map[string]string{
		"word/document.xml": strings.Repeat("A", maxDocEntryBytes+1024),
	})
	if got := callTool(t, s, "read_file", object{"path": bombPath}); !strings.Contains(got, "safe extraction size limits") {
		t.Errorf("zip bomb = %q, want size limit error", got)
	}

	// Corrupt/encrypted file returns helpful message.
	badPath := filepath.Join(dir, "bad.docx")
	os.WriteFile(badPath, []byte("not a zip"), 0o644)
	if got := callTool(t, s, "read_file", object{"path": badPath}); !strings.Contains(got, "password-protected or corrupted") {
		t.Errorf("corrupt docx = %q", got)
	}
}

func TestEditFileAtomicMultiEdit(t *testing.T) {
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "multi.txt")
	os.WriteFile(file, []byte("alpha\r\nbeta\r\ngamma\r\n"), 0o644)

	// Atomic rollback: edit #1 matches, edit #2 fails -> file must remain untouched!
	got := callTool(t, s, "edit_file", object{
		"path": file,
		"edits": []object{
			{"old_text": "alpha", "new_text": "ALPHA"},
			{"old_text": "missing", "new_text": "X"},
		},
	})
	if !strings.Contains(got, "edit #2: old_text appears 0 times") {
		t.Errorf("atomic failure msg = %q", got)
	}
	if data, _ := os.ReadFile(file); string(data) != "alpha\r\nbeta\r\ngamma\r\n" {
		t.Errorf("file was mutated on failed multi-edit: %q", data)
	}

	// Reject mixing edits and old_text.
	if got := callTool(t, s, "edit_file", object{
		"path":     file,
		"old_text": "alpha",
		"new_text": "A",
		"edits":    []object{{"old_text": "beta", "new_text": "B"}},
	}); !strings.Contains(got, "not both") {
		t.Errorf("mixed args = %q", got)
	}

	// Successful multi-edit preserving CRLF.
	if got := callTool(t, s, "edit_file", object{
		"path": file,
		"edits": []object{
			{"old_text": "alpha\nbeta", "new_text": "A\nB"},
			{"old_text": "gamma", "new_text": "C"},
		},
	}); got != "Saved" {
		t.Fatalf("multi-edit = %q", got)
	}
	if data, _ := os.ReadFile(file); string(data) != "A\r\nB\r\nC\r\n" {
		t.Errorf("multi-edit result = %q, want CRLF preserved", data)
	}
}

func TestDownloadLinkFolderZip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := filepath.Join(t.TempDir(), "my folder")
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644)
	os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("world"), 0o644)
	secretDir := filepath.Join(root, "secret")
	os.MkdirAll(secretDir, 0o700)
	os.WriteFile(filepath.Join(secretDir, "key.txt"), []byte("no"), 0o600)
	// Optional symlink inside folder (skipped on unprivileged Windows).
	_ = os.Symlink(filepath.Join(home, ".geminipc.json"), filepath.Join(root, "sym.json"))

	s := startServer(t)
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{secretDir}})

	linkURL := callTool(t, s, "download_link", object{"path": root})
	if !strings.HasSuffix(linkURL, ".zip") {
		t.Fatalf("folder download link = %q, want .zip suffix", linkURL)
	}
	req, _ := http.NewRequest("GET", linkURL, nil)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Disposition") != `attachment; filename="my folder.zip"` {
		t.Fatalf("zip download: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	body, _ := io.ReadAll(resp.Body)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		if strings.Contains(f.Name, `\`) {
			t.Errorf("zip entry contains backslash: %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(data)
	}
	if got["a.txt"] != "hello" || got["sub/b.txt"] != "world" {
		t.Errorf("unexpected zip contents: %+v", got)
	}
	if _, leaked := got["secret/key.txt"]; leaked {
		t.Errorf("zip leaked denied file")
	}
	if _, leaked := got["sym.json"]; leaked {
		t.Errorf("zip included symlink")
	}
}

func TestShortenUTF8AndSpillover(t *testing.T) {
	// 3-byte and 4-byte UTF-8 characters must stay valid after shorten().
	for _, unit := range []string{"é", "中", "🚀"} {
		big := strings.Repeat(unit, 15000)
		cut := shorten(big)
		if !utf8.ValidString(cut) {
			t.Errorf("shorten(%q) produced invalid UTF-8", unit)
		}
		if !strings.Contains(cut, "bytes cut") {
			t.Errorf("shorten(%q) missing cut marker", unit)
		}
	}

	// Spillover store FIFO eviction and cleanup.
	store := &spilloverStore{maxFile: 1 << 20, maxTotal: 60000}
	p1, err := store.save(strings.Repeat("1", 30000))
	if err != nil {
		t.Fatal(err)
	}
	p2, err := store.save(strings.Repeat("2", 30000))
	if err != nil {
		t.Fatal(err)
	}
	p3, err := store.save(strings.Repeat("3", 30000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Errorf("oldest spillover file %s was not evicted", p1)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Errorf("expected %s to remain: %v", p2, err)
	}
	if _, err := os.Stat(p3); err != nil {
		t.Errorf("expected %s to remain: %v", p3, err)
	}
	dir := store.dir
	store.cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("spillover dir %s was not removed on cleanup", dir)
	}

	// Integration: redaction MUST run BEFORE spillover is written to disk!
	s := startServer(t)
	t.Cleanup(s.spillover.cleanup)
	secret := "TOP_SECRET_VALUE_987654321"
	s.scrubber.setStatic([]string{secret})
	huge := strings.Repeat("line a\n", 2500) + secret + "\n" + strings.Repeat("line b\n", 2500)
	formatted := s.formatEphemeral(huge)
	if strings.Contains(formatted, secret) {
		t.Fatal("formatted output leaked secret")
	}
	idx := strings.Index(formatted, spillHintSuffixStart)
	if idx < 0 {
		t.Fatalf("missing spillover hint in %q", formatted[len(formatted)-100:])
	}
	rest := formatted[idx+len(spillHintSuffixStart):]
	spillPath, _, _ := strings.Cut(rest, ";")
	diskBytes, err := os.ReadFile(spillPath)
	if err != nil {
		t.Fatalf("read spillover file %q: %v", spillPath, err)
	}
	if strings.Contains(string(diskBytes), secret) || !strings.Contains(string(diskBytes), redactPlaceholder) {
		t.Fatalf("spillover file leaked unredacted secret!")
	}

	// Verify read_file can inspect the spillover file, and read_file itself does NOT spill.
	readBack := callTool(t, s, "read_file", object{"path": spillPath})
	if strings.Contains(readBack, spillHintSuffixStart) || !strings.Contains(readBack, "[to read the cut part, use offset") {
		t.Errorf("read_file should not spill: %.200q", readBack[len(readBack)-120:])
	}
}
