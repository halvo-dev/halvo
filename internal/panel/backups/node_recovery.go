package backups

import (
	"context"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

func (s *Service) nodeRecovery(ctx context.Context, r Repository, rot rotationRecord) error {
	access, err := s.nodeAccess(ctx, r)
	if err != nil {
		return err
	}
	effect := func(stage string, build func(*daemonv1.Command) error) (*daemonv1.CommandResult, error) {
		return s.nodeEffect(ctx, r, rot.ID+"/"+stage, "key", build)
	}
	transition := func(state string) error {
		if s.AfterEffect != nil {
			if err := s.AfterEffect(state); err != nil {
				return err
			}
		}
		_, err := s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state=$3,version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID, state)
		if err != nil {
			return err
		}
		if state != "done" {
			return errNodePending
		}
		return nil
	}
	if rot.State == "started" {
		pass, err := s.open("rotation/"+rot.ID+"/"+r.ID, rot.Password)
		if err != nil {
			return err
		}
		res, err := effect("add", func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_AddRecoveryKey{AddRecoveryKey: &daemonv1.AddRecoveryKey{Repository: access, RotationId: rot.ID, NewPassword: pass.Reveal(), NewFile: rot.File}}
			return nil
		})
		if err != nil {
			return err
		}
		key := res.GetManagement().GetKeyId()
		if key == "" {
			return unavailable()
		}
		if s.AfterEffect != nil {
			if err := s.AfterEffect("key_added"); err != nil {
				return err
			}
		}
		_, err = s.Pool.Exec(ctx, `UPDATE backups.recovery_rotations SET state='key_added',new_key_id=$3,version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID, key)
		if err != nil {
			return err
		}
		return errNodePending
	}
	if rot.State == "key_added" {
		_, err := effect("file", func(c *daemonv1.Command) error {
			c.Action = &daemonv1.Command_WriteRecoveryFile{WriteRecoveryFile: &daemonv1.WriteRecoveryFile{Repository: access, File: rot.File, Fingerprint: rot.NewFingerprint}}
			return nil
		})
		if err != nil {
			return err
		}
		return transition("file_written")
	}
	if rot.State == "file_written" {
		// AddRecoveryKey's successful management outcome proves the daemon
		// listed the marker's key; WriteRecoveryFile proves the bounded file
		// was parsed and published. Node-local verification is node-owned.
		err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE backups.recovery_rotations SET state='verified',new_password=NULL,version=version+1,error_code=NULL WHERE repository_id=$1 AND rotation_id=$2`, r.ID, rot.ID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE backups.repositories SET recovery_key_wrapped=$2,recovery_restic_key_id=$3,recovery_password_pending=NULL,recovery_missing=false WHERE id=$1`, r.ID, rot.File, rot.NewKey)
			return err
		})
		if err != nil {
			return err
		}
		return errNodePending
	}
	if rot.State == "verified" {
		if rot.OldKey != nil {
			_, err := effect("remove_key", func(c *daemonv1.Command) error {
				c.Action = &daemonv1.Command_RemoveKey{RemoveKey: &daemonv1.RemoveKey{Repository: access, KeyId: *rot.OldKey}}
				return nil
			})
			if err != nil {
				return err
			}
		}
		return transition("old_key_removed")
	}
	if rot.State == "old_key_removed" {
		if rot.OldFingerprint != "" && rot.OldFingerprint != rot.NewFingerprint {
			_, err := effect("remove_file", func(c *daemonv1.Command) error {
				c.Action = &daemonv1.Command_RemoveRecoveryFile{RemoveRecoveryFile: &daemonv1.RemoveRecoveryFile{Repository: access, Fingerprint: rot.OldFingerprint, RotationId: rot.ID}}
				return nil
			})
			if err != nil {
				return err
			}
		}
		return transition("old_file_removed")
	}
	if rot.State == "old_file_removed" {
		return transition("done")
	}
	return nil
}
