package auth

import (
	"context"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SetPassword sets a user's password (SPEC-0010 D8, SPEC-0016 D34; a
// setup-pending account leaves setup_pending): a session needs sudo mode
// (403 sudo_required), an application key sets it without one and never for
// a root target (D49, the dominance rule). auth_version + 1, every session,
// ticket and open one-time token deleted, admin:user.password-set recorded
// (its mail fan-out queues password_changed), revoked. The second factors
// stay.
func (a Admin) SetPassword(ctx context.Context, actor AdminActor, targetID string, password secret.Secret) error {
	if err := ValidatePassword(password); err != nil {
		return problem.Validation(problem.Field("/password", apierrors.ValidationFailed))
	}
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials, sudo: actor.Key == nil}
	if err := a.precheck(actor, targetID, r); err != nil {
		return err
	}
	hash, err := a.s.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		now := c.now
		av, err := c.q.SetPassword(ctx, store.SetPasswordParams{PasswordHash: &hash, Now: &now, ID: c.target.ID, AuthVersion: c.target.AuthVersion})
		if err != nil {
			return err
		}
		if _, err := c.q.DeleteOpenTokens(ctx, c.target.ID); err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserPasswordSet, nil, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}
