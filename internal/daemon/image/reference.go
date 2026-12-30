// Package image owns the trusted image set (SPEC-0002 D15, D33, D46): the
// strict reference grammar, normalization, prefix matching, the registry
// manifest check through safehttp and the serialized, size-checked pull.
package image

import (
	"errors"
	"regexp"
	"strings"
)

// ErrInvalidReference is a reference outside the grammar of egg validation
// rule 7.
var ErrInvalidReference = errors.New("image: invalid reference")

var (
	pathComponent = regexp.MustCompile(`^[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*$`)
	tagPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostPattern   = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*(:[0-9]{1,5})?$`)
)

// Reference is a parsed, normalized image reference.
type Reference struct {
	Registry   string // lowercase host[:port], default port removed
	Repository string // path below the registry, library/ made explicit
	Tag        string // empty when only a digest is given
	Digest     string // sha256:<hex> or empty
}

// Name is registry/repository.
func (r Reference) Name() string { return r.Registry + "/" + r.Repository }

// String is the normalized reference.
func (r Reference) String() string {
	s := r.Name()
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

// Pinned is the reference by its digest (repo@sha256:…), the only form the
// daemon pulls (D33).
func (r Reference) Pinned(digest string) string { return r.Name() + "@" + digest }

// Parse parses and normalizes a reference: `[registry/]path(:tag)?(@sha256:…)?`
// with a tag or a digest (egg validation rule 7, D46).
func Parse(ref string) (Reference, error) {
	if ref == "" || len(ref) > 255 || strings.ContainsAny(ref, " \t\r\n\x00") {
		return Reference{}, ErrInvalidReference
	}
	var r Reference
	rest := ref
	if at := strings.Index(rest, "@"); at >= 0 {
		r.Digest = rest[at+1:]
		rest = rest[:at]
		if !digestPattern.MatchString(r.Digest) {
			return Reference{}, ErrInvalidReference
		}
	}
	// A tag follows the last ':' after the last '/'.
	slash := strings.LastIndex(rest, "/")
	if colon := strings.LastIndex(rest, ":"); colon > slash {
		r.Tag = rest[colon+1:]
		rest = rest[:colon]
		if !tagPattern.MatchString(r.Tag) {
			return Reference{}, ErrInvalidReference
		}
	}
	if r.Tag == "" && r.Digest == "" {
		return Reference{}, ErrInvalidReference
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 1 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		if !hostPattern.MatchString(parts[0]) {
			return Reference{}, ErrInvalidReference
		}
		r.Registry = normalizeHost(parts[0])
		parts = parts[1:]
	} else {
		r.Registry = "docker.io"
	}
	for _, p := range parts {
		if !pathComponent.MatchString(p) {
			return Reference{}, ErrInvalidReference
		}
	}
	if r.Registry == "docker.io" && len(parts) == 1 {
		parts = append([]string{"library"}, parts...)
	}
	r.Repository = strings.Join(parts, "/")
	if len(r.String()) > 512 {
		return Reference{}, ErrInvalidReference
	}
	return r, nil
}

func normalizeHost(host string) string {
	host = strings.ToLower(host)
	host = strings.TrimSuffix(host, ":443")
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "docker.io"
	}
	return host
}

// ParsePrefix validates and normalizes an --allowed-image-prefix: it names
// its registry explicitly and ends with "/" (every repository below a
// namespace) or ":" (every tag of one repository).
func ParsePrefix(prefix string) (string, error) {
	if len(prefix) < 2 || len(prefix) > 255 {
		return "", ErrInvalidReference
	}
	sep := prefix[len(prefix)-1]
	if sep != '/' && sep != ':' {
		return "", ErrInvalidReference
	}
	body := prefix[:len(prefix)-1]
	parts := strings.Split(body, "/")
	if len(parts) < 2 || (!strings.ContainsAny(parts[0], ".:") && parts[0] != "localhost") || !hostPattern.MatchString(parts[0]) {
		return "", ErrInvalidReference
	}
	for _, p := range parts[1:] {
		if !pathComponent.MatchString(p) {
			return "", ErrInvalidReference
		}
	}
	return normalizeHost(parts[0]) + "/" + strings.Join(parts[1:], "/") + string(sep), nil
}

// DefaultPrefixes are the default pull prefixes of D46 and their owners. games
// and steamcmd are listed for the owners whose images eggs still use.
func DefaultPrefixes() []string {
	return []string{
		"ghcr.io/pterodactyl/yolks:", "ghcr.io/pterodactyl/installers:", // GitHub organization pterodactyl
		"ghcr.io/pterodactyl/games:", "ghcr.io/pterodactyl/steamcmd:",
		"ghcr.io/parkervcp/yolks:", "ghcr.io/parkervcp/installers:", // GitHub user parkervcp
		"ghcr.io/parkervcp/games:", "ghcr.io/parkervcp/steamcmd:",
		"ghcr.io/ptero-eggs/yolks:", "ghcr.io/ptero-eggs/installers:", // GitHub organization ptero-eggs
		"ghcr.io/pelican-eggs/yolks:", "ghcr.io/pelican-eggs/installers:", // GitHub organization pelican-eggs
		"ghcr.io/pelican-eggs/games:", "ghcr.io/pelican-eggs/steamcmd:",
		"docker.io/library/eclipse-temurin:", // Docker Official Image, for the Forge egg of an older Pterodactyl (TASK-0735)
	}
}

// Set is the trusted image set: exact, local-only images and pull prefixes.
type Set struct {
	exact    map[string]bool // normalized exact references
	prefixes []string        // normalized prefixes
}

// NewSet validates and normalizes the configured images and prefixes.
func NewSet(exact, prefixes []string) (*Set, error) {
	s := &Set{exact: map[string]bool{}}
	for _, e := range exact {
		r, err := Parse(e)
		if err != nil {
			return nil, err
		}
		s.exact[r.String()] = true
	}
	for _, p := range prefixes {
		n, err := ParsePrefix(p)
		if err != nil {
			return nil, err
		}
		s.prefixes = append(s.prefixes, n)
	}
	return s, nil
}

// Decision is how a trusted reference is obtained.
type Decision int

const (
	// NotAllowed is outside the trusted set (image_not_allowed).
	NotAllowed Decision = iota
	// LocalOnly is an exact image: it is run only if present, never pulled.
	LocalOnly
	// Pullable matches a prefix: it may be pulled by its checked digest.
	Pullable
)

// Decide classifies a reference against the set. A reference with a tag and
// a digest is checked by its repository and pulled by the digest (D46).
func (s *Set) Decide(ref string) (Reference, Decision) {
	r, err := Parse(ref)
	if err != nil {
		return Reference{}, NotAllowed
	}
	// SPEC-0013 D4 (review F9): the macvlan netns holder is imported by the
	// daemon itself; no configured or pulled image may take its name.
	if r.Repository == ReservedHolderRepository {
		return r, NotAllowed
	}
	if s.exact[r.String()] {
		return r, LocalOnly
	}
	name := r.Name()
	for _, p := range s.prefixes {
		if strings.HasPrefix(name+":", p) || strings.HasPrefix(name+"/", p) {
			return r, Pullable
		}
	}
	return r, NotAllowed
}

// ReservedHolderRepository is the macvlan netns holder's repository
// (halvo/netns-holder, SPEC-0013 D4), never allowed as a server, installer
// or pulled image.
const ReservedHolderRepository = "halvo/netns-holder"

// Allowed reports whether a reference is in the trusted set.
func (s *Set) Allowed(ref string) bool {
	_, d := s.Decide(ref)
	return d != NotAllowed
}
