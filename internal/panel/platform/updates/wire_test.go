package updates

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
)

// SPEC-0012 D10, D49(2), S-07 (TASK-0114 negative 1): request.json is
// parsed strictly; only a valid run ID, SemVer version and channel pass.
func TestParseRequest(t *testing.T) {
	run, user := ids.New(ids.UpdateRun), ids.New(ids.User)
	good := fmt.Sprintf(`{"run_id":%q,"version":"1.2.0","channel":"stable","requested_by":%q}`, run, user)
	if r, err := ParseRequest([]byte(good)); err != nil || r.Version != "1.2.0" || r.Channel != "stable" || r.RunID != run {
		t.Fatalf("%+v %v", r, err)
	}
	for name, in := range map[string]string{
		"oversized":      good + strings.Repeat(" ", MaxRequestBytes),
		"leading v":      strings.Replace(good, `"1.2.0"`, `"v1.2.0"`, 1),
		"build metadata": strings.Replace(good, `"1.2.0"`, `"1.2.0+x"`, 1),
		"shell":          strings.Replace(good, `"1.2.0"`, `"1.2.0;id"`, 1),
		"channel":        strings.Replace(good, `"stable"`, `"nightly"`, 1),
		"unspecified":    strings.Replace(good, `"stable"`, `""`, 1),
		"run id":         strings.Replace(good, run, "run_x", 1),
		"user":           strings.Replace(good, user, "root", 1),
		"unknown member": strings.Replace(good, `}`, `,"url":"https://evil"}`, 1),
		"upper-case key": strings.Replace(good, `"version"`, `"VERSION"`, 1),
		"trailing data":  good + `{}`,
		"not an object":  `[]`,
	} {
		if _, err := ParseRequest([]byte(in)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// SPEC-0012 D49(4): the fixed verifier mapping.
func TestVerifierCode(t *testing.T) {
	for err, want := range map[error]apierrors.Code{
		release.ErrKeysMissing:      apierrors.ReleaseKeysMissing,
		release.ErrIndexExpired:     apierrors.UpdateIndexExpired,
		release.ErrIndexFromFuture:  apierrors.UpdateIndexFromFuture,
		release.ErrIndexRollback:    apierrors.UpdateIndexRollback,
		release.ErrMismatch:         apierrors.ReleaseMismatch,
		release.ErrNotInIndex:       apierrors.ReleaseNotInIndex,
		release.ErrState:            apierrors.UpdateStateFailed,
		errStateRecord:              apierrors.UpdateStateFailed,
		release.ErrDowngrade:        apierrors.ValidationFailed,
		release.ErrSignatureInvalid: apierrors.ReleaseSignatureInvalid,
		release.ErrMalformed:        apierrors.ReleaseSignatureInvalid,
		release.ErrTooLarge:         apierrors.ReleaseSignatureInvalid,
		release.ErrArtifactDigest:   apierrors.ReleaseSignatureInvalid,
		release.ErrArtifactSize:     apierrors.ReleaseSignatureInvalid,
		errors.New("anything else"): apierrors.ReleaseSignatureInvalid,
	} {
		if got := VerifierCode(fmt.Errorf("wrapped: %w", err)); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
}

// SPEC-0012 D11, D29: a damaged public state is never imported.
func TestParsePublicState(t *testing.T) {
	run := ids.New(ids.UpdateRun)
	ok := fmt.Sprintf(`{"schema":1,"source":"https://r","run":{"run_id":%q,"from_version":"1.1.0","to_version":"1.2.0","channel":"stable","state":"running","step":"dump","failed_step":"","error_code":"","detail":"","migrations_ran":false,"dump":"","cached":"","started_at":"2026-11-26T12:00:00Z","updated_at":"2026-11-26T12:00:00Z","finished_at":null}}`, run)
	if _, err := ParsePublicState([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{
		"schema":         strings.Replace(ok, `"schema":1`, `"schema":2`, 1),
		"step":           strings.Replace(ok, `"dump",`, `"format_disk",`, 1),
		"state":          strings.Replace(ok, `"running"`, `"exploded"`, 1),
		"finished open":  strings.Replace(ok, `"running"`, `"succeeded"`, 1),
		"error code":     strings.Replace(ok, `"error_code":""`, `"error_code":"Bad Code"`, 1),
		"unknown member": strings.Replace(ok, `"schema":1`, `"schema":1,"x":1`, 1),
		"oversized":      strings.Replace(ok, `"detail":""`, `"detail":"`+strings.Repeat("x", MaxStateBytes)+`"`, 1),
	} {
		if _, err := ParsePublicState([]byte(in)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// SPEC-0012 D17, D41: contract comparison and node compatibility.
func TestContracts(t *testing.T) {
	for _, c := range []struct {
		a, b  string
		newer bool
	}{{"v1.10", "v1.9", true}, {"v1.9", "v1.9", false}, {"v1.8", "v1.9", false}, {"v2.0", "v1.99", true}} {
		if got := newerContract(c.a, c.b); got != c.newer {
			t.Errorf("newerContract(%s, %s) = %v", c.a, c.b, got)
		}
	}
	v := func(s string) *string { return &s }
	// The daemons of the first release speak v1.11: previous, so that the panel
	// still offers them the update.
	for contract, want := range map[string]openapi.NodeUpdateStateCompatibility{"v1.13": "current", "v1.12": "previous", "v1.11": "previous",
		"v1.10": "previous", "v1.9": "outdated"} {
		if got := compatibility(v(contract)); got != want {
			t.Errorf("compatibility(%s) = %s, want %s", contract, got, want)
		}
	}
	if compatibility(nil) != "unknown" {
		t.Error("a node without a version is not unknown")
	}
	if Reportable("v1.2.3") != "1.2.3" || Reportable("dev") != "0.0.0-dev" {
		t.Fatal("Reportable")
	}
}
