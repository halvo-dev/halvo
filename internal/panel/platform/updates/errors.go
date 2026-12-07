package updates

import (
	"errors"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/release"
)

// errStateRecord marks a failure to persist the accepted index (D48(4)):
// the index is then not trusted (update_state_failed).
var errStateRecord = errors.New("updates: index state not recorded")

// VerifierCode is the fixed mapping of verifier errors to error codes
// (SPEC-0012 D49(4), UpdateIndexState): the panel's index checks, the start
// operations and the root helper all use it. ErrDowngrade is a request
// error (validation_failed); every other release error (signature, parse,
// size, schema, artifact size or digest) is release_signature_invalid.
func VerifierCode(err error) apierrors.Code {
	switch {
	case err == nil:
		return ""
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
	case errors.Is(err, release.ErrState), errors.Is(err, errStateRecord):
		return apierrors.UpdateStateFailed
	case errors.Is(err, release.ErrDowngrade):
		return apierrors.ValidationFailed
	default:
		return apierrors.ReleaseSignatureInvalid
	}
}

// verifierProblem is the API problem of a verifier error.
func verifierProblem(err error) error {
	code := VerifierCode(err)
	switch code {
	case apierrors.ValidationFailed:
		return problem.Validation(problem.Field("/version", apierrors.ValidationFailed))
	case apierrors.ReleaseKeysMissing:
		return problem.New(code, "The panel has no built-in release key; self-update is unavailable.")
	case apierrors.UpdateIndexExpired:
		return problem.New(code, "The update information is outdated; check for updates again.")
	case apierrors.UpdateStateFailed:
		return problem.New(code, "The update index state cannot be recorded.")
	default:
		return problem.New(code, "The release information did not verify.")
	}
}
