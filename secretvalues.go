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
	aboutSecret = []string{"URL", "URI", "ENDPOINT", "HOST", "HOSTNAME", "PATH", "FILE", "FILENAME", "DIR", "DIRECTORY", "MODE", "TYPE", "METHOD", "PROVIDER", "NAME"}

	urlUser    = regexp.MustCompile(`://([^\s/:@]*)(?::([^\s?#]*))?@`)
	namedValue = regexp.MustCompile(`([A-Za-z][\w.-]*)["']?\s*[=:]\s*["']?([^\s"';&]+)`) // in JSON, a connection string, a query or cookies

	wordRuns = regexp.MustCompile(`[A-Za-z0-9]+`)
	// a word or a few, such as claude, HTTP, us or MyCompany, or a number or version, such as v2, 4096 or 70b
	plainRun = regexp.MustCompile(`^(?:(?:[a-z]*|[A-Z]*|(?:[A-Z]?[a-z]{2,})+)[0-9]{0,4}|[0-9]{1,8}|[vV]?[0-9]{1,4}[a-zA-Z]{0,2})$`)
	// what tokens are made of
	tokenRuns = regexp.MustCompile(`[A-Za-z0-9+/=_-]{20,}`)
)

// The most common pairs of letters in English. Most pairs in ordinary words are here,
// but only one in four of random letters.
const commonPairs = " th he in er an re on at en nd ti es or te of ed is it al ar st to nt ng se ha as ou io le ve co me de hi ri ro ic ne ea ra ce li ch ll be ma si om ur ca el ta la ns di fo ho pe ec pr no ct us ac ot il tr ly nc et ut ss so rs un lo wa ge ie wh ee wi em ad ol rt po we na ul ni ts mo ow pa im mi ai sh ir su id os iv ia am fi ci vi pl ig tu ev ld ry mp fe bl ab gh ty op wo sa ay ex ke fr oo av ag if ap gr od bo sp rd do uc bu ei ov by rm ep tt oc fa ef cu rn sc gi da yo cr cl du "

// plainlyOrdinary finds values made of words and short numbers, such as text-embedding-3-small.
func plainlyOrdinary(value string) bool {
	letters, digits, pairs, common := 0, 0, 0, 0
	for _, run := range wordRuns.FindAllString(value, -1) {
		if !plainRun.MatchString(run) {
			return false
		}
		word := strings.TrimRight(run, "0123456789")
		digits += len(run) - len(word)
		letters += len(word)
		word = strings.ToLower(word)
		for i := 1; i < len(word); i++ {
			pairs++
			if strings.Contains(commonPairs, " "+word[i-1:i+1]+" ") {
				common++
			}
		}
	}
	return letters > digits && pairs >= 8 && common*100 >= pairs*65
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
		if len(v) >= 8 && !strings.EqualFold(v, "password") {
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
