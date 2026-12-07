package release

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of SPEC-0012 D1 and D3.
const (
	// Product is the only accepted manifest product.
	Product = "halvo"
	// MaxManifestBytes bounds manifest.json.
	MaxManifestBytes = 1 << 20
	// MaxArtifactBytes bounds one artifact.
	MaxArtifactBytes = 512 << 20
	// MaxChangelogBytes bounds the plain-text changelog.
	MaxChangelogBytes = 64 << 10
	// MaxArtifacts bounds the artifact list.
	MaxArtifacts = 256

	maxNameBytes = 128
	maxURLBytes  = 512
)

// Channels.
const (
	ChannelStable = "stable"
	ChannelBeta   = "beta"
)

// Artifact kinds.
const (
	KindDeb    = "deb"
	KindBinary = "binary"
	KindImage  = "image"
	KindScript = "script"
	KindSBOM   = "sbom"
)

// Manifest is a release manifest (SPEC-0012 D1).
type Manifest struct {
	Schema          int        `json:"schema"`
	Product         string     `json:"product"`
	Version         string     `json:"version"`
	Channel         string     `json:"channel"`
	ReleasedAt      time.Time  `json:"released_at"`
	MinUpgradeFrom  string     `json:"min_upgrade_from"`
	ContractVersion string     `json:"contract_version"`
	Changelog       string     `json:"changelog"`
	Artifacts       []Artifact `json:"artifacts"`
}

// Artifact is one file of a release. URL is relative to the release base.
type Artifact struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Distro string `json:"distro,omitempty"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ParseManifest parses and validates manifest.json without checking any
// signature. Use Verifier.VerifyManifest for untrusted input.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := decodeStrict(data, MaxManifestBytes, &m); err != nil {
		return nil, err
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Debian packages of a release. One release lists both packages for every
// platform, so a client must select by package and never by kind and
// platform alone (the panel would otherwise install halvod or the daemon
// halvo, whichever the manifest lists first).
const (
	// PackagePanel is the panel package the update helper installs.
	PackagePanel = "halvo"
	// PackageDaemon is the daemon package halvod installs on itself.
	PackageDaemon = "halvod"
)

// FindPackage returns the .deb of package pkg for os and arch and, if
// distro is not empty, for that distro. Artifacts of another package never
// match (see IsPackage).
func (m *Manifest) FindPackage(pkg, os, arch, distro string) (Artifact, bool) {
	for _, a := range m.Artifacts {
		if a.Kind == KindDeb && a.OS == os && a.Arch == arch && (distro == "" || a.Distro == distro) && m.IsPackage(a, pkg) {
			return a, true
		}
	}
	return Artifact{}, false
}

// IsPackage reports whether a is the .deb of package pkg of this release.
// The package is read from the signed artifact name, which tools/release
// writes as <pkg>_<version>_<distro>_<arch>.deb (<pkg>_<version>_<arch>.deb
// for a distro-independent package): the name must carry exactly pkg, the
// manifest version and the artifact's own arch and, if present, distro.
func (m *Manifest) IsPackage(a Artifact, pkg string) bool {
	if a.Kind != KindDeb || pkg == "" || m.Version == "" || a.Arch == "" {
		return false
	}
	mid, ok := strings.CutPrefix(a.Name, pkg+"_"+m.Version+"_")
	if !ok {
		return false
	}
	if mid, ok = strings.CutSuffix(mid, a.Arch+".deb"); !ok {
		return false
	}
	return mid == "" || (a.Distro != "" && mid == a.Distro+"_")
}

// AllowsUpgradeFrom reports whether installed is at least min_upgrade_from
// (the D11 preflight item).
func (m *Manifest) AllowsUpgradeFrom(installed string) (bool, error) {
	inst, err := ParseVersion(installed)
	if err != nil {
		return false, err
	}
	minV, err := ParseVersion(m.MinUpgradeFrom)
	if err != nil {
		return false, err
	}
	return minV.Compare(inst) <= 0, nil
}

func (m *Manifest) validate() error {
	if m.Schema != 1 {
		return ErrUnsupportedSchema
	}
	if m.Product != Product {
		return fmt.Errorf("%w: product %q, expected %q", ErrMismatch, m.Product, Product)
	}
	ver, err := ParseVersion(m.Version)
	if err != nil {
		return err
	}
	if !validChannel(m.Channel) {
		return malformed("channel must be stable or beta")
	}
	if m.ReleasedAt.IsZero() {
		return malformed("released_at is missing")
	}
	minV, err := ParseVersion(m.MinUpgradeFrom)
	if err != nil {
		return fmt.Errorf("min_upgrade_from: %w", err)
	}
	if minV.Compare(ver) > 0 {
		return malformed("min_upgrade_from is newer than version")
	}
	if !validContractVersion(m.ContractVersion) {
		return malformed("contract_version must be v<major>.<minor>")
	}
	if len(m.Changelog) > MaxChangelogBytes {
		return tooLarge("changelog exceeds %d bytes", MaxChangelogBytes)
	}
	if !plainText(m.Changelog) {
		return malformed("changelog must be plain UTF-8 text")
	}
	if len(m.Artifacts) == 0 {
		return malformed("no artifacts")
	}
	if len(m.Artifacts) > MaxArtifacts {
		return tooLarge("more than %d artifacts", MaxArtifacts)
	}
	names := make(map[string]struct{}, len(m.Artifacts))
	urls := make(map[string]struct{}, len(m.Artifacts))
	for i, a := range m.Artifacts {
		if err := a.validate(); err != nil {
			return fmt.Errorf("artifact %d: %w", i, err)
		}
		if _, dup := names[a.Name]; dup {
			return malformed("artifact %d: duplicate name", i)
		}
		if _, dup := urls[a.URL]; dup {
			return malformed("artifact %d: duplicate url", i)
		}
		names[a.Name] = struct{}{}
		urls[a.URL] = struct{}{}
	}
	return nil
}

func (a Artifact) validate() error {
	if !validFileName(a.Name) {
		return malformed("invalid name")
	}
	switch a.Kind {
	case KindDeb, KindBinary, KindImage, KindScript, KindSBOM:
	default:
		return malformed("invalid kind")
	}
	if !validToken(a.OS, 32) || !validToken(a.Arch, 32) {
		return malformed("invalid os or arch")
	}
	if a.Distro != "" && !validToken(a.Distro, 64) {
		return malformed("invalid distro")
	}
	if !validRelativeURL(a.URL) {
		return malformed("url must be a relative path without dot segments")
	}
	if a.Size <= 0 {
		return malformed("size must be positive")
	}
	if a.Size > MaxArtifactBytes {
		return tooLarge("artifact exceeds %d bytes", MaxArtifactBytes)
	}
	if !validSHA256(a.SHA256) {
		return malformed("sha256 must be 64 lowercase hex digits")
	}
	return nil
}

func validChannel(c string) bool { return c == ChannelStable || c == ChannelBeta }

// validContractVersion accepts "v<major>.<minor>" (NodeLink contract).
func validContractVersion(s string) bool {
	rest, ok := strings.CutPrefix(s, "v")
	if !ok || len(s) > 16 {
		return false
	}
	maj, minr, ok := strings.Cut(rest, ".")
	if !ok {
		return false
	}
	_, ok1 := numericIdent(maj)
	_, ok2 := numericIdent(minr)
	return ok1 && ok2
}

// validFileName: [A-Za-z0-9][A-Za-z0-9._+-]*, no "..".
func validFileName(s string) bool {
	if s == "" || len(s) > maxNameBytes || strings.Contains(s, "..") || !alnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !alnum(c) && c != '.' && c != '_' && c != '+' && c != '-' {
			return false
		}
	}
	return true
}

// validToken: [a-z0-9][a-z0-9._-]* (os, arch, distro).
func validToken(s string, limit int) bool {
	if s == "" || len(s) > limit || !lowerAlnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !lowerAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// validRelativeURL accepts slash-separated segments of file-name bytes: no
// scheme, host, query, fragment, percent-encoding, backslash, leading slash
// or dot segment, so resolving it against the release base stays below it.
func validRelativeURL(s string) bool {
	if s == "" || len(s) > maxURLBytes {
		return false
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == "" || seg == "." || seg == ".." || !validFileName(seg) {
			return false
		}
	}
	return true
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// plainText: valid UTF-8 without control characters other than tab, LF, CR.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

func alnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func lowerAlnum(c byte) bool { return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' }
