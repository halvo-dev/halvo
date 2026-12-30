package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/store"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Admin user management (SPEC-0010 D8, D9, D25, D33, D40, D50, D52;
// P-API-02, P-PERM-01; T-A04; S-01, S-03).
//
// Every mutation of an account is a service of the auth owner (auth.Admin:
// suspension, MFA reset, email, password, root flag, deletion; TASK-0181:
// creation and username), and every role assignment is authz.Roles'
// (SetUserRoles); this module decides nothing about credentials and writes
// no auth.* or authz.* row itself (D33, seam_test.go). It reads the admin
// view of users (store queries over auth.users and authz.user_roles) and
// checks the node-independent read permission for the reads; the auth
// owner checks permission, sudo, root session and dominance for every
// mutation.
//
// The target dominance of a role assignment (D25, D52) has no auth.Admin
// service: SetRoles locks both accounts through the auth owner
// (LockUsersForRoles, the first auth.users lock of the transaction),
// computes the actor's grants under those locks and requires
// authz.DominatesUser over the target (the account-details class of
// auth.ClassCredentials) before authz.Roles.SetUserRoles applies the grant
// rule, the bounds and the revocation in the same transaction.

// Accounts is the account creation and username change of the auth owner
// (auth.Admin.Create and auth.Admin.SetUsername, TASK-0181). Create runs
// inside tx so the role assignment of createAdminUser joins it.
type Accounts interface {
	Create(ctx context.Context, tx pgx.Tx, actor auth.AdminActor, in NewAccount) (auth.User, error)
	SetUsername(ctx context.Context, actor auth.AdminActor, targetID, username string) error
}

// NewAccount is one createAdminUser body: without Password the account is
// setup_pending and gets the account-setup mail (SPEC-0008).
type NewAccount struct {
	Username string
	Email    string
	Password *secret.Secret
	auth.AdminIdentityUpdate
}

// ErrNotImplemented answers the operations whose auth service has not
// landed (TASK-0181) yet.
var ErrNotImplemented = problem.New(apierrors.NotImplemented, "This feature is not implemented yet.")

// errForbidden is the 403 of a missing read permission.
var errForbidden = problem.New(apierrors.Forbidden, "You lack the permission for this action.")

// Users is the admin user management.
type Users struct {
	Pool     *pgxpool.Pool
	Auth     *auth.Service
	Roles    *authz.Roles
	Authz    *authz.Authorizer
	Accounts Accounts
	Servers  OwnedServers
	// Avatars are the pictures of the users (SPEC-0009 D102); nil shows none.
	Avatars Avatars
	Logger  *slog.Logger
}

// Avatars are the pictures of the users (avatars.Service): the addresses subj
// may see, who has an uploaded picture, and its removal inside a transaction
// that already decided.
type Avatars interface {
	Addresses(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error)
	Uploaded(ctx context.Context, userIDs ...string) (map[string]bool, error)
	Remove(ctx context.Context, tx pgx.Tx, userID string) (bool, error)
}

// User is the AdminUser view (never a credential, factor secret or token).
type User struct {
	ID                  string
	Username            string
	Email               string
	EmailVerified       bool
	ExternalID          *string
	IsManagedExternally bool
	FirstName           string
	LastName            string
	RootAdmin           bool
	SuspendedAt         *time.Time
	SetupPending        bool
	HasPassword         bool
	MFAEnabled          bool
	Roles               []authz.RoleRef
	CreatedAt           time.Time
	// AvatarURL is the address of the picture; empty without one and for an
	// admin who may not see it. HasUploadedAvatar is nil without Avatars.
	AvatarURL         string
	HasUploadedAvatar *bool
	// Language and Timezone are nil until one was chosen; the account then
	// shows its defaults, which are no choice of the user.
	Language *string
	Timezone *string
}

// ListEntry is one user directory entry (UserDirectoryEntry).
type ListEntry struct {
	ID           string
	Username     string
	Email        string
	RootAdmin    bool
	SetupPending bool
	Suspended    bool
	Roles        []authz.RoleRef
	CreatedAt    time.Time
	AvatarURL    string // List only
}

// ListFilter is the listUsers query (D8, SPEC-0005 D23).
type ListFilter struct {
	Query     string
	Cursor    *string
	Limit     *int
	Suspended *bool
	RootAdmin *bool
	RoleID    *string
}

// Directory bounds (SPEC-0005 D23, D75).
const (
	directoryMinQuery = 2
	directoryMaxQuery = 254
)

func (u *Users) logger() *slog.Logger {
	if u.Logger == nil {
		return slog.Default()
	}
	return u.Logger
}

// requireRead checks admin.users.read, node-independent (D4).
func (u *Users) requireRead(ctx context.Context, subj authz.Subject) error {
	return adminCheck(u.Authz.CheckAdminNode(ctx, subj, permissions.AdminUsersRead, ""))
}

// adminCheck maps an authz decision to the API's codes.
func adminCheck(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, authz.ErrOtherNode):
		return problem.New(apierrors.NotFound, "")
	case errors.Is(err, authz.ErrDenied):
		return errForbidden
	}
	return err
}

// List serves listUsers.
func (u *Users) List(ctx context.Context, subj authz.Subject, f ListFilter) ([]ListEntry, *string, error) {
	if err := u.requireRead(ctx, subj); err != nil {
		return nil, nil, err
	}
	out, next, err := u.list(ctx, f)
	if err != nil || u.Avatars == nil {
		return out, next, err
	}
	userIDs := make([]string, 0, len(out))
	for _, e := range out {
		userIDs = append(userIDs, e.ID)
	}
	addresses, err := u.Avatars.Addresses(ctx, subj, "", userIDs)
	if err != nil {
		return nil, nil, err
	}
	for i := range out {
		out[i].AvatarURL = addresses[out[i].ID]
	}
	return out, next, nil
}

// SystemList is List for the local CLI (`halvo user list`, D15, D41):
// local database access is full trust, no grant is checked.
func (u *Users) SystemList(ctx context.Context, f ListFilter) ([]ListEntry, *string, error) {
	return u.list(ctx, f)
}

// SystemFind returns the ID of the user whose email or username is
// identifier (the CLI's account argument); auth.ErrNoSuchUser if none.
func (u *Users) SystemFind(ctx context.Context, identifier string) (string, error) {
	id, err := store.New(u.Pool).FindUserID(ctx, auth.NormalizeIdentifier(identifier))
	if db.IsNoRows(err) {
		return "", auth.ErrNoSuchUser
	}
	if err != nil {
		return "", fmt.Errorf("admin: find user: %w", err)
	}
	return id, nil
}

func (u *Users) list(ctx context.Context, f ListFilter) ([]ListEntry, *string, error) {
	q := auth.NormalizeIdentifier(f.Query)
	var fields []problem.FieldError
	if n := utf8.RuneCountInString(q); (n > 0 && n < directoryMinQuery) || len(q) > directoryMaxQuery || !utf8.ValidString(q) {
		fields = append(fields, problem.Field("/query", apierrors.ValidationFailed))
	}
	if f.RoleID != nil && !ids.Valid(ids.Role, *f.RoleID) {
		fields = append(fields, problem.Field("/role_id", apierrors.ValidationFailed))
	}
	after, n, err := page.Params(f.Limit, f.Cursor, ids.User)
	var pe *problem.Error
	if errors.As(err, &pe) {
		fields = append(fields, pe.Fields...)
	} else if err != nil {
		return nil, nil, err
	}
	if len(fields) > 0 {
		return nil, nil, problem.Validation(fields...)
	}
	qs := store.New(u.Pool)
	rows, err := qs.ListAdminUsers(ctx, store.ListAdminUsersParams{
		Prefix: escapeLike(q), Suspended: f.Suspended, RootAdmin: f.RootAdmin, RoleID: f.RoleID,
		After: after, Max: int32(n + 1), //nolint:gosec // n ≤ page.MaxLimit
	})
	if err != nil {
		return nil, nil, fmt.Errorf("admin: list users: %w", err)
	}
	var next *string
	if len(rows) > n {
		rows = rows[:n]
		next = page.Cursor(rows[n-1].ID)
	}
	userIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		userIDs = append(userIDs, r.ID)
	}
	roles, err := u.rolesOf(ctx, qs, userIDs)
	if err != nil {
		return nil, nil, err
	}
	out := make([]ListEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, ListEntry{
			ID: r.ID, Username: r.Username, Email: r.Email, RootAdmin: r.RootAdmin, SetupPending: r.SetupPending,
			Suspended: r.Suspended, Roles: roles[r.ID], CreatedAt: r.CreatedAt,
		})
	}
	return out, next, nil
}

func (u *Users) rolesOf(ctx context.Context, qs *store.Queries, userIDs []string) (map[string][]authz.RoleRef, error) {
	out := map[string][]authz.RoleRef{}
	if len(userIDs) == 0 {
		return out, nil
	}
	rows, err := qs.RolesOfUsers(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("admin: roles of users: %w", err)
	}
	for _, r := range rows {
		out[r.UserID] = append(out[r.UserID], authz.RoleRef{ID: r.ID, Name: r.Name})
	}
	return out, nil
}

// escapeLike escapes the LIKE wildcards of a prefix (ESCAPE '\').
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Get serves getAdminUser.
func (u *Users) Get(ctx context.Context, subj authz.Subject, userID string) (User, error) {
	if err := u.requireRead(ctx, subj); err != nil {
		return User{}, err
	}
	return u.show(ctx, subj, userID)
}

// show is view with the picture as subj sees it, the answer of every
// operation.
func (u *Users) show(ctx context.Context, subj authz.Subject, userID string) (User, error) {
	user, err := u.view(ctx, userID)
	if err != nil {
		return User{}, err
	}
	return u.withAvatar(ctx, subj, user)
}

func (u *Users) withAvatar(ctx context.Context, subj authz.Subject, user User) (User, error) {
	if u.Avatars == nil {
		return user, nil
	}
	addresses, err := u.Avatars.Addresses(ctx, subj, "", []string{user.ID})
	if err != nil {
		return User{}, err
	}
	uploaded, err := u.Avatars.Uploaded(ctx, user.ID)
	if err != nil {
		return User{}, err
	}
	has := uploaded[user.ID]
	user.AvatarURL, user.HasUploadedAvatar = addresses[user.ID], &has
	return user, nil
}

// view reads the AdminUser view of userID (404 if absent), without the
// picture.
func (u *Users) view(ctx context.Context, userID string) (User, error) {
	if !ids.Valid(ids.User, userID) {
		return User{}, auth.ErrNoSuchUser
	}
	return u.findUser(ctx, store.GetAdminUserParams{ID: &userID})
}

// GetByExternalID applies the same read permission and projection as Get.
func (u *Users) GetByExternalID(ctx context.Context, subj authz.Subject, externalID string) (User, error) {
	if err := u.requireRead(ctx, subj); err != nil {
		return User{}, err
	}
	if !auth.ValidUserExternalID(externalID) {
		return User{}, problem.Validation(problem.Field("/external_id", apierrors.ValidationFailed))
	}
	user, err := u.findUser(ctx, store.GetAdminUserParams{ExternalID: &externalID})
	if err != nil {
		return User{}, err
	}
	return u.withAvatar(ctx, subj, user)
}

func (u *Users) findUser(ctx context.Context, params store.GetAdminUserParams) (User, error) {
	qs := store.New(u.Pool)
	row, err := qs.GetAdminUser(ctx, params)
	if db.IsNoRows(err) {
		return User{}, auth.ErrNoSuchUser
	}
	if err != nil {
		return User{}, fmt.Errorf("admin: user: %w", err)
	}
	mfa, err := u.Auth.HasSecondFactor(ctx, u.Pool, row.ID)
	if err != nil {
		return User{}, err
	}
	roles, err := u.rolesOf(ctx, qs, []string{row.ID})
	if err != nil {
		return User{}, err
	}
	return User{
		ID: row.ID, Username: row.Username, Email: row.Email, EmailVerified: row.EmailVerified, RootAdmin: row.RootAdmin,
		ExternalID: row.ExternalID, IsManagedExternally: row.IsManagedExternally, FirstName: row.FirstName, LastName: row.LastName,
		SuspendedAt: row.SuspendedAt, SetupPending: row.SetupPending, HasPassword: row.HasPassword, MFAEnabled: mfa,
		Roles: roles[row.ID], CreatedAt: row.CreatedAt, Language: row.Language, Timezone: row.Timezone,
	}, nil
}

// requireManage is the operation permission of the mutations, checked
// before any body is applied (the auth owner checks it again under its
// locks).
func (u *Users) requireManage(ctx context.Context, subj authz.Subject) error {
	return adminCheck(u.Authz.CheckAdminNode(ctx, subj, permissions.AdminUsersManage, ""))
}

// Create serves createAdminUser: the account through the auth owner and
// its roles through authz.Roles in one transaction (D5, D8, D33).
func (u *Users) Create(ctx context.Context, actor auth.AdminActor, subj authz.Subject, in NewAccount, roleIDs []string) (User, error) {
	// Until auth.Admin.Create (TASK-0181) is wired the operation is the
	// contract stub for every caller (501 before any decision).
	if u.Accounts == nil {
		return User{}, ErrNotImplemented
	}
	if err := u.requireManage(ctx, subj); err != nil {
		return User{}, err
	}
	var created auth.User
	err := db.InTx(ctx, u.Pool, func(tx pgx.Tx) error {
		var err error
		if created, err = u.Accounts.Create(ctx, tx, actor, in); err != nil {
			return err
		}
		if len(roleIDs) == 0 {
			return nil
		}
		_, err = u.Roles.SetUserRoles(ctx, tx, subj, created.ID, roleIDs)
		return err
	})
	if err != nil {
		return User{}, err
	}
	return u.show(ctx, subj, created.ID)
}

// Update is one updateAdminUser body; nil fields are absent.
type Update struct {
	Username      *string
	Email         *string
	EmailVerified *bool
	Password      *secret.Secret
	RoleIDs       *[]string
	Suspended     *bool
	auth.AdminIdentityUpdate
}

// Update serves updateAdminUser. Each field is one service of its owner
// with its own transaction, applied in this order: password, email (with
// email_verified), roles, username, identity, suspension. The two that can
// need sudo mode come first, so a ticket that ends during the request leaves
// the other fields unchanged, and the notice of a new password goes to the
// address the user had before. Every refusal that the state at the start of
// the request decides is checked first (precheck: formats, self-edit, the
// target, the root session and sudo of email_verified, the sudo of a
// password, dominance per mutated class, the role grant rule and bounds,
// taken identifiers, the last active root), so a request the services would
// refuse changes nothing; the services decide again under their locks. Only
// a concurrent change between the precheck and a later service (or a root
// that is active but has no usable login method) can still leave earlier
// fields committed (each one complete and recorded on its own; TASK-0092
// review L1).
func (u *Users) Update(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string, in Update) (User, error) {
	if err := u.requireManage(ctx, subj); err != nil {
		return User{}, err
	}
	if !ids.Valid(ids.User, userID) {
		return User{}, auth.ErrNoSuchUser
	}
	if in.EmailVerified != nil && !*in.EmailVerified {
		return User{}, problem.Validation(problem.Field("/email_verified", apierrors.ValidationFailed))
	}
	if in.Username != nil && u.Accounts == nil {
		return User{}, ErrNotImplemented
	}
	if err := u.precheckUpdate(ctx, actor, subj, userID, in); err != nil {
		return User{}, err
	}
	admin := u.Auth.Admin()
	if in.Password != nil {
		if err := admin.SetPassword(ctx, actor, userID, *in.Password); err != nil {
			return User{}, err
		}
	}
	if in.Email != nil || in.EmailVerified != nil {
		email := ""
		if in.Email != nil {
			email = *in.Email
		} else {
			cur, err := u.view(ctx, userID)
			if err != nil {
				return User{}, err
			}
			email = cur.Email
		}
		if err := admin.SetEmail(ctx, actor, userID, email, in.EmailVerified != nil); err != nil {
			return User{}, err
		}
	}
	if in.RoleIDs != nil {
		if err := u.SetRoles(ctx, subj, userID, *in.RoleIDs); err != nil {
			return User{}, err
		}
	}
	if in.Username != nil {
		if err := u.Accounts.SetUsername(ctx, actor, userID, *in.Username); err != nil {
			return User{}, err
		}
	}
	if in.Present() {
		if err := admin.SetIdentity(ctx, actor, userID, in.AdminIdentityUpdate); err != nil {
			return User{}, err
		}
	}
	if in.Suspended != nil {
		var err error
		if *in.Suspended {
			err = admin.Suspend(ctx, actor, userID)
		} else {
			err = admin.Unsuspend(ctx, actor, userID)
		}
		if err != nil {
			return User{}, err
		}
	}
	return u.show(ctx, subj, userID)
}

// precheckUpdate applies, before the first service, every refusal of
// Update that the current state decides (see Update).
func (u *Users) precheckUpdate(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string, in Update) error {
	fields := in.Validate()
	if in.Username != nil && auth.ValidateUsername(auth.NormalizeIdentifier(*in.Username)) != nil {
		fields = append(fields, problem.Field("/username", apierrors.ValidationFailed))
	}
	if in.Email != nil {
		if e := auth.NormalizeIdentifier(*in.Email); auth.ValidateEmail(e) != nil || len(e) < 3 {
			fields = append(fields, problem.Field("/email", apierrors.ValidationFailed))
		}
	}
	if in.Password != nil && auth.ValidatePassword(*in.Password) != nil {
		fields = append(fields, problem.Field("/password", apierrors.ValidationFailed))
	}
	if in.RoleIDs != nil {
		seen := map[string]bool{}
		for i, id := range *in.RoleIDs {
			if !ids.Valid(ids.Role, id) || seen[id] {
				fields = append(fields, problem.Field("/role_ids/"+strconv.Itoa(i), apierrors.ValidationFailed))
			}
			seen[id] = true
		}
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	// The own account (for an application key: its creator's) changes
	// only through the account routes (D25).
	if userID == subj.UserID {
		if in.RoleIDs != nil {
			return authz.ErrRoleSelf
		}
		return auth.ErrAdminSelf
	}
	target, err := u.view(ctx, userID)
	if err != nil {
		return err
	}
	// Before the dominance check, so the answer tells whether the sent name is
	// the stored one. That is harmless: admin.users.manage implies
	// admin.users.read, so the caller may read the name anyway.
	if fields := in.ValidateNames(target.FirstName, target.LastName); len(fields) > 0 {
		return problem.Validation(fields...)
	}
	if in.EmailVerified != nil {
		switch {
		case actor.Session == nil || !actor.Session.User.RootAdmin:
			return auth.ErrRootSessionRequired
		case !actor.Session.SudoUntil.After(u.Auth.Now()):
			return auth.ErrSudoRequired
		}
	}
	// An application key has no session and no sudo ticket (SPEC-0016 D34).
	if in.Password != nil && actor.Session != nil && !actor.Session.SudoUntil.After(u.Auth.Now()) {
		return auth.ErrSudoRequired
	}
	g, err := u.Authz.AdminGrants(ctx, subj)
	if err != nil {
		return err
	}
	credentials := in.RoleIDs != nil || in.Username != nil || in.Email != nil || in.EmailVerified != nil ||
		in.Password != nil || in.Present()
	for class, needed := range map[permissions.Permission]bool{auth.ClassCredentials: credentials, auth.ClassSuspension: in.Suspended != nil} {
		if !needed {
			continue
		}
		ok, err := authz.DominatesUser(ctx, u.Pool, u.logger(), g, userID, target.RootAdmin, class)
		if err != nil {
			return err
		}
		if !ok {
			return auth.ErrTargetNotDominated
		}
	}
	qs := store.New(u.Pool)
	if in.ExternalIDSet && in.ExternalID != nil {
		taken, err := qs.UserExternalIDTaken(ctx, store.UserExternalIDTakenParams{ID: userID, ExternalID: in.ExternalID})
		if err != nil {
			return fmt.Errorf("admin: external ID: %w", err)
		}
		if taken {
			return auth.ErrUserExternalIDTaken
		}
	}
	if in.RoleIDs != nil {
		if err := u.precheckRoles(ctx, qs, g, target, *in.RoleIDs); err != nil {
			return err
		}
	}
	for _, c := range []struct {
		v       *string
		current string
	}{{in.Username, target.Username}, {in.Email, target.Email}} {
		if c.v == nil || auth.NormalizeIdentifier(*c.v) == c.current {
			continue
		}
		taken, err := qs.IdentifierTaken(ctx, store.IdentifierTakenParams{ID: userID, Identifier: auth.NormalizeIdentifier(*c.v)})
		if err != nil {
			return fmt.Errorf("admin: identifier: %w", err)
		}
		if taken {
			return problem.New(apierrors.Conflict, "The username or email address is already in use.")
		}
	}
	if in.Suspended != nil && *in.Suspended && target.RootAdmin && target.SuspendedAt == nil {
		n, err := qs.OtherActiveRoots(ctx, userID)
		if err != nil {
			return fmt.Errorf("admin: roots: %w", err)
		}
		if n == 0 {
			return auth.ErrLastRootAdmin
		}
	}
	return nil
}

// precheckRoles applies the bounds and the D5 grant rule of a role change
// (authz.Roles.SetUserRoles decides again under its locks): at most
// MaxRolesPerUser, every added role exists, and the actor holds every
// added and removed role on every node it covers.
func (u *Users) precheckRoles(ctx context.Context, qs *store.Queries, g authz.AdminGrants, target User, roleIDs []string) error {
	if len(roleIDs) > authz.MaxRolesPerUser {
		return authz.ErrRoleLimit
	}
	changed := map[string]bool{}
	for _, id := range roleIDs {
		changed[id] = true
	}
	for _, r := range target.Roles {
		if changed[r.ID] {
			delete(changed, r.ID) // kept
		} else {
			changed[r.ID] = true // removed
		}
	}
	if len(changed) == 0 {
		return nil
	}
	list := make([]string, 0, len(changed))
	for id := range changed {
		list = append(list, id)
	}
	rows, err := qs.RolesByID(ctx, list)
	if err != nil {
		return fmt.Errorf("admin: roles: %w", err)
	}
	found := map[string]bool{}
	for _, r := range rows {
		found[r.ID] = true
		scope := authz.NodeScope{All: r.NodeIds == nil, NodeIDs: r.NodeIds}
		if !authz.HoldsRoleGrant(g, r.Permissions, scope) {
			return authz.ErrRolePermissionNotHeld
		}
	}
	for i, id := range roleIDs {
		if changed[id] && !found[id] {
			return problem.Validation(problem.Field("/role_ids/"+strconv.Itoa(i), apierrors.ValidationFailed))
		}
	}
	return nil
}

// SetRoles replaces the roles of userID (D5, D25, D52): no self-assignment,
// the target dominated by the actor under the account locks, then
// authz.Roles.SetUserRoles (grant rule, bounds, revocation) in the same
// transaction.
func (u *Users) SetRoles(ctx context.Context, subj authz.Subject, userID string, roleIDs []string) error {
	return u.changeRoles(ctx, subj, userID, func(pgx.Tx) ([]string, error) { return roleIDs, nil })
}

// ChangeRoles gives userID the roles add and takes the roles remove, under the
// rules of SetRoles (SPEC-0016, TASK-0528). The other roles stay as they are at
// that moment, so two requests at the same time both count.
func (u *Users) ChangeRoles(ctx context.Context, subj authz.Subject, userID string, add, remove []string) error {
	return u.changeRoles(ctx, subj, userID, func(tx pgx.Tx) ([]string, error) {
		held, err := u.Roles.UserRoles(ctx, tx, userID)
		if err != nil {
			return nil, err
		}
		var roleIDs []string
		for _, r := range held {
			if !slices.Contains(remove, r.ID) {
				roleIDs = append(roleIDs, r.ID)
			}
		}
		for _, id := range add {
			if !slices.Contains(roleIDs, id) {
				roleIDs = append(roleIDs, id)
			}
		}
		return roleIDs, nil
	})
}

// changeRoles sets the roles that wanted returns under the account locks.
func (u *Users) changeRoles(ctx context.Context, subj authz.Subject, userID string, wanted func(pgx.Tx) ([]string, error)) error {
	if userID == subj.UserID {
		return authz.ErrRoleSelf
	}
	return db.InTx(ctx, u.Pool, func(tx pgx.Tx) error {
		locked, err := u.Auth.LockUsersForRoles(ctx, tx, []string{subj.UserID, userID})
		if err != nil {
			return err
		}
		targetRoot, ok := locked[userID]
		if !ok {
			return auth.ErrNoSuchUser
		}
		actorRoot, ok := locked[subj.UserID]
		if !ok {
			return auth.ErrUnauthorized
		}
		fresh := subj
		if fresh.Key == nil {
			fresh.RootAdmin = actorRoot
		}
		// No grant cache: the request's cache may hold grants read before
		// these locks (PANEL-03); the transaction reads the committed ones.
		g, err := authz.NewGrants(tx).WithLogger(u.logger()).AdminGrants(authz.WithoutGrantCache(ctx), fresh)
		if err != nil {
			return err
		}
		dominated, err := authz.DominatesUser(ctx, tx, u.logger(), g, userID, targetRoot, auth.ClassCredentials)
		if err != nil {
			return err
		}
		if !dominated {
			return auth.ErrTargetNotDominated
		}
		roleIDs, err := wanted(tx)
		if err != nil {
			return err
		}
		_, err = u.Roles.SetUserRoles(ctx, tx, subj, userID, roleIDs)
		return err
	})
}

// Delete serves deleteAdminUser (auth.Admin.Delete).
func (u *Users) Delete(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string) error {
	if err := u.requireManage(ctx, subj); err != nil {
		return err
	}
	return u.Auth.Admin().Delete(ctx, actor, userID)
}

// DeleteAvatar serves deleteAdminUserAvatar: the uploaded picture goes, whether
// or not uploads are on (auth.Admin.RemoveAvatar: the dominance rule).
func (u *Users) DeleteAvatar(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string) error {
	if u.Avatars == nil {
		return ErrNotImplemented
	}
	if err := u.requireManage(ctx, subj); err != nil {
		return err
	}
	return u.Auth.Admin().RemoveAvatar(ctx, actor, userID, u.Avatars.Remove)
}

// ResetMFA serves resetAdminUserMfa (auth.Admin.ResetMFA: sessions in sudo
// mode only; an application key is 403 api_key_not_allowed).
func (u *Users) ResetMFA(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string) error {
	if err := u.requireManage(ctx, subj); err != nil {
		return err
	}
	return u.Auth.Admin().ResetMFA(ctx, actor, userID)
}

// SetRoot serves setAdminUserRoot (auth.Admin.SetRoot).
func (u *Users) SetRoot(ctx context.Context, actor auth.AdminActor, subj authz.Subject, userID string, root bool) (User, error) {
	if err := u.requireManage(ctx, subj); err != nil {
		return User{}, err
	}
	if _, err := u.Auth.Admin().SetRoot(ctx, actor, userID, root); err != nil {
		return User{}, err
	}
	return u.show(ctx, subj, userID)
}
