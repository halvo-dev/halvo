// Package releasetest signs release fixtures with throwaway minisign keys
// generated in memory, for the tests of internal/shared/release and its
// callers (SPEC-0012 AC-02, ADR-0024). It never reads, writes or derives a
// production key; private keys exist only in the test process.
package releasetest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/blake2b"

	"github.com/halvo/halvo/internal/shared/release"
)

// Key is a throwaway minisign key pair.
type Key struct {
	id   [8]byte
	priv ed25519.PrivateKey
	pub  release.PublicKey
}

// NewKey generates a random key pair.
func NewKey(t testing.TB) *Key {
	t.Helper()
	var seed [ed25519.SeedSize]byte
	var id [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		t.Fatalf("releasetest: seed: %v", err)
	}
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("releasetest: key id: %v", err)
	}
	return NewKeyFromSeed(seed, id)
}

// NewKeyFromSeed derives a deterministic key pair (fuzz seeds, fixed
// vectors generated in tests).
func NewKeyFromSeed(seed [ed25519.SeedSize]byte, id [8]byte) *Key {
	priv := ed25519.NewKeyFromSeed(seed[:])
	k := &Key{id: id, priv: priv}
	line := base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), id[:]...), priv.Public().(ed25519.PublicKey)...))
	pub, err := release.ParsePublicKey(line)
	if err != nil {
		panic(fmt.Sprintf("releasetest: own public key does not parse: %v", err))
	}
	k.pub = pub
	return k
}

// PublicKey returns the parsed public key.
func (k *Key) PublicKey() release.PublicKey { return k.pub }

// PublicKeyFile returns the public key as minisign writes it.
func (k *Key) PublicKeyFile() string {
	return fmt.Sprintf("untrusted comment: minisign public key %s\n%s\n", k.pub.KeyID(), k.pub.String())
}

// KeyIDString returns the key ID as minisign prints it.
func (k *Key) KeyIDString() string { return k.pub.KeyID().String() }

// SigEntry is one entry of a "<file>.sigs" document.
type SigEntry struct {
	Alg             string `json:"alg"`
	KeyID           string `json:"key_id"`
	Signature       string `json:"signature"`
	TrustedComment  string `json:"trusted_comment"`
	GlobalSignature string `json:"global_signature"`
}

// Entry signs msg prehashed ("ED") with trusted comment tc.
func (k *Key) Entry(msg []byte, tc string) SigEntry {
	h := blake2b.Sum512(msg)
	return k.entry("ED", h[:], tc)
}

// LegacyEntry signs msg with the legacy "Ed" algorithm (must be refused).
func (k *Key) LegacyEntry(msg []byte, tc string) SigEntry {
	return k.entry("Ed", msg, tc)
}

func (k *Key) entry(alg string, signed []byte, tc string) SigEntry {
	sig := ed25519.Sign(k.priv, signed)
	blob := append(append([]byte(alg), k.id[:]...), sig...)
	global := ed25519.Sign(k.priv, append(append([]byte{}, sig...), tc...))
	return SigEntry{
		Alg:             release.AlgMinisignEd25519,
		KeyID:           k.KeyIDString(),
		Signature:       base64.StdEncoding.EncodeToString(blob),
		TrustedComment:  tc,
		GlobalSignature: base64.StdEncoding.EncodeToString(global),
	}
}

// Minisig returns e as a .minisig file.
func Minisig(e SigEntry) []byte {
	return fmt.Appendf(nil, "untrusted comment: signature from minisign secret key\n%s\ntrusted comment: %s\n%s\n",
		e.Signature, e.TrustedComment, e.GlobalSignature)
}

// Sigs returns a "<file>.sigs" document with entries.
func Sigs(entries ...SigEntry) []byte {
	data, err := json.Marshal(struct {
		Signatures []SigEntry `json:"signatures"`
	}{entries})
	if err != nil {
		panic(err)
	}
	return data
}

// Sign returns a "<file>.sigs" document with one prehashed signature.
func (k *Key) Sign(msg []byte) []byte {
	return Sigs(k.Entry(msg, TrustedComment(msg)))
}

// TrustedComment returns a trusted comment like minisign's default.
func TrustedComment(msg []byte) string {
	return fmt.Sprintf("timestamp:%d\tfile:%s\thashed", len(msg), "fixture")
}

// SHA256 returns the hex SHA-256 of data.
func SHA256(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// Manifest returns a valid manifest for version and channel with one panel
// .deb artifact whose bytes are artifact.
func Manifest(version, channel string, artifact []byte) release.Manifest {
	return PackageManifest(release.PackagePanel, version, channel, artifact)
}

// PackageManifest is Manifest with one .deb of package pkg
// (release.PackagePanel or release.PackageDaemon).
func PackageManifest(pkg, version, channel string, artifact []byte) release.Manifest {
	return release.Manifest{
		Schema:          1,
		Product:         release.Product,
		Version:         version,
		Channel:         channel,
		ReleasedAt:      time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
		MinUpgradeFrom:  "0.1.0",
		ContractVersion: "v1.9",
		Changelog:       "Fixes.\n",
		Artifacts: []release.Artifact{{
			Name:   pkg + "_" + version + "_amd64.deb",
			Kind:   release.KindDeb,
			OS:     "linux",
			Arch:   "amd64",
			Distro: "noble",
			URL:    "v" + version + "/" + pkg + "_" + version + "_amd64.deb",
			Size:   int64(len(artifact)),
			SHA256: SHA256(artifact),
		}},
	}
}

// Index returns a valid index listing the manifests (version → manifest
// bytes); latest is the given version.
func Index(channel, latest string, issued time.Time, validity time.Duration, manifests map[string][]byte) release.ChannelIndex {
	idx := release.ChannelIndex{
		Schema:    1,
		Channel:   channel,
		Latest:    latest,
		IssuedAt:  issued.UTC(),
		ExpiresAt: issued.Add(validity).UTC(),
	}
	for v, m := range manifests {
		idx.Releases = append(idx.Releases, release.IndexRelease{Version: v, ManifestSHA256: SHA256(m)})
	}
	slices.SortFunc(idx.Releases, func(a, b release.IndexRelease) int { return strings.Compare(a.Version, b.Version) })
	return idx
}

// Marshal encodes v as JSON (the signed file bytes).
func Marshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// LittleEndianID returns id as the key ID bytes minisign stores.
func LittleEndianID(id uint64) [8]byte {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], id)
	return b
}
