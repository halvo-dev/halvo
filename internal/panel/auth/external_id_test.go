package auth_test

import (
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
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
