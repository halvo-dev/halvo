package mail_test

import (
	"context"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The notification settings of a server name the user and the server. The
// deletion of the user's account locks the servers of its memberships and then
// the user (internal/panel/doc.go).
// Task: TASK-0658 AC-01
func TestNotificationSettingsVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	d := p.EnrollNode("node")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, root.ID)
	member := p.CreateUser("member", false)
	if _, err := p.Pool.Exec(ctx, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{}', now(), now())`,
		ids.New(ids.Subuser), srv, member.ID); err != nil {
		t.Fatal(err)
	}
	waiting := func(n int) {
		t.Helper()
		paneltest.Eventually(t, 10*time.Second, "lock waits", func() bool {
			var k int
			if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&k); err != nil {
				t.Fatal(err)
			}
			return k >= n
		})
	}

	// The deletion holds the server and waits for the user. This lock of the
	// user lets the foreign key of the settings through.
	hold, err := p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // rolled back below
	if _, err := hold.Exec(ctx, `SELECT id FROM auth.users WHERE id = $1 FOR KEY SHARE`, member.ID); err != nil {
		t.Fatal(err)
	}
	deleted, updated := make(chan error, 1), make(chan error, 1)
	go func() { deleted <- p.App.Auth.Admin().Delete(ctx, auth.SystemAdmin(), member.ID) }()
	waiting(1)
	go func() {
		_, err := p.App.Notifications.Update(ctx, authz.Subject{UserID: member.ID}, srv, openapi.NotificationSettings{BackupFinishedManual: true})
		updated <- err
	}()
	waiting(2)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, deleted); err != nil {
		t.Errorf("account deletion: %v", err)
	}
	if err := paneltest.Outcome(t, updated); problem.CodeOf(err) != apierrors.NotFound {
		t.Errorf("settings of the deleted user: %v, want %s", err, apierrors.NotFound)
	}
}
