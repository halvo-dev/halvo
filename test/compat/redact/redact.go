// Package redact replaces credentials, tokens, host names, addresses and
// mail addresses in recorded API fixtures with fixed placeholders, and finds
// values that must never be in one (S-13, SPEC-0016 D35, TASK-0617).
//
// The rules are deterministic: the same input gives the same output and the
// same log. The invented names of the recording stack (example.com and the
// documentation address ranges) stay as they are.
package redact

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Finding is one value a rule matched, as a place, never as the value.
type Finding struct {
	Rule string `json:"rule"`
	// Path is the place in the JSON document, such as response.body.token.
	Path string `json:"path"`
}

// placeholder of the rules; RED is part of each one, so a second run leaves
// them alone.
const (
	phPassword = "REDACTED_PASSWORD"
	phToken    = "REDACTED_TOKEN"
	phKey      = "REDACTED_KEY"
	phJWT      = "REDACTED_JWT"
	phEmail    = "redacted@example.com"
	phHost     = "redacted.example.com"
	phIPv4     = "192.0.2.254"
	phIPv6     = "2001:db8::254"
)

// secretKeys are JSON object keys whose string value is a credential in any
// answer of the two panels.
var secretKeys = map[string]string{
	"password":              phPassword,
	"password_confirmation": phPassword,
	"current_password":      phPassword,
	"token":                 phToken,
	"token_id":              phToken,
	"daemon_token":          phToken,
	"daemon_token_id":       phToken,
	"secret":                phToken,
	"secret_token":          phToken,
	"api_key":               phKey,
	"authorization":         "Bearer " + phKey,
}

var (
	jwtRE = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)
	// ptlc_/ptla_ are Pterodactyl keys, pacc_/papp_/peli_ Pelican keys.
	keyRE    = regexp.MustCompile(`\b(ptl[ca]|pacc|papp|peli)_[A-Za-z0-9]{4,}`)
	bearerRE = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/|=-]{8,}`)
	pemRE    = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)
	appKeyRE = regexp.MustCompile(`\bbase64:[A-Za-z0-9+/]{40,}={0,2}`)
	// Credentials in a query string or in the userinfo part of a URL.
	queryRE    = regexp.MustCompile(`(?i)([?&](?:token|signature|key|secret|password)=)([^&\s"']+)`)
	userinfoRE = regexp.MustCompile(`(://)[^/@\s"']+:[^/@\s"']+@`)
	emailRE    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	urlHostRE  = regexp.MustCompile(`([a-z][a-z0-9+.-]*://)([^/\s"'?#<>\\]+)`)
	ipv4RE     = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	ipv6RE     = regexp.MustCompile(`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}`)
	// A name with one of these endings is a host name, not a file name or a
	// template value such as server.host.
	hostRE = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+` +
		`(?:com|net|org|dev|io|de|eu|app|cloud|gg|me|info|biz|xyz|online|site|tech|local|internal|lan)\b`)
)

// publicHosts may stay in a fixture: public registries and schema hosts
// that the panels print for everyone.
var publicHosts = []string{
	"ghcr.io", "docker.io", "quay.io", "github.com", "raw.githubusercontent.com", "discord.com",
	"gravatar.com", "www.gravatar.com",
}

// fieldNames look like host names, but are fields of a request.
var fieldNames = []string{"limits.io"}

var keepNets = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("0.0.0.0/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("::/128"),
}

func hostAllowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || slices.Contains(publicHosts, host) {
		return true
	}
	for _, d := range []string{"example.com", "example.net", "example.org"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func ipAllowed(s string) (allowed, valid bool) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return true, false
	}
	return slices.ContainsFunc(keepNets, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) }), true
}

// Text redacts one string and names the rules that matched.
func Text(s string) (string, []string) {
	var rules []string
	apply := func(rule string, re *regexp.Regexp, f func(string) string) {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			r := f(m)
			if r != m {
				rules = append(rules, rule)
			}
			return r
		})
	}
	fixed := func(p string) func(string) string { return func(string) string { return p } }

	apply("private-key", pemRE, fixed(phKey))
	apply("app-key", appKeyRE, fixed(phKey))
	apply("jwt", jwtRE, fixed(phJWT))
	apply("api-key", keyRE, fixed(phKey))
	apply("bearer", bearerRE, func(m string) string {
		if strings.HasSuffix(m, phKey) {
			return m
		}
		return "Bearer " + phKey
	})
	apply("url-credential", queryRE, func(m string) string {
		name, v, _ := strings.Cut(m, "=")
		if strings.HasPrefix(v, "REDACTED_") {
			return m
		}
		return name + "=" + phToken
	})
	apply("url-credential", userinfoRE, fixed("://"))
	apply("email", emailRE, func(m string) string {
		_, host, _ := strings.Cut(m, "@")
		if hostAllowed(host) {
			return m
		}
		return phEmail
	})
	apply("host", urlHostRE, func(m string) string {
		scheme, rest, _ := strings.Cut(m, "://")
		host, port := rest, ""
		if i := strings.LastIndex(rest, ":"); i >= 0 && !strings.HasSuffix(rest, "]") {
			host, port = rest[:i], rest[i:]
		}
		bare := strings.Trim(host, "[]")
		if allowed, valid := ipAllowed(bare); valid {
			if allowed {
				return m
			}
			return scheme + "://" + phIPv4 + port
		}
		if hostAllowed(host) || strings.ContainsAny(host, "{}$") {
			return m
		}
		return scheme + "://" + phHost + port
	})
	apply("host", hostRE, func(m string) string {
		if hostAllowed(m) || slices.Contains(fieldNames, m) {
			return m
		}
		return phHost
	})
	apply("ip", ipv4RE, func(m string) string {
		if allowed, _ := ipAllowed(m); allowed {
			return m
		}
		return phIPv4
	})
	apply("ip", ipv6RE, func(m string) string {
		if allowed, _ := ipAllowed(m); allowed {
			return m
		}
		return phIPv6
	})
	return s, rules
}

// Value redacts a decoded JSON value in place of its strings and returns the
// new value with the log of what it replaced.
func Value(v any) (any, []Finding) {
	var log []Finding
	return walk(v, "", "", &log), log
}

func walk(v any, path, key string, log *[]Finding) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			// A key can carry a value too (headers of a webhook, a
			// map by address).
			name, rules := Text(k)
			for _, r := range rules {
				*log = append(*log, Finding{Rule: r, Path: join(path, "(key)")})
			}
			out[name] = walk(v[k], join(path, name), k, log)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = walk(e, fmt.Sprintf("%s[%d]", path, i), key, log)
		}
		return out
	case string:
		if ph, ok := secretKeys[strings.ToLower(key)]; ok && v != "" {
			if v != ph && !strings.HasPrefix(v, "REDACTED_") {
				*log = append(*log, Finding{Rule: "secret-field", Path: path})
				return ph
			}
			return v
		}
		s, rules := Text(v)
		for _, r := range rules {
			*log = append(*log, Finding{Rule: r, Path: path})
		}
		return s
	default:
		return v
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// Decode reads one JSON document and keeps every number as it was written.
func Decode(data []byte) (any, error) {
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode fixture: %w", err)
	}
	return v, nil
}

// Encode writes a fixture: sorted keys, two spaces, no HTML escaping.
func Encode(v any) ([]byte, error) {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return nil, fmt.Errorf("encode fixture: %w", err)
	}
	return []byte(b.String()), nil
}

// Check lists what a finished fixture must not contain: everything Value
// would still replace. An empty list means the fixture may be committed.
func Check(data []byte) ([]Finding, error) {
	v, err := Decode(data)
	if err != nil {
		return nil, err
	}
	_, log := Value(v)
	return log, nil
}
