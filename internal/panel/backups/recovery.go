package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	genactivity "github.com/halvo/halvo/gen/activity"
	backupfile "github.com/halvo/halvo/gen/backup"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// lockRecoveryTx takes the recovery lock of the instance: the holder reads or
// changes the recovery configuration and brings repositories in line with
// it. It comes before every repository row (lock order,
// internal/panel/doc.go).
func lockRecoveryTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('backups.recovery',0))`)
	return err
}

// shareRecoveryTx is lockRecoveryTx for a transaction that may create a
// repository or that locks more than those of one server. The configuration
// cannot change before a new repository is committed with it, and saving it
// locks no repository before such a transaction is done with all of its own.
// Such transactions do not wait for each other.
func shareRecoveryTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended('backups.recovery',0))`)
	return err
}

// LockReportedRepositoriesTx locks, in ID order, every repository that the
// reports on these commands of the node can reach, and then their targets,
// whose jobs the entries add, too. A Hello calls it after its
// node and server rows and before its first entry: the entries come in the
// order of the daemon, and each one queues unique jobs, so a later one must not
// wait for a repository (lock order, internal/panel/doc.go). commands are the
// commands and backup operations that the message names; only those of the node
// that are not final count (S-04; servers.LockNodeServers).
//
// A backup operation reaches its repository and, at the end of a safety backup,
// the one of the restore that waits for it. A server command reaches the
// repositories of its server (resources, deletion, transfer) and the one of the
// backup that the server is created from. The other actions reach none: the
// server may be on another node by now, and a start that expired on the old one
// must not hold what the new one works with.
func (s *Service) LockReportedRepositoriesTx(ctx context.Context, tx pgx.Tx, node string, commands []string) error {
	if err := shareRecoveryTx(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `WITH operations AS (SELECT repository_id,operation_id FROM backups.operation_commands WHERE node_id=$1 AND id=ANY($2) AND state NOT IN ('succeeded','failed','fenced')),
 reported AS (SELECT DISTINCT server_id FROM servers.commands WHERE node_id=$1 AND id=ANY($2) AND (status IN ('pending','sent','accepted','expired') OR status='failed' AND error_code='command_lost')
  AND action IN ('create','delete','update_resources','transfer_prepare','transfer_out','transfer_commit','transfer_cancel','transfer_cleanup'))
 SELECT id FROM backups.repositories WHERE id IN (
 SELECT repository_id FROM operations
 UNION ALL SELECT b.repository_id FROM operations o JOIN backups.restores r ON r.pre_backup_id=o.operation_id AND r.safety_waiting JOIN backups.backups b ON b.id=r.backup_id
 UNION ALL SELECT repository_id FROM backups.management_commands WHERE node_id=$1 AND command_id=ANY($2) AND state NOT IN ('succeeded','failed')
 UNION ALL SELECT r.id FROM reported c JOIN backups.repositories r ON r.server_id=c.server_id
 UNION ALL SELECT b.repository_id FROM reported c JOIN servers.servers v ON v.id=c.server_id JOIN backups.backups b ON b.id=v.from_backup_id)
 ORDER BY id FOR UPDATE`, node, commands)
	if err != nil {
		return err
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return lockTargetsTx(ctx, tx, repositories)
}

// ConfigureRecovery stores only a public key. CLI confirmation happens before
// this transaction; words/private keys never reach a service, HTTP, or the DB.
func (s *Service) ConfigureRecovery(ctx context.Context, public []byte, rotate bool) error {
	if len(public) != 32 {
		return validation("/public_key")
	}
	hash := sha256.Sum256(public)
	fingerprint := hex.EncodeToString(hash[:16])
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockRecoveryTx(ctx, tx); err != nil {
			return err
		}
		var old []byte
		var oldFingerprint string
		var rotation *string
		err := tx.QueryRow(ctx, `SELECT public_key,fingerprint,rotation_id FROM backups.recovery_config WHERE singleton FOR UPDATE`).Scan(&old, &oldFingerprint, &rotation)
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		if !rotate && err == nil {
			return problem.New(apierrors.Conflict, "Recovery is already configured; use rotate.")
		}
		if rotate && db.IsNoRows(err) {
			return problem.New(apierrors.Conflict, "Recovery is not configured; use init.")
		}
		if rotation != nil {
			var running bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.recovery_rotations WHERE rotation_id=$1 AND state<>'done')`, *rotation).Scan(&running); err != nil {
				return err
			}
			if running {
				return problem.New(apierrors.RecoveryRotationRunning, "A recovery rotation is still running.")
			}
		}
		var newRotation *string
		if rotate {
			value := ids.New(ids.RecoveryRotation)
			newRotation = &value
		}
		_, err = tx.Exec(ctx, `INSERT INTO backups.recovery_config(singleton,public_key,fingerprint,rotation_id,created_at) VALUES(true,$1,$2,$3,$4)
 ON CONFLICT(singleton) DO UPDATE SET old_public_key=backups.recovery_config.public_key,old_fingerprint=backups.recovery_config.fingerprint,public_key=excluded.public_key,fingerprint=excluded.fingerprint,rotation_id=excluded.rotation_id`, public, fingerprint, newRotation, s.Clock.Now())
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM backups.repositories ORDER BY id FOR UPDATE`)
		if err != nil {
			return err
		}
		var repositories []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			repositories = append(repositories, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range repositories {
			if err := s.prepareRecoveryTx(ctx, tx, id, public, fingerprint, newRotation); err != nil {
				return err
			}
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "recovery", RepositoryID: id}); err != nil {
				return err
			}
		}
		// SPEC-0008 D5: the CLI's recovery init or rotate, by the system
		// actor; the recovery key is instance-wide, so no backup_target is
		// named.
		name := genactivity.AdminRecoveryInit
		if rotate {
			name = genactivity.AdminRecoveryRotate
		}
		return s.recordAdmin(ctx, tx, authz.Subject{}, "", name, map[string]any{})
	})
}

func (s *Service) prepareRecoveryTx(ctx context.Context, tx pgx.Tx, id string, public []byte, fingerprint string, rotation *string) error {
	if s.Recovery == nil {
		return unavailable()
	}
	r, err := s.Repository(ctx, tx, id)
	if err != nil {
		return err
	}
	rot := ids.New(ids.RecoveryRotation)
	if rotation != nil {
		rot = *rotation
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.recovery_rotations WHERE repository_id=$1 AND rotation_id=$2)`, id, rot).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	pass, err := password()
	if err != nil {
		return err
	}
	var wrapped []byte
	var current backupfile.RecoveryFile
	reuse := len(r.RecoveryPending) > 0 && json.Unmarshal(r.RecoveryFile, &current) == nil && current.RecipientFingerprint == fingerprint
	if reuse {
		pass, err = s.open("repository/"+id+"/recovery", r.RecoveryPending)
		wrapped = r.RecoveryFile
	} else {
		wrapped, err = s.Recovery.Wrap(public, id, pass, r.OriginServerID, s.Clock.Now())
	}
	if err != nil {
		return err
	}
	sealed, err := s.seal("rotation/"+rot+"/"+id, pass)
	if err != nil {
		return err
	}
	oldFingerprint := ""
	oldKey := r.RecoveryKeyID
	if len(r.RecoveryFile) > 0 {
		var old backupfile.RecoveryFile
		if json.Unmarshal(r.RecoveryFile, &old) != nil {
			return unavailable()
		}
		oldFingerprint = old.RecipientFingerprint
	}
	if reuse {
		oldFingerprint = ""
		oldKey = nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO backups.recovery_rotations(repository_id,rotation_id,state,old_key_id,old_fingerprint,new_fingerprint,new_password,new_file)
 VALUES($1,$2,'started',$3,$4,$5,$6,$7)`, id, rot, oldKey, oldFingerprint, fingerprint, sealed, wrapped)
	return err
}

type rotationRecord struct {
	ID, State, OldFingerprint, NewFingerprint string
	OldKey, NewKey                            *string
	Password, File                            []byte
}

func (s *Service) rotation(ctx context.Context, id string) (rotationRecord, error) {
	var r rotationRecord
	err := s.Pool.QueryRow(ctx, `SELECT rotation_id,state,old_key_id,new_key_id,old_fingerprint,new_fingerprint,new_password,new_file FROM backups.recovery_rotations WHERE repository_id=$1 ORDER BY journal_seq DESC LIMIT 1`, id).Scan(&r.ID, &r.State, &r.OldKey, &r.NewKey, &r.OldFingerprint, &r.NewFingerprint, &r.Password, &r.File)
	return r, err
}

func (s *Service) runRecovery(ctx context.Context, id string) error {
	r, err := s.Repository(ctx, nil, id)
	if err != nil {
		return err
	}
	if r.State == "initializing" && r.ServerResticKeyID == nil {
		return errNodePending
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	rotation, err := s.rotation(ctx, id)
	if db.IsNoRows(err) {
		err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if err := lockRecoveryTx(ctx, tx); err != nil {
				return err
			}
			var public []byte
			var fingerprint string
			var rot *string
			err := tx.QueryRow(ctx, `SELECT public_key,fingerprint,rotation_id FROM backups.recovery_config WHERE singleton`).Scan(&public, &fingerprint, &rot)
			if db.IsNoRows(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if rot != nil {
				var active bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.recovery_rotations WHERE rotation_id=$1 AND state<>'done')`, *rot).Scan(&active); err != nil {
					return err
				}
				if !active {
					rot = nil
				}
			}
			return s.prepareRecoveryTx(ctx, tx, id, public, fingerprint, rot)
		})
		if err != nil {
			return err
		}
		rotation, err = s.rotation(ctx, id)
		if db.IsNoRows(err) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if rotation.State == "done" {
		return nil
	}
	if t.View.Kind == "node_local" {
		if rotation.State == "started" && r.RecoveryKeyID != nil && !r.RecoveryMissing {
			var current backupfile.RecoveryFile
			if json.Unmarshal(r.RecoveryFile, &current) != nil {
				return unavailable()
			}
			if current.RecipientFingerprint == rotation.NewFingerprint {
				_, err := s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state='file_written',new_key_id=$3,old_key_id=NULL,old_fingerprint='' WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rotation.ID, r.RecoveryKeyID)
				if err != nil {
					return err
				}
				rotation.State = "file_written"
				rotation.NewKey = r.RecoveryKeyID
				rotation.OldKey = nil
				rotation.OldFingerprint = ""
			} else if rotation.OldKey == nil {
				_, err := s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET old_key_id=$3,old_fingerprint=$4 WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rotation.ID, r.RecoveryKeyID, current.RecipientFingerprint)
				if err != nil {
					return err
				}
				rotation.OldKey = r.RecoveryKeyID
				rotation.OldFingerprint = current.RecipientFingerprint
			}
		}
		err := s.nodeRecovery(ctx, r, rotation)
		if err != nil {
			var snooze *river.JobSnoozeError
			if !errors.As(err, &snooze) {
				_, _ = s.Pool.Exec(context.WithoutCancel(ctx), `UPDATE backups.recovery_rotations SET error_code='backup_target_unavailable' WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rotation.ID)
			}
		}
		return err
	}
	if s.Runner == nil || s.Backend == nil {
		return unavailable()
	}
	repo, err := s.FullAccess(ctx, r)
	if err != nil {
		return err
	}
	defer repo.Close()
	lease, err := s.beginExclusive(ctx, r, "key")
	if err != nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, ExclusiveDuration("key"))
	defer cancel()
	err = s.advanceRecovery(run, t, r, repo, rotation)
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*ExclusiveDuration("unlock")/300)
	defer stop()
	finishErr := s.endExclusive(finish, r.ID, lease, "recovery", err == nil)
	if err != nil {
		_, _ = s.Pool.Exec(finish, `UPDATE backups.recovery_rotations SET error_code='backup_target_unavailable' WHERE repository_id=$1 AND rotation_id=$2`, id, rotation.ID)
		return errors.Join(unavailable(), finishErr)
	}
	return finishErr
}

func (s *Service) advanceRecovery(ctx context.Context, t Target, r Repository, repo Repo, rot rotationRecord) error {
	marker := "halvo-rot-" + rot.ID
	transition := func(state string) error {
		if s.AfterEffect != nil {
			if err := s.AfterEffect(state); err != nil {
				return err
			}
		}
		_, err := s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state=$3,version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID, state)
		rot.State = state
		return err
	}
	if rot.State == "started" {
		keys, err := s.Runner.KeyList(ctx, repo)
		if err != nil {
			return err
		}
		key := ""
		for _, k := range keys {
			if k.Host == marker && k.User == "halvo-recovery" {
				if key != "" {
					return unavailable()
				}
				key = k.ID
			}
		}
		if key == "" {
			pass, err := s.open("rotation/"+rot.ID+"/"+r.ID, rot.Password)
			if err != nil {
				return err
			}
			key, err = s.Runner.KeyAdd(ctx, repo, pass, marker)
			if err != nil {
				return err
			}
		}
		if s.AfterEffect != nil {
			if err := s.AfterEffect("key_added"); err != nil {
				return err
			}
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET new_key_id=$3,state='key_added',version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID, key); err != nil {
			return err
		}
		rot.NewKey = &key
		rot.State = "key_added"
	}
	if rot.State == "key_added" {
		if err := s.Backend.WriteRecovery(ctx, t, r, rot.NewFingerprint, rot.File); err != nil {
			return err
		}
		if err := transition("file_written"); err != nil {
			return err
		}
	}
	if rot.State == "file_written" {
		data, err := s.Backend.ReadRecovery(ctx, t, r, rot.NewFingerprint)
		if err != nil {
			return err
		}
		var file backupfile.RecoveryFile
		if len(data) > 4096 || json.Unmarshal(data, &file) != nil || file.RepositoryId != r.ID || file.RecipientFingerprint != rot.NewFingerprint || file.Format != "halvo.recovery/v1" || !bytes.Equal(data, rot.File) {
			return unavailable()
		}
		keys, err := s.Runner.KeyList(ctx, repo)
		if err != nil {
			return err
		}
		found := false
		for _, k := range keys {
			if rot.NewKey != nil && k.ID == *rot.NewKey && k.Host == marker {
				found = true
			}
		}
		if !found {
			return unavailable()
		}
		if s.AfterEffect != nil {
			if err := s.AfterEffect("verified"); err != nil {
				return err
			}
		}
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE backups.recovery_rotations SET state='verified',new_password=NULL,version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE backups.repositories SET recovery_key_wrapped=$2,recovery_restic_key_id=$3,recovery_password_pending=NULL,recovery_missing=false WHERE id=$1`, r.ID, rot.File, rot.NewKey)
			return err
		}); err != nil {
			return err
		}
		rot.State = "verified"
	}
	if rot.State == "verified" {
		if rot.OldKey != nil && rot.NewKey != nil && *rot.OldKey != *rot.NewKey {
			keys, err := s.Runner.KeyList(ctx, repo)
			if err != nil {
				return err
			}
			for _, k := range keys {
				if k.ID == *rot.OldKey {
					if err := s.Runner.KeyRemove(ctx, repo, *rot.OldKey); err != nil {
						return err
					}
				}
			}
		}
		if err := transition("old_key_removed"); err != nil {
			return err
		}
	}
	if rot.State == "old_key_removed" {
		if rot.OldFingerprint != "" && rot.OldFingerprint != rot.NewFingerprint {
			if err := s.Backend.RemoveRecovery(ctx, t, r, rot.OldFingerprint); err != nil {
				return err
			}
		}
		if err := transition("old_file_removed"); err != nil {
			return err
		}
	}
	if rot.State == "old_file_removed" {
		return transition("done")
	}
	return nil
}

// ActiveBackupDeleteAllowed is shared with TASK-0057 (D102). No remote cancel
// command exists in v1, so an active row must keep its slot and evidence.
func ActiveBackupDeleteAllowed(state string) bool {
	return state == "succeeded" || state == "failed"
}
