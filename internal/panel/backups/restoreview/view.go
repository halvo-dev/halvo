// Package restoreview projects the durable restore history for server polling.
package restoreview

import (
	"context"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Result is the current/latest restore, including warnings after DONE.
type Result struct {
	ID, ServerID, BackupID, Mode, State string
	Phase, ErrorCode                    *string
	PreBackupID                         *string
	CreatedAt                           time.Time
	SkippedAbsoluteSymlinks             *int64
	SkippedSample                       []string
}

// JSON maps the shared read model to the frozen Restore API model.
func (r *Result) JSON() *openapi.Restore {
	if r == nil {
		return nil
	}
	out := &openapi.Restore{Id: r.ID, ServerId: r.ServerID, BackupId: r.BackupID,
		Mode: openapi.BackupRestoreMode(r.Mode), State: openapi.RestoreState(r.State), CreatedAt: r.CreatedAt,
		SkippedAbsoluteSymlinks: r.SkippedAbsoluteSymlinks, PreBackupId: r.PreBackupID}
	if r.Phase != nil {
		phase := openapi.BackupRestorePhase(*r.Phase)
		out.PhaseReached = &phase
	}
	if r.ErrorCode != nil {
		code := problem.TypeURI(*r.ErrorCode)
		out.ErrorType = &code
	}
	if r.SkippedSample != nil {
		sample := append([]string{}, r.SkippedSample...)
		out.SkippedSample = &sample
	}
	return out
}

// ForServers batches the already-authorized server IDs so list polling does
// not add a query per server. The active fence and this latest pointer differ.
func ForServers(ctx context.Context, q db.DBTX, servers []string) (map[string]*Result, error) {
	rows, err := q.Query(ctx, `SELECT r.id,r.server_id,r.backup_id,r.mode,r.state,r.phase_reached,r.error_code,r.created_at,r.skipped_absolute_symlinks,r.skipped_sample,r.pre_backup_id
 FROM servers.servers s JOIN backups.restores r ON r.id=s.latest_restore_id AND r.server_id=s.id WHERE s.id=ANY($1::text[])`, servers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*Result)
	for rows.Next() {
		r := &Result{}
		if err := rows.Scan(&r.ID, &r.ServerID, &r.BackupID, &r.Mode, &r.State, &r.Phase, &r.ErrorCode, &r.CreatedAt, &r.SkippedAbsoluteSymlinks, &r.SkippedSample, &r.PreBackupID); err != nil {
			return nil, err
		}
		out[r.ServerID] = r
	}
	return out, rows.Err()
}
