package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// spec0012Manifest is every SPEC-0012 operation of TASK-0111
// (testdata/spec0012-operations.json), in the spec0011Operation shape: route,
// access class, owner task, transfer annotation, permission, every error code
// (the implicit maintenance included), success status and JSON body schemas.
var spec0012Manifest = func() []spec0011Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0012-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0011Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

// spec0012ErrorStatuses are the new codes of SPEC-0012 § Contract delta (D13,
// D35, D45(3)).
var spec0012ErrorStatuses = map[apierrors.Code]int{
	"maintenance": 503, "release_keys_missing": 503, "release_signature_invalid": 502, "update_index_expired": 503,
	"update_preflight_failed": 409, "update_in_progress": 409, "update_unsupported_platform": 422, "update_panel_first": 409,
	"setup_code_invalid": 401, "setup_completed": 404, "setup_not_initialized": 409, "schema_too_new": 503,
	// D49(3), D49(4) (TASK-0111 contract review).
	"update_index_from_future": 502, "update_index_rollback": 502, "release_mismatch": 502, "release_not_in_index": 502,
	"update_state_failed": 503, "setup_step_done": 409,
}

// spec0012VerifierCodes are the fixed codes of the release verifier's
// refusals (D48, D49(4)) that both update starts list.
var spec0012VerifierCodes = []apierrors.Code{
	"release_keys_missing", "update_index_expired", "update_index_from_future", "update_index_rollback",
	"release_mismatch", "release_not_in_index", "release_signature_invalid", "update_state_failed",
}

// spec0012PermissionKeys are the new keys of § Contract delta (D9, D10, D15).
var spec0012PermissionKeys = []permissions.Permission{"admin.updates.read", "admin.updates.manage"}

// withSpec0012Errors adds the implicit maintenance code (SPEC-0012 D13) to the
// frozen error list of an earlier operation outside the public access class;
// withSpec0011Errors calls it, so every historical test that extends its
// frozen list sees the SPEC-0012 addition (and, through withSpec0013Errors,
// SPEC-0013's).
func withSpec0012Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	if class, ok := permissions.OperationClass(id); !ok || class == permissions.ClassPublic {
		return withSpec0013Errors(id, frozen)
	}
	codes := append(slices.Clone(frozen), "maintenance")
	slices.Sort(codes)
	// SPEC-0013 (TASK-0120) adds its codes to earlier operations too.
	return withSpec0013Errors(id, slices.Compact(codes))
}

// spec0012Events are the SPEC-0012 events (D47(5)) with their subjects; every
// one is an admin event of panel/platform with a webhook and no mail.
var spec0012Events = map[string][]string{
	"admin:update.start":            {"update_run"},
	"admin:update.node-start":       {"node", "update_run"},
	"admin:egg-index.source-add":    {"egg_index_source"},
	"admin:egg-index.source-delete": {"egg_index_source"},
	"admin:setup.complete":          {},
}

// spec0012NotRecorded are the write operations SPEC-0012 adds to not_recorded
// (D47(5)): the update check and the setup operations before completion.
var spec0012NotRecorded = []string{"checkForUpdates", "createSetupSession", "handoverSetupSession", "updateSetupStep"}

const (
	spec0012EventCount   = 5 // len(spec0012Events)
	spec0012SettingCount = 3 // update.base_url, update.channel, app.default_locale (D45(6))
)

// spec0012AccessClass is the one class SPEC-0012 appends to
// contracts/access.yaml (D45(9)).
const spec0012AccessClass = "  - class: setup_session\n"

// withoutSpec0012AccessClass returns the access catalog without the appended
// setup_session class and the later avatar class, so the earlier "access matrix unchanged" tests keep
// pinning every other byte.
func withoutSpec0012AccessClass(t *testing.T, text string) string {
	t.Helper()
	text = withoutTask0514AccessClass(t, text)
	before, _, ok := strings.Cut(text, spec0012AccessClass)
	if !ok || strings.Count(text, "  - class: ") != strings.Count(before, "  - class: ")+1 {
		t.Fatal("setup_session must be the last access class (SPEC-0012 D45(9))")
	}
	return before
}
