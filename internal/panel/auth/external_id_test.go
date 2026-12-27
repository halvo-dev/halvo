package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Task: TASK-0544 AC-03
func TestManagedAccountInvalidatesPendingEmailChange(t *testing.T) {
	w := newMfaWorld(t)
	user := w.p.CreateUser("managed-user", false)
	root := w.p.CreateUser("managed-root", true)
	rootSession, _ := w.session(root)
	actor := auth.HumanAdmin(rootSession, testClient)
	svc := w.p.App.Auth
	session := w.sudo(user)
	ctx := t.Context()
	if err := svc.RequestEmailChange(ctx, session, "pending@example.test", testClient); err != nil {
		t.Fatal(err)
	}
	token := w.emailToken(user.ID)
	if err := svc.Admin().SetIdentity(ctx, actor, user.ID, auth.AdminIdentityUpdate{IsManagedExternally: ref(true)}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.ConfirmEmailChange(ctx, token, testClient), apierrors.TokenInvalid)
	if err := svc.Admin().SetIdentity(ctx, actor, user.ID, auth.AdminIdentityUpdate{IsManagedExternally: ref(false)}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.ConfirmEmailChange(ctx, token, testClient), apierrors.TokenInvalid)
	if err := svc.RequestEmailChange(ctx, session, "new@example.test", testClient); err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfirmEmailChange(ctx, w.emailToken(user.ID), testClient); err != nil {
		t.Fatal(err)
	}
}

// An admin hands an account to another system while its user changes the names.
// Whoever comes first is served; the user's change is refused as soon as the
// handover is stored, because the flag is read on the locked row.
// Task: TASK-0639 AC-02
func TestAttackOwnNamesRaceManagedExternally(t *testing.T) {
	for _, adminFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "admin first", false: "user first"}[adminFirst], func(t *testing.T) {
			w := newMfaWorld(t)
			user, root := w.p.CreateUser("race-user", false), w.p.CreateUser("race-root", true)
			session, _ := w.session(user)
			rootSession, _ := w.session(root)
			actor := auth.HumanAdmin(rootSession, testClient)
			svc := w.p.App.Auth
			ctx, before := t.Context(), activitytest.LastID(t, w.p.Pool)

			gate, err := w.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = gate.Rollback(context.Background()) }()
			if _, err := gate.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE", user.ID); err != nil {
				t.Fatal(err)
			}
			// Both wait for the row; PostgreSQL serves them in the order they came.
			start := func(waiting int, run func() error) <-chan error {
				done := make(chan error, 1)
				go func() { done <- run() }()
				paneltest.Eventually(t, 10*time.Second, "a wait for the user row", func() bool {
					var n int
					if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n == waiting
				})
				return done
			}
			var names, managed <-chan error
			rename := func() error {
				_, err := svc.UpdateAccount(ctx, session, auth.AccountUpdate{FirstName: ref("Own"), LastName: ref("Name")}, testClient)
				return err
			}
			hand := func() error {
				return svc.Admin().SetIdentity(ctx, actor, user.ID, auth.AdminIdentityUpdate{IsManagedExternally: ref(true), FirstName: ref("Handed")})
			}
			if adminFirst {
				managed = start(1, hand)
				names = start(2, rename)
			} else {
				names = start(1, rename)
				managed = start(2, hand)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, managed); err != nil {
				t.Fatalf("handover: %v", err)
			}
			renamed, want := paneltest.Outcome(t, names), [2]string{"Handed", "Name"}
			if adminFirst {
				wantCode(t, renamed, apierrors.Conflict)
				want[1] = ""
				activitytest.AssertNotRecorded(t, w.p.Pool, activity.AccountProfileUpdate, activitytest.After(before))
			} else {
				if renamed != nil {
					t.Fatalf("names: %v", renamed)
				}
				activitytest.AssertOne(t, w.p.Pool, activity.AccountProfileUpdate, activitytest.After(before), activitytest.HasSubject("user", user.ID))
			}
			account, err := svc.Account(ctx, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := [2]string{account.FirstName, account.LastName}; got != want || !account.IsManagedExternally {
				t.Fatalf("stored %q, managed %v; want %q and managed", got, account.IsManagedExternally, want)
			}
		})
	}
}
