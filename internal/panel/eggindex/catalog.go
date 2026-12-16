package eggindex

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// The signed egg catalog (SPEC-0012 D24 as amended on 2026-12-16,
// TASK-0619): Halvo's default source at eggs.halvo.dev is an index signed
// with the catalog key, a trust root separate from the release keys. The
// pipeline in tools/eggcatalog builds and verifies it with the functions
// below, so a catalog passes the same checks the panel applies.

// CatalogChecker returns the production checker: a signature from one of
// the catalog key slots (release.NewCatalogVerifier), never from a release
// key. It never returns nil: while both slots are empty every check fails
// with release.ErrKeysMissing, so the default source is refused rather
// than accepted unsigned.
func CatalogChecker() Checker {
	v, err := release.NewCatalogVerifier()
	if err != nil {
		return func([]byte, []byte) error { return err }
	}
	return verifierChecker(v)
}

// NewCatalogChecker returns a checker for the given catalog public keys:
// the tools that verify a catalog with an explicit key file and tests with
// throwaway keys. The panel uses CatalogChecker only.
func NewCatalogChecker(keys ...release.PublicKey) (Checker, error) {
	v, err := release.NewVerifier(keys)
	if err != nil {
		return nil, err
	}
	return verifierChecker(v), nil
}

func verifierChecker(v *release.Verifier) Checker {
	return func(data, sigs []byte) error {
		_, err := v.VerifySigned(data, sigs, MaxIndexBytes)
		return err
	}
}

// VerifyCatalog checks an index and its ".sigs" document as the panel
// accepts its default source (fetchIndex): the signature over the exact
// bytes through check before anything is parsed (a nil check refuses),
// then ParseIndex, an expires_at after now and an issued_at at most
// MaxFutureSkew after now. The rollback check against the last accepted
// index is the caller's. ErrorCode maps a returned error to the source
// error code the panel would store.
func VerifyCatalog(check Checker, data, sigs []byte, now time.Time) (*Index, error) {
	if len(data) > MaxIndexBytes {
		return nil, failed(StateInvalid, "too_large")
	}
	if len(sigs) > MaxSigsBytes {
		return nil, failed(StateInvalid, "signature_invalid")
	}
	if check == nil || check(data, sigs) != nil {
		return nil, failed(StateInvalid, "signature_invalid")
	}
	idx, err := ParseIndex(data)
	if err != nil {
		return nil, err
	}
	if !now.Before(idx.ExpiresAt) {
		return nil, failed(StateExpired, "index_expired")
	}
	if idx.IssuedAt.After(now.Add(MaxFutureSkew)) {
		return nil, failed(StateInvalid, "index_from_future")
	}
	return idx, nil
}

// CheckEgg checks a fetched egg file against its index entry as Import
// does before the SPEC-0002 preview: at most MaxEggBytes and exactly the
// entry's SHA-256.
func CheckEgg(e Entry, data []byte) error {
	if len(data) > MaxEggBytes {
		return failed(StateInvalid, "egg_too_large")
	}
	sum := sha256.Sum256(data)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(e.SHA256)) != 1 {
		return failed(StateInvalid, "egg_sha256_mismatch")
	}
	return nil
}

// ErrorCode returns the error code of an error from ParseIndex,
// VerifyCatalog or CheckEgg, and "" for any other error.
func ErrorCode(err error) string {
	if fe, ok := errors.AsType[*fetchErr](err); ok {
		return fe.code
	}
	return ""
}
