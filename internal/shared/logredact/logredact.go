// Package logredact scrubs credentials from log records (S-13): the panel
// and the daemon process loggers run every attribute through one Redactor
// (GA-16).
package logredact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Redacted is the replacement text (the secret.Secret rendering).
const Redacted = secret.Redacted

// Bounds of the known-secret list.
const (
	// MinKnownSecret is the shortest known secret replaced literally;
	// shorter values would redact ordinary words.
	MinKnownSecret = 8
	// MaxKnownSecrets bounds the list (oldest dropped first).
	MaxKnownSecrets = 256
)

// The patterns of credentials that untyped foreign errors embed (S-13,
// D34): they run on every string the log handler writes, after the shapes of
// shapes.go.
var (
	// ?…token=…&… for every parameter name naming a credential.
	queryParam = regexp.MustCompile(`(?i)([?&;](?:[a-z0-9_.\-]*(?:token|secret|password|passwd|pwd|code|key|signature|sig|session|ticket|auth|credential)[a-z0-9_.\-]*)=)[^&#\s"'<>]*`)
	// password=… / token: … (libpq keyword DSNs, form bodies, headers).
	// The key may carry a prefix or suffix (smtp_password=, PGPASSWORD=,
	// client_token:, rv0093 F7).
	keyValue = regexp.MustCompile(`(?i)(\b[a-z0-9_.\-]*(?:password|passwd|passphrase|pwd|secret|token|api_?key)[a-z0-9_.\-]*\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;&"'<>]+)`)
	// Authorization: Bearer … / Basic … (8+ token characters).
	authScheme = regexp.MustCompile(`(?i)\b(bearer|basic|digest)\s+[A-Za-z0-9._~+/=\-]{8,}`)
	// An SMTP AUTH echo: AUTH PLAIN <base64>, AUTH LOGIN <base64>, …
	smtpAuth = regexp.MustCompile(`(?i)\b(AUTH\s+(?:PLAIN|LOGIN|XOAUTH2|OAUTHBEARER|CRAM-MD5))\s+\S+`)
	// Halvo opaque tokens (internal/shared/tokens, halvo_ prefix).
	halvoToken = regexp.MustCompile(`\bhalvo_[A-Za-z0-9_\-]{16,}`)
	// API keys in the format of another panel (internal/panel/auth, TASK-0614):
	// 48 characters, and so no ordinary word. Nothing is asked of the sign before
	// the prefix, which is an n where a line break is escaped.
	compatKey = regexp.MustCompile(`(?:ptlc|ptla|pacc|papp)_[A-Za-z0-9]{43}\b`)
	// JSON Web Tokens.
	jwt = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`)
	// Base64 words of 12+ characters; replaced only when they decode to a
	// SASL PLAIN response (a NUL-separated credential) or a known secret.
	base64Word = regexp.MustCompile(`[A-Za-z0-9+/]{12,}={0,2}`)
)

// secretKey is an attribute key whose plain string value is never written.
var secretKey = regexp.MustCompile(`(?i)^(?:password|passwd|passphrase|secret|client_secret|token|access_token|refresh_token|api_key|apikey|authorization|cookie|set-cookie|dsn|database_url|private_key)$`)

// Redactor scrubs credentials from log text (S-13): the patterns above
// and the literal values of known secrets (secret settings, the database
// password): Pin registers a value for the process's lifetime (the startup
// secrets), Add one that may be evicted after MaxKnownSecrets newer ones.
type Redactor struct {
	mu     sync.RWMutex
	pinned []string
	order  []string // added values, insertion order (eviction)
	known  []knownSecret
}

// knownSecret is a value with its precomputed forms (rv0093 F13): forms are
// the value itself, URL-escaped, and as it stands in JSON and in JSON inside
// JSON (a finished log line, TASK-0543), without repetitions.
type knownSecret struct {
	forms []string
	raw   []byte
}

func formsOf(v string) []string {
	forms := []string{v}
	inJSON := func(v string, html bool) string {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html) // slog does not, json.Marshal does
		if e.Encode(v) != nil {
			return v
		}
		return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(b.String(), "\n"), `"`), `"`)
	}
	plain, html := inJSON(v, false), inJSON(v, true)
	for _, f := range []string{url.QueryEscape(v), plain, html, inJSON(plain, false), inJSON(html, false)} {
		if !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	// The longest first: a value that ends with a backslash has two in JSON,
	// and one of them left behind would swallow the quote after it.
	slices.SortStableFunc(forms, func(a, b string) int { return len(b) - len(a) })
	return forms
}

// New returns an empty redactor.
func New() *Redactor { return &Redactor{} }

// Pin registers a known secret that is never evicted (rv0093 F6); values
// shorter than MinKnownSecret are ignored.
func (r *Redactor) Pin(s secret.Secret) { r.add(s, true) }

// Add registers a known secret; the oldest added (never a pinned) value is
// evicted beyond MaxKnownSecrets. Values shorter than MinKnownSecret are
// ignored.
func (r *Redactor) Add(s secret.Secret) { r.add(s, false) }

func (r *Redactor) add(s secret.Secret, pin bool) {
	if r == nil || s.IsZero() {
		return
	}
	v := s.Reveal()
	if len(v) < MinKnownSecret {
		return
	}
	r.mu.RLock()
	seen := slices.Contains(r.pinned, v) || (!pin && slices.Contains(r.order, v))
	r.mu.RUnlock()
	if seen {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if pin {
		if slices.Contains(r.pinned, v) {
			return
		}
		r.pinned = append(r.pinned, v)
		r.order = slices.DeleteFunc(r.order, func(k string) bool { return k == v })
	} else {
		if slices.Contains(r.pinned, v) || slices.Contains(r.order, v) {
			return
		}
		r.order = append(r.order, v)
		if len(r.order) > MaxKnownSecrets {
			r.order = r.order[1:]
		}
	}
	r.known = r.known[:0]
	for _, k := range append(slices.Clone(r.pinned), r.order...) {
		r.known = append(r.known, knownSecret{forms: formsOf(k), raw: []byte(k)})
	}
	sort.Slice(r.known, func(i, j int) bool { return len(r.known[i].raw) > len(r.known[j].raw) })
}

// String returns s with every credential replaced by [redacted].
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	if r != nil {
		r.mu.RLock()
		for _, k := range r.known {
			for _, f := range k.forms {
				s = strings.ReplaceAll(s, f, Redacted) // s itself without a match
			}
		}
		r.mu.RUnlock()
	}
	s = PrivateKeys(s)
	s = urlSecrets(s)
	s = queryParam.ReplaceAllString(s, "${1}"+Redacted)
	s = jsonSecrets(s)
	s = keyValue.ReplaceAllString(s, "${1}"+Redacted)
	s = authScheme.ReplaceAllString(s, "$1 "+Redacted)
	s = smtpAuth.ReplaceAllString(s, "$1 "+Redacted)
	s = halvoToken.ReplaceAllString(s, Redacted)
	s = compatKey.ReplaceAllString(s, Redacted)
	s = jwt.ReplaceAllString(s, Redacted)
	s = base64Word.ReplaceAllStringFunc(s, r.base64)
	return s
}

// base64 replaces a base64 word that decodes to a SASL PLAIN response or
// contains a known secret.
func (r *Redactor) base64(w string) string {
	raw, err := base64.StdEncoding.DecodeString(w)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(w, "=")); err != nil {
			return w
		}
	}
	if saslPlain(raw) {
		return Redacted
	}
	if r != nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
		for _, k := range r.known {
			if bytes.Contains(raw, k.raw) {
				return Redacted
			}
		}
	}
	return w
}

// saslPlain reports a SASL PLAIN response: authzid NUL authcid NUL passwd,
// printable UTF-8 apart from the two separators (RFC 4616).
func saslPlain(raw []byte) bool {
	parts := bytes.Split(raw, []byte{0})
	if len(parts) != 3 || len(parts[1]) == 0 || len(parts[2]) == 0 || !utf8.Valid(raw) {
		return false
	}
	for _, c := range string(raw) {
		if c != 0 && (c < 0x20 || c == 0x7f) {
			return false
		}
	}
	return true
}

// ReplaceAttr is the slog.HandlerOptions.ReplaceAttr of the redaction:
// slog calls it for every attribute, built-in ones (the message) and those
// inside groups included, before formatting. A string is scrubbed; a plain
// string under a credential key is replaced entirely; an error becomes its
// scrubbed text; any other value is kept unless its JSON text needs
// scrubbing, then it is written as that scrubbed text.
func (r *Redactor) ReplaceAttr(_ []string, a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	switch a.Value.Kind() {
	case slog.KindString:
		if secretKey.MatchString(a.Key) {
			return slog.String(a.Key, Redacted)
		}
		return slog.String(a.Key, r.String(a.Value.String()))
	case slog.KindAny:
		v := a.Value.Any()
		if secretKey.MatchString(a.Key) {
			return slog.String(a.Key, Redacted)
		}
		if err, ok := v.(error); ok {
			return slog.String(a.Key, r.String(err.Error()))
		}
		b, err := json.Marshal(v)
		if err != nil {
			return a
		}
		if s := r.String(string(b)); s != string(b) {
			return slog.String(a.Key, s)
		}
	}
	return a
}

// NewJSONHandler is a JSON handler at level whose every attribute passes
// the redaction of r (nil: none).
func NewJSONHandler(w io.Writer, level slog.Leveler, r *Redactor) slog.Handler {
	opts := &slog.HandlerOptions{Level: level}
	if r != nil {
		opts.ReplaceAttr = r.ReplaceAttr
	}
	return slog.NewJSONHandler(w, opts)
}
