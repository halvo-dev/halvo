package backups

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AdminBackup is the narrow management result, including orphan provenance.
func (s *Service) AdminBackup(ctx context.Context, sub authz.Subject, id string) (openapi.AdminBackup, error) {
	var out openapi.AdminBackup
	if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, id); err != nil {
		return out, err
	}
	b, err := scanBackup(s.Pool.QueryRow(ctx, backupSelect+`WHERE b.id=$1 AND b.deleted_at IS NULL`, id))
	if err != nil {
		return out, err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, err
	}
	err = s.Pool.QueryRow(ctx, `SELECT r.id,r.origin_server_id,r.origin_server_name,r.server_id IS NULL,r.node_id FROM backups.repositories r JOIN backups.backups b ON b.repository_id=r.id WHERE b.id=$1`, id).Scan(&out.RepositoryId, &out.OriginServerId, &out.OriginServerName, &out.Orphaned, &out.NodeId)
	return out, err
}

// ListAdminBackups calls each with one page of the backups, newest first, and
// returns the cursor of the next page. It includes kept repositories whose
// server has been deleted. It reads a few backups at a time, as List does, and
// checks the filters for each of them again: a backup that no longer fits
// them is left out.
func (s *Service) ListAdminBackups(ctx context.Context, subj authz.Subject, f openapi.ListAdminBackupsParams, each func(openapi.AdminBackup) error) (next *string, err error) {
	// SPEC-0010 D4, D27 (TASK-0092): only the repositories of the nodes
	// the caller holds admin.backups.read on, filtered in SQL.
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminBackupsRead)
	if err != nil {
		return nil, scopeErr(err)
	}
	nodeFilter, nodeArgs := authz.NodeFilterSQL(scope, "r.node_id", 8)
	after, n, err := page.Params(f.Limit, f.Cursor, ids.Backup)
	if err != nil {
		return nil, err
	}
	for _, v := range []struct {
		v    *string
		p    ids.Prefix
		name string
	}{{f.ServerId, ids.Server, "server_id"}, {f.NodeId, ids.Node, "node_id"}, {f.TargetId, ids.BackupTarget, "target_id"}} {
		if v.v != nil && !ids.Valid(v.p, *v.v) {
			return nil, validation("/" + v.name)
		}
	}
	if f.State != nil && !f.State.Valid() {
		return nil, validation("/state")
	}
	from := ` FROM backups.backups b JOIN backups.repositories r ON r.id=b.repository_id JOIN backups.targets t ON t.id=r.target_id
 WHERE b.deleted_at IS NULL AND ($1::text='' OR b.id<$1) AND ($2::text IS NULL OR r.origin_server_id=$2) AND ($3::text IS NULL OR r.node_id=$3)
 AND ($4::text IS NULL OR r.target_id=$4) AND ($5::text IS NULL OR b.state=$5) AND ($6::boolean IS NULL OR (r.server_id IS NULL)=$6)
 AND ` + nodeFilter
	// args are the ones of from; $7 is for the rest of the query.
	args := func(own any) []any {
		return append([]any{after, f.ServerId, f.NodeId, f.TargetId, f.State, f.Orphaned, own}, nodeArgs...)
	}
	rows, err := s.Pool.Query(ctx, `SELECT b.id`+from+` ORDER BY b.id DESC LIMIT $7`, args(n+1)...)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(all) > n {
		all = all[:n]
		next = page.Cursor(all[n-1])
	}
	for batch := range slices.Chunk(all, listBatch) {
		rows, err := s.Pool.Query(ctx, `SELECT jsonb_build_object(
 'id',b.id,'server_id',b.server_id,'name',b.name,'state',b.state,'error_type',CASE WHEN b.error_code IS NULL THEN NULL ELSE 'urn:halvo:problem:'||b.error_code END,
 'locked',b.locked,'scheduled',b.scheduled,'ignored',b.ignored,'bytes_added',b.bytes_added,'total_bytes',b.total_bytes,'files',b.files,'snapshot_id',b.snapshot_id,
 'incomplete',b.incomplete,'unreadable_files',b.unreadable_files,'attempts',b.attempts,'target_kind',t.kind,'created_at',b.created_at,'started_at',b.started_at,'finished_at',b.finished_at,
 'deletion_state',b.deletion_state,'counts_toward_limit',`+takesSlot+`,'repository_id',r.id,'origin_server_id',r.origin_server_id,'origin_server_name',r.origin_server_name,'orphaned',r.server_id IS NULL,'node_id',r.node_id)`+from+` AND b.id=ANY($7) ORDER BY b.id DESC`, args(batch)...)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (b openapi.AdminBackup, err error) {
			var data []byte
			if err = row.Scan(&data); err == nil {
				err = json.Unmarshal(data, &b)
			}
			return b, err
		})
		if err != nil {
			return nil, err
		}
		for _, b := range list {
			if err := each(b); err != nil {
				return nil, err
			}
		}
	}
	return next, nil
}

func opaque(s string) *string { v := base64.RawURLEncoding.EncodeToString([]byte(s)); return &v }
func parseCursor(c *string) (string, error) {
	if c == nil {
		return "", nil
	}
	if len(*c) == 0 || len(*c) > page.MaxCursorBytes {
		return "", validation("/cursor")
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(*c)
	if err != nil {
		return "", validation("/cursor")
	}
	return string(b), nil
}
func listLimit(limit *int) (int, error) {
	n := page.DefaultLimit
	if limit != nil {
		n = *limit
	}
	if n < 1 || n > page.MaxLimit {
		return 0, validation("/limit")
	}
	return n, nil
}

// ListSuspicious returns one ID namespace across snapshot and unknown-path evidence.
func (s *Service) ListSuspicious(ctx context.Context, subj authz.Subject, f openapi.ListSuspiciousBackupsParams) (openapi.SuspiciousSnapshotList, error) {
	out := openapi.SuspiciousSnapshotList{Data: []openapi.SuspiciousSnapshot{}}
	if err := s.checkUnrestricted(ctx, subj, permissions.AdminBackupsRead); err != nil {
		return out, err
	}
	n, err := listLimit(f.Limit)
	if err != nil {
		return out, err
	}
	c, err := parseCursor(f.Cursor)
	if err != nil {
		return out, err
	}
	var after int64
	if c != "" {
		if !strings.HasPrefix(c, "suspicious:") {
			return out, validation("/cursor")
		}
		after, err = strconv.ParseInt(strings.TrimPrefix(c, "suspicious:"), 10, 64)
		if err != nil || after < 1 {
			return out, validation("/cursor")
		}
	}
	if f.Kind != nil && !f.Kind.Valid() {
		return out, validation("/kind")
	}
	if f.RepositoryId != nil && !ids.Valid(ids.BackupRepository, *f.RepositoryId) {
		return out, validation("/repository_id")
	}
	if f.NodeId != nil && !ids.Valid(ids.Node, *f.NodeId) {
		return out, validation("/node_id")
	}
	rows, err := s.Pool.Query(ctx, `SELECT x.id,x.kind,x.repository_id,x.snapshot_id,x.path,x.bytes,x.time,x.tags,x.first_seen_at,x.reviewed_at IS NOT NULL FROM (
 SELECT id,'snapshot'::text kind,repository_id,snapshot_id,NULL::text path,NULL::bigint bytes,time,tags,first_seen_at,reviewed_at FROM backups.suspicious_snapshots
 UNION ALL SELECT id,'path',repository_id,NULL,path,bytes,NULL,'{}'::text[],first_seen_at,reviewed_at FROM backups.suspicious_paths
 ) x JOIN backups.repositories r ON r.id=x.repository_id WHERE x.id>$1 AND ($2::text IS NULL OR x.kind=$2) AND ($3::text IS NULL OR r.id=$3) AND ($4::text IS NULL OR r.node_id=$4) ORDER BY x.id LIMIT $5`, after, f.Kind, f.RepositoryId, f.NodeId, n+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var x openapi.SuspiciousSnapshot
		if err := rows.Scan(&x.Id, &x.Kind, &x.RepositoryId, &x.SnapshotId, &x.Path, &x.Bytes, &x.Time, &x.Tags, &x.FirstSeenAt, &x.Reviewed); err != nil {
			return out, err
		}
		out.Data = append(out.Data, x)
	}
	if len(out.Data) > n {
		out.Data = out.Data[:n]
		out.NextCursor = opaque(fmt.Sprintf("suspicious:%d", out.Data[n-1].Id))
	}
	return out, rows.Err()
}

// ReviewSuspicious records the admin's explicit decision. Deletion is a durable
// exclusive job; marking evidence reviewed never changes repository contents.
func (s *Service) ReviewSuspicious(ctx context.Context, subj authz.Subject, id int64, action openapi.SuspiciousReviewAction) error {
	if err := s.checkUnrestricted(ctx, subj, permissions.AdminBackupsManage); err != nil {
		return err
	}
	if id < 1 {
		return missing()
	}
	if !action.Valid() {
		return validation("/action")
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var repo string
		if err := tx.QueryRow(ctx, `SELECT repository_id FROM backups.suspicious_snapshots WHERE id=$1 UNION ALL SELECT repository_id FROM backups.suspicious_paths WHERE id=$1`, id).Scan(&repo); err != nil {
			return domainError(err)
		}
		if string(action) == "delete" {
			if err := s.lockFreeTx(ctx, tx, repo); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.suspicious_snapshots SET reviewed_at=$2,decision=$3 WHERE id=$1`, id, s.Clock.Now(), action); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.suspicious_paths SET reviewed_at=$2,decision=$3 WHERE id=$1`, id, s.Clock.Now(), action); err != nil {
			return err
		}
		if string(action) == "delete" {
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "suspicious_delete", RepositoryID: repo, SuspiciousID: id}); err != nil {
				return err
			}
		}
		// SPEC-0008 D56: the evidence is an unknown snapshot or path of the
		// repository, so the event names the repository's server (none for
		// an orphaned repository) and no backup.
		var server string
		if err := tx.QueryRow(ctx, `SELECT coalesce(server_id,'') FROM backups.repositories WHERE id=$1`, repo).Scan(&server); err != nil {
			return err
		}
		p, err := activity.Properties(genactivity.AdminBackupReviewSuspiciousProperties{Decision: string(action)})
		if err != nil {
			return err
		}
		var subjects []genactivity.Subject
		if server != "" {
			subjects = append(subjects, subject("server", server))
		}
		return s.recordAdmin(ctx, tx, subj, server, genactivity.AdminBackupReviewSuspicious, p, subjects...)
	})
	s.StopDigestBuild(ctx, err)
	return err
}

// RecoveryStatus retains global counts/fingerprints on every rotation page.
func (s *Service) RecoveryStatus(ctx context.Context, subj authz.Subject, f openapi.GetRecoveryStatusParams) (openapi.RecoveryStatus, error) {
	var out openapi.RecoveryStatus
	if err := s.checkUnrestricted(ctx, subj, permissions.AdminBackupsRead); err != nil {
		return out, err
	}
	n, err := listLimit(f.Limit)
	if err != nil {
		return out, err
	}
	c, err := parseCursor(f.Cursor)
	if err != nil {
		return out, err
	}
	err = db.InReadSnapshot(ctx, s.Pool, func(tx pgx.Tx) error {
		var rotation, old *string
		err := tx.QueryRow(ctx, `SELECT fingerprint,rotation_id,old_fingerprint FROM backups.recovery_config WHERE singleton`).Scan(&out.Fingerprint, &rotation, &old)
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		out.Configured = out.Fingerprint != nil
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM backups.repositories WHERE recovery_missing`).Scan(&out.RepositoriesWithoutRecovery); err != nil {
			return err
		}
		if rotation == nil {
			if c != "" {
				return validation("/cursor")
			}
			return nil
		}
		after := ""
		if c != "" {
			parts := strings.Split(c, ":")
			if len(parts) != 2 || parts[0] != *rotation || !ids.Valid(ids.BackupRepository, parts[1]) {
				return validation("/cursor")
			}
			after = parts[1]
		}
		r := &openapi.RecoveryRotation{State: openapi.RecoveryRotationStateRunning, NewFingerprint: *out.Fingerprint, Repositories: []openapi.RecoveryRepositoryRotation{}}
		if old != nil {
			r.OldFingerprint = *old
		}
		var total int64
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE state='done'),count(*) FILTER(WHERE error_code IS NOT NULL) FROM backups.recovery_rotations WHERE rotation_id=$1`, *rotation).Scan(&total, &r.Done, &r.Failed); err != nil {
			return err
		}
		if r.Done == total {
			r.State = openapi.RecoveryRotationStateDone
		} else if r.Failed > 0 {
			r.State = openapi.RecoveryRotationStatePartial
		}
		rows, err := tx.Query(ctx, `SELECT repository_id,state,old_key_id IS NOT NULL FROM backups.recovery_rotations WHERE rotation_id=$1 AND repository_id>$2 ORDER BY repository_id LIMIT $3`, *rotation, after, n+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x openapi.RecoveryRepositoryRotation
			var old bool
			if err := rows.Scan(&x.RepositoryId, &x.State, &old); err != nil {
				return err
			}
			x.OpensWith = opensWith(string(x.State))
			if !old {
				filtered := []openapi.RecoveryRepositoryRotationOpensWith{}
				for _, value := range x.OpensWith {
					if value != "old" {
						filtered = append(filtered, value)
					}
				}
				x.OpensWith = filtered
			}
			r.Repositories = append(r.Repositories, x)
		}
		if len(r.Repositories) > n {
			r.Repositories = r.Repositories[:n]
			r.NextCursor = opaque(*rotation + ":" + r.Repositories[n-1].RepositoryId)
		}
		out.Rotation = r
		return rows.Err()
	})
	return out, err
}

func opensWith(state string) []openapi.RecoveryRepositoryRotationOpensWith {
	switch state {
	case "verified":
		return []openapi.RecoveryRepositoryRotationOpensWith{"old", "new"}
	case "old_key_removed", "old_file_removed", "done":
		return []openapi.RecoveryRepositoryRotationOpensWith{"new"}
	default:
		return []openapi.RecoveryRepositoryRotationOpensWith{"old"}
	}
}

// NodeTombstones pages the SPEC-0005 forced-deletion tombstones with the
// admin.servers.read permission, including their original failure and timestamp.
func (s *Service) NodeTombstones(ctx context.Context, subj authz.Subject, node string, f openapi.ListNodeServerTombstonesParams) (openapi.ServerTombstoneList, error) {
	out := openapi.ServerTombstoneList{Data: []openapi.ServerTombstone{}}
	if err := s.checkNode(ctx, subj, permissions.AdminServersRead, node); err != nil {
		return out, err
	}
	after, n, err := page.Params(f.Limit, f.Cursor, ids.Server)
	if err != nil {
		return out, err
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM infra.nodes WHERE id=$1)`, node).Scan(&exists); err != nil {
		return out, err
	}
	if !exists {
		return out, missing()
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,name,node_id,deletion_state,CASE WHEN deletion_error_code IS NULL THEN NULL ELSE 'urn:halvo:problem:'||deletion_error_code END,created_at FROM servers.servers WHERE node_id=$1 AND deletion_state='forced' AND id>$2 ORDER BY id LIMIT $3`, node, after, n+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var x openapi.ServerTombstone
		if err := rows.Scan(&x.Id, &x.Name, &x.NodeId, &x.DeletionState, &x.DeletionErrorType, &x.CreatedAt); err != nil {
			return out, err
		}
		out.Data = append(out.Data, x)
	}
	if len(out.Data) > n {
		out.Data = out.Data[:n]
		out.NextCursor = page.Cursor(out.Data[n-1].Id)
	}
	return out, rows.Err()
}
