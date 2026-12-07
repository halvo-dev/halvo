package release_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// Known-answer vectors produced by the minisign CLI for the message "test"
// (published with the test suite of github.com/jedisct1/go-minisign, MIT).
// They are public data only (a public key and two signatures); no secret key
// exists for them in this repository. They pin interoperability with the
// real tool: key ID byte order, the BLAKE2b prehash and the global signature.
const (
	kaPublicKey = "RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"
	kaPrehashed = "untrusted comment: signature from minisign secret key\n" +
		"RUQf6LRCGA9i559r3g7V1qNyJDApGip8MfqcadIgT9CuhV3EMhHoN1mGTkUidF/z7SrlQgXdy8ofjb7bNJJylDOocrCo8KLzZwo=\n" +
		"trusted comment: timestamp:1635443258\tfile:test\thashed\n" +
		"/cj37GK60vryibFn+ftOgbCvW9NKhKYgjVpFFQUcWPAnjO23wrvVDTt7cloNC06maoBli9q6qwZDXXoaxweICQ==\n"
	kaLegacy = "untrusted comment: signature from minisign secret key\n" +
		"RWQf6LRCGA9i59SLOFxz6NxvASXDJeRtuZykwQepbDEGt87ig1BNpWaVWuNrm73YiIiJbq71Wi+dP9eKL8OC351vwIasSSbXxwA=\n" +
		"trusted comment: timestamp:1635442742\tfile:test\n" +
		"0YteLgV960ia80vnA/fHbvkyjl/IoP/HNOCaZfrF0CdhAlp7ok+Tpkya+VpWPX5C/Is3q8a/kEDSY7fBmmgJCg==\n"
)

// sigsFromMinisig converts a .minisig file to a one-entry .sigs document.
func sigsFromMinisig(t *testing.T, minisig string) []byte {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(minisig, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("minisig has %d lines", len(lines))
	}
	sig, err := release.ParseMinisig([]byte(minisig))
	if err != nil {
		t.Fatalf("ParseMinisig: %v", err)
	}
	return releasetest.Sigs(releasetest.SigEntry{
		Alg:             release.AlgMinisignEd25519,
		KeyID:           sig.KeyID.String(),
		Signature:       lines[1],
		TrustedComment:  strings.TrimPrefix(lines[2], "trusted comment: "),
		GlobalSignature: lines[3],
	})
}

func TestMinisignKnownVectorPrehashed(t *testing.T) {
	pub, err := release.ParsePublicKey(kaPublicKey)
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	if got := pub.String(); got != kaPublicKey {
		t.Fatalf("public key round trip = %q", got)
	}
	sig, err := release.ParseMinisig([]byte(kaPrehashed))
	if err != nil {
		t.Fatalf("ParseMinisig: %v", err)
	}
	if sig.Algorithm != "ED" || sig.KeyID != pub.KeyID() {
		t.Fatalf("parsed %q key %s, want ED key %s", sig.Algorithm, sig.KeyID, pub.KeyID())
	}
	if sig.TrustedComment != "timestamp:1635443258\tfile:test\thashed" {
		t.Fatalf("trusted comment = %q", sig.TrustedComment)
	}
	v, err := release.NewVerifier([]release.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	if err := release.CheckSignedForTest(v, []byte("test"), sigsFromMinisig(t, kaPrehashed)); err != nil {
		t.Fatalf("real minisign signature refused: %v", err)
	}
	if err := release.CheckSignedForTest(v, []byte("Test"), sigsFromMinisig(t, kaPrehashed)); !errors.Is(err, release.ErrBadSignature) {
		t.Fatalf("other bytes: err = %v, want ErrBadSignature", err)
	}
}

func TestMinisignKnownVectorLegacyRefused(t *testing.T) {
	pub := release.MustParsePublicKey(kaPublicKey)
	sig, err := release.ParseMinisig([]byte(kaLegacy))
	if err != nil {
		t.Fatalf("ParseMinisig: %v", err)
	}
	if sig.Algorithm != "Ed" {
		t.Fatalf("algorithm = %q, want Ed", sig.Algorithm)
	}
	v, err := release.NewVerifier([]release.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	err = release.CheckSignedForTest(v, []byte("test"), sigsFromMinisig(t, kaLegacy))
	if !errors.Is(err, release.ErrSignatureInvalid) || !errors.Is(err, release.ErrLegacyAlgorithm) {
		t.Fatalf("legacy Ed: err = %v, want ErrSignatureInvalid and ErrLegacyAlgorithm", err)
	}
}

func TestKeyIDString(t *testing.T) {
	k := releasetest.NewKeyFromSeed([32]byte{1}, releasetest.LittleEndianID(0x0123456789ABCDEF))
	if got := k.KeyIDString(); got != "0123456789ABCDEF" {
		t.Fatalf("key ID = %q", got)
	}
	id, err := release.ParseKeyID("0123456789abcdef")
	if err != nil || id != k.PublicKey().KeyID() {
		t.Fatalf("ParseKeyID = %v, %v", id, err)
	}
	for _, bad := range []string{"", "0123", "0123456789ABCDEG", "0123456789ABCDEF0"} {
		if _, err := release.ParseKeyID(bad); !errors.Is(err, release.ErrMalformed) {
			t.Errorf("ParseKeyID(%q) err = %v", bad, err)
		}
	}
}

func TestPublicKeyFileFormat(t *testing.T) {
	k := releasetest.NewKey(t)
	got, err := release.ParsePublicKey(k.PublicKeyFile())
	if err != nil {
		t.Fatalf("ParsePublicKey(file): %v", err)
	}
	if got != k.PublicKey() {
		t.Fatal("parsed key differs")
	}
	bad := []string{
		"",
		"untrusted comment: x\n",
		"comment: x\n" + k.PublicKey().String(),
		"untrusted comment: a\nuntrusted comment: b\n" + k.PublicKey().String(),
		k.PublicKey().String()[:20],
		strings.Replace(k.PublicKey().String(), "RW", "RU", 1), // "ED" is a signature algorithm, not a key one
		k.PublicKey().String() + "\r",
		strings.Repeat("A", 4096),
	}
	for _, b := range bad {
		if _, err := release.ParsePublicKey(b); err == nil {
			t.Errorf("ParsePublicKey(%q) accepted", b)
		}
	}
}

func TestParseMinisigRoundTrip(t *testing.T) {
	k := releasetest.NewKey(t)
	msg := []byte("manifest bytes")
	e := k.Entry(msg, "timestamp:1\tfile:manifest.json\thashed")
	sig, err := release.ParseMinisig(releasetest.Minisig(e))
	if err != nil {
		t.Fatalf("ParseMinisig: %v", err)
	}
	if sig.KeyID != k.PublicKey().KeyID() || sig.TrustedComment != e.TrustedComment {
		t.Fatal("parsed fields differ")
	}
	// Without the final newline as well.
	if _, err := release.ParseMinisig(bytes.TrimSuffix(releasetest.Minisig(e), []byte("\n"))); err != nil {
		t.Fatalf("no final newline: %v", err)
	}
}

func TestParseMinisigMalformed(t *testing.T) {
	k := releasetest.NewKey(t)
	good := string(releasetest.Minisig(k.Entry([]byte("x"), "tc")))
	lines := strings.Split(strings.TrimSuffix(good, "\n"), "\n")
	join := func(l ...string) []byte { return []byte(strings.Join(l, "\n") + "\n") }
	cases := map[string][]byte{
		"empty":               nil,
		"three lines":         join(lines[0], lines[1], lines[2]),
		"five lines":          join(lines[0], lines[1], lines[2], lines[3], "x"),
		"no untrusted prefix": join("comment: x", lines[1], lines[2], lines[3]),
		"no trusted prefix":   join(lines[0], lines[1], "comment: tc", lines[3]),
		"CRLF":                []byte(strings.ReplaceAll(good, "\n", "\r\n")),
		"short signature":     join(lines[0], lines[1][:40], lines[2], lines[3]),
		"short global":        join(lines[0], lines[1], lines[2], lines[3][:40]),
		"bad base64":          join(lines[0], "!"+lines[1][1:], lines[2], lines[3]),
		"unknown algorithm":   join(lines[0], "RX"+lines[1][2:], lines[2], lines[3]),
		"NUL in comment":      join(lines[0], lines[1], "trusted comment: a\x00b", lines[3]),
		"long comment":        join(lines[0], lines[1], "trusted comment: "+strings.Repeat("a", release.MaxCommentBytes+1), lines[3]),
		"oversized":           bytes.Repeat([]byte("a"), release.MaxMinisigBytes+1),
	}
	for name, in := range cases {
		if _, err := release.ParseMinisig(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
