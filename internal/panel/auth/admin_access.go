package auth

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Admin actions on another user's preferences, keys, identities, reset mail
// and servers (TASK-0545; SPEC-0010 D25, D33, D52; S-01, S-03, S-13).
//
// They follow the rules at the top of admin.go: one transaction locks both
// accounts, then checks the actor, the permission, the sudo ticket and the
// dominance rule, and only then reads or writes. Each has its own permission
// instead of admin.users.manage. Only the preferences are open to application
// keys; the rest needs a session, and in sudo mode when it changes something.
//
// The removals of a credential revoke as every credential change does
// (revokeTarget): auth_version + 1 and the user's revocation entry. Neither a
// session nor a token names the credential it came from, so everything of the
// user ends, not only what this one opened:
//
//   - an API key of either kind: its requests fail at once, because the row is
//     gone; the console, file and download tokens it issued carry the old
//     auth_version, and the daemon closes their sessions at the revocation;
//   - an SSH key: the daemon closes the SFTP sessions at the revocation, and
//     the renewal of their lease finds neither the key nor the auth_version;
//   - an identity: the panel sessions are deleted with their tickets, which
//     covers the ones signed in through the provider.

// ErrLastLoginMethodOfUser refuses to unlink the last way another user can
// sign in (the rule of the own account, removeIdentity).
var ErrLastLoginMethodOfUser = problem.New(apierrors.IdentityLastLoginMethod,
	"This is the user's last way to sign in. The user needs a password, a passkey or another linked account first.")

// languages are the values of auth.account_preferences.language.
var languages = []string{"en", "de"}

// AdminPreferences are the preferences an admin may set for another user; nil
// fields keep their value.
type AdminPreferences struct {
	Timezone, Language *string
}

func (p AdminPreferences) validate() error {
	var fields []problem.FieldError
	if p.Timezone == nil && p.Language == nil {
		fields = append(fields, problem.Field("", apierrors.ValidationFailed))
	}
	if p.Timezone != nil && !ValidTimezone(*p.Timezone) {
		fields = append(fields, problem.Field("/timezone", apierrors.ValidationFailed))
	}
	if p.Language != nil && !slices.Contains(languages, *p.Language) {
		fields = append(fields, problem.Field("/language", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	return nil
}

// SetPreferences sets a user's timezone and language
// (updateAdminUserPreferences). admin.users.preferences covers both fields. It
// records admin:user.preferences-update with the names of the changed fields;
// values that are already stored record nothing. No session ends: a preference
// is no credential.
func (a Admin) SetPreferences(ctx context.Context, actor AdminActor, targetID string, in AdminPreferences) error {
	if err := in.validate(); err != nil {
		return err
	}
	r := adminRule{op: permissions.AdminUsersPreferences, class: ClassCredentials}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		changed, err := a.s.mergePreferences(ctx, c.tx, c.target.ID, AccountUpdate{Timezone: in.Timezone, Language: in.Language}, c.now)
		if err != nil || len(changed) == 0 {
			return err
		}
		props, err := activity.AdminUserPreferencesUpdateProperties{Changed: changed}.Build()
		if err != nil {
			return err
		}
		return a.s.record(ctx, c.tx, c.event(activity.AdminUserPreferencesUpdate, props, actor.Client))
	})
}

// AdminKeyInfo is an API key as another user's admin sees it: no value, hash,
// prefix, scope or IP address.
type AdminKeyInfo struct {
	ID                    string
	Kind                  KeyKind
	Description           string
	ExpiresAt, LastUsedAt *time.Time
	CreatedAt             time.Time
}

// ListKeys returns one keyset page of the account keys a user owns and the
// application keys it created (listAdminUserApiKeys) and records
// admin:user.api-keys-read.
func (a Admin) ListKeys(ctx context.Context, actor AdminActor, targetID, after string, limit int) ([]AdminKeyInfo, error) {
	var out []AdminKeyInfo
	r := adminRule{op: permissions.AdminUsersApiKeysRead, class: ClassCredentials, humanOnly: true}
	err := a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		rows, err := c.q.ListUserApiKeys(ctx, store.ListUserApiKeysParams{UserID: c.target.ID, After: after, N: int32(min(max(limit, 1), 100))})
		if err != nil {
			return err
		}
		out = make([]AdminKeyInfo, 0, len(rows))
		for _, k := range rows {
			out = append(out, AdminKeyInfo{ID: k.ID, Kind: KeyKind(k.Kind), Description: k.Description,
				ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt, CreatedAt: k.CreatedAt})
		}
		return a.s.record(ctx, c.tx, c.event(activity.AdminUserApiKeysRead, nil, actor.Client))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// removeCredential runs one removal of a credential of the target: remove
// deletes it (and answers not found), then auth_version + 1, the event name
// with the subject of the credential and what remove adds to it, and the
// revocation last.
func (a Admin) removeCredential(ctx context.Context, actor AdminActor, targetID string, op permissions.Permission, guard bool,
	name activity.Name, sub activity.Subject, remove func(c *adminTx, ev *activity.Event) error,
) error {
	r := adminRule{op: op, class: ClassCredentials, humanOnly: true, sudo: true}
	err := a.run(ctx, actor, targetID, r, guard, func(c *adminTx) error {
		ev := c.event(name, nil, actor.Client)
		ev.Subjects = append(ev.Subjects, sub)
		if err := remove(c, &ev); err != nil {
			return err
		}
		av, err := c.q.BumpAuthVersion(ctx, c.target.ID)
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, ev); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
	if err != nil {
		return err
	}
	a.s.logger.InfoContext(ctx, "an admin removed a credential; every session and credential token of its user was revoked",
		"user_id", targetID, "event", string(name), sub.Type+"_id", sub.ID)
	return nil
}

// DeleteKey deletes an account key the user owns or an application key it
// created (deleteAdminUserApiKey) and records admin:user.api-key-delete. The
// key of anybody else is ErrKeyNotFound.
func (a Admin) DeleteKey(ctx context.Context, actor AdminActor, targetID, keyID string) error {
	return a.removeCredential(ctx, actor, targetID, permissions.AdminUsersApiKeysDelete, false,
		activity.AdminUserApiKeyDelete, activity.Subject{Type: "api_key", ID: keyID}, func(c *adminTx, _ *activity.Event) error {
			if !ids.Valid(ids.Key, keyID) {
				return ErrKeyNotFound
			}
			n, err := c.q.DeleteUserApiKey(ctx, store.DeleteUserApiKeyParams{ID: keyID, UserID: c.target.ID})
			if err == nil && n != 1 {
				return ErrKeyNotFound
			}
			return err
		})
}

// ListSSHKeys returns every SSH key of a user, oldest first
// (listAdminUserSshKeys), and records admin:user.ssh-keys-read.
func (a Admin) ListSSHKeys(ctx context.Context, actor AdminActor, targetID string) ([]SSHKey, error) {
	var out []SSHKey
	r := adminRule{op: permissions.AdminUsersSshKeysRead, class: ClassCredentials, humanOnly: true}
	err := a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		rows, err := c.q.ListUserSshKeys(ctx, c.target.ID)
		if err != nil {
			return err
		}
		out = sshKeyList(rows)
		return a.s.record(ctx, c.tx, c.event(activity.AdminUserSshKeysRead, nil, actor.Client))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteSSHKey deletes an SSH key of the user (deleteAdminUserSshKey) and
// records admin:user.ssh-key-delete. The key of anybody else is
// ErrSSHKeyNotFound.
func (a Admin) DeleteSSHKey(ctx context.Context, actor AdminActor, targetID, keyID string) error {
	return a.removeCredential(ctx, actor, targetID, permissions.AdminUsersSshKeysDelete, false,
		activity.AdminUserSshKeyDelete, activity.Subject{Type: "ssh_key", ID: keyID}, func(c *adminTx, _ *activity.Event) error {
			if !ids.Valid(ids.SSHKey, keyID) {
				return ErrSSHKeyNotFound
			}
			_, err := c.q.DeleteSshKey(ctx, store.DeleteSshKeyParams{ID: keyID, UserID: c.target.ID})
			if db.IsNoRows(err) {
				return ErrSSHKeyNotFound
			}
			return err
		})
}

// ListIdentities returns the providers linked to a user, oldest link first
// (listAdminUserIdentities, TASK-0666). It is what an admin needs to call
// UnlinkIdentity, so it has the same permission.
func (a Admin) ListIdentities(ctx context.Context, actor AdminActor, targetID string) ([]Identity, error) {
	var out []Identity
	r := adminRule{op: permissions.AdminUsersIdentityUnlink, class: ClassCredentials, humanOnly: true}
	err := a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		rows, err := c.q.ListUserIdentities(ctx, c.target.ID)
		if err != nil {
			return err
		}
		out = identityList(rows)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UnlinkIdentity removes the user's link to the provider idpID
// (unlinkAdminUserIdentity) and records admin:user.identity-unlink. The last
// way to sign in stays (ErrLastLoginMethodOfUser): the rule of the own account
// (removeIdentity, D14, D70), under the same lock.
func (a Admin) UnlinkIdentity(ctx context.Context, actor AdminActor, targetID, idpID string) error {
	return a.removeCredential(ctx, actor, targetID, permissions.AdminUsersIdentityUnlink, true,
		activity.AdminUserIdentityUnlink, activity.Subject{Type: "identity_provider", ID: idpID}, func(c *adminTx, ev *activity.Event) error {
			if !ids.Valid(ids.IdentityProvider, idpID) {
				return ErrIdentityNotFound
			}
			rows, err := c.q.ListUserIdentities(ctx, c.target.ID)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(rows, func(r store.ListUserIdentitiesRow) bool { return r.IdpID == idpID })
			if i < 0 {
				return ErrIdentityNotFound
			}
			// The same facts as in account:identity.unlink.
			ev.Subjects = append(ev.Subjects, activity.Subject{Type: "identity", ID: rows[i].ID})
			if ev.Properties, err = (activity.AdminUserIdentityUnlinkProperties{Kind: rows[i].Kind}).Build(); err != nil {
				return err
			}
			_, err = a.s.removeIdentity(ctx, c.tx, c.target.ID, c.target.RootAdmin, rows[i].ID, ErrLastLoginMethodOfUser)
			return err
		})
}

// errAddressChanged: the user's address changed between the read that named
// its limit and the lock of the user row; the request starts again.
var errAddressChanged = errors.New("auth: address changed during the reset request")

// errSetupPending: the regular reset sends nothing to an account whose setup is
// open, and unlike there an admin may know why.
var errSetupPending = problem.New(apierrors.Conflict,
	"The user has not finished the account setup. Resend the account setup mail instead.")

// resetAttempts bounds the restarts of errAddressChanged.
const resetAttempts = 3

// SendPasswordReset queues the regular password reset mail for a user
// (sendAdminUserPasswordReset): the token, lifetime and mail of
// RequestPasswordReset and its limits, per address and per IP of the admin. A
// newer link replaces the older one. The token goes to the outbox only; it is
// in no answer, event or log line. It records admin:user.password-reset-send.
//
// The limits come first in the transaction, as in mailRequest: whoever holds
// them waits for the user row, so nobody may wait for them with that row
// locked. They count once the actor is authorized (a refusal rolls them back),
// also for a request that is over the limit.
func (a Admin) SendPasswordReset(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersPasswordReset, class: ClassCredentials, humanOnly: true, sudo: true}
	if err := a.precheck(actor, targetID, r); err != nil {
		return err
	}
	configured, err := a.s.mailConfigured(ctx)
	if err != nil {
		return err
	}
	var limited error
	for range resetAttempts {
		err = db.InTx(ctx, a.s.pool, func(tx pgx.Tx) error {
			var err error
			limited, err = a.sendPasswordReset(ctx, tx, actor, targetID, r, configured)
			return err
		})
		if !errors.Is(err, errAddressChanged) {
			break
		}
	}
	if err != nil {
		return adminErr(err)
	}
	return limited
}

// sendPasswordReset is one attempt. limited is the answer of a spent limit,
// apart from err: its transaction commits, so that the counters stay.
func (a Admin) sendPasswordReset(ctx context.Context, tx pgx.Tx, actor AdminActor, targetID string, r adminRule, configured bool) (limited, err error) {
	u, err := store.New(tx).GetUser(ctx, targetID)
	if db.IsNoRows(err) {
		return nil, ErrNoSuchUser
	}
	if err != nil {
		return nil, err
	}
	req := resetRequest
	req.event = "" // the admin's event instead of the user's own request
	if err := a.s.limitIn(ctx, tx, limitIn{req.emailLimit, u.Email}, limitIn{req.ipLimit, ipSubject(actor.Client.IP)}); err != nil {
		var pe *problem.Error
		if !errors.As(err, &pe) {
			return nil, err
		}
		limited = err
	}
	c, err := a.begin(ctx, tx, actor, targetID, r)
	switch {
	case err != nil:
		return nil, err
	case c.target.Email != u.Email:
		return nil, errAddressChanged
	case !configured:
		return nil, ErrMailNotConfigured
	case c.target.SetupPending != req.pending:
		return nil, errSetupPending
	case limited != nil:
		return limited, nil
	}
	tok, h := newOneTimeToken()
	if err := a.s.issueRequested(ctx, tx, req, c.target.ID, c.target.Email, tok, h, actor.Client, &FlowWork{}); err != nil {
		return nil, err
	}
	return nil, a.s.record(ctx, tx, c.event(activity.AdminUserPasswordResetSend, nil, actor.Client))
}

// ServersSuspension checks the actor of setAdminUserServersSuspension, before
// any lock where that is possible, and returns the decision for the servers
// module: called in the transaction that holds the user's servers, it locks
// both accounts and applies the rules of begin. The user row stays locked until
// commit, so no server can be created for the user or given to it meanwhile.
func (a Admin) ServersSuspension(actor AdminActor, targetID string) (func(ctx context.Context, tx pgx.Tx) error, error) {
	r := adminRule{op: permissions.AdminUsersServersSuspension, class: ClassSuspension, humanOnly: true, sudo: true}
	if err := a.precheck(actor, targetID, r); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := a.begin(ctx, tx, actor, targetID, r)
		return adminErr(err)
	}, nil
}
