package release

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// Verifier checks channel indexes, manifests and artifacts against a fixed
// set of trusted public keys. It is safe for concurrent use.
type Verifier struct {
	keys []PublicKey
	now  func() time.Time
}

// Option configures a Verifier.
type Option func(*Verifier)

// WithClock sets the clock used for index expiry (default time.Now).
func WithClock(now func() time.Time) Option {
	return func(v *Verifier) { v.now = now }
}

// NewBuiltinVerifier returns a verifier for the built-in key slots
// (BuiltinKeys). Production code uses only this constructor. With both slots
// empty it returns ErrKeysMissing (release_keys_missing, SPEC-0012 D4).
func NewBuiltinVerifier(opts ...Option) (*Verifier, error) {
	return NewVerifier(BuiltinKeys[:], opts...)
}

// NewVerifier returns a verifier for keys; empty slots are ignored and
// ErrKeysMissing is returned when no key remains. Keys reach a binary only
// as compiled Go values, never through configuration or linker flags; tests
// of callers use it with keys they generate (internal/shared/release/
// releasetest).
func NewVerifier(keys []PublicKey, opts ...Option) (*Verifier, error) {
	v := &Verifier{now: time.Now}
	for _, k := range keys {
		if !k.IsZero() {
			v.keys = append(v.keys, k)
		}
	}
	if len(v.keys) == 0 {
		return nil, ErrKeysMissing
	}
	for _, o := range opts {
		o(v)
	}
	return v, nil
}

// KeyIDs returns the IDs of the verifier's keys.
func (v *Verifier) KeyIDs() []KeyID {
	ids := make([]KeyID, len(v.keys))
	for i, k := range v.keys {
		ids[i] = k.id
	}
	return ids
}

// checkSigned verifies that at least one signature in sigs is a valid
// prehashed minisign signature over data from one of the verifier's keys.
func (v *Verifier) checkSigned(data, sigs []byte) (KeyID, error) {
	parsed, err := ParseSignatures(sigs)
	if err != nil {
		return KeyID{}, fmt.Errorf("%w: %w", ErrSignatureInvalid, err)
	}
	return verifyAny(v.keys, data, parsed)
}

// VerifySigned verifies a detached "<file>.sigs" document over arbitrary
// bytes, such as the signed egg index (SPEC-0012 D24, D3): data must be at
// most maxBytes long, sigs is bounded by MaxSigsBytes and parsed strictly,
// and one valid prehashed minisign signature (with a valid global signature)
// from one of the verifier's keys must cover data. Legacy "Ed" signatures are
// refused. It returns the ID of the accepted key and the same errors as
// VerifyIndex and VerifyManifest (ErrTooLarge, ErrSignatureInvalid joined to
// the per-signature reason). It checks the signature only; the caller
// parses data afterwards and never before.
func (v *Verifier) VerifySigned(data, sigs []byte, maxBytes int) (KeyID, error) {
	if maxBytes <= 0 {
		return KeyID{}, errors.New("release: VerifySigned needs a positive maxBytes")
	}
	if len(data) > maxBytes {
		return KeyID{}, tooLarge("signed document exceeds %d bytes", maxBytes)
	}
	return v.checkSigned(data, sigs)
}

// IndexCheck is what the caller expects of a channel index.
type IndexCheck struct {
	// Channel is the configured channel (update.channel).
	Channel string
	// LastIssuedAt is the issued_at of the last accepted index of Channel
	// from the state file (IndexState.LastIssuedAt); zero before the first.
	LastIssuedAt time.Time
}

// VerifiedIndex is a channel index that passed VerifyIndex. Only VerifyIndex
// creates one, so VerifyManifest cannot be handed an unverified index.
type VerifiedIndex struct {
	idx    ChannelIndex
	keyID  KeyID
	digest string
}

// Index returns a copy of the verified index.
func (vi *VerifiedIndex) Index() ChannelIndex {
	c := vi.idx
	c.Releases = slices.Clone(vi.idx.Releases)
	return c
}

// KeyID returns the ID of the key whose signature was accepted.
func (vi *VerifiedIndex) KeyID() KeyID { return vi.keyID }

// SHA256 returns the hex SHA-256 of the index bytes.
func (vi *VerifiedIndex) SHA256() string { return vi.digest }

// VerifyIndex verifies channels/<channel>.json and its .sigs document: size,
// signature, schema, channel = want.Channel, not expired, issued_at at most
// MaxIndexClockSkew after the local clock, and issued_at not older than
// want.LastIssuedAt (SPEC-0012 D2, D38(8), D48). The caller records the
// accepted index with StateFile.Record before trusting it further.
func (v *Verifier) VerifyIndex(data, sigs []byte, want IndexCheck) (*VerifiedIndex, error) {
	if !validChannel(want.Channel) {
		return nil, fmt.Errorf("%w: configured channel %q", ErrMismatch, want.Channel)
	}
	if len(data) > MaxIndexBytes {
		return nil, tooLarge("index exceeds %d bytes", MaxIndexBytes)
	}
	keyID, err := v.checkSigned(data, sigs)
	if err != nil {
		return nil, err
	}
	idx, err := ParseChannelIndex(data)
	if err != nil {
		return nil, err
	}
	if idx.Channel != want.Channel {
		return nil, fmt.Errorf("%w: index channel %q, configured %q", ErrMismatch, idx.Channel, want.Channel)
	}
	now := v.now()
	if !now.Before(idx.ExpiresAt) {
		return nil, fmt.Errorf("%w: expired at %s", ErrIndexExpired, idx.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if idx.IssuedAt.After(now.Add(MaxIndexClockSkew)) {
		return nil, fmt.Errorf("%w: issued %s, local clock %s", ErrIndexFromFuture,
			idx.IssuedAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if idx.IssuedAt.Before(want.LastIssuedAt) {
		return nil, fmt.Errorf("%w: issued %s, last accepted %s", ErrIndexRollback,
			idx.IssuedAt.UTC().Format(time.RFC3339), want.LastIssuedAt.UTC().Format(time.RFC3339))
	}
	sum := sha256.Sum256(data)
	return &VerifiedIndex{idx: *idx, keyID: keyID, digest: hex.EncodeToString(sum[:])}, nil
}

// CheckIndexFresh returns ErrIndexExpired once the verified index has reached
// its expires_at on the verifier's clock. VerifyManifest calls it; callers
// call it again immediately before installing (SPEC-0012 D48(1)), because a
// download can cross the deadline.
func (v *Verifier) CheckIndexFresh(idx *VerifiedIndex) error {
	if idx == nil {
		return errors.New("release: CheckIndexFresh needs a verified index")
	}
	if !v.now().Before(idx.idx.ExpiresAt) {
		return fmt.Errorf("%w: expired at %s", ErrIndexExpired, idx.idx.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// ManifestCheck is what the caller expects of a manifest.
type ManifestCheck struct {
	// Version is the requested version (the only value that crosses the
	// privilege boundary, SPEC-0012 D10).
	Version string
	// Installed is the currently installed version.
	Installed string
	// AllowDowngrade permits version ≤ installed; only `halvo update
	// rollback` sets it (SPEC-0012 D3, D12).
	AllowDowngrade bool
}

// VerifyManifest verifies manifest.json and its .sigs document against a
// verified index: size, signature, SHA-256 listed in the index for the
// requested version, product, channel = index channel, manifest version =
// index entry = requested version, no downgrade, and the index not expired
// on the current clock (SPEC-0012 D1–D3, D38(8), D48(1)); a retained
// VerifiedIndex never authorizes a manifest after its deadline.
func (v *Verifier) VerifyManifest(data, sigs []byte, idx *VerifiedIndex, want ManifestCheck) (*Manifest, error) {
	if idx == nil {
		return nil, errors.New("release: VerifyManifest needs a verified index")
	}
	if err := v.CheckIndexFresh(idx); err != nil {
		return nil, err
	}
	reqV, err := ParseVersion(want.Version)
	if err != nil {
		return nil, fmt.Errorf("requested version: %w", err)
	}
	instV, err := ParseVersion(want.Installed)
	if err != nil {
		return nil, fmt.Errorf("installed version: %w", err)
	}
	m, err := v.verifyManifestBytes(data, sigs)
	if err != nil {
		return nil, err
	}
	entry, ok := idx.idx.Lookup(want.Version)
	if !ok {
		return nil, fmt.Errorf("%w: version %s", ErrNotInIndex, reqV)
	}
	sum := sha256.Sum256(data)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(entry.ManifestSHA256)) != 1 {
		return nil, fmt.Errorf("%w: SHA-256 differs from the index entry for %s", ErrNotInIndex, reqV)
	}
	if m.Channel != idx.idx.Channel {
		return nil, fmt.Errorf("%w: manifest channel %q, index channel %q", ErrMismatch, m.Channel, idx.idx.Channel)
	}
	mV, _ := ParseVersion(m.Version) // validated by ParseManifest
	if mV.Compare(reqV) != 0 {
		return nil, fmt.Errorf("%w: manifest version %s, requested %s", ErrMismatch, mV, reqV)
	}
	if !want.AllowDowngrade && mV.Compare(instV) <= 0 {
		return nil, fmt.Errorf("%w: %s is not newer than installed %s", ErrDowngrade, mV, instV)
	}
	return m, nil
}

// VerifyCachedManifest re-verifies a stored manifest without an index: size,
// signature, schema and version. It exists only for the rollback path, which
// re-checks the cached previous package against the SHA-256 in the stored
// signed manifest (SPEC-0012 D29); updates always use VerifyManifest.
func (v *Verifier) VerifyCachedManifest(data, sigs []byte, version string) (*Manifest, error) {
	want, err := ParseVersion(version)
	if err != nil {
		return nil, fmt.Errorf("cached version: %w", err)
	}
	m, err := v.verifyManifestBytes(data, sigs)
	if err != nil {
		return nil, err
	}
	mV, _ := ParseVersion(m.Version) // validated by ParseManifest
	if mV.Compare(want) != 0 {
		return nil, fmt.Errorf("%w: manifest version %s, expected %s", ErrMismatch, mV, want)
	}
	return m, nil
}

func (v *Verifier) verifyManifestBytes(data, sigs []byte) (*Manifest, error) {
	if len(data) > MaxManifestBytes {
		return nil, tooLarge("manifest exceeds %d bytes", MaxManifestBytes)
	}
	if _, err := v.checkSigned(data, sigs); err != nil {
		return nil, err
	}
	return ParseManifest(data)
}

// VerifyArtifact reads r to its end (at most a.Size+1 bytes) and checks its
// length and SHA-256 against the manifest entry a. The caller verifies the
// copy it installs from, never a path reopened by name (SPEC-0012 D29).
func VerifyArtifact(r io.Reader, a Artifact) error {
	if err := a.validate(); err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, a.Size+1))
	if err != nil {
		return fmt.Errorf("release: read artifact: %w", err)
	}
	if n != a.Size {
		return fmt.Errorf("%w: %s", ErrArtifactSize, a.Name)
	}
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h.Sum(nil))), []byte(a.SHA256)) != 1 {
		return fmt.Errorf("%w: %s", ErrArtifactDigest, a.Name)
	}
	return nil
}
