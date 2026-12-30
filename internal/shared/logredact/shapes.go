package logredact

import (
	"regexp"
	"strings"
)

// The shapes that a single replacement pattern cannot describe (TASK-0543).
// Each runs in linear time and looks only at texts that hold its marker.

// maxPrivateKey bounds how far the end of a private key is searched. A larger
// one, RSA with 16384 bits, takes 13 KiB.
const maxPrivateKey = 16 << 10

var (
	keyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]{0,40}PRIVATE KEY(?: BLOCK)?-----`)
	keyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]{0,40}PRIVATE KEY(?: BLOCK)?-----`)
	// The lines of a key whose end is missing, also with escaped line breaks.
	keyLines = regexp.MustCompile(`^(?:(?:\s|\\+[nr])*[A-Za-z0-9+/=]{16,})+`)

	// scheme://user:password@, with a password that a caller did not escape: it
	// may hold a slash, and a quote unless that ends a JSON string or a sentence.
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*)://([^/\s:@'"<>]*)(?::((?:[^@\s"'<>]|["'<>][^@\s"'<>,:;}\]).])*))?@`)
	// The start of a path after a host with a port, as in https://host:8443/@name,
	// or the end of a JSON string there. Any other sign after the digits may as
	// well belong to a password, so that is not kept.
	portAndPath = regexp.MustCompile(`^[0-9]{1,5}(?:/|\\+")`)

	// "password": in a JSON text at any depth: the quotes of an embedded text
	// have backslashes, and so have its line breaks. The value is a string or a
	// list of them.
	jsonSecretKey = regexp.MustCompile(`(?i)"[a-z0-9_.\-]*(?:password|passwd|passphrase|secret|token|api_key|apikey|private_key|credential)[a-z0-9_.\-]*\\{0,31}"\s*:\s*(\[(?:\s|\\+[nrt])*)?(\\{0,31})"`)
	// From the end of a string in a list to the start of the next one.
	jsonNextString = regexp.MustCompile(`^\\{0,31}"(?:\s|\\+[nrt])*,(?:\s|\\+[nrt])*\\{0,31}"`)
)

// longUser is the length from which a user of a URL without a password counts
// as a token whatever the scheme.
const longUser = 20

// PrivateKeys returns s without the private keys in PEM form that it holds.
// String does the same; a caller that splits a text into lines calls it before.
func PrivateKeys(s string) string {
	if !strings.Contains(s, "PRIVATE KEY") {
		return s
	}
	var b strings.Builder
	for {
		at := keyBegin.FindStringIndex(s)
		if at == nil {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:at[0]])
		b.WriteString(Redacted)
		s = s[at[1]:]
		window := s[:min(len(s), maxPrivateKey)]
		if end := keyEnd.FindStringIndex(window); end != nil {
			s = s[end[1]:]
		} else {
			s = s[len(keyLines.FindString(window)):]
		}
	}
}

func urlSecrets(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return urlUserinfo.ReplaceAllStringFunc(s, func(match string) string {
		m := urlUserinfo.FindStringSubmatch(match)
		scheme, user, password := m[1], m[2], m[3]
		web := strings.HasPrefix(strings.ToLower(scheme), "http")
		if web && portAndPath.MatchString(password) {
			return match // no user info: a host, a port and a path with an @
		}
		// https://<token>@host, https://<token>:x-oauth-basic@host
		alone := len(match) == len(scheme)+len("://")+len(user)+len("@") || password == ""
		if alone && strings.ContainsAny(user, "?#") {
			return match // a host and a query with an @
		}
		if user != "" && (len(user) >= longUser || web && alone) {
			return scheme + "://" + Redacted + "@"
		}
		if alone {
			return match
		}
		return scheme + "://" + user + ":" + Redacted + "@"
	})
}

// jsonSecrets replaces the string values of the members that name a
// credential, in a JSON text and in JSON texts inside of it.
func jsonSecrets(s string) string {
	var b strings.Builder
	for {
		at := jsonSecretKey.FindStringSubmatchIndex(s)
		if at == nil {
			if b.Len() == 0 {
				return s
			}
			b.WriteString(s)
			return b.String()
		}
		list, depth := at[2] >= 0, at[5]-at[4]
		for next := at[1]; next > 0; {
			b.WriteString(s[:next])
			b.WriteString(Redacted)
			s = s[next:]
			s = s[jsonStringEnd(s, depth):]
			next = 0
			if list {
				next = len(jsonNextString.FindString(s))
			}
		}
	}
}

// jsonStringEnd returns where the closing quote of a JSON string begins, with
// its backslashes. The opening one had n of them: 0, then 1, 3, 7 at each depth.
// More of them before a quote belong to the value, fewer end a text around it. A
// string that does not end goes to the end of its line.
func jsonStringEnd(s string, n int) int {
	run := 0
	for i := range len(s) {
		switch s[i] {
		case '\\':
			run++
			continue
		case '"':
			if run < n { // the end of a text around it: the value was cut
				return i - run
			}
			if run%(2*(n+1)) == n {
				return i - n
			}
			// Also such an end, but the cut value has backslashes before it.
			if rest := run % (n + 1); rest != n {
				return i - rest
			}
		case '\n':
			return i
		}
		run = 0
	}
	return len(s)
}
