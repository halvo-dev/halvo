package nodesettings

import (
	"context"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The settings for the exports of resumable backup downloads (SPEC-0006 D124,
// D125).
const (
	BackupExportMaxBytesField    = "backup_export_max_bytes"
	BackupArchiveDigestField     = "backup_archive_digest"
	backupExportsContractVersion = "v1.13"
	archiveDigestOnDownload      = string(openapi.BackupArchiveDigestOnDownload)
	archiveDigestAfterBackup     = string(openapi.BackupArchiveDigestAfterBackup)
)

// BackupExports holds the desired export settings of a node.
type BackupExports struct {
	// MaxBytes is the budget of the export files. Nil is the daemon's default
	// and 0 turns exports off.
	MaxBytes *int64
	// ArchiveDigest is on_download or after_backup.
	ArchiveDigest string
}

var defaultBackupExports = BackupExports{ArchiveDigest: archiveDigestOnDownload}

// BackupExportsUpdate preserves fields with nil values.
type BackupExportsUpdate struct {
	MaxBytes      *int64
	ArchiveDigest *string
}

func (u BackupExportsUpdate) merge(settings BackupExports) BackupExports {
	if u.MaxBytes != nil {
		settings.MaxBytes = u.MaxBytes
	}
	if u.ArchiveDigest != nil {
		settings.ArchiveDigest = *u.ArchiveDigest
	}
	return settings
}

func (s BackupExports) changedFrom(old BackupExports) []string {
	var fields []string
	if (s.MaxBytes == nil) != (old.MaxBytes == nil) || s.MaxBytes != nil && *s.MaxBytes != *old.MaxBytes {
		fields = append(fields, BackupExportMaxBytesField)
	}
	if s.ArchiveDigest != old.ArchiveDigest {
		fields = append(fields, BackupArchiveDigestField)
	}
	return fields
}

// Overrides returns the fields with non-default values.
func (s BackupExports) Overrides() []string { return s.changedFrom(defaultBackupExports) }

func (s BackupExports) validate() error {
	var fields []problem.FieldError
	if s.MaxBytes != nil && *s.MaxBytes < 0 {
		fields = append(fields, problem.Field("/"+BackupExportMaxBytesField, apierrors.ValidationFailed))
	}
	if !openapi.BackupArchiveDigest(s.ArchiveDigest).Valid() {
		fields = append(fields, problem.Field("/"+BackupArchiveDigestField, apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	return nil
}

// addTo sets the overrides in the wire snapshot. The panel itself asks for the
// exports after a backup; the node learns the digest setting all the same.
func (s BackupExports) addTo(out *daemonv1.NodeSettings) {
	if s.MaxBytes != nil {
		n := uint64(max(*s.MaxBytes, 0))
		out.BackupExportMaxBytes = &n
	}
	if s.ArchiveDigest == archiveDigestAfterBackup {
		out.BackupArchiveDigest = daemonv1.BackupArchiveDigest_BACKUP_ARCHIVE_DIGEST_AFTER_BACKUP
	}
}

// ReadBackupExports reads the stored values for the API view and the wire
// snapshot.
func ReadBackupExports(ctx context.Context, q db.DBTX, nodeID string) (BackupExports, error) {
	var s BackupExports
	err := q.QueryRow(ctx, `SELECT backup_export_max_bytes, backup_archive_digest FROM infra.nodes WHERE id = $1`, nodeID).
		Scan(&s.MaxBytes, &s.ArchiveDigest)
	return s, err
}

// UnsupportedBackupExports adds both fields to those a node reported as
// unsupported when it builds no exports at all.
func UnsupportedBackupExports(unsupported []string, exports bool) []string {
	if exports {
		return unsupported
	}
	return append([]string{BackupExportMaxBytesField, BackupArchiveDigestField}, unsupported...)
}

// SetBackupExportsTx validates and stores the supplied settings under the
// caller's node lock. A changed revision queues delivery through the existing
// outbox.
func SetBackupExportsTx(ctx context.Context, tx pgx.Tx, nodeID string, update BackupExportsUpdate, supported bool, unsupported []string) ([]string, error) {
	requested := update.merge(defaultBackupExports)
	if err := requested.validate(); err != nil {
		return nil, err
	}
	if err := refuseUnsupported(requested.Overrides(), backupExportsContractVersion, supported, unsupported); err != nil {
		return nil, err
	}
	old, err := ReadBackupExports(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	next := update.merge(old)
	changed := next.changedFrom(old)
	if len(changed) == 0 {
		return nil, nil
	}
	_, err = tx.Exec(ctx, `UPDATE infra.nodes SET backup_export_max_bytes = $2, backup_archive_digest = $3,
settings_revision = settings_revision + 1 WHERE id = $1`, nodeID, next.MaxBytes, next.ArchiveDigest)
	return changed, err
}
