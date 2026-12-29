package admin

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
)

// The actions on another user's preferences, keys, identities, reset mail and
// servers (TASK-0545; S-01). As for the other mutations, the permission is
// checked here for the early answer; auth.Admin decides under its locks about
// the permission, sudo and dominance, and the servers module about
// admin.servers.suspend on every node.

// OwnedServers suspends the servers a user owns (servers.Service).
type OwnedServers interface {
	SetOwnerSuspension(ctx context.Context, subj authz.Subject, ownerID string, suspended bool, authorize func(ctx context.Context, tx pgx.Tx) error) error
}

func (u *Users) require(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return adminCheck(u.Authz.CheckAdminNode(ctx, subj, p, ""))
}

// SetPreferences serves updateAdminUserPreferences.
func (u *Users) SetPreferences(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string, in auth.AdminPreferences) (User, error) {
	if err := u.require(ctx, subj, permissions.AdminUsersPreferences); err != nil {
		return User{}, err
	}
	if err := u.Auth.Admin().SetPreferences(ctx, actor, userID, in); err != nil {
		return User{}, err
	}
	return u.show(ctx, subj, userID)
}

// APIKeys serves listAdminUserApiKeys: at most limit keys after the ID after.
func (u *Users) APIKeys(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID, after string, limit int) ([]auth.AdminKeyInfo, error) {
	if err := u.require(ctx, subj, permissions.AdminUsersApiKeysRead); err != nil {
		return nil, err
	}
	return u.Auth.Admin().ListKeys(ctx, actor, userID, after, limit)
}

// DeleteAPIKey serves deleteAdminUserApiKey.
func (u *Users) DeleteAPIKey(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID, keyID string) error {
	if err := u.require(ctx, subj, permissions.AdminUsersApiKeysDelete); err != nil {
		return err
	}
	return u.Auth.Admin().DeleteKey(ctx, actor, userID, keyID)
}

// SSHKeys serves listAdminUserSshKeys.
func (u *Users) SSHKeys(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string) ([]auth.SSHKey, error) {
	if err := u.require(ctx, subj, permissions.AdminUsersSshKeysRead); err != nil {
		return nil, err
	}
	return u.Auth.Admin().ListSSHKeys(ctx, actor, userID)
}

// DeleteSSHKey serves deleteAdminUserSshKey.
func (u *Users) DeleteSSHKey(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID, keyID string) error {
	if err := u.require(ctx, subj, permissions.AdminUsersSshKeysDelete); err != nil {
		return err
	}
	return u.Auth.Admin().DeleteSSHKey(ctx, actor, userID, keyID)
}

// UnlinkIdentity serves unlinkAdminUserIdentity.
func (u *Users) UnlinkIdentity(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID, idpID string) error {
	if err := u.require(ctx, subj, permissions.AdminUsersIdentityUnlink); err != nil {
		return err
	}
	return u.Auth.Admin().UnlinkIdentity(ctx, actor, userID, idpID)
}

// SendPasswordReset serves sendAdminUserPasswordReset.
func (u *Users) SendPasswordReset(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string) error {
	if err := u.require(ctx, subj, permissions.AdminUsersPasswordReset); err != nil {
		return err
	}
	return u.Auth.Admin().SendPasswordReset(ctx, actor, userID)
}

// SetServersSuspension serves setAdminUserServersSuspension.
func (u *Users) SetServersSuspension(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string, suspended bool) error {
	if u.Servers == nil {
		return ErrNotImplemented
	}
	if err := u.require(ctx, subj, permissions.AdminUsersServersSuspension); err != nil {
		return err
	}
	authorize, err := u.Auth.Admin().ServersSuspension(actor, userID)
	if err != nil {
		return err
	}
	return u.Servers.SetOwnerSuspension(ctx, subj, userID, suspended, authorize)
}
