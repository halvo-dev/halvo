package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Notifier is the mail OutboxWriter of the Recorder (D12, D14, D57): for
// a recorded event whose catalog entry names a mail template it checks the
// instance toggle mail.notify.<template>, resolves the recipient and writes
// one outbox row with the template's allowlisted data in the event's
// transaction. It only reads and inserts, never sends (D32, parity D2).
// Without a configured SMTP host and sender nothing is queued, so no
// backlog builds up before mail is set up (D46 (3)).
type Notifier struct {
	Outbox   *Outbox
	Settings Settings
	// Allow is the per-user check of a recipient (TASK-0072: the
	// per-user and per-server backup_finished toggles, D14); nil allows.
	Allow func(ctx context.Context, tx pgx.Tx, ev activity.Recorded, userID string) (bool, error)
}

var _ activity.OutboxWriter = (*Notifier)(nil)

// toggles maps a notification template to its instance toggle (D14);
// account_setup, password_reset and test have none.
var toggles = map[string]gensettings.Key{
	"password_changed":   gensettings.MailNotifyPasswordChanged,
	"subuser_added":      gensettings.MailNotifySubuserAdded,
	"subuser_removed":    gensettings.MailNotifySubuserRemoved,
	"install_finished":   gensettings.MailNotifyInstallFinished,
	"reinstall_finished": gensettings.MailNotifyReinstallFinished,
	"backup_finished":    gensettings.MailNotifyBackupFinished,
	"restore_finished":   gensettings.MailNotifyRestoreFinished,
	"transfer_finished":  gensettings.MailNotifyTransferFinished, // SPEC-0011 D42
}

func subjectID(ev genactivity.Event, typ string) string {
	for _, s := range ev.Subjects {
		if s.Type == typ {
			return s.ID
		}
	}
	return ""
}

func intProperty(props map[string]any, key string) (int64, bool) {
	switch v := props[key].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case json.Number:
		// The generated property builders decode with UseNumber.
		i, err := v.Int64()
		return i, err == nil
	}
	return 0, false
}

func boolProperty(props map[string]any, key string) (bool, bool) {
	b, ok := props[key].(bool)
	return b, ok
}

// recipient is one resolved mail of an event.
type recipient struct {
	userID, address string
	data            map[string]any
}

// WriteOutbox implements activity.OutboxWriter.
func (n *Notifier) WriteOutbox(ctx context.Context, tx pgx.Tx, rec activity.Recorded) error {
	tmpl := rec.Definition.Mail
	if tmpl == "" {
		return nil
	}
	if key, ok := toggles[tmpl]; ok {
		on, err := n.Settings.Bool(ctx, tx, key)
		if err != nil {
			return fmt.Errorf("mail: toggle: %w", err)
		}
		if !on {
			return nil
		}
	}
	// A mail that cannot be sent costs only itself, never the event or the
	// change around it: a node whose message caused the change would send it
	// again and again.
	cfg, err := LoadConfig(ctx, n.Settings, tx)
	if err != nil {
		if _, lost := tx.Exec(ctx, "SELECT 1"); lost != nil {
			return err // an error of the database, which the change shares
		}
		n.Outbox.refuse(refusal{template: tmpl, serverID: rec.Event.ServerID, reason: refusedConfiguration})
		return nil
	}
	if !cfg.Configured() {
		return nil
	}
	r, ok, err := n.resolve(ctx, tx, tmpl, rec.Event)
	if err != nil || !ok {
		return err
	}
	if n.Allow != nil {
		allowed, err := n.Allow(ctx, tx, rec, r.userID)
		if err != nil || !allowed {
			return err
		}
	}
	m := Message{
		Template: tmpl, RecipientUserID: r.userID, RecipientAddress: r.address, Data: r.data,
		CauseServerID: rec.Event.ServerID, EventID: rec.ID,
	}
	if k := rec.Event.Actor.Kind; (k == genactivity.UserActor || k == genactivity.APIKeyActor) && rec.Event.Actor.ID != "" {
		m.CauseActorID = rec.Event.Actor.ID
	}
	_, err = n.Outbox.Enqueue(ctx, tx, m)
	if errors.Is(err, ErrInvalidMessage) {
		n.Outbox.refuse(refusal{template: tmpl, serverID: rec.Event.ServerID, reason: refusedMessage})
		return nil // nothing was written
	}
	return err
}

// resolve finds the recipient and the template data of an event: account
// mails go to the subject user, subuser mails to the added or removed user,
// server mails to the server's owner. ok is false when there is nobody to
// mail (a deleted user or server).
func (n *Notifier) resolve(ctx context.Context, tx pgx.Tx, tmpl string, ev genactivity.Event) (recipient, bool, error) {
	q := store.New(tx)
	user := func(id string) (recipient, bool, error) {
		if id == "" {
			return recipient{}, false, nil
		}
		u, err := q.GetUserAddress(ctx, id)
		if db.IsNoRows(err) {
			return recipient{}, false, nil
		}
		if err != nil {
			return recipient{}, false, fmt.Errorf("mail: recipient: %w", err)
		}
		return recipient{userID: u.ID, address: u.Email, data: map[string]any{}}, true, nil
	}
	if tmpl == "password_changed" {
		return user(subjectID(ev, "user"))
	}
	if ev.ServerID == "" {
		return recipient{}, false, nil
	}
	srv, err := q.GetServerForMail(ctx, ev.ServerID)
	if db.IsNoRows(err) {
		return recipient{}, false, nil
	}
	if err != nil {
		return recipient{}, false, fmt.Errorf("mail: server: %w", err)
	}
	var r recipient
	switch tmpl {
	case "subuser_added", "subuser_removed":
		var ok bool
		if r, ok, err = user(subjectID(ev, "user")); err != nil || !ok {
			return r, ok, err
		}
		if c, ok := intProperty(ev.Properties, "permission_count"); ok && tmpl == "subuser_added" {
			r.data["permission_count"] = c
		}
	default:
		r = recipient{userID: srv.OwnerID, address: srv.OwnerEmail, data: map[string]any{}}
	}
	r.data["server_id"] = ev.ServerID
	r.data["server_name"] = srv.Name
	switch ev.Name {
	case genactivity.ServerInstallFinish, genactivity.ServerReinstallFinish:
		ok, _ := boolProperty(ev.Properties, "succeeded")
		r.data["succeeded"] = ok
	case genactivity.ServerBackupComplete, genactivity.ServerBackupRestoreComplete:
		r.data["succeeded"] = true
	case genactivity.ServerBackupFail, genactivity.ServerBackupRestoreFail:
		r.data["succeeded"] = false
	case genactivity.AdminServerTransferComplete:
		r.data["succeeded"] = true // SPEC-0011 D42
	case genactivity.AdminServerTransferFail:
		r.data["succeeded"] = false
	}
	if tmpl == "backup_finished" || tmpl == "restore_finished" {
		if id := subjectID(ev, "backup"); id != "" {
			name, err := q.GetBackupName(ctx, id)
			if err != nil && !db.IsNoRows(err) {
				return recipient{}, false, fmt.Errorf("mail: backup: %w", err)
			}
			if err == nil {
				r.data["backup_name"] = name
			}
		}
	}
	return r, true, nil
}
