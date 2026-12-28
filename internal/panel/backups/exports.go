package backups

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Resumable downloads (SPEC-0006 D124). The first Prepare of a grant asks the
// node for an export; its attempt is the grant's ID. The node answers with
// ExportProgress before the STARTED event of its lease when it builds or
// reuses one, and with STARTED alone when it streams. A finished export gets
// a new token and a second Prepare, whose attempt is its own command ID.
//
// downloads.resumable: null until the node decided, then true for an export
// and false for a stream; false from the start for a node without exports.

// The two failures of a build that leave the backup itself downloadable: the
// export has no room, so the grant falls back to the stream.
var exportHasNoRoom = map[string]bool{
	string(apierrors.BackupStorageLimit):  true,
	string(apierrors.DiskReserveExceeded): true,
}

// exportTokensPerServer bounds the grants of one server that have, or may still
// get, the token of an export. The node keeps each until it expires, whatever
// happened to its grant, and refuses more (S-08).
const exportTokensPerServer = 8

// checkExportTokensTx refuses a new grant until a token of the server expires.
// The caller holds the server row.
func (s *Service) checkExportTokensTx(ctx context.Context, tx pgx.Tx, server string) error {
	now := s.Clock.Now()
	var tokens int
	var next *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*),min(d.expires_at) FROM backups.downloads d JOIN backups.backups b ON b.id=d.backup_id
 WHERE b.server_id=$1 AND d.resumable IS NOT FALSE AND (d.size_bytes IS NOT NULL OR d.state='preparing') AND d.expires_at>$2`, server, now.Add(-exportTokenLeeway)).Scan(&tokens, &next); err != nil {
		return err
	}
	if tokens < exportTokensPerServer || next == nil {
		return nil
	}
	return problem.RateLimited(max(next.Add(exportTokenLeeway).Sub(now), time.Second))
}

// exportTokenLeeway covers the 5 s for which a node accepts an expired token.
const exportTokenLeeway = 10 * time.Second

// downloadCommandCurrent holds for the command that decides over download d:
// once a second Prepare exists, the first no longer. $2 is the id of the
// command, $3 its node and $4 its creation: the second one goes to the same
// node later, and only these columns have an index, not operation_id.
const downloadCommandCurrent = `NOT EXISTS(SELECT 1 FROM backups.operation_commands n WHERE n.node_id=$3 AND n.expires_at>=$4 AND n.operation_id=d.id AND n.attempt_id<>d.id AND n.id<>$2)`

// settleDownloadTx applies the receipt of a Prepare. The first one of a node
// that may build an export decides nothing on its own (settleStreamTx).
func (s *Service) settleDownloadTx(ctx context.Context, tx pgx.Tx, c operationCommand, code *string) error {
	if code != nil {
		if err := s.digestBuildFailed(ctx, tx, c.op); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE backups.downloads d SET state=CASE WHEN $5>=d.expires_at-interval '30 seconds' THEN 'expired' WHEN $6::text IS NULL THEN 'ready' ELSE 'failed' END,error_code=$6
 WHERE d.id=$1 AND d.state='preparing' AND ($6::text IS NOT NULL OR d.resumable IS FALSE OR d.size_bytes IS NOT NULL) AND `+downloadCommandCurrent, c.op, c.id, c.node, c.created, s.Clock.Now(), code)
	return err
}

// settleStreamTx makes a grant ready whose node was asked for an export but
// streams: the Prepare succeeded and its lease started without progress. The
// receipt and the lease event arrive in any order, so both call it.
func (s *Service) settleStreamTx(ctx context.Context, tx pgx.Tx, download string) error {
	_, err := tx.Exec(ctx, `UPDATE backups.downloads d SET resumable=false,state=CASE WHEN $2>=d.expires_at-interval '30 seconds' THEN 'expired' ELSE 'ready' END
 WHERE d.id=$1 AND d.state='preparing' AND d.resumable IS NULL AND EXISTS(SELECT 1 FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE c.operation='download' AND c.operation_id=d.id AND c.attempt_id=d.id AND c.state='succeeded' AND l.confirmed_deadline IS NOT NULL)`, download, s.Clock.Now())
	return err
}

// ApplyExportProgressTx records that the node builds an export for a grant.
// Until the export is ready the grant has no usable token and lives as long as
// the lease of the build. Only the node and enrollment the download was
// prepared on may report it (S-04); a grant that ended meanwhile stays so.
func (s *Service) ApplyExportProgressTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, p *daemonv1.BackupExportProgress) error {
	if p.GetBytes() > math.MaxInt64 {
		return validation("/export_progress/bytes")
	}
	if !ids.Valid(ids.BackupDownload, p.GetDownloadId()) {
		return missing()
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT d.id FROM backups.downloads d JOIN backups.operation_commands c ON c.operation='download' AND c.operation_id=d.id AND c.attempt_id=d.id WHERE d.id=$1 AND c.node_id=$2 AND c.epoch=$3`, p.GetDownloadId(), node, epoch).Scan(&id)
	if db.IsNoRows(err) {
		// Nobody waits for the progress of a digest build.
		if _, found, err := reportedDigestBuildTx(ctx, tx, node, epoch, p.GetDownloadId()); err != nil || found {
			return err
		}
		return missing()
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE backups.downloads d SET resumable=true,progress_bytes=greatest(coalesce(d.progress_bytes,0),$2),token_envelope=NULL,
 expires_at=greatest(d.expires_at,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))
 FROM backups.operation_commands c JOIN backups.repository_leases l ON l.id=c.lease_id
 WHERE d.id=$1 AND c.operation='download' AND c.operation_id=d.id AND c.attempt_id=d.id AND d.state='preparing' AND d.resumable IS NOT FALSE AND d.size_bytes IS NULL`, id, int64(min(p.GetBytes(), math.MaxInt64)))
	return err
}

// exportingTx locks the first Prepare of a grant and reports whether the grant
// still waits for its export.
func (s *Service) exportingTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, download string) (c operationCommand, waiting bool, err error) {
	if !ids.Valid(ids.BackupDownload, download) {
		return c, false, missing()
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE operation='download' AND operation_id=$1 AND attempt_id=$1 AND node_id=$2 AND epoch=$3`, download, node, epoch).Scan(&id)
	if db.IsNoRows(err) {
		return c, false, missing()
	}
	if err != nil {
		return c, false, err
	}
	if c, _, err = s.lockOperationTx(ctx, tx, node, epoch, id); err != nil {
		return c, false, err
	}
	err = tx.QueryRow(ctx, `SELECT state='preparing' AND resumable IS TRUE AND size_bytes IS NULL FROM backups.downloads WHERE id=$1 FOR UPDATE`, download).Scan(&waiting)
	if db.IsNoRows(err) {
		return c, false, missing()
	}
	return c, waiting, err
}

// prepareAgainTx signs a new token for a grant and prepares it on the node a
// second time: for the finished export ready, or as a stream when ready is
// nil. The grant keeps the authorization of the request that created it: after
// a revocation in between it gets no token.
func (s *Service) prepareAgainTx(ctx context.Context, tx pgx.Tx, c operationCommand, ready *daemonv1.BackupExportReady) error {
	if s.Signer == nil {
		return unavailable()
	}
	fail := func() error { return s.failDownloadTx(ctx, tx, c.op, apierrors.OperationInterrupted) }
	if c.server == "" {
		return fail()
	}
	v, err := loadServer(ctx, tx, c.server, true)
	if err != nil {
		return err
	}
	if v.node != c.node || v.epoch != c.epoch || v.deleting {
		return fail()
	}
	var user string
	var av, gg int64
	var current bool
	if err := tx.QueryRow(ctx, `SELECT d.user_id,d.issued_auth_version,d.issued_grant_generation,d.issued_auth_version=u.auth_version AND d.issued_grant_generation=s.grant_generation
 FROM backups.downloads d JOIN auth.users u ON u.id=d.user_id JOIN servers.servers s ON s.id=$2 WHERE d.id=$1`, c.op, c.server).Scan(&user, &av, &gg, &current); err != nil {
		return err
	}
	if !current || av < 1 || gg < 1 {
		_, err := tx.Exec(ctx, `UPDATE backups.downloads SET state='expired',token_envelope=NULL WHERE id=$1`, c.op)
		return err
	}
	now := s.Clock.Now()
	tok, claims, err := s.Signer.Sign(tokens.DataPathRequest{NodeID: c.node, UserID: user, ServerID: c.server, Scope: tokens.ScopeBackupDownload, AuthVersion: uint64(av), GrantGeneration: uint64(gg), Lifetime: tokens.DataPathLifetime}, now)
	if err != nil {
		return err
	}
	encrypted, err := s.seal("download/"+c.op, tok)
	if err != nil {
		return err
	}
	var size *int64
	var sum *string
	if ready != nil {
		n, h := int64(min(ready.GetSizeBytes(), math.MaxInt64)), ready.GetSha256()
		size, sum = &n, &h
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.downloads SET resumable=$2,size_bytes=$3,sha256=$4,progress_bytes=CASE WHEN $2 THEN progress_bytes END,token_jti=$5,token_envelope=$6,expires_at=$7 WHERE id=$1`,
		c.op, ready != nil, size, sum, claims.ID, encrypted, claims.ExpiresAt); err != nil {
		return err
	}
	return s.queueOperationTx(ctx, tx, v, c.repo, "download", c.op, "", minTime(claims.ExpiresAt.Add(-30*time.Second), now.Add(5*time.Minute)))
}

func (s *Service) failDownloadTx(ctx context.Context, tx pgx.Tx, download string, code apierrors.Code) error {
	_, err := tx.Exec(ctx, `UPDATE backups.downloads SET state='failed',error_code=$2,token_envelope=NULL WHERE id=$1 AND state='preparing'`, download, string(code))
	return err
}

// applyExportFailedTx ends the build of a grant that waits for its export. The
// outcome of a stream changes nothing here: its grant was ready before.
func (s *Service) applyExportFailedTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, o *daemonv1.BackupDownloadOutcome) error {
	// A digest build that ends with an outcome failed: the node had no export
	// for it, or streams, and the token of the stream expired unused.
	if _, found, err := reportedDigestBuildTx(ctx, tx, node, epoch, o.GetDownloadId()); err != nil {
		return err
	} else if found {
		return s.digestBuildFailed(ctx, tx, o.GetDownloadId())
	}
	c, waiting, err := s.exportingTx(ctx, tx, node, epoch, o.GetDownloadId())
	if problem.CodeOf(err) == apierrors.NotFound {
		return nil // an unknown grant, or its history is gone
	}
	if err != nil || !waiting || c.server != o.GetServerId() {
		return err
	}
	if exportHasNoRoom[o.GetErrorCode()] {
		return s.prepareAgainTx(ctx, tx, c, nil)
	}
	code := apierrors.Code(o.GetErrorCode())
	if _, ok := apierrors.Describe(code); !ok {
		code = apierrors.BackupFailed
	}
	return s.failDownloadTx(ctx, tx, c.op, code)
}

// CancelDownload ends the caller's own grant while it is preparing, or while
// its token was not used yet: the token is no longer shown. It changes panel
// state only: a node that still builds the export keeps it for its retention,
// but no token for it is signed. A grant that ended already stays as it is.
func (s *Service) CancelDownload(ctx context.Context, sub authz.Subject, server, backup, id string) error {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDownload); err != nil {
		return err
	}
	err := s.Pool.QueryRow(ctx, `UPDATE backups.downloads d SET error_code=CASE WHEN d.state IN ('preparing','ready') THEN $5 ELSE d.error_code END,token_envelope=NULL,
 state=CASE WHEN d.state IN ('preparing','ready') THEN 'failed' ELSE d.state END
 FROM backups.backups b WHERE d.id=$1 AND d.backup_id=$2 AND b.id=d.backup_id AND b.server_id=$3 AND d.user_id=$4 AND b.deleted_at IS NULL RETURNING d.id`,
		id, backup, server, sub.UserID, string(apierrors.OperationCanceled)).Scan(&id)
	return domainError(err)
}
