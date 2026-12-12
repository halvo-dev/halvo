package auth

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/halvo/halvo/internal/shared/secret"
)

// User administration in the auth owner (SPEC-0010 D7–D9, D25–D27, D33,
// D38, D40, D41, D50, D52; SPEC-0009 D51, D58, D70; AC-09, AC-13, AC-14;
// T-A04, T-B04, T-D02; S-01, S-03, S-11).
//
// The admin module (TASK-0092) calls these services and never writes an
// auth table. Every service runs one transaction:
//
//  1. the root guard's advisory lock first (lockLoginMethods, D70), for
//     every transition that can remove a root or a root's login method
//     (suspend, MFA reset, email change, root revoke, delete);
//  2. for a deletion, the servers of the target's memberships (FOR UPDATE,
//     ascending), as every subuser transaction locks its server first;
//  3. the actor's and the target's auth.users rows in ascending ID order
//     (the actor FOR SHARE, the target FOR UPDATE; SPEC-0009 D58);
//  4. the actor's session and sudo ticket, or the application key row
//     FOR SHARE, re-validated;
//  5. the role grants (authz.roles → authz.user_roles, D58) and the
//     target's server-scope access, read under those locks: no role
//     change, assignment, ownership or membership of either user can commit
//     in between, since each of them needs one of the locked user rows;
//  6. the mutation, which bumps auth_version (S-03, D6, D9), and the
//     revocation log head last (RevokeUser).
//
// The checks, in this order: an application key on a human-only service
// (MFA reset, root flag) is 403 api_key_not_allowed; the actor's own
// account (for a key: its creator's) is 403 forbidden, it follows the
// personal rules of SPEC-0009 (D25); a missing target is 404; a suspended
// actor is 403 account_suspended; the actor must hold the operation's
// permission unrestricted (admin.users.manage, admin.users.setup for the
// setup resend; users are node-independent, D4); root changes and marking
// an address verified need a human root admin (403 root_session_required)
// in sudo mode (403 sudo_required), and the MFA reset a session in sudo
// mode; then the dominance rule (dominance.go, 403 target_not_dominated).
// The CLI (SystemAdmin, D41) has no session: it is exempt from the
// session, sudo, permission and dominance rules, never from the root
// guard (409 last_root_admin).

// Errors of the admin services.
var (
	// ErrAccountSuspended refuses a suspended user (SPEC-0009 D51).
	ErrAccountSuspended = problem.New(apierrors.AccountSuspended, "The account is suspended.")
	// ErrAdminSelf refuses the actor's own account (D25): it changes
	// through the account routes.
	ErrAdminSelf = problem.New(apierrors.Forbidden, "Change your own account through the account settings.")
	// ErrAdminForbidden: the actor lacks the operation's permission.
	ErrAdminForbidden = problem.New(apierrors.Forbidden, "You lack the permission for this action.")

	// errSuspended is the login's internal refusal of a suspended account.
	errSuspended = errors.New("auth: account suspended")
)

// AdminActor is who calls an admin service: a human session, an
// application key or the local CLI (System, D41). Client is the origin
// recorded on the events.
type AdminActor struct {
	Session *Session
	Key     *APIKey
	System  bool
	Client  Client
}

// HumanAdmin is the actor of a request authenticated by sess.
func HumanAdmin(sess Session, c Client) AdminActor { return AdminActor{Session: &sess, Client: c} }

// KeyAdmin is the actor of a request authenticated by the application key
// k.
func KeyAdmin(k APIKey, c Client) AdminActor { return AdminActor{Key: &k, Client: c} }

// SystemAdmin is the local CLI (D41): actor system, no session.
func SystemAdmin() AdminActor { return AdminActor{System: true} }

// AdminActorFrom returns the actor of the request ctx: its API key (if a
// key authenticated it) or its session; ok is false for neither.
func AdminActorFrom(ctx context.Context, c Client) (AdminActor, bool) {
	if k, ok := APIKeyFrom(ctx); ok {
		return KeyAdmin(k, c), true
	}
	if s, ok := SessionFrom(ctx); ok {
		return HumanAdmin(s, c), true
	}
	return AdminActor{}, false
}

// userID is the acting user: the session's user or the key's creator; ""
// for the CLI.
func (a AdminActor) userID() string {
	switch {
	case a.System:
		return ""
	case a.Key != nil:
		return a.Key.User.ID
	case a.Session != nil:
		return a.Session.User.ID
	}
	return ""
}

// suspendedBy is the auth.users.suspended_by value of the actor.
func (a AdminActor) suspendedBy() string {
	switch {
	case a.System:
		return "system"
	case a.Key != nil:
		return a.Key.ID
	}
	return a.userID()
}

// Admin is the user administration of the auth owner (SPEC-0010 D33).
type Admin struct{ s *Service }

// Admin returns the admin services.
func (s *Service) Admin() Admin { return Admin{s: s} }

// adminRule is the access rule of one service.
type adminRule struct {
	// op is the operation's permission, held unrestricted.
	op permissions.Permission
	// class is the admin server key of the mutation (D52).
	class DominanceClass
	// humanOnly refuses application keys (api_key_not_allowed); sudo needs
	// a session in sudo mode; root needs a human root admin in sudo mode
	// (root_session_required, D25, D49).
	humanOnly, sudo, root bool
}

// adminTx is one admin transaction after begin.
type adminTx struct {
	tx     pgx.Tx
	q      *store.Queries
	target store.LockAdminTargetRow
	actor  activity.Actor
	// now is read after the user rows were locked (rv0155 F1).
	now time.Time
}

// event returns an admin event about the target.
func (c *adminTx) event(name activity.Name, props map[string]any, client Client) activity.Event {
	if props == nil {
		props = noProps()
	}
	return activity.Event{
		Name: name, Actor: c.actor, Subjects: []activity.Subject{{Type: "user", ID: c.target.ID}},
		Properties: props, IP: client.IP, UserAgent: eventUserAgent(client.UserAgent),
	}
}

// precheck applies the rules that need no database: the actor's form,
// keys on human-only services and the own account (D25).
func (a Admin) precheck(actor AdminActor, targetID string, r adminRule) error {
	if err := actorForm(actor, r); err != nil {
		return err
	}
	if !actor.System && actor.userID() == targetID {
		return ErrAdminSelf
	}
	if !ids.Valid(ids.User, targetID) {
		return ErrNoSuchUser
	}
	if a.s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing an admin change without revocation")
	}
	return nil
}

// actorForm checks the actor's form: a key on a human-only service or a
// root rule, a session without an ID or user, or no actor at all.
func actorForm(actor AdminActor, r adminRule) error {
	switch {
	case actor.System:
	case actor.Key != nil:
		if actor.Key.Kind != KeyApplication || r.humanOnly {
			return ErrKeyNotAllowed
		}
		if r.root {
			return ErrRootSessionRequired
		}
	case actor.Session != nil:
		if actor.Session.ID == 0 || actor.Session.User.ID == "" {
			return ErrUnauthorized
		}
	default:
		return ErrUnauthorized
	}
	return nil
}

// begin locks the actor's and the target's user rows (ascending ID; the
// caller took the root guard first if it needs it), re-validates the
// actor and applies the rule and the dominance check.
func (a Admin) begin(ctx context.Context, tx pgx.Tx, actor AdminActor, targetID string, r adminRule) (*adminTx, error) {
	q := store.New(tx)
	target, locked, err := lockAdminUsers(ctx, q, actor.userID(), targetID)
	if err != nil {
		return nil, err
	}
	c := &adminTx{tx: tx, q: q, target: target}
	// The clock is read after the row locks (rv0155 F1): a wait on a
	// locked row must not stretch an expired sudo ticket, and the
	// mutation's timestamps are those of the decision.
	c.now = a.s.clock.Now()
	if actor.System {
		c.actor = activity.Actor{Kind: activity.SystemActor}
		return c, nil
	}
	grants, err := a.authorize(ctx, tx, actor, locked, r.op)
	if err != nil {
		return nil, err
	}
	humanRoot := actor.Session != nil && locked.RootAdmin
	if r.root && !humanRoot {
		return nil, ErrRootSessionRequired
	}
	if r.sudo || r.root {
		if err := a.s.requireSudo(ctx, tx, *actor.Session, locked.AuthVersion, c.now); err != nil {
			return nil, err
		}
	}
	if err := a.dominate(ctx, tx, grants, humanRoot, c.target, r.class); err != nil {
		return nil, err
	}
	c.actor = actor.eventActor()
	return c, nil
}

// lockAdminUsers locks the target FOR UPDATE and the actor FOR SHARE in
// ascending ID order. A target that is also the actor needs just one lock.
func lockAdminUsers(ctx context.Context, q *store.Queries, actorID, targetID string) (store.LockAdminTargetRow, store.LockUserForShareRow, error) {
	order := []string{targetID}
	if actorID != "" && actorID != targetID {
		order = append(order, actorID)
		slices.Sort(order)
	}
	var target store.LockAdminTargetRow
	var actor store.LockUserForShareRow
	for _, id := range order {
		if id == targetID {
			t, err := q.LockAdminTarget(ctx, id)
			if db.IsNoRows(err) {
				return target, actor, ErrNoSuchUser
			}
			if err != nil {
				return target, actor, fmt.Errorf("auth: lock target: %w", err)
			}
			target = t
			continue
		}
		l, err := q.LockUserForShare(ctx, id)
		if db.IsNoRows(err) {
			return target, actor, ErrUnauthorized
		}
		if err != nil {
			return target, actor, fmt.Errorf("auth: lock actor: %w", err)
		}
		actor = l
	}
	if actorID == targetID {
		actor = store.LockUserForShareRow{AuthVersion: target.AuthVersion, RootAdmin: target.RootAdmin, Suspended: target.SuspendedAt != nil}
	}
	return target, actor, nil
}

// eventActor is the recorded actor: the key, the human admin or the
// system (the CLI).
func (a AdminActor) eventActor() activity.Actor {
	switch {
	case a.System:
		return activity.Actor{Kind: activity.SystemActor}
	case a.Key != nil:
		return activity.Actor{Kind: activity.APIKeyActor, ID: a.Key.ID}
	}
	return activity.Actor{Kind: activity.UserActor, ID: a.userID(), IsAdmin: true}
}

// authorize re-validates the actor under its locked user row: a suspended
// actor is account_suspended, then its effective grants (actorGrants) must
// hold op unrestricted (else forbidden).
func (a Admin) authorize(ctx context.Context, tx pgx.Tx, actor AdminActor, locked store.LockUserForShareRow, op permissions.Permission) (AdminGrants, error) {
	if locked.Suspended {
		return AdminGrants{}, ErrAccountSuspended
	}
	grants, err := a.actorGrants(ctx, tx, actor, locked)
	if err != nil {
		return AdminGrants{}, err
	}
	if !grants.HasAll(op) {
		return AdminGrants{}, ErrAdminForbidden
	}
	return grants, nil
}

// actorGrants re-validates the actor under its user row lock and returns
// its effective grants: a session must still be valid with the user's
// auth_version; an application key must still exist, be unexpired, bound
// to the creator's password and authenticated under the creator's current
// auth_version (else token_invalid), and acts with its scopes ∩ the
// creator's grants, never the root flag (D25, D30).
func (a Admin) actorGrants(ctx context.Context, tx pgx.Tx, actor AdminActor, locked store.LockUserForShareRow) (AdminGrants, error) {
	q := store.New(tx)
	if actor.Key == nil {
		sess := actor.Session
		sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: a.s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && (sv != locked.AuthVersion || sess.AuthVersion != locked.AuthVersion)) {
			return AdminGrants{}, ErrUnauthorized
		}
		if err != nil {
			return AdminGrants{}, fmt.Errorf("auth: session: %w", err)
		}
		return a.s.userGrants(ctx, tx, sess.User.ID, locked.RootAdmin)
	}
	key := actor.Key
	if key.AuthVersion != locked.AuthVersion {
		return AdminGrants{}, ErrKeyInvalid
	}
	k, err := q.LockApiKeyForShare(ctx, store.LockApiKeyForShareParams{ID: key.ID, UserID: key.User.ID})
	if db.IsNoRows(err) {
		return AdminGrants{}, ErrKeyInvalid
	}
	if err != nil {
		return AdminGrants{}, fmt.Errorf("auth: lock api key: %w", err)
	}
	if KeyKind(k.Kind) != KeyApplication || (k.ExpiresAt != nil && !a.s.clock.Now().Before(*k.ExpiresAt)) || !k.PasswordCurrent {
		return AdminGrants{}, ErrKeyInvalid
	}
	creator, err := a.s.userGrants(ctx, tx, key.User.ID, locked.RootAdmin)
	if err != nil {
		return AdminGrants{}, err
	}
	return keyGrants(creator, key.Scopes), nil
}

// dominate applies the dominance rule (dominance.go) to the locked target.
func (a Admin) dominate(ctx context.Context, tx pgx.Tx, actor AdminGrants, humanRoot bool, t store.LockAdminTargetRow, class DominanceClass) error {
	access := a.s.admin.access.Load()
	if access == nil {
		return errors.New("auth: no server access source wired; refusing an admin change without the dominance check")
	}
	target, err := a.s.userGrants(ctx, tx, t.ID, t.RootAdmin)
	if err != nil {
		return err
	}
	var nodes []string
	if !target.Root {
		if nodes, err = (*access).ServerAccessNodes(ctx, tx, t.ID); err != nil {
			return err
		}
	}
	if !dominates(actor, humanRoot, target, nodes, class) {
		return ErrTargetNotDominated
	}
	return nil
}

// run runs fn in one admin transaction: the root guard's lock first when
// guard is set, then begin.
func (a Admin) run(ctx context.Context, actor AdminActor, targetID string, r adminRule, guard bool, fn func(c *adminTx) error) error {
	if err := a.precheck(actor, targetID, r); err != nil {
		return err
	}
	err := db.InTx(ctx, a.s.pool, func(tx pgx.Tx) error {
		if guard {
			if err := lockLoginMethods(ctx, tx); err != nil {
				return err
			}
		}
		c, err := a.begin(ctx, tx, actor, targetID, r)
		if err != nil {
			return err
		}
		return fn(c)
	})
	return adminErr(err)
}

// adminErr passes problems through and wraps the rest.
func adminErr(err error) error {
	var pe *problem.Error
	if err == nil || errors.As(err, &pe) {
		return err
	}
	return fmt.Errorf("auth: admin: %w", err)
}

// revokeTarget ends every session and open ticket of the target and writes the
// revocation log entry for auth_version av last (S-03, D58).
func (a Admin) revokeTarget(ctx context.Context, c *adminTx, av int64) error {
	if _, err := c.q.DeleteUserSessions(ctx, c.target.ID); err != nil {
		return err
	}
	if _, err := c.q.DeleteAllUserTickets(ctx, &c.target.ID); err != nil {
		return err
	}
	return a.s.revoker.RevokeUser(ctx, c.tx, c.target.ID, av)
}

// Suspend suspends a user (D9, D26): refused for the last usable root
// admin under the root guard (409 last_root_admin); sets suspended_at and
// suspended_by, bumps auth_version, deletes every session and ticket,
// records admin:user.suspend and revokes. An already suspended user is
// left unchanged and nothing is recorded.
func (a Admin) Suspend(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersManage, class: ClassSuspension}
	return a.run(ctx, actor, targetID, r, true, func(c *adminTx) error {
		if c.target.SuspendedAt != nil {
			return nil
		}
		if c.target.RootAdmin {
			ok, err := a.s.RootGuard().usableRoot(ctx, c.tx, c.target.ID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrLastRootAdmin
			}
		}
		by := actor.suspendedBy()
		now := c.now
		av, err := c.q.SetSuspension(ctx, store.SetSuspensionParams{SuspendedAt: &now, SuspendedBy: &by, ID: c.target.ID})
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserSuspend, nil, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// Unsuspend lifts a suspension (D9): auth_version + 1, admin:user.unsuspend,
// revoked like every change; a user who is not suspended is left
// unchanged.
func (a Admin) Unsuspend(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersManage, class: ClassSuspension}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		if c.target.SuspendedAt == nil {
			return nil
		}
		av, err := c.q.SetSuspension(ctx, store.SetSuspensionParams{ID: c.target.ID})
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserUnsuspend, nil, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// ResetMFA removes every TOTP, email factor, passkey, pending enrollment,
// email code and recovery code of a user (D8; resetFactors), needs a
// session in sudo mode (keys: api_key_not_allowed), refuses leaving the
// instance without a usable root (the target's passkey may have been the
// last root login, 409 last_root_admin), bumps auth_version, deletes the
// sessions, records admin:user.mfa-reset, queues a factor_removed notice
// per removed kind and revokes.
func (a Admin) ResetMFA(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials, humanOnly: true, sudo: true}
	return a.run(ctx, actor, targetID, r, true, func(c *adminTx) error {
		kinds, err := a.s.UserFactors(ctx, c.tx, c.target.ID)
		if err != nil {
			return err
		}
		reset := func() error { return a.s.resetFactors(ctx, c.tx, c.target.ID) }
		if c.target.RootAdmin {
			err = a.s.RootGuard().keepUsableRoot(ctx, c.tx, ErrLastRootAdmin, reset)
		} else {
			err = reset()
		}
		if err != nil {
			return err
		}
		av, err := c.q.BumpAuthVersion(ctx, c.target.ID)
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserMfaReset, nil, actor.Client)); err != nil {
			return err
		}
		for _, k := range kinds {
			if err := a.s.noticeMail(ctx, c.tx, "factor_changed", c.target.ID, func(ctx context.Context, tx pgx.Tx) error {
				return a.s.mailer.SendFactorChanged(ctx, tx, c.target.ID, k, false)
			}); err != nil {
				return err
			}
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// SetEmail sets a user's email address (D8). verified marks the address
// verified and needs a human root admin in sudo mode (403
// root_session_required, sudo_required); a new address is otherwise
// unverified, and an unchanged one keeps its state. A taken address is
// 409 conflict. The change bumps auth_version, deletes the user's open
// email codes, email-change tickets and one-time tokens (their links went
// to the old address) and sessions, records admin:user.update with the
// changed field names and revokes; an unchanged address records nothing.
// A root's address change keeps a usable root (email MFA needs a verified
// address, 409 last_root_admin).
func (a Admin) SetEmail(ctx context.Context, actor AdminActor, targetID, email string, verified bool) error {
	email = NormalizeIdentifier(email)
	if ValidateEmail(email) != nil || len(email) < 3 {
		return problem.Validation(problem.Field("/email", apierrors.ValidationFailed))
	}
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials, root: verified}
	return a.run(ctx, actor, targetID, r, true, func(c *adminTx) error {
		same := email == c.target.Email
		next := verified || (same && c.target.EmailVerified)
		if same && next == c.target.EmailVerified {
			return nil
		}
		var changed []string
		if !same {
			changed = append(changed, "email")
		}
		if next != c.target.EmailVerified {
			changed = append(changed, "email_verified")
		}
		var av int64
		update := func() error {
			var err error
			av, err = c.q.AdminSetEmail(ctx, store.AdminSetEmailParams{Email: email, EmailVerified: next, ID: c.target.ID})
			if db.IsUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		var err error
		if c.target.RootAdmin {
			err = a.s.RootGuard().keepUsableRoot(ctx, c.tx, ErrLastRootAdmin, update)
		} else {
			err = update()
		}
		if err != nil {
			return err
		}
		if !same {
			if _, err := c.q.DeleteAllEmailCodes(ctx, c.target.ID); err != nil {
				return err
			}
			if _, err := c.q.DeleteOpenTokens(ctx, c.target.ID); err != nil {
				return err
			}
		}
		props, err := activity.AdminUserUpdateProperties{Changed: changed}.Build()
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserUpdate, props, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// SetPassword sets a user's password (D8; a setup-pending account leaves
// setup_pending): auth_version + 1, every session, ticket and open
// one-time token deleted, admin:user.update with changed [password],
// revoked.
func (a Admin) SetPassword(ctx context.Context, actor AdminActor, targetID string, password secret.Secret) error {
	if err := ValidatePassword(password); err != nil {
		return problem.Validation(problem.Field("/password", apierrors.ValidationFailed))
	}
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials}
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
		props, err := activity.AdminUserUpdateProperties{Changed: []string{"password"}}.Build()
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserUpdate, props, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// SetRoot grants or revokes the root flag (D25, D26): a human root admin
// in sudo mode only (keys: api_key_not_allowed; role holders:
// root_session_required), or the CLI (D41); revoking the last usable root
// is 409 last_root_admin under the root guard. A change bumps
// auth_version, deletes the sessions, records admin:user.root-grant or
// admin:user.root-revoke and revokes; an unchanged flag records nothing.
// changed reports whether the flag changed.
func (a Admin) SetRoot(ctx context.Context, actor AdminActor, targetID string, root bool) (changed bool, err error) {
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials, humanOnly: true, root: true}
	err = a.run(ctx, actor, targetID, r, true, func(c *adminTx) error {
		if c.target.RootAdmin == root {
			return nil
		}
		name := activity.AdminUserRootGrant
		if !root {
			name = activity.AdminUserRootRevoke
			ok, err := a.s.RootGuard().usableRoot(ctx, c.tx, c.target.ID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrLastRootAdmin
			}
		}
		av, err := c.q.SetRootAdmin(ctx, store.SetRootAdminParams{RootAdmin: root, ID: c.target.ID})
		if err != nil {
			return err
		}
		changed = true
		if err := a.s.record(ctx, c.tx, c.event(name, nil, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
	return changed && err == nil, err
}

// RevokeSessions ends every session of a user (auth_version + 1, sessions
// and tickets deleted, revoked: data-path tokens and SFTP sessions end,
// S-03) and records admin:user.update with changed [sessions].
func (a Admin) RevokeSessions(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		av, err := c.q.BumpAuthVersion(ctx, c.target.ID)
		if err != nil {
			return err
		}
		props, err := activity.AdminUserUpdateProperties{Changed: []string{"sessions"}}.Build()
		if err != nil {
			return err
		}
		if err := a.s.record(ctx, c.tx, c.event(activity.AdminUserUpdate, props, actor.Client)); err != nil {
			return err
		}
		return a.revokeTarget(ctx, c, av)
	})
}

// Delete deletes a user (D8, D26; the account deletion of SPEC-0009 D26
// run by an admin): refused for the last usable root admin (409
// last_root_admin) and for an owner of servers (409 account_owns_servers);
// removes the user's API keys, SSH keys, passkeys, identities, sessions,
// tickets and memberships, records admin:user.delete with the former
// username, deletes the row (the rest cascades) and revokes per membership
// server and the user (auth_version + 1).
func (a Admin) Delete(ctx context.Context, actor AdminActor, targetID string) error {
	if a.s.removal == nil {
		return errors.New("auth: no account removal wired; refusing a deletion without revocation")
	}
	r := adminRule{op: permissions.AdminUsersManage, class: ClassDeletion}
	if err := a.precheck(actor, targetID, r); err != nil {
		return err
	}
	var err error
	for range deletionAttempts {
		err = db.InTx(ctx, a.s.pool, func(tx pgx.Tx) error { return a.deleteUser(ctx, tx, actor, targetID, r) })
		if !errors.Is(err, errMembershipsChanged) {
			break
		}
	}
	if err != nil {
		return adminErr(err)
	}
	a.s.logger.InfoContext(ctx, "user deleted by an admin; every session and credential of the user revoked", "user_id", targetID)
	return nil
}

func (a Admin) deleteUser(ctx context.Context, tx pgx.Tx, actor AdminActor, targetID string, r adminRule) error {
	if err := lockLoginMethods(ctx, tx); err != nil {
		return err
	}
	// The membership servers before the user rows (deletion.go).
	locked, err := a.s.removal.LockMemberships(ctx, tx, targetID)
	if err != nil {
		return err
	}
	c, err := a.begin(ctx, tx, actor, targetID, r)
	if err != nil {
		return err
	}
	members, err := a.s.removal.Memberships(ctx, tx, targetID)
	if err != nil {
		return err
	}
	for _, id := range members {
		if !slices.Contains(locked, id) {
			return errMembershipsChanged
		}
	}
	if c.target.RootAdmin {
		ok, err := a.s.RootGuard().usableRoot(ctx, tx, targetID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLastRootAdmin
		}
	}
	owns, err := a.s.removal.OwnsServers(ctx, tx, targetID)
	if err != nil {
		return err
	}
	if owns {
		return ErrAccountOwnsServers
	}
	q := c.q
	if _, err := q.DeleteUserSessions(ctx, targetID); err != nil {
		return err
	}
	if _, err := q.DeleteAllUserTickets(ctx, &targetID); err != nil {
		return err
	}
	for _, del := range []func(context.Context, string) (int64, error){
		q.DeleteUserIdentities, q.DeleteUserPasskeys, q.DeleteUserApiKeys, q.DeleteUserSshKeys,
	} {
		if _, err := del(ctx, targetID); err != nil {
			return err
		}
	}
	removed, err := a.s.removal.RemoveMemberships(ctx, tx, targetID, members)
	if err != nil {
		return err
	}
	props, err := activity.AdminUserDeleteProperties{Username: c.target.Username}.Build()
	if err != nil {
		return err
	}
	if err := a.s.record(ctx, tx, c.event(activity.AdminUserDelete, props, actor.Client)); err != nil {
		return err
	}
	if n, err := q.DeleteAccount(ctx, targetID); err != nil || n != 1 {
		return errors.Join(err, errors.New("auth: account row not deleted"))
	}
	if err := a.s.removal.RevokeServers(ctx, tx, removed); err != nil {
		return err
	}
	return a.s.revoker.RevokeUser(ctx, tx, targetID, c.target.AuthVersion+1)
}

// ResendSetup is resendAdminAccountSetup (SPEC-0008 D47, SPEC-0010 D40):
// admin.users.setup and the dominance rule (a credential mutation of
// another user), then user_not_setup_pending, mail_not_configured and 5
// per user per hour; a new account_setup mail replaces the older token and
// admin:user.setup-resend is recorded in the same transaction.
func (a Admin) ResendSetup(ctx context.Context, actor AdminActor, targetID string) error {
	r := adminRule{op: permissions.AdminUsersSetup, class: ClassCredentials}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		if !c.target.SetupPending {
			return ErrNotSetupPending
		}
		configured, err := a.s.mailConfigured(ctx)
		if err != nil {
			return err
		}
		if !configured {
			return ErrMailNotConfigured
		}
		if err := limit(ctx, limitKey{a.s.limits.adminResend, c.target.ID}); err != nil {
			return err
		}
		if err := a.s.issueSetup(ctx, c.tx, c.target.ID, nil); err != nil {
			return err
		}
		return a.s.record(ctx, c.tx, c.event(activity.AdminUserSetupResend, nil, actor.Client))
	})
}

// AdminsWithoutFactor returns the admins without a second factor (D50,
// ADR-0029; the health check and the dashboard notice of TASK-0093): root
// admins and role holders that are not suspended and have no factor,
// ordered by ID.
func (a Admin) AdminsWithoutFactor(ctx context.Context) ([]User, error) {
	q := store.New(a.s.pool)
	roots, err := q.ActiveRootAdmins(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: root admins: %w", err)
	}
	cands := make([]User, 0, len(roots))
	for _, r := range roots {
		cands = append(cands, User{ID: r.ID, Username: r.Username, Email: r.Email, RootAdmin: true})
	}
	if src := a.s.admin.roles.Load(); src != nil {
		holders, err := (*src).RoleHolders(ctx, a.s.pool)
		if err != nil {
			return nil, fmt.Errorf("auth: role holders: %w", err)
		}
		rows, err := q.ActiveUsers(ctx, holders)
		if err != nil {
			return nil, fmt.Errorf("auth: role holders: %w", err)
		}
		for _, r := range rows {
			if !r.RootAdmin {
				cands = append(cands, User{ID: r.ID, Username: r.Username, Email: r.Email})
			}
		}
	}
	slices.SortFunc(cands, func(x, y User) int {
		switch {
		case x.ID < y.ID:
			return -1
		case x.ID > y.ID:
			return 1
		}
		return 0
	})
	out := make([]User, 0, len(cands))
	for _, u := range cands {
		has, err := a.s.HasSecondFactor(ctx, nil, u.ID)
		if err != nil {
			return nil, err
		}
		if !has {
			out = append(out, u)
		}
	}
	return out, nil
}
