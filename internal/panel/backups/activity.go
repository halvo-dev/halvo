package backups

import (
	"context"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
)

// SPEC-0008 D6 (TASK-0072): the backups module records its catalog events
// through the Recorder in the change's transaction. A nil Recorder (unit
// tests without the app) records nothing.

func (s *Service) record(ctx context.Context, tx pgx.Tx, ev genactivity.Event) error {
	if s.Recorder == nil {
		return nil
	}
	return s.Recorder.Record(ctx, tx, ev)
}

// recordServer records a server-scope event of server (owned by owner) by
// sub; actor_is_admin per D4. A zero sub is the system (node reports,
// jobs).
func (s *Service) recordServer(ctx context.Context, tx pgx.Tx, sub authz.Subject, server, owner string, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	if s.Recorder == nil {
		return nil
	}
	base, err := activity.ServerOrigin(ctx, tx, sub, server, owner)
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.With(base, name, props, subjects...))
}

// recordBackup records a server-scope event of a backup of server.
func (s *Service) recordBackup(ctx context.Context, tx pgx.Tx, sub authz.Subject, server, owner, backup string, name genactivity.Name, props map[string]any) error {
	return s.recordServer(ctx, tx, sub, server, owner, name, props, genactivity.Subject{Type: "backup", ID: backup})
}

// recordAdmin records an admin-scope event by sub; serverID, if set, is the
// event's server.
func (s *Service) recordAdmin(ctx context.Context, tx pgx.Tx, sub authz.Subject, serverID string, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	ev := activity.With(activity.Origin(ctx, sub), name, props, subjects...)
	ev.ServerID = serverID
	return s.record(ctx, tx, ev)
}

func subject(typ, id string) genactivity.Subject { return genactivity.Subject{Type: typ, ID: id} }

// backupServer reads the server and its owner of a backup in tx; both
// are empty for an orphaned backup (its server was deleted).
func backupServer(ctx context.Context, tx pgx.Tx, backup string) (server, owner string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(b.server_id,''),coalesce(s.owner_id,'') FROM backups.backups b LEFT JOIN servers.servers s ON s.id=b.server_id WHERE b.id=$1`, backup).Scan(&server, &owner)
	return server, owner, err
}

// problemURN is the D62 problem type of an error code (error_type, D53).
func problemURN(code string) string { return "urn:halvo:problem:" + code }

// recordSystemTx records a server-scope event of backup reported by the
// node or settled by the panel (system actor). Without a server (an
// operation of a deleted server) there is nothing to record.
func (s *Service) recordSystemTx(ctx context.Context, tx pgx.Tx, server, backup string, name genactivity.Name, props map[string]any) error {
	if server == "" {
		return nil
	}
	return s.recordBackup(ctx, tx, authz.Subject{}, server, "", backup, name, props)
}

// recordBackupFailTx records server:backup.fail with the failure's problem
// type (D5, D14: the backup_finished mail of a failure).
func (s *Service) recordBackupFailTx(ctx context.Context, tx pgx.Tx, server, backup, code string) error {
	return s.recordSystemTx(ctx, tx, server, backup, genactivity.ServerBackupFail, map[string]any{"error_type": problemURN(code)})
}

// recordRestoreTx records the terminal restore event of the restore c.op.
func (s *Service) recordRestoreTx(ctx context.Context, tx pgx.Tx, c operationCommand, name genactivity.Name, props map[string]any) error {
	if s.Recorder == nil || c.server == "" {
		return nil
	}
	var backup string
	if err := tx.QueryRow(ctx, `SELECT backup_id FROM backups.restores WHERE id=$1`, c.op).Scan(&backup); err != nil {
		return err
	}
	return s.recordSystemTx(ctx, tx, c.server, backup, name, props)
}

// adminBackupSubjects are the subjects of an admin:backup.* event: the
// server (absent for an orphaned backup of a deleted server) and the backup.
func adminBackupSubjects(server, backup string) []genactivity.Subject {
	if server == "" {
		return []genactivity.Subject{subject("backup", backup)}
	}
	return []genactivity.Subject{subject("server", server), subject("backup", backup)}
}

// recordUpdateTx records a backup update. A client update records
// server:backup.rename and server:backup.lock|unlock per changed field; an
// admin update records admin:backup.unlock for an unlock and
// admin:backup.update with the other changed field names (D56). A no-op
// update records nothing.
func (s *Service) recordUpdateTx(ctx context.Context, tx pgx.Tx, sub authz.Subject, server, owner, backup string, admin bool, oldName string, name *string, renamed, lockChanged bool, locked *bool) error {
	if s.Recorder == nil {
		return nil
	}
	if admin {
		unlocked := lockChanged && !*locked
		if unlocked {
			if err := s.recordAdmin(ctx, tx, sub, server, genactivity.AdminBackupUnlock, map[string]any{}, adminBackupSubjects(server, backup)...); err != nil {
				return err
			}
		}
		changed := activity.Changed(activity.Field("name", renamed), activity.Field("locked", lockChanged && !unlocked))
		if len(changed) == 0 {
			return nil
		}
		p, err := activity.Properties(genactivity.AdminBackupUpdateProperties{Changed: changed})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, sub, server, genactivity.AdminBackupUpdate, p, adminBackupSubjects(server, backup)...)
	}
	if renamed {
		p, err := activity.Properties(genactivity.ServerBackupRenameProperties{OldName: oldName, NewName: *name})
		if err != nil {
			return err
		}
		if err := s.recordBackup(ctx, tx, sub, server, owner, backup, genactivity.ServerBackupRename, p); err != nil {
			return err
		}
	}
	if lockChanged {
		ev := genactivity.ServerBackupUnlock
		if *locked {
			ev = genactivity.ServerBackupLock
		}
		return s.recordBackup(ctx, tx, sub, server, owner, backup, ev, map[string]any{})
	}
	return nil
}
