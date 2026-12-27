package auth

import (
	"context"
	"errors"
	"fmt"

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

// Account creation and renaming through the admin API (SPEC-0010 D8, D25,
// D33, D52; SPEC-0008 D15, AC-09; TASK-0181 for TASK-0092's createAdminUser
// and the username field of updateAdminUser).

// ErrAccountTaken refuses a username or email another account has (409
// conflict). It names neither field: the admin directory already shows
// both, so the generic answer exposes nothing new.
var ErrAccountTaken = problem.New(apierrors.Conflict, "The username or email address is already in use.")

// AdminCreate is a new account of Admin.Create. A nil Password creates a
// setup_pending account and queues its account_setup mail (SPEC-0008
// D15). The new account is never a root admin (D25: the root flag changes
// only through SetRoot); its roles are set by authz.Roles.SetUserRoles in
// the same transaction.
type AdminCreate struct {
	Username string
	Email    string
	Password *secret.Secret
	AdminIdentityUpdate
}

// Create creates an account inside the caller's transaction tx, so the
// role assignment (authz.Roles.SetUserRoles) joins it and the caller
// commits or rolls back both.
//
// Username and email are trimmed and lowercased and checked by the
// SPEC-0001 and SPEC-0009 rules, the password by the password policy (422
// validation_failed at /username, /email, /password). The actor needs
// admin.users.manage on every node and must not be suspended; an
// application key acts with its scopes ∩ its creator's current grants and
// never with the creator's root flag (TASK-0084, TASK-0091, D30). The
// actor's user row is locked FOR UPDATE, not FOR SHARE: SetUserRoles takes
// the actor's and the new user's rows FOR UPDATE in the same transaction,
// and upgrading a share lock would deadlock two concurrent creations by
// one actor. A password is hashed with the configured hasher before any
// row lock. Without a password, mail must be configured (409
// mail_not_configured, checked after the authorization so a refused actor
// learns nothing about the mail setup). A taken username or email is 409
// conflict (ErrAccountTaken); the insert runs in a savepoint, so tx stays
// usable, but the caller rolls back on every error. admin:user.create is
// recorded with source api and the request actor (actor_kind api_key for
// a key); the CLI actor (SystemAdmin, D41) records source cli. A refusal
// inserts no row, queues no mail and records nothing.
func (a Admin) Create(ctx context.Context, tx pgx.Tx, actor AdminActor, in AdminCreate) (User, error) {
	username := NormalizeIdentifier(in.Username)
	email := NormalizeIdentifier(in.Email)
	fields := append(in.Validate(), in.ValidateNames("", "")...)
	if ValidateUsername(username) != nil {
		fields = append(fields, problem.Field("/username", apierrors.ValidationFailed))
	}
	if ValidateEmail(email) != nil || len(email) < 3 {
		fields = append(fields, problem.Field("/email", apierrors.ValidationFailed))
	}
	if in.Password != nil && ValidatePassword(*in.Password) != nil {
		fields = append(fields, problem.Field("/password", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return User{}, problem.Validation(fields...)
	}
	r := adminRule{op: permissions.AdminUsersManage}
	if err := actorForm(actor, r); err != nil {
		return User{}, err
	}
	var hash *string
	if in.Password != nil {
		h, err := a.s.hashPassword(ctx, *in.Password)
		if err != nil {
			return User{}, adminErr(err)
		}
		hash = &h
	}
	u, err := a.create(ctx, tx, actor, r, User{ID: ids.New(ids.User), Username: username, Email: email}, hash, in.AdminIdentityUpdate)
	if err != nil {
		return User{}, adminErr(err)
	}
	return u, nil
}

func (a Admin) create(ctx context.Context, tx pgx.Tx, actor AdminActor, r adminRule, u User, hash *string, identity AdminIdentityUpdate) (User, error) {
	q := store.New(tx)
	source := SourceAPI
	if actor.System {
		source = SourceCLI
	} else {
		t, err := q.LockAdminTarget(ctx, actor.userID())
		if db.IsNoRows(err) {
			return User{}, ErrUnauthorized
		}
		if err != nil {
			return User{}, fmt.Errorf("auth: lock actor: %w", err)
		}
		locked := store.LockUserForShareRow{AuthVersion: t.AuthVersion, RootAdmin: t.RootAdmin, Suspended: t.SuspendedAt != nil}
		if _, err := a.authorize(ctx, tx, actor, locked, r.op); err != nil {
			return User{}, err
		}
	}
	// The clock is read after the row locks (rv0155 F1).
	now := a.s.clock.Now()
	pending := hash == nil
	if pending {
		configured, err := a.s.mailConfigured(ctx)
		if err != nil {
			return User{}, err
		}
		if !configured {
			return User{}, ErrMailNotConfigured
		}
	}
	err := savepoint(ctx, tx, func(sp pgx.Tx) error {
		sq := store.New(sp)
		var err error
		if pending {
			err = sq.InsertPasswordlessAccount(ctx, store.InsertPasswordlessAccountParams{
				ID: u.ID, Username: u.Username, Email: u.Email, CreatedAt: now,
			})
		} else {
			err = sq.CreateUser(ctx, store.CreateUserParams{
				ID: u.ID, Username: u.Username, Email: u.Email, PasswordHash: hash, CreatedAt: now,
			})
		}
		if err != nil || !identity.Present() {
			return err
		}
		return sq.SetUserIdentity(ctx, identity.params(u.ID))
	})
	if userExternalIDTaken(err) {
		return User{}, ErrUserExternalIDTaken
	}
	if db.IsUniqueViolation(err) {
		return User{}, ErrAccountTaken
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: create user: %w", err)
	}
	if pending {
		if err := a.s.issueSetup(ctx, tx, u.ID, nil); err != nil {
			return User{}, err
		}
	}
	props, err := activity.AdminUserCreateProperties{Source: source, SetupPending: pending}.Build()
	if err != nil {
		return User{}, err
	}
	if err := a.s.record(ctx, tx, activity.Event{
		Name: activity.AdminUserCreate, Actor: actor.eventActor(),
		Subjects: []activity.Subject{{Type: "user", ID: u.ID}}, Properties: props,
		IP: actor.Client.IP, UserAgent: eventUserAgent(actor.Client.UserAgent),
	}); err != nil {
		return User{}, err
	}
	return u, nil
}

// SetUsername renames another user (the username of updateAdminUser, D8):
// admin.users.manage unrestricted and the dominance rule of the credential
// class (ClassCredentials, D25, D52), the SPEC-0001 username rules (422 at
// /username; trimmed and lowercased) and 409 conflict for a taken name.
// It takes no root guard lock (a username removes no login method) and the
// lock order of every admin transition (rootguard.go); the clock is read
// after the row locks. A rename does not bump auth_version (sessions and
// keys stay bound to the user ID) and does not spend the target's own
// change limit of SPEC-0009 D25. It records admin:user.update with changed
// [username]; an unchanged name records nothing.
func (a Admin) SetUsername(ctx context.Context, actor AdminActor, targetID, name string) error {
	name = NormalizeIdentifier(name)
	if ValidateUsername(name) != nil {
		return problem.Validation(problem.Field("/username", apierrors.ValidationFailed))
	}
	r := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials}
	return a.run(ctx, actor, targetID, r, false, func(c *adminTx) error {
		if name == c.target.Username {
			return nil
		}
		err := savepoint(ctx, c.tx, func(sp pgx.Tx) error {
			n, err := store.New(sp).SetUsername(ctx, store.SetUsernameParams{Username: name, ID: c.target.ID})
			if err == nil && n != 1 {
				err = errors.New("auth: username not set")
			}
			return err
		})
		if db.IsUniqueViolation(err) {
			return errUsernameTaken
		}
		if err != nil {
			return err
		}
		props, err := activity.AdminUserUpdateProperties{Changed: []string{"username"}}.Build()
		if err != nil {
			return err
		}
		return a.s.record(ctx, c.tx, c.event(activity.AdminUserUpdate, props, actor.Client))
	})
}

// savepoint runs fn in a savepoint of tx: an error (a unique violation)
// rolls back only the savepoint.
func savepoint(ctx context.Context, tx pgx.Tx, fn func(sp pgx.Tx) error) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(sp); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	return sp.Commit(ctx)
}
