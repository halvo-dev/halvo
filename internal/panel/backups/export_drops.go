package backups

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// DropBackupExport (SPEC-0006 D124). The node deletes the export of a
// node_local backup with its snapshot. The snapshot of a gateway or S3 backup
// is forgotten by the panel, so the node learns of it only from this command.
// The same command stops a running digest build (interruptDigestBuild); such a
// drop names the download of the build.

const (
	// exportDropAge is the longest retention of an export on the node: after
	// it there is nothing left to drop.
	exportDropAge = 24 * time.Hour
	// exportDropRetry is the time between two deliveries without an answer.
	exportDropRetry = time.Minute
	// exportDropLifetime bounds one delivery; the node accepts 10 minutes.
	exportDropLifetime = 5 * time.Minute
)

// queueExportDropTx tells the node of a just deleted backup to drop its export.
// A node that builds no exports has none, and the exports of a server that is
// gone from its node went with it.
func (s *Service) queueExportDropTx(ctx context.Context, tx pgx.Tx, backup string) error {
	var server, node string
	var epoch int64
	err := tx.QueryRow(ctx, `SELECT s.id,n.id,n.enrollment_epoch FROM backups.backups b JOIN servers.servers s ON s.id=b.server_id JOIN infra.nodes n ON n.id=s.node_id WHERE b.id=$1`, backup).Scan(&server, &node, &epoch)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if exports, err := infra.SupportsBackupExports(ctx, tx, node); err != nil || !exports {
		return err
	}
	command := ids.New(ids.Command)
	if _, err := tx.Exec(ctx, `INSERT INTO backups.export_drops(command_id,node_id,epoch,server_id,backup_id,created_at) VALUES($1,$2,$3,$4,$5,$6)`, command, node, epoch, server, backup, s.Clock.Now()); err != nil {
		return err
	}
	return s.enqueue(ctx, tx, JobArgs{Operation: "export_drop", CommandID: command})
}

// DeliverExportDrop sends a DropBackupExport until the node answered it. It
// gives up when the node was enrolled again, which discards its exports, or
// when the export has outlived its retention.
func (s *Service) DeliverExportDrop(ctx context.Context, id string) error {
	if s.Sender == nil {
		return unavailable()
	}
	var node, server, backup string
	var epoch int64
	var created time.Time
	var current, asked bool
	now := s.Clock.Now()
	// A drop that stops a build ends with the build, and it waits while somebody
	// downloads the same backup: the node would cancel that download, too, also
	// one whose second Prepare streams because the export failed.
	err := s.Pool.QueryRow(ctx, `SELECT d.node_id,d.epoch,d.server_id,d.backup_id,d.created_at,EXISTS(SELECT 1 FROM infra.nodes n WHERE n.id=d.node_id AND n.enrollment_epoch=d.epoch)
 AND (d.download_id IS NULL OR EXISTS(SELECT 1 FROM backups.digest_builds g JOIN backups.operation_commands c ON c.operation='download' AND c.attempt_id=g.download_id JOIN backups.repository_leases l ON l.id=c.lease_id WHERE g.download_id=d.download_id AND l.ended_at IS NULL)),
 d.download_id IS NOT NULL AND EXISTS(SELECT 1 FROM backups.downloads w JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=w.id LEFT JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE w.backup_id=d.backup_id AND (w.state IN ('preparing','ready') AND w.expires_at>$2 OR `+openDownload+`))
 FROM backups.export_drops d WHERE d.command_id=$1`, id, now).Scan(&node, &epoch, &server, &backup, &created, &current, &asked)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !current || !now.Before(created.Add(exportDropAge)) {
		_, err := s.Pool.Exec(ctx, `DELETE FROM backups.export_drops WHERE command_id=$1`, id)
		return err
	}
	// The node may have been rolled back since: it never gets the command then.
	exports, err := infra.SupportsBackupExports(ctx, s.Pool, node)
	if err != nil {
		return err
	}
	if exports && !asked {
		cmd := &daemonv1.Command{CommandId: id, ExpiresAt: timestamppb.New(now.Add(exportDropLifetime)), Action: &daemonv1.Command_DropBackupExport{DropBackupExport: &daemonv1.DropBackupExport{ServerId: server, BackupId: backup}}}
		if err := s.Sender.SendEpoch(ctx, node, epoch, cmd); err != nil {
			s.Logger.Debug("backups: export drop not delivered", "node_id", node, "backup_id", backup)
		}
	}
	return river.JobSnooze(exportDropRetry)
}

// applyExportDropResultTx ends a DropBackupExport on the answer of the node and
// enrollment it was sent to (S-04); found is false for any other command. A
// server that is not on the node has no export there; after any other failure
// the command is sent again.
func (s *Service) applyExportDropResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, res *daemonv1.CommandResult) (found bool, err error) {
	done := res.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || res.GetErrorCode() == string(apierrors.BackupWrongNode)
	err = tx.QueryRow(ctx, `WITH own AS (SELECT command_id FROM backups.export_drops WHERE command_id=$1 AND node_id=$2 AND epoch=$3),
 gone AS (DELETE FROM backups.export_drops d USING own WHERE d.command_id=own.command_id AND $4)
 SELECT EXISTS(SELECT 1 FROM own)`, res.GetCommandId(), node, epoch, done).Scan(&found)
	return found, err
}
