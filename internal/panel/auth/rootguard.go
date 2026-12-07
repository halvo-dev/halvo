package auth

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The root guard (SPEC-0009 D65, D70, D82; SPEC-0010 D7, D26, D38).
//
// Every transition that can remove an active root admin — demote, suspend
// and delete through the admin API (TASK-0155), account self-deletion
// (TASK-0085), `halvo user set-root --off` and `halvo user delete`
// (TASK-0092) — calls RootGuard.Remove first in its transaction. It takes
// one instance-wide transaction-level advisory lock, before any auth.users
// row (D70), and then counts the usable root admins other than the target
// (those who can log in with the methods enabled now, Remove): zero
// is 409 last_root_admin. The lock serializes every such transition until
// commit, so two concurrent ones see each other's result and at most one of
// the last two roots can go. A suspended root is never usable
// (OtherRootLogins filters suspended_at, TASK-0155, SPEC-0010 D26, D50).
// `halvo auth recover` removes factors, not the root flag, and does not
// take the guard (D65).

// ErrLastRootAdmin refuses removing the last root admin.
var ErrLastRootAdmin = problem.New(apierrors.LastRootAdmin, "The last root administrator cannot be removed.")

// RootGuard is the one root guard of the instance.
type RootGuard struct{ s *Service }

// RootGuard returns the root guard.
func (s *Service) RootGuard() RootGuard { return RootGuard{s: s} }

// Remove locks the guard in tx and refuses with ErrLastRootAdmin unless
// another root admin remains who can complete a login with the methods
// enabled now (canLogIn), a linked identity of an enabled provider
// included (TASK-0083). It must be the first lock of tx (D70).
func (g RootGuard) Remove(ctx context.Context, tx pgx.Tx, userID string) error {
	if err := lockLoginMethods(ctx, tx); err != nil {
		return err
	}
	ok, err := g.usableRoot(ctx, tx, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLastRootAdmin
	}
	return nil
}

// lockLoginMethods takes the root guard's advisory lock in tx. It is the
// one invariant lock of every transition that can remove a login path
// (TASK-0083 review R1, R2): root removal (Remove), provider disable and
// deletion, identity unlink and passkey deletion. Each of them reads the
// remaining login methods (and, where a root can be affected, the usable
// roots) only after taking it, so two such transitions never decide on
// each other's stale state. It must be the first lock of tx (D70).
func lockLoginMethods(ctx context.Context, tx pgx.Tx) error { return db.LockLoginMethods(ctx, tx) }

// usableRoot reports whether a root admin other than exclude ("" for
// none) can complete a login with the methods enabled now (canLogIn); the
// caller holds lockLoginMethods.
func (g RootGuard) usableRoot(ctx context.Context, tx pgx.Tx, exclude string) (bool, error) {
	others, err := store.New(tx).OtherRootLogins(ctx, exclude)
	if err != nil {
		return false, fmt.Errorf("auth: root guard: %w", err)
	}
	pol, err := g.s.Policy(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("auth: root guard: %w", err)
	}
	rpID, passkeys, err := g.s.loginRP(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, o := range others {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM auth.passkeys WHERE user_id=$1 AND rp_id=$2 AND NOT suspect)`, o.ID, rpID).Scan(&o.HasPasskey); err != nil {
			return false, err
		}
		ok, err := g.canLogIn(ctx, tx, o, pol, passkeys)
		if err != nil {
			return false, fmt.Errorf("auth: root guard: %w", err)
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// The single lock order of the identity and login-method transitions
// (D31, D58, D70; TASK-0083 review R1–R5):
//
//	root guard advisory lock (lockLoginMethods)
//	→ servers.servers rows (FOR UPDATE, ascending, by the account
//	  deletion's memberships and the subuser transactions; FOR SHARE by an
//	  SFTP grant's pre-user phase, LockTarget, after the node fence;
//	  TASK-0151, rv0151 F1)
//	→ auth.users rows, as one set in ascending ID (the actor and the
//	  affected users; FOR UPDATE, or FOR SHARE for a lone actor)
//	→ the role-creation advisory lock → authz.roles → authz.user_roles
//	  (the role writer authz.Roles, SPEC-0010 D1–D6, SPEC-0009 D58,
//	  TASK-0091: its users through LockUsersForRoles first, then the
//	  roles, FOR UPDATE for an update or deletion and FOR SHARE for an
//	  assignment; no login-method lock)
//	→ auth.sessions → auth.tickets
//	→ auth.identity_providers (FOR UPDATE by updates and deletions, FOR
//	  SHARE or the foreign key's KEY SHARE by login, link and IdP sudo)
//	→ auth.identities
//	→ the application-key instance lock (applicationKeyLock, TASK-0084)
//	→ auth.api_keys
//	→ auth.ssh_keys (TASK-0151)
//	→ the revocation log head last
//
// A transaction takes only a prefix it needs but never a lock to the left
// of one it already holds: provider updates lock their users before the
// provider row and decide on the row read under that lock; callbacks lock
// the user before the identity insert and the commit-time FOR SHARE. The
// API-key paths (apikeys.go) take no login-method lock: a creation locks
// its user FOR UPDATE, then (application keys) the instance lock, then
// inserts the key; LockForIssueKey takes the user FOR SHARE, then the key
// FOR SHARE; a deletion locks the actor and the key user FOR UPDATE in
// ascending ID order, then the sessions (rotation), the key and the
// revocation log head; an authentication reads without locks and its
// last-use write locks only the key row, alone. The SSH-key paths
// (sshkeys.go, TASK-0151) take no login-method lock either (an SSH key is
// no panel login method): a creation locks its user FOR UPDATE and inserts
// the key; a removal locks the user FOR UPDATE, then the sessions
// (rotation), the key and the revocation log head. An SFTP grant
// (password or key, credentials.go and sshkeys.go) takes no login-method
// lock: after the node fence its pre-user phase (SftpInput.LockTarget,
// SftpKeyInput.LockTarget) takes the target server FOR SHARE, then the
// user FOR SHARE and (key grants) the key FOR SHARE, and its authorize
// callback revalidates under those locks; so a grant and an account
// deletion of the same member (servers, then the user) wait for each
// other instead of deadlocking.
//
// The account deletion (deletion.go, TASK-0085) is a login-method removal
// and takes this order with one insertion: the advisory lock, then the
// servers.servers rows of the user's memberships (FOR UPDATE, ascending;
// every subuser transaction locks its server before the user row, so this
// keeps that order), then the user row FOR UPDATE, then sessions,
// tickets, identities, passkeys, API keys and SSH keys of the user, the
// user row's delete, and the revocation log head last (per membership
// server, then the user). The email-change confirmation takes the user
// row FOR UPDATE, then its ticket, then the user's sessions, tickets,
// one-time tokens and email codes, then the head. The captcha (captcha.go,
// TASK-0152) takes no lock of this order: a proof-of-work redemption is a
// lone autocommit INSERT into auth.pow_redeemed that runs before the
// request's first transaction, so it never holds a lock while another is
// taken.
//
// The admin transitions (admin.go, TASK-0155; SPEC-0010 D33) take this
// order too: the advisory lock first for every transition that can remove
// a root or a root's login method (suspend, MFA reset, email change, root
// flag, delete; not unsuspend, password, session revocation or the setup
// resend); for a deletion then the servers.servers rows of the target's
// memberships (FOR UPDATE, ascending, as the account deletion); then the
// actor's and the target's auth.users rows as one set in ascending ID (the
// actor FOR SHARE, the target FOR UPDATE; the CLI has no actor row); then
// an application key actor's key row FOR SHARE (every writer of a key row
// holds its user's row FOR UPDATE first, so this read cannot wait on a
// later lock of the order), the actor's session and sudo ticket (read),
// the role rows (authz.roles → authz.user_roles, read through AdminRoles,
// SPEC-0009 D58) and the target's servers (read without locks: an
// ownership or membership insert needs the locked target row FOR KEY
// SHARE); then the mutation's rows (factors, identities, passkeys, API
// keys, SSH keys, one-time tokens, email codes, sessions, tickets,
// memberships) and the revocation log head last.
//
// The rename (Admin.SetUsername, TASK-0181) takes the same order without
// the advisory lock (a username removes no login method) and without the
// revocation log head (no auth_version bump). The creation (Admin.Create,
// TASK-0181) runs in the caller's transaction, which holds no lock of
// this order yet: the actor's auth.users row FOR UPDATE (not FOR SHARE:
// the role assignment authz.Roles.SetUserRoles joins the transaction and
// takes the actor's and the new user's rows FOR UPDATE, and a share lock
// upgraded there would deadlock two creations by one actor), then an
// application key actor's key row FOR SHARE and the role rows (read),
// then the new auth.users row (insert; invisible to every other
// transaction until commit, so its ID needs no place in the ascending
// set), its one-time token for the setup mail and the activity row. The
// CLI actor locks no actor row.

// keepUsableRoot runs change inside tx, which holds lockLoginMethods, and
// refuses with refusal when a usable root admin existed before change and
// none is left after it (TASK-0083 review R1: disabling or deleting a
// provider, unlinking a root's identity or deleting a root's passkey must
// not leave the instance without a root who can log in).
func (g RootGuard) keepUsableRoot(ctx context.Context, tx pgx.Tx, refusal error, change func() error) error {
	before, err := g.usableRoot(ctx, tx, "")
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	if !before {
		return nil
	}
	after, err := g.usableRoot(ctx, tx, "")
	if err != nil {
		return err
	}
	if !after {
		return refusal
	}
	return nil
}

// canLogIn reports whether the root o can complete a login now. Enrolment
// alone is not enough (an enrolled factor may be unusable, e.g. a suspect
// passkey, which still counts as enrolled so the account is never
// downgraded to password-only, D47):
//
//   - a passkey that is not suspect while passkeys are available: the
//     usernameless login is both factors and works with password login
//     switched off (D1, D6, D12);
//   - a password without any enrolled factor: only while
//     auth.password_login is enabled (the login is then authenticated or
//     mfa_setup_required, where a factor can be enrolled);
//   - a password with an enrolled factor (also the break-glass login of
//     D12 with password login off): the login is mfa_pending, so the root
//     needs a factor that completes the MFA step — usableSecondFactor;
//   - a linked identity of an enabled provider (TASK-0083, D14, D39): the
//     IdP login is the first factor whatever auth.password_login says, so
//     without an enrolled factor it logs in (authenticated or
//     mfa_setup_required) and with one it needs usableSecondFactor. A
//     disabled or deleted provider's identity is no login (the query
//     counts enabled providers only).
func (g RootGuard) canLogIn(ctx context.Context, tx pgx.Tx, o store.OtherRootLoginsRow, pol Policy, passkeys bool) (bool, error) {
	if passkeys && o.HasPasskey {
		return true, nil
	}
	if !o.HasPassword && !o.HasIdentity {
		return false, nil
	}
	kinds, err := g.s.UserFactors(ctx, tx, o.ID)
	if err != nil {
		return false, err
	}
	if len(kinds) == 0 {
		return o.HasIdentity || pol.PasswordLogin, nil
	}
	return g.s.usableSecondFactor(ctx, tx, o.ID, o.HasPasskey, kinds, passkeys)
}

// usableSecondFactor reports whether a user with the enrolled factor kinds
// can complete the MFA step: a remaining recovery code, TOTP, email MFA
// with a verified address while mail is configured (D5, D93), or a passkey
// that is not suspect (hasPasskey) while passkeys are available. A suspect
// passkey, email MFA without mail and a passkey without a relying party
// complete nothing.
func (s *Service) usableSecondFactor(ctx context.Context, tx pgx.Tx, userID string, hasPasskey bool, kinds []FactorKind, passkeys bool) (bool, error) {
	q := store.New(tx)
	f, err := q.StoredFactors(ctx, userID)
	if err != nil {
		return false, err
	}
	if f.RecoveryCodes > 0 {
		return true, nil
	}
	return s.usableEnrolledSecondFactor(ctx, tx, userID, hasPasskey, kinds, passkeys)
}

// usableEnrolledSecondFactor excludes recovery codes: they do not permit
// removing the last required enrolled factor (D7, R7).
func (s *Service) usableEnrolledSecondFactor(ctx context.Context, tx pgx.Tx, userID string, hasPasskey bool, kinds []FactorKind, passkeys bool) (bool, error) {
	q := store.New(tx)
	for _, k := range kinds {
		switch k {
		case FactorTOTP:
			return true, nil
		case FactorPasskey:
			if passkeys && hasPasskey {
				return true, nil
			}
		case FactorEmail:
			u, err := q.GetMfaUser(ctx, userID)
			if err != nil {
				return false, err
			}
			if !u.EmailVerified {
				continue
			}
			mail, err := s.mailConfigured(ctx)
			if err != nil {
				return false, err
			}
			if mail {
				return true, nil
			}
		}
	}
	return false, nil
}
