package release_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// Fuzz targets of SPEC-0012 D3 and D46(6), wired into `task attack` by
// TASK-0119 (FuzzVerifySigned, D24: by the TASK-0112 follow-up). Keys are
// derived from fixed seeds so the corpus stays valid.

var fuzzKey = releasetest.NewKeyFromSeed([32]byte{7, 7, 7}, releasetest.LittleEndianID(0x1122334455667788))

var fuzzMsg = []byte(`{"schema":1}`)

// FuzzMinisignSignature fuzzes the .minisig parser, the .sigs parser and
// verification. Property: whatever is accepted for fuzzMsg carries exactly
// the seed signature's key ID, signature, trusted comment and global
// signature (no malleability, no forgery).
func FuzzMinisignSignature(f *testing.F) {
	good := fuzzKey.Entry(fuzzMsg, "timestamp:1\tfile:manifest.json\thashed")
	f.Add(releasetest.Minisig(good))
	f.Add(releasetest.Sigs(good))
	f.Add(releasetest.Sigs(fuzzKey.LegacyEntry(fuzzMsg, "tc")))
	f.Add([]byte(kaPrehashed))
	f.Add([]byte(kaLegacy))
	f.Add([]byte(`{"signatures":[{"alg":"ml-dsa-65"}]}`))
	ref, err := release.ParseMinisig(releasetest.Minisig(good))
	if err != nil {
		f.Fatal(err)
	}
	v, err := release.NewVerifier([]release.PublicKey{fuzzKey.PublicKey()})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if sig, err := release.ParseMinisig(data); err == nil {
			doc := releasetest.Sigs(releasetest.SigEntry{
				Alg:   release.AlgMinisignEd25519,
				KeyID: sig.KeyID.String(),
				// Re-encode through the .minisig text lines.
				Signature:       minisigLine(data, 1),
				TrustedComment:  strings.TrimPrefix(minisigLine(data, 2), "trusted comment: "),
				GlobalSignature: minisigLine(data, 3),
			})
			if release.CheckSignedForTest(v, fuzzMsg, doc) == nil && !sameSignature(sig, ref) {
				t.Fatalf("a different .minisig verified: %q", data)
			}
		}
		sigs, err := release.ParseSignatures(data)
		if err != nil {
			return
		}
		if len(sigs) > release.MaxSignatures {
			t.Fatalf("%d signatures accepted", len(sigs))
		}
		if release.CheckSignedForTest(v, fuzzMsg, data) == nil {
			ok := false
			for _, s := range sigs {
				ok = ok || sameSignature(s, ref)
			}
			if !ok {
				t.Fatalf("a .sigs document without the seed signature verified: %q", data)
			}
		}
	})
}

func minisigLine(data []byte, n int) string {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if n < len(lines) {
		return lines[n]
	}
	return ""
}

func sameSignature(a, b release.Signature) bool {
	return a.Algorithm == b.Algorithm && a.KeyID == b.KeyID && a.Sig == b.Sig &&
		a.TrustedComment == b.TrustedComment && a.GlobalSig == b.GlobalSig
}

// FuzzReleaseManifest fuzzes the manifest parser. Properties: an accepted
// manifest satisfies the D1/D3 bounds, survives a re-encode, and never
// verifies against signatures over other bytes.
func FuzzReleaseManifest(f *testing.F) {
	seed := releasetest.Marshal(releasetest.Manifest("1.2.0", release.ChannelStable, []byte("x")))
	f.Add(seed)
	f.Add([]byte(`{"schema":1,"product":"halvo","version":"1.0.0"}`))
	f.Add([]byte(`{"schema":1,"schema":1}`))
	f.Add(bytes.Replace(seed, []byte(`"url":"`), []byte(`"url":"../`), 1))
	seedSigs := fuzzKey.Sign(seed)
	v, err := release.NewVerifier([]release.PublicKey{fuzzKey.PublicKey()})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := release.ParseManifest(data)
		if err != nil {
			return
		}
		if m.Schema != 1 || m.Product != release.Product || len(m.Artifacts) == 0 || len(m.Artifacts) > release.MaxArtifacts ||
			len(m.Changelog) > release.MaxChangelogBytes {
			t.Fatalf("accepted manifest outside the bounds: %+v", m)
		}
		for _, a := range m.Artifacts {
			if a.Size <= 0 || a.Size > release.MaxArtifactBytes || strings.Contains(a.URL, "..") ||
				strings.HasPrefix(a.URL, "/") || strings.Contains(a.URL, ":") || strings.Contains(a.URL, `\`) {
				t.Fatalf("accepted artifact outside the bounds: %+v", a)
			}
		}
		if _, err := release.ParseManifest(releasetest.Marshal(m)); err != nil {
			t.Fatalf("re-encoded manifest refused: %v", err)
		}
		if !bytes.Equal(data, seed) {
			if _, err := v.VerifyCachedManifest(data, seedSigs, m.Version); err == nil {
				t.Fatal("manifest verified with signatures over other bytes")
			}
		}
	})
}

// FuzzChannelIndex fuzzes the channel index parser. Properties: an accepted
// index lists latest, has unique versions and a validity of at most 30
// days, and survives a re-encode.
func FuzzChannelIndex(f *testing.F) {
	issuedAt := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	seed := releasetest.Marshal(releasetest.Index(release.ChannelStable, "1.2.0", issuedAt, 7*24*time.Hour,
		map[string][]byte{"1.2.0": []byte("a"), "1.1.0": []byte("b")}))
	f.Add(seed)
	f.Add([]byte(`{"schema":1,"channel":"beta","latest":"1.0.0","releases":[]}`))
	f.Add(bytes.Replace(seed, []byte(`"1.1.0"`), []byte(`"v1.2.0"`), 1))
	f.Fuzz(func(t *testing.T, data []byte) {
		idx, err := release.ParseChannelIndex(data)
		if err != nil {
			return
		}
		if _, ok := idx.Lookup(idx.Latest); !ok {
			t.Fatal("latest not listed")
		}
		if d := idx.ExpiresAt.Sub(idx.IssuedAt); d <= 0 || d > release.MaxIndexValidity {
			t.Fatalf("validity %v accepted", d)
		}
		if len(idx.Releases) == 0 || len(idx.Releases) > release.MaxIndexReleases {
			t.Fatalf("%d releases accepted", len(idx.Releases))
		}
		seen := map[string]bool{}
		for _, r := range idx.Releases {
			v, err := release.ParseVersion(r.Version)
			if err != nil || seen[v.String()] {
				t.Fatalf("invalid or duplicate version %q accepted", r.Version)
			}
			seen[v.String()] = true
		}
		if _, err := release.ParseChannelIndex(releasetest.Marshal(idx)); err != nil {
			t.Fatalf("re-encoded index refused: %v", err)
		}
	})
}

var fuzzSignedMsg = []byte("{\"schema\":1,\"eggs\":[]}\n\x00\xff")

// FuzzVerifySigned fuzzes VerifySigned over arbitrary bytes (the signed egg
// index, SPEC-0012 D24). Properties: an accepted (data, sigs, maxBytes) has
// data = fuzzSignedMsg within maxBytes, sigs carrying exactly the seed
// signature, and the seed key's ID; every refusal is ErrSignatureInvalid or
// ErrTooLarge (or a non-positive maxBytes) and returns no key ID.
func FuzzVerifySigned(f *testing.F) {
	good := fuzzKey.Entry(fuzzSignedMsg, "timestamp:1\tfile:index.json\thashed")
	goodSigs := releasetest.Sigs(good)
	f.Add(fuzzSignedMsg, goodSigs, len(fuzzSignedMsg))
	f.Add(fuzzSignedMsg, goodSigs, len(fuzzSignedMsg)-1)
	f.Add(fuzzSignedMsg, goodSigs, 0)
	f.Add(append(bytes.Clone(fuzzSignedMsg), ' '), goodSigs, 1<<10)
	f.Add(fuzzSignedMsg, releasetest.Sigs(fuzzKey.LegacyEntry(fuzzSignedMsg, "tc")), 1<<10)
	f.Add(fuzzSignedMsg, []byte(`{"signatures":[]}`), 1<<10)
	f.Add(fuzzSignedMsg, []byte(`{"signatures":[{"alg":"ml-dsa-65"}]}`), 1<<10)
	f.Add([]byte{}, []byte{}, 1)
	ref, err := release.ParseMinisig(releasetest.Minisig(good))
	if err != nil {
		f.Fatal(err)
	}
	v, err := release.NewVerifier([]release.PublicKey{fuzzKey.PublicKey()})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data, sigs []byte, maxBytes int) {
		id, err := v.VerifySigned(data, sigs, maxBytes)
		if err != nil {
			if id != (release.KeyID{}) {
				t.Fatalf("key ID %s returned with error %v", id, err)
			}
			if maxBytes > 0 && !errors.Is(err, release.ErrSignatureInvalid) && !errors.Is(err, release.ErrTooLarge) {
				t.Fatalf("refusal outside the error set: %v", err)
			}
			return
		}
		if maxBytes <= 0 || len(data) > maxBytes || len(sigs) > release.MaxSigsBytes {
			t.Fatalf("accepted outside the bounds: %d bytes, %d sigs bytes, maxBytes %d", len(data), len(sigs), maxBytes)
		}
		if !bytes.Equal(data, fuzzSignedMsg) {
			t.Fatalf("other bytes verified: %q", data)
		}
		if id != fuzzKey.PublicKey().KeyID() {
			t.Fatalf("key ID %s accepted", id)
		}
		parsed, err := release.ParseSignatures(sigs)
		if err != nil {
			t.Fatalf("accepted sigs fail to parse: %v", err)
		}
		ok := false
		for _, s := range parsed {
			ok = ok || sameSignature(s, ref)
		}
		if !ok {
			t.Fatalf("a .sigs document without the seed signature verified: %q", sigs)
		}
	})
}
