package mail

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Notifications are the per-user server notification settings of SPEC-0008
// D14 (TASK-0072): per user and server, backup_finished separately for
// manual and scheduled backups, both off by default (Pelican's per-user
// server settings). restore_finished has only the instance toggle (D14
// supersedes SPEC-0006 D52). Allow is the Notifier's per-user check.
//
// The recipient of backup_finished is the server's owner (TASK-0070's
// recipient set, Notifier.resolve), so only the owner's toggles take
// effect; a subuser may read and store its own toggles (server.details.read)
// but receives no backup_finished mail. The UI shows the toggles to the
// owner only (review L2; a wider recipient set is a spec decision).
type Notifications struct {
	Pool  *pgxpool.Pool
	Clock clock.Clock
	Authz *authz.Authorizer
}

// Allow implements Notifier.Allow: a backup_finished mail is queued only
// when its recipient turned on the toggle of the backup's kind for the
// event's server; every other template is allowed. It reads in the event's
// transaction, so a toggle change and a backup outcome are ordered by the
// database.
func (n *Notifications) Allow(ctx context.Context, tx pgx.Tx, ev activity.Recorded, userID string) (bool, error) {
	if ev.Definition.Mail != "backup_finished" {
		return true, nil
	}
	if userID == "" || ev.Event.ServerID == "" {
		return false, nil
	}
	q := store.New(tx)
	row, err := q.GetServerNotificationSettings(ctx, store.GetServerNotificationSettingsParams{UserID: userID, ServerID: ev.Event.ServerID})
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mail: notification settings: %w", err)
	}
	if row.BackupFinishedManual == row.BackupFinishedScheduled {
		return row.BackupFinishedManual, nil // the kind does not matter
	}
	backup := subjectID(ev.Event, "backup")
	if backup == "" {
		return false, nil
	}
	scheduled, err := q.GetBackupScheduled(ctx, backup)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mail: backup kind: %w", err)
	}
	if scheduled {
		return row.BackupFinishedScheduled, nil
	}
	return row.BackupFinishedManual, nil
}

// access checks that sub may read server (server.details.read, the
// operation's permission): an invisible or deleting server is not_found,
// a suspended one is server_suspended for everyone but a root admin (the
// same rules as the server activity read).
func (n *Notifications) access(ctx context.Context, sub authz.Subject, serverID string) error {
	if !ids.Valid(ids.Server, serverID) {
		return problem.New(apierrors.NotFound, "")
	}
	var owner string
	var suspended, deleting bool
	err := n.Pool.QueryRow(ctx, `SELECT owner_id, suspended_at IS NOT NULL, deletion_state IS NOT NULL FROM servers.servers WHERE id = $1`, serverID).Scan(&owner, &suspended, &deleting)
	if db.IsNoRows(err) {
		return problem.New(apierrors.NotFound, "")
	}
	if err != nil {
		return fmt.Errorf("mail: server: %w", err)
	}
	if err := n.Authz.Check(ctx, sub, permissions.ServerDetailsRead, authz.ServerState(serverID, owner, suspended, deleting)); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return problem.New(apierrors.NotFound, "")
		}
		return err
	}
	if deleting {
		return problem.New(apierrors.NotFound, "")
	}
	if suspended && !sub.RootAdmin {
		return problem.New(apierrors.ServerSuspended, "")
	}
	return nil
}

// Get returns the caller's settings for serverID (both off without a row).
func (n *Notifications) Get(ctx context.Context, sub authz.Subject, serverID string) (openapi.NotificationSettings, error) {
	if err := n.access(ctx, sub, serverID); err != nil {
		return openapi.NotificationSettings{}, err
	}
	row, err := store.New(n.Pool).GetServerNotificationSettings(ctx, store.GetServerNotificationSettingsParams{UserID: sub.UserID, ServerID: serverID})
	if db.IsNoRows(err) {
		return openapi.NotificationSettings{}, nil
	}
	if err != nil {
		return openapi.NotificationSettings{}, fmt.Errorf("mail: notification settings: %w", err)
	}
	return openapi.NotificationSettings{BackupFinishedManual: row.BackupFinishedManual, BackupFinishedScheduled: row.BackupFinishedScheduled}, nil
}

// Update stores the caller's settings for serverID. It records no activity
// event (SPEC-0008 D59: updateNotificationSettings is not_recorded).
//
// The row names the user and the server, and PostgreSQL checks these foreign
// keys in that order. The deletion of an account locks the servers of its
// memberships before the user, so the server is locked first
// (internal/panel/doc.go).
func (n *Notifications) Update(ctx context.Context, sub authz.Subject, serverID string, in openapi.NotificationSettings) (openapi.NotificationSettings, error) {
	if err := n.access(ctx, sub, serverID); err != nil {
		return openapi.NotificationSettings{}, err
	}
	clk := n.Clock
	if clk == nil {
		clk = clock.System{}
	}
	var row store.UpsertServerNotificationSettingsRow
	err := db.InTx(ctx, n.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM servers.servers WHERE id = $1 FOR KEY SHARE`, serverID); err != nil {
			return err
		}
		var err error
		row, err = store.New(tx).UpsertServerNotificationSettings(ctx, store.UpsertServerNotificationSettingsParams{
			UserID: sub.UserID, ServerID: serverID,
			BackupFinishedManual: in.BackupFinishedManual, BackupFinishedScheduled: in.BackupFinishedScheduled,
			UpdatedAt: clk.Now(),
		})
		return err
	})
	// A user or server deleted after the access check (foreign key).
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return openapi.NotificationSettings{}, problem.New(apierrors.NotFound, "")
	}
	if err != nil {
		return openapi.NotificationSettings{}, fmt.Errorf("mail: notification settings: %w", err)
	}
	return openapi.NotificationSettings{BackupFinishedManual: row.BackupFinishedManual, BackupFinishedScheduled: row.BackupFinishedScheduled}, nil
}
