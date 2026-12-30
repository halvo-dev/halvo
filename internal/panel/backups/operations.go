package backups

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// CreateOptions is internal only; HTTP never accepts Rotate.
type CreateOptions struct {
	Rotate    bool
	Scheduled bool
}

// CreateInput is validated again at the service boundary.
type CreateInput struct {
	Name    string
	Ignored []string
	Locked  bool
}

type serverRow struct {
	id, node, owner, name, provisioning, install, runtime string
	suspended, deleting, restoring, migrating             bool
	generation, epoch, disk, limit, upload, download      int64
}

func loadServer(ctx context.Context, q db.DBTX, id string, locked bool) (serverRow, error) {
	var v serverRow
	suffix := ""
	if locked {
		suffix = " FOR UPDATE OF s"
	}
	err := q.QueryRow(ctx, `SELECT s.id,s.node_id,s.owner_id,s.name,s.provisioning,coalesce(s.install_state,''),s.runtime_state,
 s.suspended_at IS NOT NULL,s.deletion_state IS NOT NULL,s.restore_state IS NOT NULL,
 coalesce(s.storage_migration->>'phase','done')<>'done',
 s.generation,n.enrollment_epoch,s.disk_mib,s.backup_limit,n.backup_upload_limit_kib,n.backup_download_limit_kib
 FROM servers.servers s JOIN infra.nodes n ON n.id=s.node_id WHERE s.id=$1`+suffix, id).Scan(&v.id, &v.node, &v.owner, &v.name, &v.provisioning, &v.install, &v.runtime, &v.suspended, &v.deleting, &v.restoring, &v.migrating, &v.generation, &v.epoch, &v.disk, &v.limit, &v.upload, &v.download)
	return v, domainError(err)
}

type noCache struct{ context.Context }

func (noCache) Value(any) any { return nil }

func (s *Service) clientCheck(ctx context.Context, q db.DBTX, sub authz.Subject, v serverRow, p permissions.Permission) error {
	az := s.Authz
	if s.TxGrants != nil {
		az = authz.New(s.TxGrants(q))
	}
	ctx = noCache{ctx}
	res := authz.ServerState(v.id, v.owner, v.suspended, v.deleting)
	if err := az.Check(ctx, sub, permissions.ServerDetailsRead, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return missing()
		}
		return err
	}
	if v.deleting {
		return missing()
	}
	if v.suspended {
		return problem.New(apierrors.ServerSuspended, "The server is suspended.")
	}
	if err := az.Check(ctx, sub, p, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
		}
		return err
	}
	return nil
}

// CheckClient performs authorization before a handler reads a body or backup ID.
// Mutations repeat it with fresh grants after locking the server.
func (s *Service) CheckClient(ctx context.Context, sub authz.Subject, id string, p permissions.Permission) error {
	v, err := loadServer(ctx, s.Pool, id, false)
	if err != nil {
		return err
	}
	return s.clientCheck(ctx, s.Pool, sub, v, p)
}

func (s *Service) lockServer(ctx context.Context, tx pgx.Tx, id string) (serverRow, error) {
	var node string
	if err := tx.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id=$1`, id).Scan(&node); err != nil {
		return serverRow{}, domainError(err)
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR SHARE`, node).Scan(&node); err != nil {
		return serverRow{}, err
	}
	v, err := loadServer(ctx, tx, id, true)
	if err != nil {
		return serverRow{}, err
	}
	// SPEC-0011 D29: every caller is a mutation of the transfer conflict
	// state (backups, restores, deletes, updates, feature limits).
	if err := transferstate.BackupConflict(ctx, tx, id); err != nil {
		return serverRow{}, err
	}
	return v, nil
}

func operationGate(v serverRow) error {
	if v.restoring {
		return problem.New(apierrors.ServerRestoring, "The server is restoring.")
	}
	if v.migrating {
		return problem.New(apierrors.StorageMigrationRequired, "Storage migration must finish first.")
	}
	if v.provisioning != "ready" || v.install == "pending" || v.install == "running" {
		return problem.New(apierrors.ServerInstalling, "The server is installing.")
	}
	return nil
}

// takesSlot is the one rule for which backups b count toward the limit of their
// server: createTx refuses by it, and every answer reports it as
// counts_toward_limit. A rotation whose deletion failed for good
// (markDeletionFailed) has its successor already. It takes no slot, or one
// damaged snapshot would end the scheduled backups.
const takesSlot = `(b.server_id IS NOT NULL AND b.state IN ('pending','running','uncertain','succeeded') AND b.deleted_at IS NULL AND (b.deletion_reason='rotation' AND b.deletion_state='failed') IS NOT TRUE)`

const backupSelect = `SELECT b.id,b.server_id,b.name,b.state,b.error_code,b.locked,b.scheduled,b.ignored,b.snapshot_id,b.bytes_added,b.total_bytes,b.files,b.incomplete,b.unreadable_files,b.deletion_state,b.progress,b.created_at,b.started_at,b.finished_at,t.kind,b.attempts,b.entries,b.restorable_entry_ceiling,b.pre_restore_of,b.content_digest,b.archive_sha256,b.archive_sha256_at,` + takesSlot + ` FROM backups.backups b JOIN backups.repositories r ON r.id=b.repository_id JOIN backups.targets t ON t.id=r.target_id `

func scanBackup(row pgx.Row) (openapi.Backup, error) {
	var b openapi.Backup
	var code *string
	var progress []byte
	err := row.Scan(&b.Id, &b.ServerId, &b.Name, &b.State, &code, &b.Locked, &b.Scheduled, &b.Ignored, &b.SnapshotId, &b.BytesAdded, &b.TotalBytes, &b.Files, &b.Incomplete, &b.UnreadableFiles, &b.DeletionState, &progress, &b.CreatedAt, &b.StartedAt, &b.FinishedAt, &b.TargetKind, &b.Attempts, &b.Entries, &b.RestorableEntryCeiling, &b.PreRestoreOf, &b.ContentDigest, &b.ArchiveSha256, &b.ArchiveSha256At, &b.CountsTowardLimit)
	if err != nil {
		return b, domainError(err)
	}
	if code != nil {
		t := problem.TypeURI(*code)
		b.ErrorType = &t
	}
	if progress != nil {
		if err := json.Unmarshal(progress, &b.Progress); err != nil {
			return b, err
		}
	}
	return b, nil
}

// Get returns one server-bound backup without secret-bearing fields.
func (s *Service) Get(ctx context.Context, sub authz.Subject, server, id string) (openapi.Backup, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsRead); err != nil {
		return openapi.Backup{}, err
	}
	return scanBackup(s.Pool.QueryRow(ctx, backupSelect+`WHERE b.id=$1 AND b.server_id=$2 AND b.deleted_at IS NULL`, id, server))
}

// listBatch is how many backups List has in memory.
const listBatch = 10

// List calls each with the backups of the server, newest first. It is bounded:
// an older rotation victim remains readable by ID when the frozen contract's
// 1000-entry page is full. The patterns of a backup can be large, so it reads a
// few backups at a time. It holds no connection while each runs, which may wait
// for a slow client. A backup that is deleted meanwhile is left out.
func (s *Service) List(ctx context.Context, sub authz.Subject, server string, each func(openapi.Backup) error) error {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsRead); err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM backups.backups WHERE server_id=$1 AND deleted_at IS NULL ORDER BY created_at DESC,id DESC LIMIT 1000`, server)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for batch := range slices.Chunk(all, listBatch) {
		rows, err := s.Pool.Query(ctx, backupSelect+`WHERE b.server_id=$1 AND b.id=ANY($2) AND b.deleted_at IS NULL ORDER BY b.created_at DESC,b.id DESC`, server, batch)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openapi.Backup, error) { return scanBackup(row) })
		if err != nil {
			return err
		}
		for _, b := range list {
			if err := each(b); err != nil {
				return err
			}
		}
	}
	return nil
}

func validCreate(in CreateInput) error {
	if in.Name != "" && (!utf8.ValidString(in.Name) || utf8.RuneCountInString(in.Name) > 191 || strings.ContainsRune(in.Name, 0)) {
		return validation("/name")
	}
	if len(in.Ignored) > 1000 {
		return validation("/ignored")
	}
	for _, p := range in.Ignored {
		if len(p) > 512 || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
			return validation("/ignored")
		}
	}
	return nil
}

// A server gets restoreLimit restores per restorePeriod. One that lost its
// repository to exclusive work before it began does not count, but it has
// stopped the server and left its rows, so all of them together have a limit,
// too.
const (
	restorePeriod   = 10 * time.Minute
	restoreLimit    = 2
	restoreAttempts = 10
)

func (s *Service) throttle(ctx context.Context, tx pgx.Tx, server string, restore bool) error {
	if restore {
		return s.throttleRestores(ctx, tx, server)
	}
	limit, period, err := s.throttleConfig(ctx, tx)
	if err != nil {
		return err
	}
	var count int
	var oldest *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*),min(created_at) FROM backups.backups WHERE server_id=$1 AND created_at>$2`, server, s.Clock.Now().Add(-period)).Scan(&count, &oldest); err != nil {
		return err
	}
	if count >= limit && oldest != nil {
		return problem.RateLimited(oldest.Add(period).Sub(s.Clock.Now()))
	}
	return nil
}

func (s *Service) throttleRestores(ctx context.Context, tx pgx.Tx, server string) error {
	now := s.Clock.Now()
	var count, attempts int
	var oldest, first *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE NOT never_began),min(created_at) FILTER (WHERE NOT never_began),count(*),min(created_at)
 FROM (SELECT created_at,state='failed' AND error_code IS NOT DISTINCT FROM $3 AND phase_reached IS NULL AS never_began FROM backups.restores WHERE server_id=$1 AND created_at>$2) r`,
		server, now.Add(-restorePeriod), string(apierrors.BackupRepositoryBusy)).Scan(&count, &oldest, &attempts, &first); err != nil {
		return err
	}
	if count >= restoreLimit && oldest != nil {
		return problem.RateLimited(oldest.Add(restorePeriod).Sub(now))
	}
	if attempts >= restoreAttempts && first != nil {
		return problem.RateLimited(first.Add(restorePeriod).Sub(now))
	}
	return nil
}

// Create checks state, throttle, count, rotation and lazy initialization in the
// server-lock transaction. Only identifiers are published to the outbox.
func (s *Service) Create(ctx context.Context, sub authz.Subject, server string, in CreateInput, opts CreateOptions) (openapi.Backup, error) {
	return s.create(ctx, sub, server, in, opts, ids.New(ids.Backup), nil)
}

// CreateScheduled atomically links a frozen run step to its backup. It uses
// the same limits, rotation, admission and lease machinery as client creates.
func (s *Service) CreateScheduled(ctx context.Context, sub authz.Subject, server, effectID string, in CreateInput, link func(pgx.Tx) error) (openapi.Backup, error) {
	if !ids.Valid(ids.Backup, effectID) || link == nil {
		return openapi.Backup{}, validation("/effect_id")
	}
	return s.create(ctx, sub, server, in, CreateOptions{Rotate: true, Scheduled: true}, effectID, link)
}

func (s *Service) create(ctx context.Context, sub authz.Subject, server string, in CreateInput, opts CreateOptions, id string, link func(pgx.Tx) error) (openapi.Backup, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsCreate); err != nil {
		return openapi.Backup{}, err
	}
	// SPEC-0014 D70: a client (or scheduled) backup reaches the node.
	if err := nodemaint.Check(ctx, s.Pool, server); err != nil {
		return openapi.Backup{}, err
	}
	if err := validCreate(in); err != nil {
		return openapi.Backup{}, err
	}
	var out openapi.Backup
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := s.lockServer(ctx, tx, server)
		if err != nil {
			return err
		}
		if link != nil {
			if err := link(tx); err != nil {
				return err
			}
		}
		out, err = s.createTx(ctx, tx, sub, v, in, opts, id)
		return err
	})
	return out, err
}

func backupDuration(bytes int64) time.Duration {
	return min(48*time.Hour, max(6*time.Hour, time.Duration(bytes/(10<<20))*time.Second))
}

// Update uses delete permission for rename and for both lock transitions.
func (s *Service) Update(ctx context.Context, sub authz.Subject, server, id string, name *string, locked *bool, admin bool) (openapi.Backup, error) {
	return s.update(ctx, sub, server, id, name, locked, false, admin)
}

// ToggleLock locks an unlocked backup and unlocks a locked one (TASK-0531). It
// decides on the locked row, so that no toggle is lost, and needs
// server.backups.delete as Update does.
func (s *Service) ToggleLock(ctx context.Context, sub authz.Subject, server, id string) (openapi.Backup, error) {
	return s.update(ctx, sub, server, id, nil, nil, true, false)
}

func (s *Service) update(ctx context.Context, sub authz.Subject, server, id string, name *string, locked *bool, toggle, admin bool) (openapi.Backup, error) {
	if admin {
		if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, id); err != nil {
			return openapi.Backup{}, err
		}
	} else if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsDelete); err != nil {
		return openapi.Backup{}, err
	}
	if name != nil && (*name == "" || !utf8.ValidString(*name) || utf8.RuneCountInString(*name) > 191 || strings.ContainsRune(*name, 0)) {
		return openapi.Backup{}, validation("/name")
	}
	if name == nil && locked == nil && !toggle {
		return openapi.Backup{}, validation("/")
	}
	var out openapi.Backup
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var owner string
		if !admin {
			v, err := s.lockServer(ctx, tx, server)
			if err != nil {
				return err
			}
			if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsDelete); err != nil {
				return err
			}
			owner = v.owner
		}
		var oldName, owningServer string
		var oldLocked, deleting bool
		if err := tx.QueryRow(ctx, `SELECT name,locked,coalesce(server_id,''),deletion_state IS NOT NULL FROM backups.backups WHERE id=$1 AND ($3 OR server_id=$2) AND deleted_at IS NULL FOR UPDATE`, id, server, admin).Scan(&oldName, &oldLocked, &owningServer, &deleting); err != nil {
			return domainError(err)
		}
		if toggle {
			locked = new(!oldLocked)
		}
		// SPEC-0011 D29: the admin route too (the client route checked in
		// lockServer).
		if owningServer != "" {
			if err := transferstate.BackupConflict(ctx, tx, owningServer); err != nil {
				return err
			}
		}
		// The job of an accepted deletion deletes the backup in any case, also
		// after a failed attempt: a lock would promise what nobody keeps.
		if deleting && locked != nil && *locked {
			return validation("/locked")
		}
		tag, err := tx.Exec(ctx, `UPDATE backups.backups SET name=coalesce($3,name),locked=coalesce($4,locked) WHERE id=$1 AND ($5 OR server_id=$2) AND deleted_at IS NULL`, id, server, name, locked, admin)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return missing()
		}
		renamed := name != nil && *name != oldName
		lockChanged := locked != nil && *locked != oldLocked
		if err := s.recordUpdateTx(ctx, tx, sub, owningServer, owner, id, admin, oldName, name, renamed, lockChanged, locked); err != nil {
			return err
		}
		out, err = scanBackup(tx.QueryRow(ctx, backupSelect+`WHERE b.id=$1`, id))
		return err
	})
	return out, err
}

// FeatureLimits changes the limit under the same row lock as Create.
func (s *Service) FeatureLimits(ctx context.Context, sub authz.Subject, server string, limit int) error {
	_, err := s.UpdateFeatureLimits(ctx, sub, server, limit, nil)
	return err
}

// UpdateFeatureLimits changes the backup limit and, when database is set,
// the database limit (SPEC-0007 D18, 0–100) in one transaction under the
// server row lock that backup and database creates take (S-11). It returns
// the stored database limit. Lowering a limit below the current count only
// blocks further creates.
func (s *Service) UpdateFeatureLimits(ctx context.Context, sub authz.Subject, server string, limit int, database *int) (int, error) {
	if err := s.checkServer(ctx, sub, permissions.AdminServersResources, server); err != nil {
		return 0, err
	}
	var stored int
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) (err error) {
		stored, err = s.UpdateFeatureLimitsTx(ctx, tx, sub, server, limit, database)
		return err
	})
	return stored, err
}

// UpdateFeatureLimitsTx is UpdateFeatureLimits in tx. The caller has checked
// admin.servers.resources.
func (s *Service) UpdateFeatureLimitsTx(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string, limit int, database *int) (int, error) {
	if limit < 0 || limit > 1000 {
		return 0, validation("/backup_limit")
	}
	if database != nil && (*database < 0 || *database > 100) {
		return 0, validation("/database_limit")
	}
	v, err := s.lockServer(ctx, tx, server)
	if err != nil {
		return 0, err
	}
	if v.deleting {
		return 0, missing()
	}
	var oldDatabase, stored int
	if err := tx.QueryRow(ctx, `SELECT database_limit FROM servers.servers WHERE id=$1`, server).Scan(&oldDatabase); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `UPDATE servers.servers SET backup_limit=$2,database_limit=coalesce($3,database_limit) WHERE id=$1 RETURNING database_limit`, server, limit, database).Scan(&stored); err != nil {
		return 0, err
	}
	// SPEC-0008 D56: admin:server.feature-limits with the changed limit
	// names (emitted_by panel/servers: the operation belongs to the
	// server's admin page).
	if changed := activity.Changed(activity.Field("backup_limit", int64(limit) != v.limit), activity.Field("database_limit", stored != oldDatabase)); len(changed) > 0 {
		p, err := activity.Properties(genactivity.AdminServerFeatureLimitsProperties{Changed: changed})
		if err != nil {
			return 0, err
		}
		if err := s.recordAdmin(ctx, tx, sub, server, genactivity.AdminServerFeatureLimits, p, subject("server", server)); err != nil {
			return 0, err
		}
	}
	return stored, s.RefreshBoundsTx(ctx, tx, server)
}

// createTx shares ordinary backup admission with the atomic safety restore.
func (s *Service) createTx(ctx context.Context, tx pgx.Tx, sub authz.Subject, v serverRow, in CreateInput, opts CreateOptions, id string) (openapi.Backup, error) {
	var out openapi.Backup
	server := v.id
	if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsCreate); err != nil {
		return out, err
	}
	if err := nodemaint.Check(ctx, tx, server); err != nil {
		return out, err
	}
	if in.Locked {
		if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsDelete); err != nil {
			return out, err
		}
	}
	if err := operationGate(v); err != nil {
		return out, err
	}
	if v.disk <= 0 {
		return out, problem.New(apierrors.BackupStorageLimit, "Backups require a positive disk bound.")
	}
	if err := s.throttle(ctx, tx, server, false); err != nil {
		return out, err
	}
	var count int64
	var rotating bool
	if err := tx.QueryRow(ctx, `SELECT count(*),coalesce(bool_or(b.deletion_reason='rotation'),false) FROM backups.backups b WHERE b.server_id=$1 AND `+takesSlot, server).Scan(&count, &rotating); err != nil {
		return out, err
	}
	if v.limit == 0 || count > v.limit || count == v.limit && (!opts.Rotate || rotating) {
		return out, problem.New(apierrors.BackupLimitReached, "The backup limit has been reached.")
	}
	r, err := s.EnsureRepositoryTx(ctx, tx, server)
	if err != nil {
		return out, err
	}
	if r.State == "failed" {
		return out, unavailable()
	}
	if err := s.checkSharedAdmissionTx(ctx, tx, r.ID); err != nil {
		return out, err
	}
	if err := s.AdmitStorageTx(ctx, tx, r.ID); err != nil {
		return out, err
	}
	if count == v.limit {
		var victim string
		if err := tx.QueryRow(ctx, `SELECT b.id FROM backups.backups b WHERE b.server_id=$1 AND b.state='succeeded' AND NOT b.locked AND b.deletion_state IS NULL AND b.deleted_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM backups.restores r JOIN servers.servers s ON s.restore_id=r.id WHERE r.backup_id=b.id AND s.restore_state IS NOT NULL)
 AND NOT EXISTS(SELECT 1 FROM servers.servers s WHERE s.from_backup_id=b.id AND s.provisioning='pending') ORDER BY b.created_at,b.id LIMIT 1 FOR UPDATE OF b`, server).Scan(&victim); err != nil {
			if db.IsNoRows(err) {
				return out, problem.New(apierrors.BackupLimitReached, "No unlocked backup can be rotated.")
			}
			return out, err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups.backups SET deletion_state='pending',deletion_reason='rotation' WHERE id=$1`, victim); err != nil {
			return out, err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "forget_backup", CommandID: victim}); err != nil {
			return out, err
		}
	}
	attempt := ids.New(ids.BackupAttempt)
	now := s.Clock.Now()
	if in.Name == "" {
		in.Name = "Backup at " + now.UTC().Format(time.RFC3339)
	}
	if in.Ignored == nil {
		in.Ignored = []string{}
	}
	description, err := s.describeServerTx(ctx, tx, server)
	if err != nil {
		return out, err
	}
	duration := backupDuration(v.disk << 20)
	_, err = tx.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,locked,scheduled,ignored,attempt_id,description,created_at,execution_deadline,overall_deadline) VALUES($1,$2,$3,$4,'pending',$5,$6,$7,$8,$9,$10,$11,$11)`, id, r.ID, server, in.Name, in.Locked, opts.Scheduled, in.Ignored, attempt, description, now, now.Add(duration))
	if err != nil {
		return out, err
	}
	if err := s.queueOperationTx(ctx, tx, v, r.ID, "backup", id, attempt, now.Add(5*time.Minute)); err != nil {
		return out, err
	}
	p, err := activity.Properties(genactivity.ServerBackupStartProperties{Name: in.Name, Scheduled: opts.Scheduled})
	if err != nil {
		return out, err
	}
	if err := s.recordBackup(ctx, tx, sub, server, v.owner, id, genactivity.ServerBackupStart, p); err != nil {
		return out, err
	}
	return scanBackup(tx.QueryRow(ctx, backupSelect+`WHERE b.id=$1`, id))
}
