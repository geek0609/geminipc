package main

import (
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	camelEdge = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	notLetter = regexp.MustCompile(`[^A-Z]+`)
	// anywhere in a word, at its end, or as a whole word: DBPASSWORD and OPENAIKEY are secrets, KEYCLOAK and PATH are not
	secretAnywhere = regexp.MustCompile(`SECRET|PASSW|PASSPHRASE|PASSCODE|APIKEY|CREDENTIAL|COOKIE|BEARER|JWT|AUTHORIZ|AUTHENTIC|TOKEN(?:[^I]|I[^Z]|I?$)`)
	secretWord     = regexp.MustCompile(`(?:KEY|PASS|PWD|CRED|AUTH)S?$|^(?:PAT|PRIVATE)S?$`)
	// AUTH_MODE and TOKEN_URL say something about a secret, but don't have to be one
	aboutSecret = []string{"URL", "URI", "ENDPOINT", "HOST", "HOSTNAME", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY", "MODE", "TYPE", "METHOD", "PROVIDER", "NAME",
		"ALGORITHM", "AUDIENCE", "DOMAIN", "ENABLED", "ISSUER", "LIMIT", "POLICY", "PREFIX", "REALM", "REGION", "SCOPE", "SCOPES", "SOCK"}
	// passwords of test databases and words for "none". Hiding these would break ordinary text and protect nothing
	commonWords = []string{"password", "changeme", "localhost", "postgres", "postgresql", "wordpress", "minioadmin",
		"undefined", "disabled", "required", "optional", "production", "development", "not-needed", "lm-studio"}

	urlUser    = regexp.MustCompile(`://([^\s/:@]*)(?::([^\s?#]*))?@`)
	namedValue = regexp.MustCompile(`([A-Za-z][\w.-]*)["']?\s*[=:]\s*["']?(?:(?i:bearer|basic|token|apikey)\s+)?([^\s"';&]+)`) // in JSON, a connection string, a query or cookies

	wordRuns = regexp.MustCompile(`[A-Za-z0-9]+`)
	hasWord  = regexp.MustCompile(`[a-z]{3}|[A-Z]{3}`)
	longWord = regexp.MustCompile(`[a-z]{21}|[a-z]{15}[0-9]|[A-Z]{15}`) // internationalization has 20
	oddSign  = regexp.MustCompile(`[!#%^&*$~]`)
	// a word or a few, such as claude, HTTP, us or MyCompany, or a number or version, such as v2, 4096 or 70b
	plainRun = regexp.MustCompile(`^(?:(?:[a-z]*|[A-Z]*|(?:[A-Z]?[a-z]{2,})+)[0-9]{0,5}|[0-9]{1,8}|[vV]?[0-9]{1,4}[a-zA-Z]{0,2})$`)
	// what tokens are made of
	tokenRuns = regexp.MustCompile(`[A-Za-z0-9+/=_-]{20,}`)
)

// plainlyOrdinary finds values made of words and short numbers, such as text-embedding-3-small. Tokens mix letters
// and digits, or have no end to their letters. It takes a passphrase in words for ordinary too, unless its name tells.
func plainlyOrdinary(value string) bool {
	return !oddSign.MatchString(value) && hasWord.MatchString(value) && !longWord.MatchString(value) &&
		!slices.ContainsFunc(wordRuns.FindAllString(value, -1), func(run string) bool { return !plainRun.MatchString(run) })
}

// looksRandom finds text that keeps changing between capital letters, small letters and digits, as tokens do.
func looksRandom(s string) bool {
	kind := func(c byte) int {
		switch {
		case c >= '0' && c <= '9':
			return 1
		case c >= 'a' && c <= 'z':
			return 2
		case c >= 'A' && c <= 'Z':
			return 3
		}
		return 0
	}
	pairs, changes := 0, 0
	for i := 1; i < len(s); i++ {
		a, b := kind(s[i-1]), kind(s[i])
		if a == 0 || b == 0 {
			continue
		}
		pairs++
		if a != b && !(a == 3 && b == 2) { // Word is no change
			changes++
		}
	}
	return changes >= 3 && changes*5 >= pairs
}

// randomParts finds tokens inside a longer value, such as the last part of a webhook's address.
func randomParts(value string) (out []string) {
	for _, run := range tokenRuns.FindAllString(value, -1) {
		if looksRandom(run) {
			out = append(out, run)
		}
		if strings.Contains(run, "/") {
			for part := range strings.SplitSeq(run, "/") {
				if len(part) >= 20 && looksRandom(part) {
					out = append(out, part)
				}
			}
		}
	}
	return out
}

func isSecretKeyName(name string) bool {
	words := strings.Fields(notLetter.ReplaceAllString(strings.ToUpper(camelEdge.ReplaceAllString(name, "${1}_${2}")), " "))
	if len(words) == 0 || slices.Contains(aboutSecret, words[len(words)-1]) {
		return false
	}
	return slices.ContainsFunc(words, func(w string) bool { return secretAnywhere.MatchString(w) || secretWord.MatchString(w) })
}

// isRealPath reports whether a value leads somewhere on this computer. The file may not be there yet,
// but its first folder must be, because a password or a token can start with / too.
func isRealPath(value string) bool {
	path := expandHome(value)
	drive := filepath.VolumeName(path)
	if len(drive) > 2 || !filepath.IsAbs(path) { // a network drive may take long to answer
		return false
	}
	if path != value {
		_, err := os.Stat(filepath.Dir(path))
		return err == nil
	}
	first, _, _ := strings.Cut(filepath.ToSlash(path[len(drive)+1:]), "/")
	_, err := os.Stat(drive + string(filepath.Separator) + first)
	return first != "" && err == nil
}

// secretsIn finds what to hide of an environment variable or header of an MCP server.
// When in doubt it hides, because a secret that Gemini sees can't be taken back.
func secretsIn(name, value string) (out []string) {
	for _, known := range []func() (string, error){os.UserHomeDir, os.Getwd, func() (string, error) { return os.Getenv("PATH"), nil }} {
		if v, err := known(); err == nil && v == value {
			return nil
		}
	}
	add := func(v string) {
		if len(v) >= 8 && !slices.Contains(commonWords, strings.ToLower(v)) {
			out = append(out, v)
		}
	}
	opaque := func(v string) bool {
		return len(v) >= 20 && !strings.ContainsAny(v, " \t\r\n/\\") && !plainlyOrdinary(v)
	}
	secretName := isSecretKeyName(name) && !isRealPath(value)
	if secretName || opaque(value) {
		add(value)
	}
	// Headers like "Authorization: Bearer <token>" must also hide the bare token.
	if scheme, rest, ok := strings.Cut(strings.TrimSpace(value), " "); ok {
		scheme, rest = strings.ToLower(scheme), strings.TrimSpace(rest)
		if secretName || scheme == "bearer" || scheme == "basic" || scheme == "token" {
			add(rest)
		}
		if login, err := base64.StdEncoding.DecodeString(rest); scheme == "basic" && err == nil {
			_, password, _ := strings.Cut(string(login), ":")
			add(password)
		}
	}
	for _, m := range urlUser.FindAllStringSubmatch(value, -1) {
		if opaque(m[1]) {
			add(m[1])
		}
		upToAt, _, _ := strings.Cut(m[2], "@") // an @ can be part of the password or start the host
		for _, password := range []string{m[2], upToAt} {
			if password == m[1] { // postgres:postgres
				continue
			}
			add(password)
			if plain, err := url.PathUnescape(password); err == nil && plain != password {
				add(plain)
			}
		}
	}
	for rest := value; ; {
		m := namedValue.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		key, found := rest[m[2]:m[3]], rest[m[4]:m[5]]
		rest = rest[m[4]:] // the value of https: has names and values too
		if isSecretKeyName(key) && !isRealPath(found) {
			upToComma, _, _ := strings.Cut(found, ",")
			for _, v := range []string{found, upToComma} {
				add(v)
				if plain, err := url.QueryUnescape(v); err == nil && plain != v {
					add(plain)
				}
			}
		}
	}
	for _, field := range strings.Fields(value) {
		if parts := randomParts(field); len(parts) > 0 && !isRealPath(field) {
			out = append(out, parts...)
		}
	}
	return out
}
