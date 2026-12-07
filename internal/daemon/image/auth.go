package image

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"

	"github.com/halvo/halvo/internal/shared/envfile"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Limits of the registry auth file (SPEC-0014 D53, S-07).
const (
	MaxAuthBytes   = 64 << 10
	MaxAuthEntries = 64
)

// ErrAuthFile matches every refusal of ParseAuth.
var ErrAuthFile = errors.New("image: invalid registry auth file")

// Credential is one registry login (D18, D53). The password is a Secret, so
// a Credential never renders it (S-13).
type Credential struct {
	// Prefix is the normalized prefix: host[/path] followed by "/".
	Prefix   string
	Username string
	Password secret.Secret
}

// LogValue implements slog.LogValuer: prefix and user only.
func (c Credential) LogValue() slog.Value {
	return slog.GroupValue(slog.String("prefix", c.Prefix), slog.String("username", c.Username))
}

// Auth is the node's registry credentials: node-side only, the panel never
// sees them (D18). The longest matching prefix wins.
type Auth struct {
	entries []Credential // longest prefix first
}

// String implements fmt.Stringer: the number of entries only.
func (a *Auth) String() string { return fmt.Sprintf("registry auth (%d entries)", a.Len()) }

// LogValue implements slog.LogValuer like String.
func (a *Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Len is the number of credentials.
func (a *Auth) Len() int {
	if a == nil {
		return 0
	}
	return len(a.entries)
}

// Lookup returns the credential of the longest prefix that covers ref's
// repository on a path boundary ("ghcr.io/org" covers ghcr.io/org/x, not
// ghcr.io/organization/x). A nil Auth has none.
func (a *Auth) Lookup(ref Reference) (Credential, bool) {
	if a == nil {
		return Credential{}, false
	}
	name := ref.Name() + "/"
	for _, c := range a.entries {
		if strings.HasPrefix(name, c.Prefix) {
			return c, true
		}
	}
	return Credential{}, false
}

// Login returns the registry's login for ref (the longest prefix of its
// Auth). The Puller asks its checker for the login it hands to the engine,
// so the manifest check and the pull always use the same one (review N2).
func (r Registry) Login(ref Reference) (Credential, bool) { return r.Auth.Lookup(ref) }

// LoadAuth reads the registry auth file named by ref (a clean absolute path
// or credential:<name>, SPEC-0014 D5) with the secret file checks of D43
// and parses it (ParseAuth).
func LoadAuth(ref, credentialsDir string) (*Auth, error) {
	s, err := envfile.ReadSecret(ref, credentialsDir, MaxAuthBytes)
	if err != nil {
		return nil, err
	}
	data := s.RevealBytes()
	defer clear(data)
	return ParseAuth(data)
}

// ParseAuth parses a Docker-config-format credentials file strictly (D53):
// exactly {"auths": {"<prefix>": {"auth": "<base64 user:password>"}}}, at
// most MaxAuthBytes and MaxAuthEntries, no other key at any level, no
// duplicate prefix, no trailing data. A prefix is host[:port][/path] without
// a scheme. Errors name the prefix, never the credential.
func ParseAuth(data []byte) (*Auth, error) {
	if len(data) > MaxAuthBytes {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrAuthFile, MaxAuthBytes)
	}
	// {"auths": {prefix: {"auth": …}}} nests three levels; strictjson
	// refuses invalid UTF-8, lone surrogates and duplicate names.
	dec, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: 3})
	if err != nil {
		return nil, fmt.Errorf("%w: malformed JSON", ErrAuthFile)
	}
	if err := delim(dec, '{'); err != nil {
		return nil, err
	}
	a := &Auth{}
	seenAuths := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil || key != "auths" || seenAuths {
			return nil, fmt.Errorf("%w: the only top-level key is \"auths\"", ErrAuthFile)
		}
		seenAuths = true
		if err = delim(dec, '{'); err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			raw, ok := tok.(string)
			if err != nil || !ok {
				return nil, fmt.Errorf("%w: malformed auths", ErrAuthFile)
			}
			prefix, err := normalizeAuthPrefix(raw)
			if err != nil {
				return nil, err
			}
			if seen[prefix] {
				return nil, fmt.Errorf("%w: duplicate prefix %q", ErrAuthFile, raw)
			}
			if len(a.entries) == MaxAuthEntries {
				return nil, fmt.Errorf("%w: more than %d entries", ErrAuthFile, MaxAuthEntries)
			}
			seen[prefix] = true
			auth, err := authEntry(dec)
			if err != nil {
				return nil, fmt.Errorf("%w: entry %q: exactly one \"auth\" string is allowed", ErrAuthFile, raw)
			}
			c, err := credential(prefix, auth)
			if err != nil {
				return nil, fmt.Errorf("%w: entry %q: %w", ErrAuthFile, raw, err)
			}
			a.entries = append(a.entries, c)
		}
		if err = delim(dec, '}'); err != nil {
			return nil, err
		}
	}
	if err := delim(dec, '}'); err != nil {
		return nil, err
	}
	if !seenAuths {
		return nil, fmt.Errorf("%w: missing \"auths\"", ErrAuthFile)
	}
	if err := dec.End(); err != nil {
		return nil, fmt.Errorf("%w: trailing data", ErrAuthFile)
	}
	slices.SortStableFunc(a.entries, func(x, y Credential) int { return len(y.Prefix) - len(x.Prefix) })
	return a, nil
}

// authEntry reads {"auth": "<string>"} token by token: the key matches
// case-sensitively and only once, unlike encoding/json's struct decoding
// (review L1).
func authEntry(dec *strictjson.Decoder) (secret.Secret, error) {
	if err := delim(dec, '{'); err != nil {
		return secret.Secret{}, err
	}
	key, err := dec.Token()
	if err != nil || key != "auth" {
		return secret.Secret{}, ErrAuthFile
	}
	tok, err := dec.Token()
	value, ok := tok.(string)
	if err != nil || !ok {
		return secret.Secret{}, ErrAuthFile
	}
	s := secret.New(value)
	if err = delim(dec, '}'); err != nil {
		return secret.Secret{}, err
	}
	return s, nil
}

func delim(dec *strictjson.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil || tok != want {
		return fmt.Errorf("%w: malformed JSON", ErrAuthFile)
	}
	return nil
}

// normalizeAuthPrefix normalizes host[:port][/path][/] like a reference
// (lower-case host, :443 and the Docker Hub aliases folded) and returns it
// with a trailing "/".
func normalizeAuthPrefix(p string) (string, error) {
	bad := fmt.Errorf("%w: prefix %q is not host[:port][/path] without a scheme", ErrAuthFile, p)
	if len(p) == 0 || len(p) > 255 || strings.Contains(p, "://") {
		return "", bad
	}
	parts := strings.Split(strings.TrimSuffix(p, "/"), "/")
	if !hostPattern.MatchString(parts[0]) {
		return "", bad
	}
	for _, c := range parts[1:] {
		if !pathComponent.MatchString(c) {
			return "", bad
		}
	}
	parts[0] = normalizeHost(parts[0])
	// Docker Hub: "docker.io/nginx" could mean the official image (which
	// references name docker.io/library/nginx) or the organization nginx;
	// the operator must say which (review L2).
	if parts[0] == "docker.io" && len(parts) == 2 && !strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("%w: prefix %q is ambiguous; write docker.io/library/%s for the official image or docker.io/%s/ for the organization", ErrAuthFile, p, parts[1], parts[1])
	}
	return strings.Join(parts, "/") + "/", nil
}

func credential(prefix string, auth secret.Secret) (Credential, error) {
	enc := auth.RevealBytes()
	defer clear(enc)
	raw := make([]byte, base64.StdEncoding.DecodedLen(len(enc)))
	defer clear(raw)
	n, err := base64.StdEncoding.Decode(raw, enc)
	if err != nil {
		return Credential{}, errors.New("auth is not base64")
	}
	user, pass, ok := bytes.Cut(raw[:n], []byte(":"))
	if !ok || len(user) == 0 || len(pass) == 0 || !utf8.Valid(raw[:n]) || bytes.ContainsFunc(raw[:n], func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return Credential{}, errors.New("auth must be base64 of user:password")
	}
	return Credential{Prefix: prefix, Username: string(user), Password: secret.FromBytes(pass)}, nil
}
