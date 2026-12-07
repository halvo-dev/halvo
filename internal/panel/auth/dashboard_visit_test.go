package auth_test

import (
	"context"
	"sync"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
)

// Task: TASK-0454 AC-02
// Task: TASK-0454 AC-03
func TestDashboardVisitBoundariesAndConcurrency(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("visit", false)
	sess, _ := w.session(u)
	a, err := w.p.App.Auth.Account(ctx, u.ID)
	if err != nil || a.LastVisitAt != nil || a.DashboardSeenAt != nil {
		t.Fatalf("initial account: %+v %v", a, err)
	}
	mark := func() auth.DashboardVisit {
		t.Helper()
		v, err := w.p.App.Auth.MarkDashboardSeen(ctx, sess)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := mark()
	if first.LastVisitAt != nil || !first.DashboardSeenAt.Equal(w.p.Clock.Now()) {
		t.Fatalf("first %+v", first)
	}
	var xmin string
	if err := w.p.Pool.QueryRow(ctx, "SELECT xmin::text FROM auth.users WHERE id=$1", u.ID).Scan(&xmin); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(5*time.Minute - time.Microsecond)
	if got := mark(); !got.DashboardSeenAt.Equal(first.DashboardSeenAt) {
		t.Fatalf("debounce %+v", got)
	}
	var after string
	if err := w.p.Pool.QueryRow(ctx, "SELECT xmin::text FROM auth.users WHERE id=$1", u.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if xmin != after {
		t.Fatal("debounced mark wrote the user row")
	}
	w.p.Clock.Advance(time.Microsecond)
	second := mark()
	if second.LastVisitAt != nil || !second.DashboardSeenAt.Equal(w.p.Clock.Now()) {
		t.Fatalf("5 min %+v", second)
	}
	w.p.Clock.Advance(30*time.Minute - time.Microsecond)
	third := mark()
	if third.LastVisitAt != nil {
		t.Fatalf("less than 30 min started another visit: %+v", third)
	}
	w.p.Clock.Advance(30 * time.Minute)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			v, err := w.p.App.Auth.MarkDashboardSeen(ctx, sess)
			if err != nil {
				t.Error(err)
				return
			}
			if v.LastVisitAt == nil || !v.LastVisitAt.Equal(third.DashboardSeenAt) || !v.DashboardSeenAt.Equal(w.p.Clock.Now()) {
				t.Errorf("concurrent mark %+v", v)
			}
		})
	}
	wg.Wait()
	a, err = w.p.App.Auth.Account(ctx, u.ID)
	if err != nil || a.LastVisitAt == nil || !a.LastVisitAt.Equal(third.DashboardSeenAt) || a.DashboardSeenAt == nil || !a.DashboardSeenAt.Equal(w.p.Clock.Now()) {
		t.Fatalf("account markers %+v %v", a, err)
	}
	w.p.Clock.Advance(5 * time.Minute)
	if got := mark(); got.LastVisitAt == nil || !got.LastVisitAt.Equal(third.DashboardSeenAt) {
		t.Fatalf("reference changed within visit %+v", got)
	}
}

// Task: TASK-0454 AC-02
func TestAttackDashboardVisitRefusesInvalidSession(t *testing.T) {
	w := newMfaWorld(t)
	u := w.p.CreateUser("visit-revoked", false)
	sess, _ := w.session(u)
	other := w.p.CreateUser("visit-forged", false)
	forged := sess
	forged.User.ID = other.ID
	_, err := w.p.App.Auth.MarkDashboardSeen(context.Background(), forged)
	wantCode(t, err, apierrors.Unauthorized)
	for _, state := range []string{auth.StateMfaPending, auth.StateMfaSetupRequired} {
		bad := sess
		bad.State = state
		_, err := w.p.App.Auth.MarkDashboardSeen(context.Background(), bad)
		wantCode(t, err, apierrors.MfaRequired)
	}
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.users SET auth_version=auth_version+1 WHERE id=$1", u.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.p.App.Auth.MarkDashboardSeen(context.Background(), sess)
	wantCode(t, err, apierrors.Unauthorized)
	a, err := w.p.App.Auth.Account(context.Background(), u.ID)
	if err != nil || a.DashboardSeenAt != nil {
		t.Fatalf("invalid session wrote markers: %+v %v", a, err)
	}
}
