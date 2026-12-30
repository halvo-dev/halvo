package core

import (
	"net/http"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The two path prefixes that Halvo shares with Pterodactyl and Pelican.
const (
	clientPrefix      = "/api/client"
	applicationPrefix = "/api/application"
)

// prefixes are the key prefixes by dialect (D1).
var prefixes = []struct {
	prefix  string
	dialect compat.Dialect
}{
	{"ptlc_", compat.Pterodactyl},
	{"ptla_", compat.Pterodactyl},
	{"pacc_", compat.Pelican},
	{"papp_", compat.Pelican},
}

// Presented is the key that a request presents. Key is zero when it is
// malformed, or when the request has more than one Authorization header.
type Presented struct {
	Dialect compat.Dialect
	Key     secret.Secret
}

// Detect says whether a request belongs to a dialect (D1). It reads the
// Authorization headers and nothing else: no cookie, no query, no body, no
// database. A bearer with the prefix of a compatible key always belongs to
// the dialect of that prefix, however malformed the rest is, so such a key
// never gets to a native handler.
func Detect(h http.Header) (Presented, bool) {
	values := h.Values("Authorization")
	for _, value := range values {
		token, ok := bearerToken(value)
		if !ok {
			continue
		}
		for _, p := range prefixes {
			if !strings.HasPrefix(token, p.prefix) {
				continue
			}
			presented := Presented{Dialect: p.dialect}
			if key := secret.New(token); len(values) == 1 {
				if _, ok := auth.ParseCompatKey(key); ok {
					presented.Key = key
				}
			}
			return presented, true
		}
	}
	return Presented{}, false
}

// bearerToken returns what follows the Bearer scheme, which is compared
// without case.
func bearerToken(value string) (string, bool) {
	const blank = " \t"
	value = strings.Trim(value, blank)
	const scheme = "Bearer"
	if len(value) <= len(scheme) || !strings.EqualFold(value[:len(scheme)], scheme) {
		return "", false
	}
	token := strings.TrimLeft(value[len(scheme):], blank)
	return token, len(token) < len(value)-len(scheme)
}

// Covers reports whether path is under one of the two shared prefixes.
func Covers(path string) bool {
	for _, prefix := range []string{clientPrefix, applicationPrefix} {
		if rest, ok := strings.CutPrefix(path, prefix); ok && (rest == "" || rest[0] == '/') {
			return true
		}
	}
	return false
}
