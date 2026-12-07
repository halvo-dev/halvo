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

var (
	issued = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	now    = issued.Add(24 * time.Hour)
)

// fixture is one signed release: manifest 1.2.0 on stable, listed in a
// stable index issued at issued and valid for 7 days.
type fixture struct {
	key           *releasetest.Key
	artifact      []byte
	manifest      []byte
	manifestSigs  []byte
	index         []byte
	indexSigs     []byte
	verifier      *release.Verifier
	manifestValue release.Manifest
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{key: releasetest.NewKey(t), artifact: []byte("deb package bytes")}
	f.manifestValue = releasetest.Manifest("1.2.0", release.ChannelStable, f.artifact)
	f.setManifest(f.manifestValue)
	f.setIndex(releasetest.Index(release.ChannelStable, "1.2.0", issued, 7*24*time.Hour, map[string][]byte{"1.2.0": f.manifest}))
	v, err := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	f.verifier = v
	return f
}

func (f *fixture) setManifest(m release.Manifest) {
	f.manifest = releasetest.Marshal(m)
	f.manifestSigs = f.key.Sign(f.manifest)
}

func (f *fixture) setIndex(idx release.ChannelIndex) {
	f.index = releasetest.Marshal(idx)
	f.indexSigs = f.key.Sign(f.index)
}

func (f *fixture) verifyIndex(t *testing.T) *release.VerifiedIndex {
	t.Helper()
	vi, err := f.verifier.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelStable})
	if err != nil {
		t.Fatalf("VerifyIndex: %v", err)
	}
	return vi
}

var installed = release.ManifestCheck{Version: "1.2.0", Installed: "1.1.0"}

func TestVerifyHappyPath(t *testing.T) {
	f := newFixture(t)
	vi := f.verifyIndex(t)
	if vi.KeyID() != f.key.PublicKey().KeyID() || vi.SHA256() != releasetest.SHA256(f.index) {
		t.Fatal("verified index metadata differs")
	}
	m, err := f.verifier.VerifyManifest(f.manifest, f.manifestSigs, vi, installed)
	if err != nil {
		t.Fatalf("VerifyManifest: %v", err)
	}
	a, ok := m.FindPackage(release.PackagePanel, "linux", "amd64", "noble")
	if !ok {
		t.Fatal("artifact not found")
	}
	if err := release.VerifyArtifact(bytes.NewReader(f.artifact), a); err != nil {
		t.Fatalf("VerifyArtifact: %v", err)
	}
	// A "v" prefix on the requested or installed version is the same value.
	if _, err := f.verifier.VerifyManifest(f.manifest, f.manifestSigs, vi, release.ManifestCheck{Version: "v1.2.0", Installed: "v1.1.0"}); err != nil {
		t.Fatalf("v prefix: %v", err)
	}
}

// TestAttackSignatureForgeries covers SPEC-0012 AC-02's signature cases on
// the manifest and the index: legacy Ed, unknown key ID, a valid signature
// over different bytes, a bad global signature, tampered bytes and missing
// or foreign-algorithm signatures.
// AC: SPEC-0012 AC-02
func TestAttackSignatureForgeries(t *testing.T) {
	f := newFixture(t)
	other := releasetest.NewKey(t)
	tc := releasetest.TrustedComment(f.manifest)

	tamperedGlobal := f.key.Entry(f.manifest, tc)
	tamperedGlobal.TrustedComment = tc + "\tfile:other"

	foreign := f.key.Entry(f.manifest, tc)
	foreign.Alg = "ml-dsa-65"

	idMismatch := f.key.Entry(f.manifest, tc)
	idMismatch.KeyID = other.KeyIDString()

	cases := []struct {
		name string
		data []byte
		sigs []byte
		want []error
	}{
		{"legacy Ed from the trusted key", f.manifest, releasetest.Sigs(f.key.LegacyEntry(f.manifest, tc)), []error{release.ErrLegacyAlgorithm}},
		{"unknown key ID", f.manifest, other.Sign(f.manifest), []error{release.ErrUnknownKeyID}},
		{"valid signature over different bytes", f.manifest, f.key.Sign(f.index), []error{release.ErrBadSignature}},
		{"bad global signature", f.manifest, releasetest.Sigs(tamperedGlobal), []error{release.ErrBadGlobalSignature}},
		{"tampered manifest", append(bytes.Clone(f.manifest[:len(f.manifest)-1]), ' ', '}'), f.manifestSigs, []error{release.ErrBadSignature}},
		{"only a foreign algorithm", f.manifest, releasetest.Sigs(foreign), nil},
		{"key_id field differs from the signature", f.manifest, releasetest.Sigs(idMismatch), []error{release.ErrMalformed}},
		{"empty signature list", f.manifest, []byte(`{"signatures":[]}`), []error{release.ErrMalformed}},
		{"no sigs document", f.manifest, nil, []error{release.ErrMalformed}},
	}
	vi := f.verifyIndex(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := f.verifier.VerifyManifest(c.data, c.sigs, vi, installed)
			if !errors.Is(err, release.ErrSignatureInvalid) {
				t.Fatalf("err = %v, want ErrSignatureInvalid", err)
			}
			for _, w := range c.want {
				if !errors.Is(err, w) {
					t.Fatalf("err = %v, want %v", err, w)
				}
			}
		})
	}
	// The index is checked the same way.
	if _, err := f.verifier.VerifyIndex(f.index, other.Sign(f.index), release.IndexCheck{Channel: release.ChannelStable}); !errors.Is(err, release.ErrUnknownKeyID) {
		t.Fatalf("index from unknown key: err = %v", err)
	}
	if _, err := f.verifier.VerifyIndex(f.index, releasetest.Sigs(f.key.LegacyEntry(f.index, "tc")), release.IndexCheck{Channel: release.ChannelStable}); !errors.Is(err, release.ErrLegacyAlgorithm) {
		t.Fatalf("legacy index signature: err = %v", err)
	}
}

func TestAtLeastOneSignatureVerifies(t *testing.T) {
	f := newFixture(t)
	second := releasetest.NewKey(t)
	unknown := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{{}, second.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	tc := releasetest.TrustedComment(f.manifest)
	sigs := releasetest.Sigs(
		unknown.Entry(f.manifest, tc),
		second.LegacyEntry(f.manifest, tc),
		second.Entry(f.manifest, tc),
	)
	if err := release.CheckSignedForTest(v, f.manifest, sigs); err != nil {
		t.Fatalf("a valid signature from slot 2 among refused ones: %v", err)
	}
	if got := v.KeyIDs(); len(got) != 1 || got[0] != second.PublicKey().KeyID() {
		t.Fatalf("KeyIDs = %v", got)
	}
	tooMany := make([]releasetest.SigEntry, release.MaxSignatures+1)
	for i := range tooMany {
		tooMany[i] = second.Entry(f.manifest, tc)
	}
	if err := release.CheckSignedForTest(v, f.manifest, releasetest.Sigs(tooMany...)); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("too many signatures: err = %v", err)
	}
}

func TestEmptySlotsReportKeysMissing(t *testing.T) {
	if _, err := release.NewVerifier(nil); !errors.Is(err, release.ErrKeysMissing) {
		t.Fatalf("NewVerifier(nil) err = %v", err)
	}
	if _, err := release.NewVerifier([]release.PublicKey{{}, {}}); !errors.Is(err, release.ErrKeysMissing) {
		t.Fatalf("NewVerifier(empty slots) err = %v", err)
	}
	release.SetBuiltinKeysForTest(t, [2]release.PublicKey{})
	if _, err := release.NewBuiltinVerifier(); !errors.Is(err, release.ErrKeysMissing) {
		t.Fatalf("NewBuiltinVerifier err = %v, want ErrKeysMissing", err)
	}
	if ids := release.BuiltinKeyIDs(); ids != [2]string{} {
		t.Fatalf("BuiltinKeyIDs = %v", ids)
	}
}

func TestBuiltinSlotsThroughTestHook(t *testing.T) {
	f := newFixture(t)
	k2 := releasetest.NewKey(t)
	release.SetBuiltinKeysForTest(t, [2]release.PublicKey{{}, f.key.PublicKey()})
	if ids := release.BuiltinKeyIDs(); ids != [2]string{"", f.key.KeyIDString()} {
		t.Fatalf("BuiltinKeyIDs = %v", ids)
	}
	v, err := release.NewBuiltinVerifier(release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelStable}); err != nil {
		t.Fatalf("index signed by the slot-2 key: %v", err)
	}
	if _, err := v.VerifyIndex(f.index, k2.Sign(f.index), release.IndexCheck{Channel: release.ChannelStable}); !errors.Is(err, release.ErrUnknownKeyID) {
		t.Fatalf("key outside the slots: err = %v", err)
	}
}

// TestAttackIndexFreezeAndRollback covers expired and older indexes
// (SPEC-0012 D2, T-U03).
func TestAttackIndexFreezeAndRollback(t *testing.T) {
	f := newFixture(t)
	check := release.IndexCheck{Channel: release.ChannelStable}

	t.Run("expired", func(t *testing.T) {
		v, _ := release.NewVerifier([]release.PublicKey{f.key.PublicKey()}, release.WithClock(func() time.Time { return issued.Add(7 * 24 * time.Hour) }))
		if _, err := v.VerifyIndex(f.index, f.indexSigs, check); !errors.Is(err, release.ErrIndexExpired) {
			t.Fatalf("err = %v, want ErrIndexExpired", err)
		}
	})
	t.Run("older than the stored one", func(t *testing.T) {
		c := check
		c.LastIssuedAt = issued.Add(time.Second)
		if _, err := f.verifier.VerifyIndex(f.index, f.indexSigs, c); !errors.Is(err, release.ErrIndexRollback) {
			t.Fatalf("err = %v, want ErrIndexRollback", err)
		}
	})
	t.Run("same issued_at is accepted", func(t *testing.T) {
		c := check
		c.LastIssuedAt = issued
		if _, err := f.verifier.VerifyIndex(f.index, f.indexSigs, c); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("validity over 30 days", func(t *testing.T) {
		g := newFixture(t)
		g.setIndex(releasetest.Index(release.ChannelStable, "1.2.0", issued, 30*24*time.Hour+time.Second, map[string][]byte{"1.2.0": g.manifest}))
		if _, err := g.verifier.VerifyIndex(g.index, g.indexSigs, check); !errors.Is(err, release.ErrMalformed) {
			t.Fatalf("err = %v, want ErrMalformed", err)
		}
	})
	t.Run("other channel", func(t *testing.T) {
		if _, err := f.verifier.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: release.ChannelBeta}); !errors.Is(err, release.ErrMismatch) {
			t.Fatalf("err = %v, want ErrMismatch", err)
		}
		if _, err := f.verifier.VerifyIndex(f.index, f.indexSigs, release.IndexCheck{Channel: "nightly"}); !errors.Is(err, release.ErrMismatch) {
			t.Fatalf("unknown configured channel: err = %v", err)
		}
	})
}

// TestAttackManifestNotInIndex covers a validly signed manifest that the
// accepted index does not list.
func TestAttackManifestNotInIndex(t *testing.T) {
	f := newFixture(t)
	vi := f.verifyIndex(t)

	// A different, validly signed 1.2.0 manifest (for example an older
	// build re-served under the same version).
	evil := f.manifestValue
	evil.Changelog = "other build"
	evilBytes := releasetest.Marshal(evil)
	if _, err := f.verifier.VerifyManifest(evilBytes, f.key.Sign(evilBytes), vi, installed); !errors.Is(err, release.ErrNotInIndex) {
		t.Fatalf("unlisted digest: err = %v, want ErrNotInIndex", err)
	}
	// A version the index does not list.
	m13 := releasetest.Manifest("1.3.0", release.ChannelStable, f.artifact)
	b13 := releasetest.Marshal(m13)
	if _, err := f.verifier.VerifyManifest(b13, f.key.Sign(b13), vi, release.ManifestCheck{Version: "1.3.0", Installed: "1.1.0"}); !errors.Is(err, release.ErrNotInIndex) {
		t.Fatalf("unlisted version: err = %v, want ErrNotInIndex", err)
	}
	if _, err := f.verifier.VerifyManifest(f.manifest, f.manifestSigs, nil, installed); err == nil {
		t.Fatal("nil index accepted")
	}
}

// TestConsistency covers product, channel and version consistency
// (SPEC-0012 D38(8)) and the downgrade rule (D3).
func TestConsistency(t *testing.T) {
	sign := func(t *testing.T, mutate func(*release.Manifest), listAs string, want release.ManifestCheck) error {
		t.Helper()
		f := newFixture(t)
		m := f.manifestValue
		mutate(&m)
		f.setManifest(m)
		f.setIndex(releasetest.Index(release.ChannelStable, listAs, issued, 7*24*time.Hour, map[string][]byte{listAs: f.manifest}))
		_, err := f.verifier.VerifyManifest(f.manifest, f.manifestSigs, f.verifyIndex(t), want)
		return err
	}
	noop := func(*release.Manifest) {}
	cases := []struct {
		name   string
		mutate func(*release.Manifest)
		listAs string
		want   release.ManifestCheck
		err    error
	}{
		{"other product", func(m *release.Manifest) { m.Product = "halvo-evil" }, "1.2.0", installed, release.ErrMismatch},
		{"beta manifest in the stable index", func(m *release.Manifest) { m.Channel = release.ChannelBeta }, "1.2.0", installed, release.ErrMismatch},
		{"manifest version differs from the index entry", func(m *release.Manifest) { m.Version = "1.3.0" }, "1.2.0", installed, release.ErrMismatch},
		{"index entry differs from the request", noop, "1.2.0", release.ManifestCheck{Version: "1.2.1", Installed: "1.1.0"}, release.ErrNotInIndex},
		{"downgrade", noop, "1.2.0", release.ManifestCheck{Version: "1.2.0", Installed: "1.3.0"}, release.ErrDowngrade},
		{"same version", noop, "1.2.0", release.ManifestCheck{Version: "1.2.0", Installed: "1.2.0"}, release.ErrDowngrade},
		{"pre-release of the installed version", func(m *release.Manifest) { m.Version = "1.2.0-rc.1" }, "1.2.0-rc.1", release.ManifestCheck{Version: "1.2.0-rc.1", Installed: "1.2.0"}, release.ErrDowngrade},
		{"installed not SemVer", noop, "1.2.0", release.ManifestCheck{Version: "1.2.0", Installed: "dev"}, release.ErrMalformed},
		{"requested not SemVer", noop, "1.2.0", release.ManifestCheck{Version: "latest", Installed: "1.1.0"}, release.ErrMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := sign(t, c.mutate, c.listAs, c.want); !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
		})
	}
	t.Run("rollback allows a downgrade", func(t *testing.T) {
		if err := sign(t, noop, "1.2.0", release.ManifestCheck{Version: "1.2.0", Installed: "1.3.0", AllowDowngrade: true}); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestVerifyCachedManifest(t *testing.T) {
	f := newFixture(t)
	m, err := f.verifier.VerifyCachedManifest(f.manifest, f.manifestSigs, "1.2.0")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if m.Version != "1.2.0" {
		t.Fatalf("version = %q", m.Version)
	}
	if _, err := f.verifier.VerifyCachedManifest(f.manifest, f.manifestSigs, "1.1.0"); !errors.Is(err, release.ErrMismatch) {
		t.Fatalf("other version: err = %v", err)
	}
	if _, err := f.verifier.VerifyCachedManifest(f.manifest, releasetest.NewKey(t).Sign(f.manifest), "1.2.0"); !errors.Is(err, release.ErrSignatureInvalid) {
		t.Fatalf("unknown key: err = %v", err)
	}
}

// TestAttackOversizedInputs covers the D3 bounds: manifest 1 MiB, index
// 256 KiB, artifact 512 MiB, signature documents and the changelog.
func TestAttackOversizedInputs(t *testing.T) {
	f := newFixture(t)
	vi := f.verifyIndex(t)

	bigManifest := append(bytes.Repeat([]byte(" "), release.MaxManifestBytes), f.manifest...)
	if _, err := f.verifier.VerifyManifest(bigManifest, f.key.Sign(bigManifest), vi, installed); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("manifest over 1 MiB: err = %v", err)
	}
	bigIndex := append(bytes.Repeat([]byte(" "), release.MaxIndexBytes), f.index...)
	if _, err := f.verifier.VerifyIndex(bigIndex, f.key.Sign(bigIndex), release.IndexCheck{Channel: release.ChannelStable}); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("index over 256 KiB: err = %v", err)
	}
	bigSigs := append(bytes.Repeat([]byte(" "), release.MaxSigsBytes), f.manifestSigs...)
	if _, err := f.verifier.VerifyManifest(f.manifest, bigSigs, vi, installed); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("sigs over 16 KiB: err = %v", err)
	}

	m := f.manifestValue
	m.Artifacts = []release.Artifact{m.Artifacts[0]}
	m.Artifacts[0].Size = release.MaxArtifactBytes + 1
	if _, err := release.ParseManifest(releasetest.Marshal(m)); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("artifact over 512 MiB: err = %v", err)
	}
	m = f.manifestValue
	m.Changelog = strings.Repeat("a", release.MaxChangelogBytes+1)
	if _, err := release.ParseManifest(releasetest.Marshal(m)); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("changelog over 64 KiB: err = %v", err)
	}

	a := f.manifestValue.Artifacts[0]
	if err := release.VerifyArtifact(bytes.NewReader(append(bytes.Clone(f.artifact), 'x')), a); !errors.Is(err, release.ErrArtifactSize) {
		t.Fatalf("longer artifact: err = %v", err)
	}
	if err := release.VerifyArtifact(bytes.NewReader(f.artifact[1:]), a); !errors.Is(err, release.ErrArtifactSize) {
		t.Fatalf("shorter artifact: err = %v", err)
	}
	tampered := bytes.Clone(f.artifact)
	tampered[0] ^= 1
	if err := release.VerifyArtifact(bytes.NewReader(tampered), a); !errors.Is(err, release.ErrArtifactDigest) {
		t.Fatalf("tampered artifact: err = %v", err)
	}
}
