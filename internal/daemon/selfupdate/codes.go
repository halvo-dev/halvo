package selfupdate

import (
	"errors"
	"strings"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/release"
)

// MaxDetailBytes bounds UpdateDaemonOutcome.detail (contract: ≤ 4096).
const MaxDetailBytes = 4096

// failure is a run failure with its fixed error code (SPEC-0012 D48,
// D49(4)) and the phase it happened in.
type failure struct {
	code  string
	phase daemonv1.UpdatePhase
	err   error
}

func (f *failure) Error() string { return f.code + ": " + f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

func fail(phase daemonv1.UpdatePhase, code apierrors.Code, err error) *failure {
	return &failure{code: string(code), phase: phase, err: err}
}

// verifierFailure maps a verifier error to its fixed code (the
// UpdateDaemonOutcome mapping of the contract).
func verifierFailure(phase daemonv1.UpdatePhase, err error) *failure {
	return &failure{code: string(VerifierCode(err)), phase: phase, err: err}
}

// VerifierCode is the D49(4) mapping: ErrKeysMissing release_keys_missing;
// ErrIndexExpired update_index_expired; ErrIndexFromFuture
// update_index_from_future; ErrIndexRollback update_index_rollback;
// ErrMismatch release_mismatch; ErrNotInIndex release_not_in_index;
// ErrState update_state_failed; ErrDowngrade validation_failed; every
// signature, parse, size, schema and artifact error release_signature_invalid.
func VerifierCode(err error) apierrors.Code {
	switch {
	case errors.Is(err, release.ErrKeysMissing):
		return apierrors.ReleaseKeysMissing
	case errors.Is(err, release.ErrIndexExpired):
		return apierrors.UpdateIndexExpired
	case errors.Is(err, release.ErrIndexFromFuture):
		return apierrors.UpdateIndexFromFuture
	case errors.Is(err, release.ErrIndexRollback):
		return apierrors.UpdateIndexRollback
	case errors.Is(err, release.ErrMismatch):
		return apierrors.ReleaseMismatch
	case errors.Is(err, release.ErrNotInIndex):
		return apierrors.ReleaseNotInIndex
	case errors.Is(err, release.ErrState):
		return apierrors.UpdateStateFailed
	case errors.Is(err, release.ErrDowngrade):
		return apierrors.ValidationFailed
	}
	return apierrors.ReleaseSignatureInvalid
}

// redact bounds a detail to MaxDetailBytes of printable UTF-8; query strings
// and user info of URLs are cut (no credentials, contract).
func redact(s string) string {
	var b strings.Builder
	for _, field := range strings.Fields(s) {
		if i := strings.Index(field, "://"); i >= 0 {
			rest := field[i+3:]
			if at := strings.LastIndex(rest, "@"); at >= 0 {
				rest = rest[at+1:]
			}
			if q := strings.IndexAny(rest, "?#"); q >= 0 {
				rest = rest[:q]
			}
			field = field[:i+3] + rest
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		for _, r := range field {
			if r == utf8.RuneError || r < 0x20 || r == 0x7f {
				r = '?'
			}
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) <= MaxDetailBytes {
		return out
	}
	cut := MaxDetailBytes
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut]
}
