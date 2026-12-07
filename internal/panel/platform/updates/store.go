package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
)

// Run is one row of updates.runs.
type Run struct {
	ID          string
	Target      string
	NodeID      *string
	FromVersion *string
	ToVersion   string
	Channel     string
	State       string
	Step        *string
	FailedStep  *string
	ErrorCode   *string
	Detail      *string
	RequestedBy *string
	CommandID   *string
	Epoch       *int64
	BytesDone   int64
	BytesTotal  int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
	FinishedAt  *time.Time
}

// API is the UpdateRun of the run.
func (r Run) API() openapi.UpdateRun {
	out := openapi.UpdateRun{
		Id: r.ID, Target: openapi.UpdateRunTarget(r.Target), NodeId: r.NodeID, FromVersion: r.FromVersion,
		ToVersion: r.ToVersion, Channel: openapi.ReleaseChannel(r.Channel), State: openapi.UpdateRunState(r.State),
		ErrorCode: r.ErrorCode, Detail: r.Detail, RequestedBy: r.RequestedBy,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.Step != nil {
		out.Step = ptr(openapi.UpdateStep(*r.Step))
	}
	if r.FailedStep != nil {
		out.FailedStep = ptr(openapi.UpdateStep(*r.FailedStep))
	}
	if r.FinishedAt != nil {
		out.FinishedAt = ptr(r.FinishedAt.UTC())
	}
	return out
}

const runColumns = `id, target, node_id, from_version, to_version, channel, state, step, failed_step, error_code, detail,
	requested_by, command_id, epoch, bytes_done, bytes_total, created_at, updated_at, finished_at`

var errRunNotFound = errors.New("updates: run not found")

func newRunID() string { return ids.New(ids.UpdateRun) }

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.Target, &r.NodeID, &r.FromVersion, &r.ToVersion, &r.Channel, &r.State, &r.Step, &r.FailedStep,
		&r.ErrorCode, &r.Detail, &r.RequestedBy, &r.CommandID, &r.Epoch, &r.BytesDone, &r.BytesTotal, &r.CreatedAt, &r.UpdatedAt, &r.FinishedAt)
	return r, err
}

func insertRun(ctx context.Context, q db.DBTX, r Run) error {
	_, err := q.Exec(ctx, `INSERT INTO updates.runs (`+runColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`,
		r.ID, r.Target, r.NodeID, r.FromVersion, r.ToVersion, r.Channel, r.State, r.Step, r.FailedStep, r.ErrorCode, r.Detail,
		r.RequestedBy, r.CommandID, r.Epoch, r.BytesDone, r.BytesTotal, r.CreatedAt, r.UpdatedAt, r.FinishedAt)
	return err
}

func getRun(ctx context.Context, q db.DBTX, id string) (Run, error) {
	if !ids.Valid(ids.UpdateRun, id) {
		return Run{}, errRunNotFound
	}
	r, err := scanRun(q.QueryRow(ctx, `SELECT `+runColumns+` FROM updates.runs WHERE id = $1`, id))
	if db.IsNoRows(err) {
		return Run{}, errRunNotFound
	}
	return r, err
}

func queryRuns(ctx context.Context, q db.DBTX, tail string, args ...any) ([]Run, error) {
	rows, err := q.Query(ctx, `SELECT `+runColumns+` FROM updates.runs `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// storedIndex is updates.index_state with the parsed manifest.
type storedIndex struct {
	Channel                    string
	State                      string
	CheckedAt                  *time.Time
	IssuedAt, ExpiresAt        time.Time
	ErrorCode                  *string
	IndexJSON, IndexSigs       []byte
	ManifestJSON, ManifestSigs []byte
	// Manifest is ManifestJSON parsed (it was verified when stored).
	Manifest *release.Manifest
}

// api is the UpdateIndexState; an accepted index past its deadline reads
// expired (D2), another channel's never_checked.
func (st storedIndex) api(now time.Time, channel string) openapi.UpdateIndexState {
	if st.CheckedAt == nil || st.Channel != channel {
		return openapi.UpdateIndexState{State: openapi.UpdateIndexNeverChecked}
	}
	out := openapi.UpdateIndexState{State: openapi.UpdateIndexStateState(st.State), CheckedAt: ptr(st.CheckedAt.UTC()), ErrorCode: st.ErrorCode}
	if !st.IssuedAt.IsZero() {
		out.IssuedAt, out.ExpiresAt = ptr(st.IssuedAt.UTC()), ptr(st.ExpiresAt.UTC())
	}
	if st.State == string(openapi.UpdateIndexFresh) && !now.Before(st.ExpiresAt) {
		out.State, out.ErrorCode = openapi.UpdateIndexExpired, ptr(string(apierrors.UpdateIndexExpired))
	}
	return out
}

func (s *Service) loadIndex(ctx context.Context, q db.DBTX) (storedIndex, error) {
	var st storedIndex
	var issued, expires *time.Time
	err := q.QueryRow(ctx, `SELECT channel, state, checked_at, issued_at, expires_at, error_code, index_json, index_sigs, manifest_json, manifest_sigs
		FROM updates.index_state`).Scan(&st.Channel, &st.State, &st.CheckedAt, &issued, &expires, &st.ErrorCode,
		&st.IndexJSON, &st.IndexSigs, &st.ManifestJSON, &st.ManifestSigs)
	if db.IsNoRows(err) {
		return storedIndex{}, nil
	}
	if err != nil {
		return storedIndex{}, fmt.Errorf("updates: index state: %w", err)
	}
	if issued != nil && expires != nil {
		st.IssuedAt, st.ExpiresAt = *issued, *expires
	}
	if st.ManifestJSON != nil {
		if m, err := release.ParseManifest(st.ManifestJSON); err == nil {
			st.Manifest = m
		}
	}
	return st, nil
}

// storeIndex writes the check result. keep leaves the stored index and
// manifest bytes unchanged (unreachable keeps the last accepted index).
func storeIndex(ctx context.Context, q db.DBTX, st storedIndex, keep bool) error {
	var issued, expires *time.Time
	if !st.IssuedAt.IsZero() {
		issued, expires = &st.IssuedAt, &st.ExpiresAt
	}
	if keep {
		_, err := q.Exec(ctx, `INSERT INTO updates.index_state (channel, state, checked_at, error_code) VALUES ($1, $2, $3, $4)
			ON CONFLICT (singleton) DO UPDATE SET state = EXCLUDED.state, checked_at = EXCLUDED.checked_at, error_code = EXCLUDED.error_code,
			channel = EXCLUDED.channel,
			index_json = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.index_json END,
			index_sigs = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.index_sigs END,
			manifest_json = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.manifest_json END,
			manifest_sigs = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.manifest_sigs END,
			issued_at = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.issued_at END,
			expires_at = CASE WHEN updates.index_state.channel = EXCLUDED.channel THEN updates.index_state.expires_at END`,
			st.Channel, st.State, st.CheckedAt, st.ErrorCode)
		return err
	}
	_, err := q.Exec(ctx, `INSERT INTO updates.index_state (channel, state, checked_at, issued_at, expires_at, error_code, index_json, index_sigs, manifest_json, manifest_sigs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (singleton) DO UPDATE SET channel = EXCLUDED.channel, state = EXCLUDED.state, checked_at = EXCLUDED.checked_at,
		issued_at = EXCLUDED.issued_at, expires_at = EXCLUDED.expires_at, error_code = EXCLUDED.error_code,
		index_json = EXCLUDED.index_json, index_sigs = EXCLUDED.index_sigs, manifest_json = EXCLUDED.manifest_json, manifest_sigs = EXCLUDED.manifest_sigs`,
		st.Channel, st.State, st.CheckedAt, issued, expires, st.ErrorCode, st.IndexJSON, st.IndexSigs, st.ManifestJSON, st.ManifestSigs)
	return err
}

func marshalRequest(r Request) ([]byte, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxRequestBytes {
		return nil, errors.New("updates: request too large")
	}
	return data, nil
}

// Activity of D47(5).
var (
	adminUpdateStart     = genactivity.AdminUpdateStart
	adminUpdateNodeStart = genactivity.AdminUpdateNodeStart
)

func adminUpdateStartProps(from, to string) genactivity.AdminUpdateStartProperties {
	return genactivity.AdminUpdateStartProperties{FromVersion: from, ToVersion: to}
}

func subject(kind, id string) genactivity.Subject { return genactivity.Subject{Type: kind, ID: id} }

func (s *Service) record(ctx context.Context, tx pgx.Tx, ev genactivity.Event) error {
	if s.Recorder == nil {
		return nil
	}
	return s.Recorder.Record(ctx, tx, ev)
}

var errSudoRequired = auth.ErrSudoRequired

// sudoSession reports whether ctx carries a session in sudo mode at now; an
// API key is refused (ErrKeyNotAllowed: a key has no sudo ticket).
func sudoSession(ctx context.Context, now time.Time) (bool, error) {
	if _, key := auth.APIKeyFrom(ctx); key {
		return false, auth.ErrKeyNotAllowed
	}
	sess, ok := auth.SessionFrom(ctx)
	if !ok {
		return false, auth.ErrUnauthorized
	}
	return sess.Sudo(now), nil
}
