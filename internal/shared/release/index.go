package release

import (
	"fmt"
	"time"
)

const (
	// MaxIndexBytes bounds channels/<channel>.json.
	MaxIndexBytes = 256 << 10
	// MaxIndexReleases bounds the release list of an index.
	MaxIndexReleases = 1024
	// MaxIndexValidity bounds expires_at − issued_at (SPEC-0012 D2).
	MaxIndexValidity = 30 * 24 * time.Hour
	// MaxIndexClockSkew is how far issued_at may lie after the local clock
	// (SPEC-0012 D48(2)): a wrong signer or client clock cannot push the
	// stored high-water mark further than this.
	MaxIndexClockSkew = 24 * time.Hour
)

// ChannelIndex is channels/<channel>.json (SPEC-0012 D2).
type ChannelIndex struct {
	Schema    int            `json:"schema"`
	Channel   string         `json:"channel"`
	Latest    string         `json:"latest"`
	Releases  []IndexRelease `json:"releases"`
	IssuedAt  time.Time      `json:"issued_at"`
	ExpiresAt time.Time      `json:"expires_at"`
}

// IndexRelease lists one release and the SHA-256 of its manifest.json.
type IndexRelease struct {
	Version        string `json:"version"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

// ParseChannelIndex parses and validates a channel index without checking
// any signature, expiry or stored state. Use Verifier.VerifyIndex for
// untrusted input.
func ParseChannelIndex(data []byte) (*ChannelIndex, error) {
	var idx ChannelIndex
	if err := decodeStrict(data, MaxIndexBytes, &idx); err != nil {
		return nil, err
	}
	if err := idx.validate(); err != nil {
		return nil, err
	}
	return &idx, nil
}

// Lookup returns the entry for version (compared by SemVer value).
func (idx *ChannelIndex) Lookup(version string) (IndexRelease, bool) {
	want, err := ParseVersion(version)
	if err != nil {
		return IndexRelease{}, false
	}
	for _, r := range idx.Releases {
		v, err := ParseVersion(r.Version)
		if err == nil && v.Compare(want) == 0 {
			return r, true
		}
	}
	return IndexRelease{}, false
}

func (idx *ChannelIndex) validate() error {
	if idx.Schema != 1 {
		return ErrUnsupportedSchema
	}
	if !validChannel(idx.Channel) {
		return malformed("channel must be stable or beta")
	}
	if idx.IssuedAt.IsZero() || idx.ExpiresAt.IsZero() {
		return malformed("issued_at and expires_at are required")
	}
	if !idx.ExpiresAt.After(idx.IssuedAt) {
		return malformed("expires_at must be after issued_at")
	}
	if idx.ExpiresAt.Sub(idx.IssuedAt) > MaxIndexValidity {
		return malformed("index validity exceeds 30 days")
	}
	if len(idx.Releases) == 0 {
		return malformed("no releases")
	}
	if len(idx.Releases) > MaxIndexReleases {
		return tooLarge("more than %d releases", MaxIndexReleases)
	}
	seen := make(map[string]struct{}, len(idx.Releases))
	for i, r := range idx.Releases {
		v, err := ParseVersion(r.Version)
		if err != nil {
			return fmt.Errorf("release %d: %w", i, err)
		}
		// String is canonical (no "v", no build metadata), so equal
		// precedence means equal strings.
		if _, dup := seen[v.String()]; dup {
			return malformed("release %d: duplicate version", i)
		}
		seen[v.String()] = struct{}{}
		if !validSHA256(r.ManifestSHA256) {
			return malformed("release %d: manifest_sha256 must be 64 lowercase hex digits", i)
		}
	}
	if _, ok := idx.Lookup(idx.Latest); !ok {
		return malformed("latest is not listed in releases")
	}
	return nil
}
