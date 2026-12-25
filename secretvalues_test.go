package main

import (
	"encoding/base64"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	awsKey  = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	hexKey  = "d41d8cd98f00b204e9800998ecf8427e"
	mixKey  = "aB3xYz9QkLmN0pQrStUvWx12"
	uuidKey = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

func scrubberFor(name, value string) *secretScrubber {
	sc := newSecretScrubber()
	sc.setStatic(collectSettingsSecrets(settings{MCPServers: map[string]mcpServer{"x": {Env: map[string]string{name: value}}}}, "", ""))
	return sc
}

func TestSecretValuesAreHidden(t *testing.T) {
	for _, c := range []struct{ name, value, secret string }{
		// names, with values that look like nothing
		{"API_KEY", "hunter2hunter", ""}, {"OPENAIKEY", "hunter2hunter", ""}, {"apiKey", "hunter2hunter", ""}, {"DBPASS", "correct-horse", ""},
		{"dbPassword", "correct-horse", ""}, {"PGPASSWORD", "correct horse", ""}, {"MYSQL_PWD", "sunshine1", ""}, {"GITHUBTOKEN", "abcdefgh", ""},
		{"TOKEN2", "abcdefgh", ""}, {"GITHUB_PAT", "abcdefgh", ""}, {"X-Auth-Token", "abcdefgh", ""}, {"PRIVATE-TOKEN", "abcdefgh", ""},
		{"TOKEN_FILE_KEY", "abcdefgh", ""}, {"SECRETS", "abcdefgh", ""}, {"NPM_AUTH", "abcdefgh", ""}, {"JWT", "abcdefgh", ""}, {"Cookie", "sid=abcdefgh", ""},
		{"DB_PASSWORD", "/K7MDENG/bPxRfi", ""}, {"DB_PASSWORD", "//password//", ""}, {"SECRET_KEY", awsKey, ""}, {"API_KEY", "12345678", ""},
		{"API_KEY", "text-embedding-3-small", ""}, {"WEBHOOK_SECRET", "https://example.com/hook", ""}, {"ACCESS_KEY_ID", "AKIAIOSFODNN7EXAMPLE", ""},
		// tokens under ordinary names
		{"GITHUB", "ghp_16C7e42F292c6912E7710c838347Ae178B4a", ""}, {"MODE", "sk-proj-" + mixKey, ""}, {"SLACK", "xoxb-123456789012-1234567890123-" + mixKey, ""},
		{"BOT", "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", ""}, {"NAME", hexKey, ""}, {"TENANT", uuidKey, ""}, {"FILE", "qwkzjxvbnmpltrwqzxcvbn", ""},
		{"AWS", awsKey, ""}, {"DATA", "/" + awsKey + "=", ""}, {"DATA", "c2VjcmV0IHZhbHVlIGhlcmUh/abc==", ""}, {"MEMORY_FILE_PATH", mixKey, ""},
		{"TOTP", "JBSWY3DPEHPK3PXPJBSWY3DP", ""}, {"LICENSE", "7KQ2X-9MZ4T-B3WRV-8HNPL", ""}, {"X", "/" + strings.Repeat("9j/4AAQSkZJRgABAQ", 2), ""},
		{"OPTIONS", "--verbose --token=abcdefgh", "abcdefgh"}, {"OPTIONS", "/usr/bin/tool --use " + mixKey, mixKey}, {"OPTIONS", "--use " + awsKey, awsKey},
		// addresses
		{"DATABASE_URL", "postgres://app:s3cr3tpw@db.example.com:5432/app", "s3cr3tpw"},
		{"DATABASE_URL", "postgres://app:p%40ss%2Fword1@db/app", "p@ss/word1"}, {"DATABASE_URL", "postgres://app:p%40ss%2Fword1@db/app", "p%40ss%2Fword1"},
		{"DATABASE_URL", "postgres://app:p/ss@word12@db/app", "p/ss@word12"}, {"HOSTS", "redis://:s3cr3tpw@a:1,redis://:0therpass@b:2/", "s3cr3tpw"},
		{"REPO", "https://" + hexKey + "@example.com/x.git", hexKey}, {"REPO", "https://x-access-token:ghs_abc12@github.com/a/b", "ghs_abc12"},
		{"SERVER_URL", "https://hooks.example.com/services/T024BE7LD/B024BE7LE/" + mixKey, mixKey}, {"SERVER_URL", "https://example.com/mcp/" + uuidKey + "/sse", uuidKey},
		{"SERVER_URL", "https://example.com/mcp?api_key=abcdefgh&x=1", "abcdefgh"}, {"AUTH_URL", "https://example.com/?token=ab%2Bcdefg", "ab+cdefg"},
		// headers and values with several parts
		{"Authorization", "Bearer abcdefgh", "abcdefgh"}, {"Authorization", "ApiKey abcdefgh", "abcdefgh"}, {"X-Custom", "Bearer abcdefgh", "abcdefgh"},
		{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("me:s3cr3tpw")), "s3cr3tpw"},
		{"CONNECTION", "Server=db;User Id=sa;Password=s3cr3tpw;Encrypt=true", "s3cr3tpw"}, {"CONFIG", `{"url": "x", "apiKey": "s3cr3tpw"}`, "s3cr3tpw"},
		{"MCP_HEADERS", `{"Authorization": "Bearer s3cr3tpw"}`, "s3cr3tpw"},
		{"OTEL_HEADERS", "x-api-key=s3cr3tpw,x-dataset=main", "s3cr3tpw"}, {"CERT", "-----BEGIN KEY-----\n" + awsKey + "\nabc", awsKey},
	} {
		secret := c.secret
		if secret == "" {
			secret = c.value
		}
		if got := scrubberFor(c.name, c.value).redact("a " + secret + " b"); got != "a "+redactPlaceholder+" b" {
			t.Errorf("%s=%s shows %s", c.name, c.value, got)
		}
		if got := scrubberFor(c.name, c.value).redact(c.value); strings.Contains(got, secret) {
			t.Errorf("%s=%s shows %s", c.name, c.value, got)
		}
	}
}

func TestOrdinaryValuesAreShown(t *testing.T) {
	home := tempHome(t)
	key := filepath.Join(home, "keys", "service account.json")
	put(t, key, "{}")
	for _, c := range []struct{ name, value string }{
		{"MEMORY_FILE_PATH", filepath.Join(home, "memory.json")}, {"MEMORY_FILE_PATH", "/app/dist/memory.json"}, {"MEMORY_FILE_PATH", "memory.json"},
		{"MEMORY_FILE_PATH", `C:\Users\someone\AppData\Local\Packages\Claude_pzs8sxrjxfjjc\memory.json`},
		{"GOOGLE_APPLICATION_CREDENTIALS", key}, {"SSH_KEY", "~/keys/id_ed25519"}, {"KEYBOARD_LAYOUT", "colemak-dh"}, {"KEYCLOAK_REALM", "production"},
		{"AUTHOR", "someone else"}, {"POSTGRES_PASSWORD", "postgres"}, {"DB_PASS", "localhost"}, {"OPENAI_API_KEY", "not-needed"},
		{"JWT_ISSUER", "https://example.com/"}, {"COOKIE_DOMAIN", "example.com"}, {"MODEL", "gpt-4o-mini-2024-07-18"}, {"MODEL", "claude-opus-4-5-20251101"},
		{"SNOWFLAKE_ACCOUNT", "xy12345.eu-central-1"}, {"DATE_FORMAT", "YYYY-MM-DDTHH:mm:ss.SSSZ"}, {"COMPATIBILITY", "version-2"}, {"FILE_PATTERN", "**/*.test.ts"},
		{"AUTH_MODE", "interactive"}, {"TOKEN_URL", "https://login.example.com/oauth2/v2.0/token"}, {"TOKENIZER", "cl100k_base"}, {"PASSWORD", "password"},
		{"MODEL", "text-embedding-3-small"}, {"MODEL", "claude-3-5-sonnet-20241022"}, {"MODEL", "meta-llama/Llama-3.3-70B-Instruct"}, {"MODEL", "Qwen/Qwen2.5-Coder-32B-Instruct-GGUF-Q4_K_M"},
		{"IMAGE", "us-central1-docker.pkg.dev"}, {"NODE_OPTIONS", "--max-old-space-size=4096"}, {"IGNORE", "node_modules,dist,build"}, {"LEVELS", "debug,info,warning,error"},
		{"NO_PROXY", "localhost,127.0.0.1,example.com"}, {"PACKAGE", "@modelcontextprotocol/server-memory"}, {"SCOPES", "read:user,user:email,repo,workflow"},
		{"DATABASE_URL", "postgresql://postgres:postgres@localhost:5432/postgres"}, {"REPO", "https://github.com/geek0609/geminipc/releases/tag/v2.2.1"},
	} {
		if got := scrubberFor(c.name, c.value).redact(c.value); got != c.value {
			t.Errorf("%s=%s became %s", c.name, c.value, got)
		}
	}
}

func TestRandomValuesAreNotOrdinary(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	random := func(n int, from string) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = from[r.Intn(len(from))]
		}
		return string(b)
	}
	const small, capital, digit = "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789"
	for kind, make := range map[string]func() string{
		"base64url": func() string { return random(22, small+capital+digit+"-_") },
		"letters":   func() string { return random(24, small) },
		"base32":    func() string { return random(20, capital+"234567") },
		"base36":    func() string { return random(20, small+digit) },
		"hex":       func() string { return random(32, digit+"abcdef") },
		"symbols":   func() string { return random(20, small+capital+digit+"!@#%^&*._-=") },
	} {
		shown := 0
		for range 10_000 {
			if value := make(); scrubberFor("X", value).redact(value) == value {
				shown++
			}
		}
		if shown > 50 { // 0.5%, because some have no digit at all
			t.Errorf("%s: %d of 10,000 are shown", kind, shown)
		}
	}
	shown := 0
	for range 10_000 {
		if value := random(19, small+capital+digit+"+/") + "/" + random(20, small+capital+digit+"+/"); scrubberFor("X", value).redact(value) == value {
			shown++
		}
	}
	if shown > 20 {
		t.Errorf("base64 with /: %d of 10,000 are shown", shown)
	}
}

func TestPlaceholderIsPutBack(t *testing.T) {
	dir := t.TempDir()
	s := startServer(t)
	const one, two = "FIRST_SECRET_VALUE", "SECOND_SECRET_VALUE"
	s.scrubber.setStatic([]string{one, two})
	config, notes := filepath.Join(dir, "config.json"), filepath.Join(dir, "notes.txt")
	server := func(name, args, key string) string {
		return "    \"" + name + "\": {\n      \"args\": [\"" + args + "\"],\n      \"env\": {\n        \"API_KEY\": \"" + key + "\"\n      }\n    }"
	}
	original := "{\n  \"servers\": {\n" + server("a", "x", one) + ",\n" + server("b", "y", two) + "\n  }\n}\n"
	put(t, notes, "shown as [REDACTED]\n")
	write := func(path, content string) string {
		return callTool(t, s, "write_file", object{"path": path, "content": content})
	}
	put(t, config, original)
	seen := callTool(t, s, "read_file", object{"path": config})
	if strings.Count(seen, redactPlaceholder) != 2 {
		t.Fatal(seen)
	}

	for name, change := range map[string]func(string) string{
		"nothing":           func(s string) string { return s },
		"the first args":    func(s string) string { return strings.Replace(s, `"x"`, `"z"`, 1) },
		"the second args":   func(s string) string { return strings.Replace(s, `"y"`, `"z"`, 1) },
		"both args":         func(s string) string { return strings.NewReplacer(`"x"`, `"z"`, `"y"`, `"w"`).Replace(s) },
		"a new first line":  func(s string) string { return "\n" + s },
		"indentation":       func(s string) string { return strings.ReplaceAll(s, "  ", "\t") },
		"one removed":       func(s string) string { return strings.Replace(s, server("a", "x", redactPlaceholder)+",\n", "", 1) },
		"both keys renamed": func(s string) string { return strings.ReplaceAll(s, "API_KEY", "TOKEN") },
		"a new entry": func(s string) string {
			return strings.Replace(s, "\n  }\n}", ",\n"+server("c", "v", "none")+"\n  }\n}", 1)
		},
	} {
		put(t, config, original)
		if got := write(config, change(seen)); got != "Saved" {
			t.Errorf("%s: %s", name, got)
		}
		want := change(original)
		if name == "one removed" {
			want = strings.Replace(original, server("a", "x", one)+",\n", "", 1)
		}
		if data, _ := os.ReadFile(config); string(data) != want {
			t.Errorf("%s: saved\n%s", name, data)
		}
	}

	// edit_file works with the text that Gemini saw
	put(t, config, original)
	if got := callTool(t, s, "edit_file", object{"path": config, "old_text": "\"args\": [\"x\"],\n      \"env\": {\n        \"API_KEY\": \"[REDACTED]\"", "new_text": "\"args\": [\"z\"],\n      \"env\": {\n        \"API_KEY\": \"[REDACTED]\""}); got != "Saved" {
		t.Error(got)
	}
	if data, _ := os.ReadFile(config); string(data) != strings.Replace(original, `"x"`, `"z"`, 1) {
		t.Errorf("saved %s", data)
	}

	// edit_file knows where it is, so entries that look alike are no problem
	put(t, config, original)
	entry := server("a", "x", redactPlaceholder) + ",\n"
	if got := callTool(t, s, "edit_file", object{"path": config, "edits": []object{
		{"old_text": "a\": {\n      \"args\": [\"x\"],\n      \"env\": {\n        \"API_KEY\": \"[REDACTED]\"", "new_text": "a\": {\n      \"env\": {\n        \"TOKEN\": \"[REDACTED]\""},
		{"old_text": "\"b\"", "new_text": "\"c\""},
	}}); got != "Saved" {
		t.Error(got)
	}
	want := strings.NewReplacer(`"args": ["x"],`+"\n      ", "", `"API_KEY": "`+one, `"TOKEN": "`+one, `"b"`, `"c"`).Replace(original)
	if data, _ := os.ReadFile(config); string(data) != want {
		t.Errorf("saved %s", data)
	}
	put(t, config, original)
	if got := callTool(t, s, "edit_file", object{"path": config, "old_text": entry, "new_text": ""}); got != "Saved" {
		t.Error(got)
	}
	if data, _ := os.ReadFile(config); string(data) != strings.Replace(original, server("a", "x", one)+",\n", "", 1) {
		t.Errorf("saved %s", data)
	}

	// only where it can't know
	put(t, config, original)
	const refused = "Error: nothing was saved. Line "
	for _, got := range []string{
		write(config, "{\n  \"servers\": {\n"+server("b", "y", redactPlaceholder)+",\n"+server("a", "x", redactPlaceholder)+"\n  }\n}\n"), // in another order
		callTool(t, s, "edit_file", object{"path": config, "old_text": `"y"`, "new_text": `"[REDACTED]"`}),
		write(config, "{\n        \"API_KEY\": \"[REDACTED]\"\n}"),
	} {
		if !strings.HasPrefix(got, refused) || !strings.Contains(got, "To continue: ") {
			t.Error(got)
		}
	}
	if data, _ := os.ReadFile(config); string(data) != original {
		t.Errorf("changed to %s", data)
	}
	// a key that the user changed meanwhile
	changed := filepath.Join(dir, "changed.env")
	put(t, changed, "API_KEY=new-one\nMODE=x\n")
	if got := write(changed, "API_KEY=[REDACTED]\nMODE=y\n"); !strings.HasPrefix(got, refused) {
		t.Error(got)
	}
	// nothing is lost in a file without secrets, but Gemini has to know
	for _, got := range []string{
		write(filepath.Join(dir, "sub", "new.md"), "# Setup\nAPI_KEY=[REDACTED]\n"),
		callTool(t, s, "edit_file", object{"path": changed, "old_text": "x", "new_text": "[REDACTED]"}),
	} {
		if !strings.HasPrefix(got, "Saved. Line 2 now has the text [REDACTED]") {
			t.Error(got)
		}
	}
	// the file has that text itself
	if got := write(notes, "still shown as [REDACTED]\n"); got != "Saved" {
		t.Error(got)
	}
	if got := callTool(t, s, "edit_file", object{"path": notes, "old_text": "still shown as [REDACTED]", "new_text": "[REDACTED] is shown"}); got != "Saved" {
		t.Error(got)
	}
}
