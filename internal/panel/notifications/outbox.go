package notifications

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// OutboxNotifications is the Recorder's notification fan-out (SPEC-0008
// D57, SPEC-0013 D30(3)).
const OutboxNotifications activity.OutboxKind = "notifications"

// Outbox is the notification OutboxWriter of the Recorder: in the event's
// transaction it turns the catalog events of D13 into notifications. It
// only reads and inserts, never makes a network call (D57).
type Outbox struct {
	Service *Service
}

var _ activity.OutboxWriter = (*Outbox)(nil)

// eventKinds maps the catalog events to their notification kind; install
// and reinstall finishes notify only when they failed.
var eventKinds = map[genactivity.Name]Kind{
	genactivity.ServerBackupFail:            BackupFailed,
	genactivity.ServerBackupRestoreComplete: RestoreFinished,
	genactivity.ServerBackupRestoreFail:     RestoreFinished,
	genactivity.AdminServerTransferComplete: TransferFinished,
	genactivity.AdminServerTransferFail:     TransferFailed,
	genactivity.ServerInstallFinish:         ServerInstallFailed,
	genactivity.ServerReinstallFinish:       ServerInstallFailed,
}

// EventKinds reports the catalog events the outbox turns into
// notifications (a test seam).
func EventKinds() map[genactivity.Name]Kind {
	return maps.Clone(eventKinds)
}

func subjectID(ev genactivity.Event, typ string) string {
	for _, s := range ev.Subjects {
		if s.Type == typ {
			return s.ID
		}
	}
	return ""
}

// WriteOutbox implements activity.OutboxWriter.
func (o *Outbox) WriteOutbox(ctx context.Context, tx pgx.Tx, rec activity.Recorded) error {
	ev := rec.Event
	kind, ok := eventKinds[ev.Name]
	if !ok || ev.ServerID == "" {
		return nil
	}
	switch ev.Name {
	case genactivity.ServerInstallFinish, genactivity.ServerReinstallFinish:
		if ok, _ := ev.Properties["succeeded"].(bool); ok {
			return nil
		}
	}
	var name, owner string
	err := tx.QueryRow(ctx, `SELECT name, owner_id FROM servers.servers WHERE id = $1`, ev.ServerID).Scan(&name, &owner)
	if db.IsNoRows(err) {
		return nil // the server is gone: nobody to notify
	}
	if err != nil {
		return fmt.Errorf("notifications: server: %w", err)
	}
	in := Input{Kind: kind, ServerID: ev.ServerID, Params: map[string]string{"server_name": name}}
	var perm permissions.Permission
	switch kind {
	case BackupFailed, RestoreFinished:
		perm = permissions.ServerBackupsRead
		in.Link = "/servers/" + ev.ServerID + "/backups"
		if id := subjectID(ev, "backup"); id != "" {
			var backup *string
			if err := tx.QueryRow(ctx, `SELECT name FROM backups.backups WHERE id = $1`, id).Scan(&backup); err != nil && !db.IsNoRows(err) {
				return fmt.Errorf("notifications: backup: %w", err)
			}
			if backup != nil {
				in.Params["backup_name"] = *backup
			}
		}
		if kind == RestoreFinished {
			in.Params["outcome"] = "succeeded"
			if ev.Name == genactivity.ServerBackupRestoreFail {
				in.Params["outcome"] = "failed"
			}
		}
		if t, ok := ev.Properties["error_type"].(string); ok && t != "" {
			in.Params["error_type"] = t
		}
	case ServerInstallFailed:
		perm = permissions.ServerDetailsRead
		in.Link = "/servers/" + ev.ServerID
		if c, ok := intProperty(ev.Properties, "exit_code"); ok {
			in.Params["exit_code"] = strconv.FormatInt(c, 10)
		}
	case TransferFinished, TransferFailed:
		// The owner only, as the SPEC-0011 D13 mail.
		in.Link = "/servers/" + ev.ServerID
		if c, ok := ev.Properties["error_code"].(string); ok && c != "" {
			in.Params["error_code"] = c
		}
		return o.Service.InsertTx(ctx, tx, in, []string{owner})
	}
	recipients, err := o.Service.serverRecipients(ctx, tx, ev.ServerID, owner, perm)
	if err != nil {
		return err
	}
	return o.Service.InsertTx(ctx, tx, in, recipients)
}

// serverRecipients are the owner and the subusers holding p on the server
// when the event is produced (D13).
func (s *Service) serverRecipients(ctx context.Context, tx pgx.Tx, serverID, owner string, p permissions.Permission) ([]string, error) {
	out := []string{owner}
	if s.Subusers == nil {
		return out, nil
	}
	members, err := s.Subusers.List(ctx, tx, serverID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if p == permissions.ServerDetailsRead {
			// Implicit for every subuser (never stored, SPEC-0005 D15).
			out = append(out, m.UserID)
			continue
		}
		if slices.Contains(m.Permissions, p) {
			out = append(out, m.UserID)
		}
	}
	return out, nil
}

// AdminRecipients are the active users holding the admin permission p on
// nodeID ("" = node-independent, an unrestricted grant): root admins and
// role holders (D13: update_available, node_outdated, node_offline,
// recovery_words_missing).
func (s *Service) AdminRecipients(ctx context.Context, q db.DBTX, p permissions.Permission, nodeID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id, root_admin FROM auth.users WHERE suspended_at IS NULL
 AND (root_admin OR id IN (SELECT user_id FROM authz.user_roles)) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("notifications: admins: %w", err)
	}
	type user struct {
		id   string
		root bool
	}
	var users []user
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.id, &u.root); err != nil {
			rows.Close()
			return nil, fmt.Errorf("notifications: admins: %w", err)
		}
		users = append(users, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notifications: admins: %w", err)
	}
	var out []string
	for _, u := range users {
		g, err := s.Authz.AdminGrants(ctx, authz.Subject{UserID: u.id, RootAdmin: u.root})
		if err != nil {
			return nil, err
		}
		if authz.CheckAdmin(g, p, nodeID) == nil {
			out = append(out, u.id)
		}
	}
	return out, nil
}

func intProperty(props map[string]any, key string) (int64, bool) {
	switch v := props[key].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case float64:
		return int64(v), true
	case interface{ Int64() (int64, error) }:
		i, err := v.Int64()
		return i, err == nil
	}
	return 0, false
}
