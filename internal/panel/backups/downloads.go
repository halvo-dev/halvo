package backups

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// How many downloads a node prepares, builds or streams at a time. One user
// gets at most half of them, over all servers, sessions and API keys: such a
// download can take hours, and the others need the rest (S-08, S-09). The bytes
// of a finished export have the limits of the node (internal/daemon/api).
const (
	downloadsPerServer = 2
	downloadsPerUser   = downloadsPerNode / 2
	downloadsPerNode   = 4
)

// downloadTakesNodePlace holds for an open download d, unless it is a canceled
// build.
const downloadTakesNodePlace = `(d.state IS DISTINCT FROM 'failed' OR d.error_code IS DISTINCT FROM 'operation_canceled' OR d.resumable IS FALSE)`

// lockIssuer locks and re-validates the request's credential (a session,
// or an account key, SPEC-0009 D18, D41, AC-13) for a download token of
// userID and returns the auth_version to stamp (servers.LockIssuer).
func (s *Service) lockIssuer(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	if key, ok := auth.APIKeyFrom(ctx); ok {
		if key.User.ID != userID || key.Kind != auth.KeyAccount {
			return 0, auth.ErrUnauthorized
		}
		return s.Auth.LockForIssueKey(ctx, tx, key)
	}
	sess, ok := auth.SessionFrom(ctx)
	if !ok || sess.User.ID != userID {
		return 0, auth.ErrUnauthorized
	}
	return s.Auth.LockForIssue(ctx, tx, sess)
}

// CreateDownload signs once under the server and user/session locks, taken in
// this order after the node (lock order, internal/panel/doc.go). Only an
// encrypted token is stored; exp and jti come from the unchanged signer.
func (s *Service) CreateDownload(ctx context.Context, sub authz.Subject, server, backup string) (openapi.BackupDownloadGrant, error) {
	return s.createDownload(ctx, sub, server, backup, false)
}

// createDownload is CreateDownload; stream asks the node to stream the backup
// also when it could build an export of it (CreateLinkDownload).
func (s *Service) createDownload(ctx context.Context, sub authz.Subject, server, backup string, stream bool) (openapi.BackupDownloadGrant, error) {
	var out openapi.BackupDownloadGrant
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDownload); err != nil {
		return out, err
	}
	// SPEC-0014 D70: the download grant reaches the node.
	if err := nodemaint.Check(ctx, s.Pool, server); err != nil {
		return out, err
	}
	if s.Auth == nil || s.Signer == nil {
		return out, unavailable()
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var node string
		if err := tx.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id=$1`, server).Scan(&node); err != nil {
			return domainError(err)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, node).Scan(&node); err != nil {
			return err
		}
		v, err := loadServer(ctx, tx, server, true)
		if err != nil {
			return err
		}
		av, err := s.lockIssuer(ctx, tx, sub.UserID)
		if err != nil {
			return err
		}
		if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsDownload); err != nil {
			return err
		}
		if err := nodemaint.Check(ctx, tx, server); err != nil {
			return err
		}
		// SPEC-0011 D29: createBackupDownload is in the transfer conflict state.
		if err := transferstate.BackupConflict(ctx, tx, server); err != nil {
			return err
		}
		var repo string
		if err := tx.QueryRow(ctx, `SELECT repository_id FROM backups.backups WHERE id=$1 AND server_id=$2`, backup, server).Scan(&repo); err != nil {
			return domainError(err)
		}
		if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
			return err
		}
		var state string
		var deleted *time.Time
		var deletion *string
		if err := tx.QueryRow(ctx, `SELECT state,deleted_at,deletion_state FROM backups.backups WHERE id=$1 AND server_id=$2 FOR UPDATE`, backup, server).Scan(&state, &deleted, &deletion); err != nil {
			return domainError(err)
		}
		if deleted != nil {
			return missing()
		}
		if state != "succeeded" || deletion != nil {
			return problem.New(apierrors.BackupNotReady, "The backup is not ready.")
		}
		// A canceled build may still run for hours. It keeps its place in the
		// limit of its server, which could otherwise start builds without end,
		// but takes none from the other servers of the node: the node streams
		// when its build slots are taken. A canceled stream counts, because the
		// node may still send it. A digest build is nobody's download and takes no
		// place, also after it was given up (for_digest); the running build of a
		// deleted account keeps its own. The user has their share of the places
		// of the node, so the same downloads count for both. The row of the node
		// is locked, so nobody else counts before this download is stored. No
		// lease outlives the expiry of its command by more than maxLeaseDuration,
		// so older commands need no look (their number grows with the history of
		// the node).
		var serverCount, userCount, nodeCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE c.server_id=$1),count(*) FILTER(WHERE d.user_id=$5 AND `+downloadTakesNodePlace+`),count(*) FILTER(WHERE `+downloadTakesNodePlace+`) FROM backups.operation_commands c LEFT JOIN backups.downloads d ON d.id=c.operation_id LEFT JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.node_id=$2 AND c.expires_at>$4 AND c.operation='download' AND NOT c.for_digest AND ((c.lease_id IS NULL AND c.state='pending' AND c.expires_at>$3) OR (l.ended_at IS NULL AND $3<=coalesce(l.confirmed_deadline,l.command_expires_at+make_interval(secs=>l.max_duration_seconds::double precision))+interval '2 minutes'))`, server, v.node, s.Clock.Now(), s.Clock.Now().Add(-maxLeaseDuration-ClockAllowance), sub.UserID).Scan(&serverCount, &userCount, &nodeCount); err != nil {
			return err
		}
		if serverCount >= downloadsPerServer || userCount >= downloadsPerUser || nodeCount >= downloadsPerNode {
			return problem.RateLimited(time.Second)
		}
		if err := s.checkExportTokensTx(ctx, tx, server); err != nil {
			return err
		}
		var gg int64
		if err := tx.QueryRow(ctx, `SELECT grant_generation FROM servers.servers WHERE id=$1`, server).Scan(&gg); err != nil {
			return err
		}
		if av < 1 || gg < 1 {
			return unavailable()
		}
		tok, claims, err := s.Signer.Sign(tokens.DataPathRequest{NodeID: v.node, UserID: sub.UserID, ServerID: server, Scope: tokens.ScopeBackupDownload, AuthVersion: uint64(av), GrantGeneration: uint64(gg), Lifetime: tokens.DataPathLifetime}, s.Clock.Now())
		if err != nil {
			return err
		}
		// A node without exports streams, as before (D124); any other one
		// decides at its Prepare.
		exports, err := infra.SupportsBackupExports(ctx, tx, v.node)
		if err != nil {
			return err
		}
		var resumable *bool
		if stream || !exports {
			resumable = new(bool)
		}
		id := ids.New(ids.BackupDownload)
		encrypted, err := s.seal("download/"+id, tok)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO backups.downloads(id,backup_id,user_id,token_jti,expires_at,state,created_at,token_envelope,issued_auth_version,issued_grant_generation,resumable) VALUES($1,$2,$3,$4,$5,'preparing',$6,$7,$8,$9,$10)`, id, backup, sub.UserID, claims.ID, claims.ExpiresAt, s.Clock.Now(), encrypted, av, gg, resumable); err != nil {
			return err
		}
		if err := s.queueOperationTx(ctx, tx, v, repo, "download", id, id, minTime(claims.ExpiresAt.Add(-30*time.Second), s.Clock.Now().Add(5*time.Minute))); err != nil {
			return err
		}
		out = openapi.BackupDownloadGrant{DownloadId: id, State: "preparing", ExpiresAt: claims.ExpiresAt}
		// SPEC-0008 D5: server:backup.download when the grant is issued.
		return s.recordBackup(ctx, tx, sub, server, v.owner, backup, genactivity.ServerBackupDownload, map[string]any{})
	})
	return out, err
}

// LinkDownload is a prepared download as a link to it needs it (SPEC-0016 D27).
type LinkDownload struct {
	Ready bool
	// TokenJTI names the prepared download on the node; its token is never
	// shown.
	TokenJTI                     string
	AuthVersion, GrantGeneration int64
	ExpiresAt                    time.Time
}

// CreateLinkDownload is CreateDownload for a single-use link: a link works
// once, so the node streams the backup and builds no export for a resumed
// download. It returns the id of the download.
func (s *Service) CreateLinkDownload(ctx context.Context, sub authz.Subject, server, backup string) (string, error) {
	grant, err := s.createDownload(ctx, sub, server, backup, true)
	return grant.DownloadId, err
}

// LinkDownload returns the download id of CreateLinkDownload, not Ready while
// the node prepares it, and the reason when it ended.
func (s *Service) LinkDownload(ctx context.Context, id string) (LinkDownload, error) {
	var d LinkDownload
	var state string
	var code *string
	if err := s.Pool.QueryRow(ctx, `SELECT state,error_code,token_jti,issued_auth_version,issued_grant_generation,expires_at FROM backups.downloads WHERE id=$1`, id).Scan(&state, &code, &d.TokenJTI, &d.AuthVersion, &d.GrantGeneration, &d.ExpiresAt); err != nil {
		return LinkDownload{}, domainError(err)
	}
	switch {
	case state == "preparing":
		return LinkDownload{}, nil
	case state == "ready" && s.Clock.Now().Before(d.ExpiresAt):
		d.Ready = true
		return d, nil
	case code != nil:
		return LinkDownload{}, problem.New(apierrors.Code(*code), "The node could not prepare the download.")
	}
	return LinkDownload{}, unavailable()
}

// Download reveals a ready token only to the issuing, still authorized user.
func (s *Service) Download(ctx context.Context, sub authz.Subject, server, backup, id string) (openapi.BackupDownloadGrant, error) {
	var out openapi.BackupDownloadGrant
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDownload); err != nil {
		return out, err
	}
	var encrypted []byte
	var code *string
	var publicURL string
	var revoked bool
	var resumable *bool
	var progress, size *int64
	var sum *string
	err := s.Pool.QueryRow(ctx, `SELECT d.id,d.state,d.expires_at,d.error_code,d.token_envelope,n.public_url,coalesce(d.issued_auth_version<>u.auth_version OR d.issued_grant_generation<>s.grant_generation,false),d.resumable,d.progress_bytes,d.size_bytes,d.sha256 FROM backups.downloads d JOIN backups.backups b ON b.id=d.backup_id JOIN servers.servers s ON s.id=b.server_id JOIN auth.users u ON u.id=d.user_id JOIN infra.nodes n ON n.id=s.node_id WHERE d.id=$1 AND d.backup_id=$2 AND b.server_id=$3 AND d.user_id=$4 AND b.deleted_at IS NULL`, id, backup, server, sub.UserID).Scan(&out.DownloadId, &out.State, &out.ExpiresAt, &code, &encrypted, &publicURL, &revoked, &resumable, &progress, &size, &sum)
	if err != nil {
		return out, domainError(err)
	}
	if revoked || !s.Clock.Now().Before(out.ExpiresAt) {
		out.State = "expired"
	}
	if code != nil {
		v := problem.TypeURI(*code)
		out.ErrorType = &v
	}
	if out.State == "preparing" && size == nil {
		out.ProgressBytes = progress
	}
	if out.State == "ready" {
		out.Resumable, out.SizeBytes, out.Sha256 = resumable, size, sum
		tok, err := s.open("download/"+id, encrypted)
		if err != nil {
			return out, err
		}
		value := tok.Reveal()
		url := strings.TrimRight(publicURL, "/") + "/api/servers/" + server + "/backups/" + backup + "/download"
		out.Token = &value
		out.Url = &url
	}
	return out, nil
}

// ApplyDownloadOutcomeTx ends only the matching prepared lease; the
// independent operation sequence makes lost acknowledgments safe to replay. A
// grant that waited for an export streams or fails now (D124).
func (s *Service) ApplyDownloadOutcomeTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, o *daemonv1.BackupDownloadOutcome) error {
	if o == nil || !ids.Valid(ids.BackupDownload, o.GetDownloadId()) || !ids.Valid(ids.Server, o.GetServerId()) {
		return validation("/download")
	}
	if err := s.applyExportFailedTx(ctx, tx, node, epoch, o); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE backups.repository_leases l SET state='ended',ended_at=$5 FROM backups.operation_commands c WHERE c.lease_id=l.id AND l.ended_at IS NULL AND c.node_id=$1 AND c.epoch=$2 AND c.operation='download' AND c.operation_id=$3 AND c.server_id=$4`, node, epoch, o.DownloadId, o.ServerId, s.Clock.Now())
	return err
}
