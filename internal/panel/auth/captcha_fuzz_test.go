package auth_test

import (
	"encoding/base64"
	"testing"

	"github.com/halvo/halvo/internal/panel/auth"
)

// FuzzPowProof is SPEC-0009 AC-12 for the proof of work (TASK-0152; D48,
// S-07): VerifyPowProof never panics on arbitrary challenge and nonce
// strings, does at most one MAC and one hash, none for inputs of another
// length, and accepts only an unmodified challenge of the key whose proof
// meets its embedded difficulty.
//
//	go test ./internal/panel/auth -run '^$' -fuzz '^FuzzPowProof$' -fuzztime=5s
func FuzzPowProof(f *testing.F) {
	// AC: SPEC-0009 AC-12
	key := vectorKey()
	easy := vectorChallenge()
	easy.Difficulty = 0
	f.Add(auth.EncodePowChallenge(key, easy), vectorNonce8)
	f.Add(vectorWire, vectorNonce8)
	f.Add(vectorWire[:93], "AAAAAAAAAAA")
	f.Add("", "")
	f.Add(auth.EncodePowChallenge(key, auth.PowChallenge{Purpose: 255, Difficulty: 24, ExpiresAt: -1}), "___________")
	f.Fuzz(func(t *testing.T, challenge, nonce string) {
		var w auth.PowWork
		c, cb, err := auth.VerifyPowProof(key, challenge, nonce, &w)
		if w.MACs > 1 || w.Hashes > 1 || w.Hashes > w.MACs {
			t.Fatalf("unbounded work %+v", w)
		}
		if (len(challenge) != auth.PowEncodedLen || len(nonce) != auth.PowNonceEncodedLen) && (w != auth.PowWork{}) {
			t.Fatalf("work on a wrong-length input %+v", w)
		}
		if err != nil {
			return
		}
		if auth.EncodePowChallenge(key, c) != challenge || cb != c.Bytes() || c.Difficulty > auth.PowMaxDifficulty {
			t.Fatalf("accepted a challenge that is not the key's own: %q", challenge)
		}
		n, derr := base64.RawURLEncoding.Strict().DecodeString(nonce)
		if derr != nil || len(n) != auth.PowNonceLen || auth.PowLeadingZeros(cb[:], n) < int(c.Difficulty) {
			t.Fatalf("accepted a proof below its difficulty: %q %q", challenge, nonce)
		}
	})
}
