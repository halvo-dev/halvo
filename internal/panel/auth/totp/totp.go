// Package totp is Halvo's own RFC 6238 time-based one-time password
// implementation (SPEC-0009 D2): HMAC-SHA1, 6 digits, 30 s steps, a window
// of the current step ± 1. It holds no state; the replay protection (the
// last accepted step per user, D53) is the caller's compare-and-set. It is
// part of the security-critical auth path (S-10, S-16).
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is HMAC-SHA1 (D2); HMAC-SHA1 is not affected by SHA-1 collisions
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"net/url"
	"time"
)

// Parameters of SPEC-0009 D2.
const (
	// SecretBytes is the length of a generated secret (160 bits).
	SecretBytes = 20
	// Digits is the length of a code.
	Digits = 6
	// Period is the length of a time step.
	Period = 30 * time.Second
	// Skew is the number of steps accepted before and after the current
	// one.
	Skew = 1
)

// Encoding is the secret's text form: base32 (RFC 4648) without padding,
// as authenticator apps expect it.
var Encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrFormat is a code that is not exactly Digits ASCII digits.
var ErrFormat = errors.New("totp: a code is 6 digits")

// NewSecret returns SecretBytes random bytes.
func NewSecret() []byte {
	b := make([]byte, SecretBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return b
}

// Step returns the RFC 6238 time step of t (T0 = Unix epoch).
func Step(t time.Time) uint64 {
	s := t.Unix()
	if s < 0 {
		return 0
	}
	return uint64(s) / uint64(Period/time.Second)
}

// HOTP returns the RFC 4226 code of counter with the given number of
// digits (6–9) as a zero-padded decimal string.
func HOTP(secret []byte, counter uint64, digits int) string {
	if digits < 6 || digits > 9 {
		panic("totp: digits must be 6–9")
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	v := bin % mod
	out := make([]byte, digits)
	for i := digits - 1; i >= 0; i-- {
		out[i] = byte('0' + v%10)
		v /= 10
	}
	return string(out)
}

// Code returns the Digits-digit code of step.
func Code(secret []byte, step uint64) string { return HOTP(secret, step, Digits) }

// Parse checks that input is a code: exactly Digits ASCII digits, nothing
// else (no spaces, signs or Unicode digits); input of another length is
// refused before any byte is looked at (S-07).
func Parse(input string) (string, error) {
	if len(input) != Digits {
		return "", ErrFormat
	}
	for i := 0; i < len(input); i++ {
		if input[i] < '0' || input[i] > '9' {
			return "", ErrFormat
		}
	}
	return input, nil
}

// Verify checks code against the steps now-Skew … now+Skew and returns the
// matching step that is greater than last (the last accepted step; 0 when
// none was accepted yet). ok is false for a wrong code and for a code whose
// only matching step is ≤ last (a replay, D2). Every candidate step is
// compared in constant time.
func Verify(secret []byte, code string, now time.Time, last uint64) (step uint64, ok bool) {
	c, err := Parse(code)
	if err != nil {
		return 0, false
	}
	cur := Step(now)
	for d := -Skew; d <= Skew; d++ {
		if d < 0 && cur < uint64(-d) {
			continue
		}
		s := cur + uint64(d)
		match := subtle.ConstantTimeCompare([]byte(Code(secret, s)), []byte(c)) == 1
		if match && s > last && !ok {
			step, ok = s, true
		}
	}
	return step, ok
}

// URI is the otpauth:// key URI of a secret for issuer and account (the
// de-facto Key Uri Format of authenticator apps).
func URI(issuer, account string, secret []byte) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", Encoding.EncodeToString(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + label + "?" + q.Encode()
}
