package auth_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth"
)

// SPEC-0009 AC-26 (TASK-0152; D48, S-07): the byte-exact v1 challenge and
// proof format, refusal of every tampered field before the work check,
// and lengths checked before anything is decoded or hashed.

// vectorKey is 0x01 … 0x20.
func vectorKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i + 1)
	}
	return k
}

// vectorChallenge: purpose login, difficulty 18, expires 2026-01-01T00:00:00Z
// (1767225600), random 0xa0 … 0xaf.
func vectorChallenge() auth.PowChallenge {
	c := auth.PowChallenge{Purpose: auth.PurposeLogin, Difficulty: 18, ExpiresAt: 1767225600}
	for i := range c.Random {
		c.Random[i] = byte(0xa0 + i)
	}
	return c
}

const (
	vectorChallengeHex = "68616c766f2d706f772d7631" + "01" + "12" + "000000006955b900" + "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf"
	vectorMACHex       = "83b827d608b90c3e170b8043343d732fcd666845258244e22cb575b18ebaebb3"
	vectorWire         = "aGFsdm8tcG93LXYxARIAAAAAaVW5AKChoqOkpaanqKmqq6ytrq-DuCfWCLkMPhcLgEM0PXMvzWZoRSWCROIstXWxjrrrsw"
	// vectorNonce8 solves the vector challenge at 9 leading zero bits
	// (SHA-256 = 006ecc34…).
	vectorNonce8 = "AAAAAAAAAGw"
)

// AC: SPEC-0009 AC-26
func TestPowFormatVectors(t *testing.T) {
	c := vectorChallenge()
	b := c.Bytes()
	if hex.EncodeToString(b[:]) != vectorChallengeHex || len(b) != 38 || auth.PowChallengeLen != 38 {
		t.Fatalf("challenge bytes %x", b)
	}
	wire := auth.EncodePowChallenge(vectorKey(), c)
	if wire != vectorWire || len(wire) != auth.PowEncodedLen || auth.PowEncodedLen != 94 {
		t.Fatalf("wire %s (%d)", wire, len(wire))
	}
	raw, err := base64.RawURLEncoding.DecodeString(wire)
	if err != nil || hex.EncodeToString(raw[38:]) != vectorMACHex {
		t.Fatalf("MAC %x %v", raw, err)
	}
	nonce, _ := base64.RawURLEncoding.DecodeString(vectorNonce8)
	if got := auth.PowLeadingZeros(b[:], nonce); got != 9 {
		t.Fatalf("leading zeros %d", got)
	}
	if auth.PowNonceEncodedLen != len(vectorNonce8) || auth.PowNonceLen != 8 {
		t.Fatal("nonce sizes")
	}
	// A difficulty-8 copy of the vector (fresh MAC) accepts the reference
	// solver's nonce; the difficulty-18 vector refuses the 9-bit nonce as
	// too weak, after one MAC and one hash.
	c8 := c
	c8.Difficulty = 8
	b8 := c8.Bytes()
	n8 := base64.RawURLEncoding.EncodeToString(auth.SolvePow(b8[:], 8))
	var w auth.PowWork
	got, gb, err := auth.VerifyPowProof(vectorKey(), auth.EncodePowChallenge(vectorKey(), c8), n8, &w)
	if err != nil || got != c8 || gb != c8.Bytes() || w != (auth.PowWork{MACs: 1, Hashes: 1}) {
		t.Fatalf("difficulty 8: %v %+v %+v", err, got, w)
	}
	w = auth.PowWork{}
	if _, _, err := auth.VerifyPowProof(vectorKey(), vectorWire, vectorNonce8, &w); err == nil || w != (auth.PowWork{MACs: 1, Hashes: 1}) {
		t.Fatalf("difficulty 18 accepted a 9-bit proof: %v %+v", err, w)
	}
}

// AC: SPEC-0009 AC-26
func TestPowLeadingZeros(t *testing.T) {
	// The reference solver's answer meets the difficulty; zero bits are
	// counted across byte and word boundaries.
	c := vectorChallenge().Bytes()
	for _, d := range []int{0, 1, 7, 8, 9, 12} {
		n := auth.SolvePow(c[:], d)
		if got := auth.PowLeadingZeros(c[:], n); got < d {
			t.Fatalf("difficulty %d: %d", d, got)
		}
	}
}

// S-07: a proof of another length is refused before any MAC or hash.
// AC: SPEC-0009 AC-26
func TestPowProofLengthsBeforeHashing(t *testing.T) {
	cases := map[string][2]string{
		"short challenge": {vectorWire[:93], vectorNonce8},
		"long challenge":  {vectorWire + "A", vectorNonce8},
		"short nonce":     {vectorWire, vectorNonce8[:10]},
		"long nonce":      {vectorWire, vectorNonce8 + "A"},
		"empty":           {"", ""},
		"huge":            {strings.Repeat("A", 1<<20), strings.Repeat("A", 1<<20)},
	}
	for name, in := range cases {
		var w auth.PowWork
		if _, _, err := auth.VerifyPowProof(vectorKey(), in[0], in[1], &w); err == nil || w != (auth.PowWork{}) {
			t.Fatalf("%s: %v %+v", name, err, w)
		}
	}
	// Right lengths, not base64url: refused before the MAC.
	var w auth.PowWork
	bad := "!" + vectorWire[1:]
	if _, _, err := auth.VerifyPowProof(vectorKey(), bad, vectorNonce8, &w); err == nil || w != (auth.PowWork{}) {
		t.Fatalf("non-base64: %v %+v", err, w)
	}
	// Non-canonical trailing bits (strict decoding).
	last := vectorWire[:93] + "t"
	if last != vectorWire {
		if _, _, err := auth.VerifyPowProof(vectorKey(), last, vectorNonce8, nil); err == nil {
			t.Fatal("non-canonical encoding accepted")
		}
	}
}

// Every field of the challenge and the MAC itself are covered by the MAC:
// a flipped bit in purpose, difficulty, expiry, random or the MAC is
// refused after one MAC and no hash.
// AC: SPEC-0009 AC-26
func TestPowTamperedFields(t *testing.T) {
	c := vectorChallenge()
	c.Difficulty = 8
	wire := auth.EncodePowChallenge(vectorKey(), c)
	raw, _ := base64.RawURLEncoding.DecodeString(wire)
	fields := map[string]int{"magic": 0, "purpose": 12, "difficulty": 13, "expires_at": 20, "random": 30, "mac": 50}
	for name, at := range fields {
		tampered := bytes.Clone(raw)
		tampered[at] ^= 0x01
		var w auth.PowWork
		_, _, err := auth.VerifyPowProof(vectorKey(), base64.RawURLEncoding.EncodeToString(tampered), vectorNonce8, &w)
		if err == nil || w != (auth.PowWork{MACs: 1}) {
			t.Fatalf("%s: %v %+v", name, err, w)
		}
	}
	// Another key (another panel) is refused too.
	other := vectorKey()
	other[0] ^= 0xff
	if _, _, err := auth.VerifyPowProof(other, wire, vectorNonce8, nil); err == nil {
		t.Fatal("foreign key accepted")
	}
	// A MAC-valid challenge with another magic or a difficulty above 24 is
	// not format v1.
	if _, _, err := auth.VerifyPowProof(vectorKey(), auth.EncodePowChallenge(vectorKey(), auth.PowChallenge{Difficulty: 25}), vectorNonce8, nil); err == nil {
		t.Fatal("difficulty 25 accepted")
	}
}

// BenchmarkSolvePow is the Go reference solve time of D48/D82 (the PR
// records the result and the machine): one solve of a fresh challenge at
// the default difficulty 18 per iteration.
func BenchmarkSolvePow(b *testing.B) {
	c := vectorChallenge()
	for i := 0; b.Loop(); i++ {
		c.Random[0], c.Random[1] = byte(i), byte(i>>8)
		cb := c.Bytes()
		auth.SolvePow(cb[:], 18)
	}
}
