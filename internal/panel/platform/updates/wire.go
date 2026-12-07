// Package updates is the panel side of SPEC-0012's self-update (TASK-0114):
// the channel index check, the update overview and preflight, the start of
// a panel update (request.json for the root helper) and of node updates
// (UpdateDaemon through NodeLink), the import of the helper's public state
// and the maintenance marker. The root helper itself (`halvo update apply`)
// is the subpackage helper; this file holds the two documents that cross the
// privilege boundary between them (D10, D29, D39, D49(2)).
package updates

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
)

// The fixed file system layout (SPEC-0012 D10, D11, D29, D39).
const (
	// RequestDir is owned by halvo and holds only request.json; the panel
	// writes and removes it, the helper only reads it through a directory fd.
	RequestDir = "/var/lib/halvo/update-requests"
	// RequestFile is the request's name inside RequestDir.
	RequestFile = "request.json"
	// StageFile is the pre-stage request inside RequestDir (TASK-0291):
	// the same format as request.json; the helper only downloads and
	// verifies its version, it never installs it.
	StageFile = "stage.json"
	// HelperDir is the helper's directory, root 0755 (D50): public/ is
	// readable by the panel user, private/ (0700) holds the journal, the
	// index state, staging, the verified copies and the dumps.
	HelperDir = "/var/lib/halvo-update"
	// PublicDir is the root-owned 0755 directory with the public state copy
	// and the maintenance marker; the panel only reads it.
	PublicDir = "/var/lib/halvo-update/public"
	// StateFile is the helper's journal name (in private/ 0600, its copy in
	// PublicDir 0644).
	StateFile = "state.json"
	// MaintenanceFile is the maintenance marker inside PublicDir (D39).
	MaintenanceFile = "maintenance"
	// UpdateEnvFile is the helper's root-owned configuration (D42).
	UpdateEnvFile = "/etc/halvo/update.env"
)

// Limits of the crossing documents (S-07).
const (
	// MaxRequestBytes bounds request.json (D10).
	MaxRequestBytes = 4 << 10
	// MaxStateBytes bounds state.json (detail ≤ 64 KiB plus the fields).
	MaxStateBytes = 128 << 10
	// MaxDetailBytes bounds a run's redacted detail (D12).
	MaxDetailBytes = 64 << 10
)

// Request is request.json {run_id, version, channel, requested_by} (D10,
// D49(2)). The helper trusts only Version and Channel, both re-validated;
// RunID names the journal entry and RequestedBy is never read by root.
type Request struct {
	RunID       string `json:"run_id"`
	Version     string `json:"version"`
	Channel     string `json:"channel"`
	RequestedBy string `json:"requested_by"`
}

var errRequest = errors.New("updates: invalid request")

// ParseRequest decodes request.json strictly: one object of at most
// MaxRequestBytes, exactly the four members, a valid run ID, a SemVer version
// without build metadata or a leading v, and channel stable or beta.
func ParseRequest(data []byte) (Request, error) {
	if len(data) > MaxRequestBytes {
		return Request{}, fmt.Errorf("%w: larger than %d bytes", errRequest, MaxRequestBytes)
	}
	var r Request
	if err := decodeStrict(data, &r); err != nil {
		return Request{}, fmt.Errorf("%w: %w", errRequest, err)
	}
	if err := ValidVersion(r.Version); err != nil {
		return Request{}, fmt.Errorf("%w: %w", errRequest, err)
	}
	if !ValidChannel(r.Channel) {
		return Request{}, fmt.Errorf("%w: channel", errRequest)
	}
	if !ids.Valid(ids.UpdateRun, r.RunID) {
		return Request{}, fmt.Errorf("%w: run_id", errRequest)
	}
	if r.RequestedBy != "" && !ids.Valid(ids.User, r.RequestedBy) {
		return Request{}, fmt.Errorf("%w: requested_by", errRequest)
	}
	return r, nil
}

// ValidChannel reports whether c is a release channel (D49(2)).
func ValidChannel(c string) bool { return c == release.ChannelStable || c == release.ChannelBeta }

// ValidVersion accepts exactly the ReleaseVersion schema: SemVer 2.0 without
// build metadata and without a leading v, at most 64 bytes.
func ValidVersion(v string) error {
	if v == "" || len(v) > 64 || strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return errors.New("updates: version must be SemVer without a leading v")
	}
	if _, err := release.ParseVersion(v); err != nil {
		return err
	}
	return nil
}

// Plain returns v without one leading "v" (internal/shared/version and Hello
// report it with one; the API never does).
func Plain(v string) string { return strings.TrimPrefix(v, "v") }

// Reportable returns Plain(v) if it is a valid ReleaseVersion and
// "0.0.0-dev" otherwise (a development build; it cannot self-update).
func Reportable(v string) string {
	if p := Plain(v); ValidVersion(p) == nil {
		return p
	}
	return "0.0.0-dev"
}

// The run states and steps of the API (UpdateRunState, UpdateStep).
const (
	StateRequested      = "requested"
	StateRunning        = "running"
	StateSucceeded      = "succeeded"
	StateFailed         = "failed"
	StateRolledBack     = "rolled_back"
	StateRollbackFailed = "rollback_failed"
)

// Finished reports whether state is terminal.
func Finished(state string) bool {
	switch state {
	case StateSucceeded, StateFailed, StateRolledBack, StateRollbackFailed:
		return true
	}
	return false
}

var validSteps = map[string]bool{
	"preflight": true, "maintenance_on": true, "dump": true, "cache": true, "install": true, "migrate": true,
	"restart": true, "health": true, "maintenance_off": true, "fetch": true, "verify": true, "stage": true,
	"check": true, "rollback": true,
}

// ValidStep reports whether s is an UpdateStep.
func ValidStep(s string) bool { return validSteps[s] }

// PublicState is the helper's journal (state.json, root 0600) and its public
// copy (root 0644, D11, D29): the last run and the helper's release source.
type PublicState struct {
	Schema int `json:"schema"`
	// Source is HALVO_UPDATE_BASE_URL of update.env (D49(2): preflight
	// release_source compares it with update.base_url).
	Source string `json:"source"`
	// Run is the last run; nil before the first.
	Run *StateRun `json:"run"`
}

// StateRun is one panel run as the helper journals it.
type StateRun struct {
	RunID         string `json:"run_id"`
	FromVersion   string `json:"from_version"`
	ToVersion     string `json:"to_version"`
	Channel       string `json:"channel"`
	State         string `json:"state"`
	Step          string `json:"step"`
	FailedStep    string `json:"failed_step"`
	ErrorCode     string `json:"error_code"`
	Detail        string `json:"detail"`
	MigrationsRan bool   `json:"migrations_ran"`
	// SchemaBefore is the goose version before the run (the restore rule
	// of D38(10), review F2).
	SchemaBefore int64 `json:"schema_before"`
	// MarkerCreated: this run created the maintenance marker, so only it
	// removes it (review F6).
	MarkerCreated bool `json:"marker_created"`
	// Resolved: an operator ran `halvo update resolve` after
	// rollback_failed; new runs may follow (review F6).
	Resolved   bool       `json:"resolved"`
	Dump       string     `json:"dump"`
	Cached     string     `json:"cached"`
	StartedAt  time.Time  `json:"started_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

var errCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ParsePublicState decodes and validates a state document (S-07): the panel
// reads only what passes, so a damaged copy never reaches the database.
func ParsePublicState(data []byte) (PublicState, error) {
	if len(data) > MaxStateBytes {
		return PublicState{}, errors.New("updates: state larger than the limit")
	}
	var st PublicState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return PublicState{}, fmt.Errorf("updates: state: %w", err)
	}
	if dec.More() {
		return PublicState{}, errors.New("updates: state: trailing data")
	}
	if st.Schema != 1 || len(st.Source) > 512 || !utf8.ValidString(st.Source) {
		return PublicState{}, errors.New("updates: state: schema or source")
	}
	if r := st.Run; r != nil {
		switch {
		case !ids.Valid(ids.UpdateRun, r.RunID), ValidVersion(r.ToVersion) != nil, !ValidChannel(r.Channel):
			return PublicState{}, errors.New("updates: state: run identity")
		case len(r.FromVersion) > 64, len(r.Detail) > MaxDetailBytes, !utf8.ValidString(r.Detail), !utf8.ValidString(r.FromVersion):
			return PublicState{}, errors.New("updates: state: run text")
		case r.Step != "" && !ValidStep(r.Step), r.FailedStep != "" && !ValidStep(r.FailedStep):
			return PublicState{}, errors.New("updates: state: run step")
		case r.ErrorCode != "" && !errCode.MatchString(r.ErrorCode):
			return PublicState{}, errors.New("updates: state: error code")
		case r.State != StateRunning && !Finished(r.State):
			return PublicState{}, errors.New("updates: state: run state")
		case Finished(r.State) != (r.FinishedAt != nil):
			return PublicState{}, errors.New("updates: state: finished_at")
		}
	}
	return st, nil
}

// decodeStrict decodes one JSON object with exactly the known members and
// nothing after it.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for k := range raw {
		if k != strings.ToLower(k) {
			return errors.New("member names must be lower case")
		}
	}
	return nil
}
