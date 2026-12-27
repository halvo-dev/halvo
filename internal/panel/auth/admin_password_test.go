package auth_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0016 D34, D49 (S-01, S-03): a session without sudo mode, or with an
// ended ticket, sets no password, not even as a root admin; neither does an
// application key against a root target. Nothing changes and nothing is
// recorded. The same calls with a fresh ticket work, a plain key needs none,
// and the second factors of the target stay.
//
// Task: TASK-0616 AC-02, AC-03
func TestAttackAdminSetPasswordNeedsSudo(t *testing.T) {
	w := newAdminWorld(t)
	ctx := context.Background()
	root, root2 := w.p.CreateUser("pw-root", true), w.p.CreateUser("pw-root2", true)
	manager, target := w.p.CreateUser("pw-manager", false), w.p.CreateUser("pw-target", false)
	w.roles.set(manager.ID, map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all})
	w.enrollTotp(target)
	key := w.appKey(root, permissions.AdminUsersManage)
	ended := w.sudoer(root)
	w.p.Clock.Advance(auth.SudoLifetime + time.Second)
	pw := secret.New("the admin chose this password")

	for _, c := range []struct {
		name   string
		actor  auth.AdminActor
		target paneltest.User
		code   apierrors.Code
	}{
		{"root without sudo", w.human(root), target, apierrors.SudoRequired},
		{"root without sudo on a root", w.human(root), root2, apierrors.SudoRequired},
		{"role holder without sudo", w.human(manager), target, apierrors.SudoRequired},
		{"ended ticket", ended, target, apierrors.SudoRequired},
		{"key on a root", key, root2, apierrors.TargetNotDominated},
		{"role holder in sudo on a root", w.sudoer(manager), root2, apierrors.TargetNotDominated},
	} {
		before, head, events := stateOf(t, w.p, c.target.ID), revocationHead(t, w.p), len(w.rec.Events(t, ""))
		if err := w.adm.SetPassword(ctx, c.actor, c.target.ID, pw); problemCode(err) != c.code {
			t.Errorf("%s: %v, want %s", c.name, err, c.code)
		}
		if after := stateOf(t, w.p, c.target.ID); after != before || revocationHead(t, w.p) != head || len(w.rec.Events(t, "")) != events {
			t.Errorf("%s: a refused password changed something: %+v → %+v", c.name, before, after)
		}
	}

	factors, err := w.p.App.Auth.UserFactors(ctx, w.p.Pool, target.ID)
	if err != nil || len(factors) == 0 {
		t.Fatalf("factors %v (%v)", factors, err)
	}
	for _, c := range []struct {
		name   string
		actor  auth.AdminActor
		target paneltest.User
		kind   string
	}{
		{"root in sudo on a root", w.sudoer(root), root2, "user"},
		{"role holder in sudo", w.sudoer(manager), target, "user"},
		{"key without a ticket", key, target, "api_key"},
	} {
		before, head, events := stateOf(t, w.p, c.target.ID), revocationHead(t, w.p), len(w.rec.Events(t, activity.AdminUserPasswordSet))
		if err := w.adm.SetPassword(ctx, c.actor, c.target.ID, pw); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		after := stateOf(t, w.p, c.target.ID)
		if after.authVersion != before.authVersion+1 || after.sessions != 0 || !userRevoked(t, w.p, c.target.ID, after.authVersion, head) {
			t.Errorf("%s: no revocation: %+v → %+v", c.name, before, after)
		}
		ev := w.rec.Events(t, activity.AdminUserPasswordSet)
		if len(ev) != events+1 || ev[events].Actor.Kind != c.kind || ev[events].Subject("user") != c.target.ID || len(ev[events].Properties) != 0 {
			t.Errorf("%s: events %+v", c.name, ev[events:])
		}
	}
	if now, err := w.p.App.Auth.UserFactors(ctx, w.p.Pool, target.ID); err != nil || !slices.Equal(now, factors) {
		t.Errorf("factors %v → %v (%v)", factors, now, err)
	}
}
