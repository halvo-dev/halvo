package release

import (
	"errors"
	"fmt"
)

// Sentinel errors. Callers match them with errors.Is and map them to error
// codes; the verifier itself never produces API error codes (SPEC-0012 D47).
var (
	// ErrKeysMissing: both built-in key slots are empty (release_keys_missing).
	ErrKeysMissing = errors.New("release: no built-in release key")
	// ErrSignatureInvalid: no signature from a trusted key verifies
	// (release_signature_invalid). The more specific errors below are joined
	// to it per refused signature.
	ErrSignatureInvalid = errors.New("release: no valid signature from a built-in key")
	// ErrLegacyAlgorithm: a minisign signature uses the legacy "Ed" algorithm.
	ErrLegacyAlgorithm = errors.New("release: legacy minisign Ed signature refused")
	// ErrUnknownKeyID: the signature's key ID matches no trusted key.
	ErrUnknownKeyID = errors.New("release: unknown key ID")
	// ErrBadSignature: the Ed25519 signature over the file does not verify.
	ErrBadSignature = errors.New("release: signature does not verify")
	// ErrBadGlobalSignature: the global signature over signature and trusted
	// comment does not verify.
	ErrBadGlobalSignature = errors.New("release: global signature does not verify")
	// ErrTooLarge: an input exceeds its size or entry limit.
	ErrTooLarge = errors.New("release: input too large")
	// ErrMalformed: an input is not well-formed.
	ErrMalformed = errors.New("release: malformed input")
	// ErrUnsupportedSchema: the schema number is not 1.
	ErrUnsupportedSchema = errors.New("release: unsupported schema")
	// ErrIndexExpired: the channel index is past expires_at
	// (update_index_expired).
	ErrIndexExpired = errors.New("release: channel index expired")
	// ErrIndexFromFuture: the channel index's issued_at lies more than
	// MaxIndexClockSkew after the local clock (SPEC-0012 D48(2)).
	ErrIndexFromFuture = errors.New("release: channel index issued in the future")
	// ErrIndexRollback: the channel index is older than the last accepted one.
	ErrIndexRollback = errors.New("release: channel index older than the last accepted one")
	// ErrNotInIndex: the manifest or version is not listed in the index.
	ErrNotInIndex = errors.New("release: manifest not listed in the channel index")
	// ErrMismatch: product, channel or version differ from what was expected.
	ErrMismatch = errors.New("release: product, channel or version mismatch")
	// ErrDowngrade: the release is not newer than the installed version.
	ErrDowngrade = errors.New("release: version is not newer than the installed version")
	// ErrArtifactSize: an artifact's length differs from the manifest.
	ErrArtifactSize = errors.New("release: artifact size mismatch")
	// ErrArtifactDigest: an artifact's SHA-256 differs from the manifest.
	ErrArtifactDigest = errors.New("release: artifact SHA-256 mismatch")
	// ErrState: the index state file is unreadable or invalid.
	ErrState = errors.New("release: invalid index state")
)

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, args...))
}

func tooLarge(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTooLarge, fmt.Sprintf(format, args...))
}
