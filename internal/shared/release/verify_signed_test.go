package release_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// signedDoc stands for the signed egg index (SPEC-0012 D24): arbitrary
// bytes, not one of the release documents.
var signedDoc = []byte("{\"schema\":1,\"eggs\":[]}\n\x00\xff")

const signedMax = 1 << 10

func TestVerifySignedValid(t *testing.T) {
	key := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	id, err := v.VerifySigned(signedDoc, key.Sign(signedDoc), signedMax)
	if err != nil {
		t.Fatalf("VerifySigned: %v", err)
	}
	if id != key.PublicKey().KeyID() {
		t.Fatalf("key ID = %s, want %s", id, key.PublicKey().KeyID())
	}
	// Exactly maxBytes is accepted.
	if _, err := v.VerifySigned(signedDoc, key.Sign(signedDoc), len(signedDoc)); err != nil {
		t.Fatalf("data of exactly maxBytes: %v", err)
	}
	// The key in slot 2 among refused signatures is found and reported.
	second := releasetest.NewKey(t)
	unknown := releasetest.NewKey(t)
	v2, err := release.NewVerifier([]release.PublicKey{key.PublicKey(), second.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	tc := releasetest.TrustedComment(signedDoc)
	sigs := releasetest.Sigs(unknown.Entry(signedDoc, tc), second.LegacyEntry(signedDoc, tc), second.Entry(signedDoc, tc))
	if id, err := v2.VerifySigned(signedDoc, sigs, signedMax); err != nil || id != second.PublicKey().KeyID() {
		t.Fatalf("slot 2 key: id = %s, err = %v", id, err)
	}
}

func TestAttackVerifySigned(t *testing.T) {
	key := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{key.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	good := key.Sign(signedDoc)
	tc := releasetest.TrustedComment(signedDoc)

	flippedSig := key.Entry(signedDoc, tc)
	blob, err := base64.StdEncoding.DecodeString(flippedSig.Signature)
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)-1] ^= 0x01
	flippedSig.Signature = base64.StdEncoding.EncodeToString(blob)

	tamperedComment := key.Entry(signedDoc, tc)
	tamperedComment.TrustedComment = tc + "\tfile:other"

	tamperedData := bytes.Clone(signedDoc)
	tamperedData[0] ^= 0x01

	bigData := bytes.Repeat([]byte("x"), signedMax+1)
	bigSigs := append(bytes.Repeat([]byte(" "), release.MaxSigsBytes), good...)

	cases := []struct {
		name     string
		data     []byte
		sigs     []byte
		maxBytes int
		want     []error
	}{
		{"tampered data", tamperedData, good, signedMax, []error{release.ErrSignatureInvalid, release.ErrBadSignature}},
		{"appended data", append(bytes.Clone(signedDoc), ' '), good, signedMax, []error{release.ErrSignatureInvalid, release.ErrBadSignature}},
		{"tampered signature", signedDoc, releasetest.Sigs(flippedSig), signedMax, []error{release.ErrSignatureInvalid, release.ErrBadSignature}},
		{"tampered trusted comment", signedDoc, releasetest.Sigs(tamperedComment), signedMax, []error{release.ErrSignatureInvalid, release.ErrBadGlobalSignature}},
		{"truncated sigs document", signedDoc, good[:len(good)-1], signedMax, []error{release.ErrSignatureInvalid, release.ErrMalformed}},
		{"unknown key", signedDoc, other.Sign(signedDoc), signedMax, []error{release.ErrSignatureInvalid, release.ErrUnknownKeyID}},
		{"legacy Ed from the trusted key", signedDoc, releasetest.Sigs(key.LegacyEntry(signedDoc, tc)), signedMax, []error{release.ErrSignatureInvalid, release.ErrLegacyAlgorithm}},
		{"oversize data", bigData, key.Sign(bigData), signedMax, []error{release.ErrTooLarge}},
		{"data one byte over maxBytes", signedDoc, good, len(signedDoc) - 1, []error{release.ErrTooLarge}},
		{"oversize sigs", signedDoc, bigSigs, signedMax, []error{release.ErrSignatureInvalid, release.ErrTooLarge}},
		{"empty signature list", signedDoc, []byte(`{"signatures":[]}`), signedMax, []error{release.ErrSignatureInvalid, release.ErrMalformed}},
		{"empty sigs document", signedDoc, []byte{}, signedMax, []error{release.ErrSignatureInvalid, release.ErrMalformed}},
		{"no sigs document", signedDoc, nil, signedMax, []error{release.ErrSignatureInvalid, release.ErrMalformed}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, err := v.VerifySigned(c.data, c.sigs, c.maxBytes)
			if err == nil {
				t.Fatalf("accepted with key %s", id)
			}
			if id != (release.KeyID{}) {
				t.Fatalf("key ID %s returned with error %v", id, err)
			}
			for _, w := range c.want {
				if !errors.Is(err, w) {
					t.Fatalf("err = %v, want %v", err, w)
				}
			}
		})
	}
	for _, m := range []int{0, -1} {
		if _, err := v.VerifySigned(signedDoc, good, m); err == nil {
			t.Fatalf("maxBytes %d accepted", m)
		}
	}
}
