package backups

import (
	"context"
	"path"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Repository holds encrypted-at-rest records; Access decrypts only for a run.
type Repository struct {
	ID, OriginServerID, OriginServerName, NodeID, TargetID, Path, State string
	ServerID                                                            *string
	ServerKey, Credential, Previous, RecoveryFile, RecoveryPending      []byte
	RecoveryKeyID                                                       *string
	ServerResticKeyID                                                   *string
	RecoveryMissing                                                     bool
	CredentialReady                                                     bool
	Epoch, Bound                                                        int64
}

// Repository reads through the caller's transaction, preserving lock order.
func (s *Service) Repository(ctx context.Context, q db.DBTX, id string) (Repository, error) {
	if q == nil {
		q = s.Pool
	}
	var r Repository
	err := q.QueryRow(ctx, `SELECT id,server_id,origin_server_id,origin_server_name,node_id,target_id,path,state,server_key,credential_password,credential_previous,credential_ready,credential_epoch,bound_bytes,recovery_key_wrapped,recovery_password_pending,recovery_restic_key_id,server_restic_key_id,recovery_missing FROM backups.repositories WHERE id=$1`, id).Scan(&r.ID, &r.ServerID, &r.OriginServerID, &r.OriginServerName, &r.NodeID, &r.TargetID, &r.Path, &r.State, &r.ServerKey, &r.Credential, &r.Previous, &r.CredentialReady, &r.Epoch, &r.Bound, &r.RecoveryFile, &r.RecoveryPending, &r.RecoveryKeyID, &r.ServerResticKeyID, &r.RecoveryMissing)
	return r, domainError(err)
}

// EnsureRepositoryTx is the lazy repository factory used by TASK-0057. Its
// caller holds the node then server row; no network call occurs in this method.
// A caller that already holds a repository row called shareRecoveryTx before
// it locked that row (lock order, internal/panel/doc.go).
func (s *Service) EnsureRepositoryTx(ctx context.Context, tx pgx.Tx, server string) (Repository, error) {
	var node, name string
	var limit, disk, epoch int64
	if err := tx.QueryRow(ctx, `SELECT s.node_id,s.name,s.backup_limit,s.disk_mib,n.enrollment_epoch FROM servers.servers s JOIN infra.nodes n ON n.id=s.node_id WHERE s.id=$1`, server).Scan(&node, &name, &limit, &disk, &epoch); err != nil {
		return Repository{}, domainError(err)
	}
	var target string
	if err := tx.QueryRow(ctx, `SELECT id FROM backups.targets WHERE id=coalesce((SELECT target_id FROM backups.target_nodes WHERE node_id=$1),(SELECT id FROM backups.targets WHERE is_default)) FOR KEY SHARE`, node).Scan(&target); err != nil {
		if db.IsNoRows(err) {
			return Repository{}, unavailable()
		}
		return Repository{}, err
	}
	var existing string
	err := tx.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE server_id=$1 AND target_id=$2 FOR UPDATE`, server, target).Scan(&existing)
	if err == nil {
		return s.Repository(ctx, tx, existing)
	}
	if !db.IsNoRows(err) {
		return Repository{}, err
	}
	id := ids.New(ids.BackupRepository)
	key, err := password()
	if err != nil {
		return Repository{}, err
	}
	credential, err := password()
	if err != nil {
		return Repository{}, err
	}
	sealedKey, err := s.seal("repository/"+id+"/server", key)
	if err != nil {
		return Repository{}, err
	}
	sealedCred, err := s.seal("repository/"+id+"/credential", credential)
	if err != nil {
		return Repository{}, err
	}
	if err := shareRecoveryTx(ctx, tx); err != nil {
		return Repository{}, err
	}
	var public []byte
	err = tx.QueryRow(ctx, `SELECT public_key FROM backups.recovery_config WHERE singleton`).Scan(&public)
	if err != nil && !db.IsNoRows(err) {
		return Repository{}, err
	}
	var wrapped, pending []byte
	if public != nil {
		if s.Recovery == nil {
			return Repository{}, unavailable()
		}
		recovery, err := password()
		if err != nil {
			return Repository{}, err
		}
		pending, err = s.seal("repository/"+id+"/recovery", recovery)
		if err != nil {
			return Repository{}, err
		}
		wrapped, err = s.Recovery.Wrap(public, id, recovery, server, s.Clock.Now())
		if err != nil {
			return Repository{}, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,node_id,target_id,path,state,server_key,credential_user,credential_password,credential_epoch,bound_bytes,recovery_key_wrapped,recovery_password_pending,created_at)
 VALUES($1,$2,$2,$3,$4,$5,$1,'initializing',$6,$1,$7,$8,$9,$10,$11,$12)`, id, server, name, node, target, sealedKey, sealedCred, epoch, (limit+1)*disk*(1<<20), wrapped, pending, s.Clock.Now())
	if err != nil {
		return Repository{}, domainError(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE backups.targets SET gateway_config_version=gateway_config_version+1 WHERE id=$1`, target); err != nil {
		return Repository{}, err
	}
	if err := s.enqueue(ctx, tx, JobArgs{Operation: "init", RepositoryID: id}); err != nil {
		return Repository{}, err
	}
	return s.Repository(ctx, tx, id)
}

// Locations implements D59 for all three target kinds and the shared vectors.
func Locations(kind, root, prefix, gateway, id, fingerprint string) (repository, restURL, recoveryFile string) {
	if kind == "gateway_s3" {
		repository = path.Join(root, prefix, id) + "/"
		recoveryFile = path.Join(root, prefix, ".halvo-recovery", id+"."+fingerprint+".json")
	} else {
		repository = filepath.Join(root, id) + string(filepath.Separator)
		recoveryFile = filepath.Join(root, ".halvo-recovery", id+"."+fingerprint+".json")
	}
	if kind != "node_local" {
		restURL = stringsTrimSlash(gateway) + "/" + id + "/"
	}
	return repository, restURL, recoveryFile
}

func stringsTrimSlash(v string) string {
	for len(v) > 0 && v[len(v)-1] == '/' {
		v = v[:len(v)-1]
	}
	return v
}

// Access returns a command's repository credentials only after the successful
// gateway probe; panel jobs use FullAccess to bypass append-only access.
func (s *Service) Access(ctx context.Context, r Repository) (Repo, error) {
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return Repo{}, err
	}
	if t.View.Kind != openapi.NodeLocal && !r.CredentialReady {
		return Repo{}, unavailable()
	}
	key, err := s.open("repository/"+r.ID+"/server", r.ServerKey)
	if err != nil {
		return Repo{}, err
	}
	pass, err := s.open("repository/"+r.ID+"/credential", r.Credential)
	if err != nil {
		return Repo{}, err
	}
	location := ""
	if t.View.GatewayUrl != nil {
		location = "rest:" + stringsTrimSlash(*t.View.GatewayUrl) + "/" + r.ID + "/"
	}
	return Repo{Location: location, User: secret.New(r.ID), Pass: pass, Password: key, CACert: []byte(t.CA)}, nil
}

// FullAccess is gateway-disk local access. S3 is provided by the guarded backend
// adapter; direct S3 execution without the CONNECT proxy is never permitted.
func (s *Service) FullAccess(ctx context.Context, r Repository) (Repo, error) {
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return Repo{}, err
	}
	key, err := s.open("repository/"+r.ID+"/server", r.ServerKey)
	if err != nil {
		return Repo{}, err
	}
	return s.fullTargetAccess(ctx, t, r.ID, key)
}

// RotateCredential accepts only idle repositories and enqueues durable work.
func (s *Service) RotateCredential(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsManage); err != nil {
		return err
	}
	if !ids.Valid(ids.BackupRepository, id) {
		return missing()
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockFreeTx(ctx, tx, id); err != nil {
			return err
		}
		// SPEC-0011 D25, D29: a transfer rotates the credential itself.
		var server *string
		if err := tx.QueryRow(ctx, `SELECT server_id FROM backups.repositories WHERE id=$1`, id).Scan(&server); err != nil {
			return err
		}
		if server != nil {
			if err := transferstate.BackupConflict(ctx, tx, *server); err != nil {
				return err
			}
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "credential_rotate", RepositoryID: id}); err != nil {
			return err
		}
		// SPEC-0008 D56: the event names the repository's backup target.
		var target string
		if err := tx.QueryRow(ctx, `SELECT target_id FROM backups.repositories WHERE id=$1`, id).Scan(&target); err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminBackupTargetRotateCredential, map[string]any{}, subject("backup_target", target))
	})
	s.StopDigestBuild(ctx, err)
	return err
}

// RotateNodeCredentialsTx is called on enrollment after locking the node. It
// revokes disclosure immediately; old-epoch leases still block all exclusives.
// A decommission holds its servers, too, and reaches their repositories later.
func (s *Service) RotateNodeCredentialsTx(ctx context.Context, tx pgx.Tx, node string, epoch int64) error {
	if err := shareRecoveryTx(ctx, tx); err != nil {
		return err
	}
	// In ID order, like the measurement of a target.
	if _, err := tx.Exec(ctx, `SELECT id FROM backups.repositories WHERE node_id=$1 AND credential_epoch<$2 ORDER BY id FOR UPDATE`, node, epoch); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `UPDATE backups.repositories SET credential_ready=false WHERE node_id=$1 AND credential_epoch<$2 RETURNING id`, node, epoch)
	if err != nil {
		return err
	}
	var repos []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		repos = append(repos, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range repos {
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "epoch_rotate", RepositoryID: id}); err != nil {
			return err
		}
	}
	return nil
}
