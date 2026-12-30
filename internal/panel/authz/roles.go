package authz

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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Admin roles (SPEC-0010 D1, D4–D6, D24, D25, D27, D30, D52; P-PERM-02,
// T-A04, T-D02, S-01, S-03, S-11). Roles is the only writer of authz.roles
// and authz.user_roles.
//
//   - Grant rule (D5): creating, changing or deleting a role needs
//     admin.roles.manage, assigning or removing one needs
//     admin.users.manage; in every case the actor must hold each key of
//     the role (its implications included) unrestricted or on every node
//     the role covers (role_permission_not_held). An update checks the
//     role before and after the change. The actor's grants are read inside
//     the write's transaction under its user row lock (never from the
//     request cache), with the current root flag; an API key acts with its
//     scopes ∩ its creator's current grants and never with the creator's
//     root flag (D25, D30).
//   - No self-assignment: nobody changes their own roles (for an API key,
//     self is its creator).
//   - Dominance of holders (D52): a change of a role's permissions or nodes
//     while it has holders also needs the actor to dominate every holder
//     (DominatesUser; target_not_dominated); only a human actor editing a
//     role it holds itself skips its own row, an API key is compared with
//     its creator like with every other holder.
//   - Node-independent keys need an unrestricted role (D4).
//   - Revocation (D6, S-03): a change of a role's permissions or nodes and
//     every assignment change bump the affected users' auth_version and
//     record the user revocation in the same transaction (RoleAccounts).
//   - Limits (D1, D24, S-11): 100 roles (counted under an advisory lock),
//     20 per user (under the user's row lock), 64 keys and 256 nodes per
//     role.
//
// Lock order (SPEC-0009 D58, 00079_roles.sql): auth.users rows FOR UPDATE
// as one ascending set → the role-creation lock → authz.roles → authz.user_roles
// → the revocation log head.

// Limits of D1 and D24.
const (
	MaxRoles              = 100
	MaxRolesPerUser       = 20
	MaxRolePermissions    = 64
	MaxRoleNodes          = 256
	MaxRoleNameRunes      = 64
	MaxRoleDescriptionLen = 1024
)

// roleCreationLock is the advisory lock key that serializes the role count
// of creations ("halvorol").
const roleCreationLock int64 = 0x68616c766f726f6c

// Pause points of the lock-order tests.
const (
	// HookRoleLocked: a role write holds its user rows and role rows.
	HookRoleLocked = "roles.locked"
	// HookRoleHolders: an update read the holders it will lock (before
	// any lock).
	HookRoleHolders = "roles.holders"
)

// Refusals of the role writer.
var (
	ErrRoleNotFound           = problem.New(apierrors.NotFound, "No such role.")
	ErrRolePermissionNotHeld  = problem.New(apierrors.RolePermissionNotHeld, "You do not hold every permission of this role on every node it covers.")
	ErrRoleLimit              = problem.New(apierrors.RoleLimitReached, "The role limit is reached.")
	ErrRoleInUse              = problem.New(apierrors.RoleInUse, "The role is assigned to users; remove it from them first.")
	ErrRoleNameTaken          = problem.New(apierrors.Conflict, "A role with this name exists.")
	ErrRoleSelf               = problem.New(apierrors.Forbidden, "Nobody can change their own roles.")
	ErrRoleHolderNotDominated = problem.New(apierrors.TargetNotDominated, "A holder of this role has rights you lack.")
	errRoleForbidden          = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	errRoleUserGone           = problem.New(apierrors.NotFound, "No such user.")
	errRoleConflict           = problem.New(apierrors.Conflict, "The role changed concurrently; nothing was changed.")
	errHoldersChanged         = errors.New("authz: role holders changed while locking")
)

// RoleAccounts are the auth module's account locks and revocations
// (auth.Service): auth.users is written only by auth.
type RoleAccounts interface {
	// LockUsersForRoles locks the users FOR UPDATE in ascending ID order
	// and returns their root flags; a missing user is absent.
	LockUsersForRoles(ctx context.Context, tx pgx.Tx, userIDs []string) (map[string]bool, error)
	// RevokeUsers bumps auth_version and records the user revocation of
	// every locked user (S-03).
	RevokeUsers(ctx context.Context, tx pgx.Tx, userIDs []string) error
}

// RolesDeps are the collaborators of Roles.
type RolesDeps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Accounts RoleAccounts
	// Authz decides the operations' permissions before the transaction
	// (the request's grant source, test fakes included); the transaction
	// re-checks with the stored grants under its locks.
	Authz *Authorizer
	// Recorder records admin:role.* and admin:user.role-* in the write's
	// transaction (SPEC-0008 D6); nil records nothing.
	Recorder activity.Recorder
}

// Roles is the role writer.
type Roles struct {
	d RolesDeps
	// Hooks are the pause points of the lock-order tests.
	Hooks hook.Hooks
}

// NewRoles returns the role writer.
func NewRoles(d RolesDeps) (*Roles, error) {
	if d.Pool == nil || d.Clock == nil || d.Accounts == nil || d.Authz == nil {
		return nil, errors.New("authz: roles: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Roles{d: d}, nil
}

// SetRecorder replaces the activity Recorder (tests).
func (r *Roles) SetRecorder(rec activity.Recorder) { r.d.Recorder = rec }

// Role is a stored role.
type Role struct {
	ID          string
	Name        string
	Description string
	// Permissions are the stored keys in catalog order (implied keys are
	// not repeated).
	Permissions []string
	Nodes       NodeScope
	UserCount   int64
	CreatedAt   time.Time
	// UpdatedAt is set by List and Get.
	UpdatedAt time.Time
}

// RoleRef names a role.
type RoleRef struct {
	ID   string
	Name string
}

// RoleInput is a role creation or change: nil fields are absent (create:
// Nodes nil means all nodes; update: unchanged).
type RoleInput struct {
	Name        *string
	Description *string
	Permissions *[]string
	// PermissionsFrom, only of an update and instead of Permissions, computes
	// them from those that the role has under its lock: for a change that keeps
	// a part of them. Its result is checked as Permissions is. It must not use
	// the database, and an update that starts again calls it again.
	PermissionsFrom func(stored []string) []string
	Nodes           *NodeScope
}

// RoleChange is the result of an assignment change.
type RoleChange struct {
	Added   []string
	Removed []string
}

// List returns one page of roles in name order (admin.roles.read).
func (r *Roles) List(ctx context.Context, actor Subject, afterID string, limit int) ([]Role, error) {
	if err := r.authorize(ctx, actor, permissions.AdminRolesRead); err != nil {
		return nil, err
	}
	q := store.New(r.d.Pool)
	afterName := ""
	if afterID != "" {
		name, err := q.RoleName(ctx, afterID)
		if db.IsNoRows(err) {
			return nil, problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed))
		}
		if err != nil {
			return nil, fmt.Errorf("authz: role cursor: %w", err)
		}
		afterName = name
	}
	rows, err := q.ListRoles(ctx, store.ListRolesParams{AfterID: afterID, AfterName: afterName, Max: int32(min(max(limit, 1), MaxRoles))})
	if err != nil {
		return nil, fmt.Errorf("authz: list roles: %w", err)
	}
	out := make([]Role, 0, len(rows))
	for _, row := range rows {
		role := roleOf(row.ID, row.Name, row.Description, row.Permissions, row.NodeIds, row.CreatedAt, row.UserCount)
		role.UpdatedAt = row.UpdatedAt
		out = append(out, role)
	}
	return out, nil
}

// Get returns one role (admin.roles.read).
func (r *Roles) Get(ctx context.Context, actor Subject, id string) (Role, error) {
	if err := r.authorize(ctx, actor, permissions.AdminRolesRead); err != nil {
		return Role{}, err
	}
	return r.get(ctx, r.d.Pool, id)
}

func (r *Roles) get(ctx context.Context, dbtx DBTX, id string) (Role, error) {
	if !ids.Valid(ids.Role, id) {
		return Role{}, ErrRoleNotFound
	}
	row, err := store.New(dbtx).GetRole(ctx, id)
	if db.IsNoRows(err) {
		return Role{}, ErrRoleNotFound
	}
	if err != nil {
		return Role{}, fmt.Errorf("authz: role: %w", err)
	}
	role := roleOf(row.ID, row.Name, row.Description, row.Permissions, row.NodeIds, row.CreatedAt, row.UserCount)
	role.UpdatedAt = row.UpdatedAt
	return role, nil
}

// UserRoles returns the roles a user holds in name order (the AdminUser
// view of TASK-0092), read through dbtx.
func (r *Roles) UserRoles(ctx context.Context, dbtx DBTX, userID string) ([]RoleRef, error) {
	if dbtx == nil {
		dbtx = r.d.Pool
	}
	rows, err := store.New(dbtx).UserRoles(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authz: user roles: %w", err)
	}
	out := make([]RoleRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, RoleRef{ID: row.ID, Name: row.Name})
	}
	return out, nil
}

// Create creates a role (admin.roles.manage, the grant rule of D5).
func (r *Roles) Create(ctx context.Context, actor Subject, in RoleInput) (Role, error) {
	if err := r.authorize(ctx, actor, permissions.AdminRolesManage); err != nil {
		return Role{}, err
	}
	var f fields
	if in.Name == nil {
		f.add("/name")
	}
	if in.Permissions == nil || in.PermissionsFrom != nil {
		f.add("/permissions")
	}
	scope := AllNodes()
	if in.Nodes != nil {
		scope = *in.Nodes
	}
	desc := ""
	if in.Description != nil {
		desc = *in.Description
	}
	var name string
	var perms []string
	if in.Name != nil {
		name = *in.Name
		validateRoleName(&f, name)
	}
	validateRoleDescription(&f, desc)
	if in.Permissions != nil {
		perms = validateRolePermissions(&f, *in.Permissions)
	}
	validateRoleNodes(&f, scope)
	if err := f.err(); err != nil {
		return Role{}, err
	}
	if err := validateRoleCombination(perms, scope); err != nil {
		return Role{}, err
	}
	id := ids.New(ids.Role)
	var out Role
	err := db.InTx(ctx, r.d.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := r.d.Accounts.LockUsersForRoles(ctx, tx, []string{actor.UserID})
		if err != nil {
			return err
		}
		g, err := r.actorGrants(ctx, tx, actor, locked)
		if err != nil {
			return err
		}
		if err := requireAdmin(g, permissions.AdminRolesManage); err != nil {
			return err
		}
		if !HoldsRoleGrant(g, perms, scope) {
			return ErrRolePermissionNotHeld
		}
		if err := checkNodesExist(ctx, q, scope); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", roleCreationLock); err != nil {
			return fmt.Errorf("authz: role creation lock: %w", err)
		}
		r.Hooks.Run(ctx, HookRoleLocked)
		n, err := q.CountRoles(ctx)
		if err != nil {
			return fmt.Errorf("authz: count roles: %w", err)
		}
		if n >= MaxRoles {
			return ErrRoleLimit
		}
		created, err := q.InsertRole(ctx, store.InsertRoleParams{
			ID: id, Name: name, Description: desc, Permissions: perms, NodeIds: storedNodes(scope), Now: r.d.Clock.Now(),
		})
		if db.IsNoRows(err) {
			return ErrRoleNameTaken
		}
		if err != nil {
			return fmt.Errorf("authz: insert role: %w", err)
		}
		props, err := activity.AdminRoleCreateProperties{Name: name}.Build()
		if err != nil {
			return err
		}
		if err := r.record(ctx, tx, r.event(ctx, activity.AdminRoleCreate, actor, locked, props, activity.Subject{Type: "role", ID: id})); err != nil {
			return err
		}
		out = roleOf(id, name, desc, perms, storedNodes(scope), created, 0)
		return nil
	})
	if err != nil {
		return Role{}, err
	}
	invalidateAdmin(ctx)
	return out, nil
}

// Update changes a role (admin.roles.manage): the grant rule on the role
// before and after the change; a change of permissions or nodes while the
// role has holders also needs the actor to dominate every holder (D52) and
// revokes every holder (D6).
func (r *Roles) Update(ctx context.Context, actor Subject, id string, in RoleInput) (Role, error) {
	if err := r.authorize(ctx, actor, permissions.AdminRolesManage); err != nil {
		return Role{}, err
	}
	if !ids.Valid(ids.Role, id) {
		return Role{}, ErrRoleNotFound
	}
	var f fields
	if in.Name == nil && in.Description == nil && in.Permissions == nil && in.PermissionsFrom == nil && in.Nodes == nil {
		f.add("")
	}
	if in.Permissions != nil && in.PermissionsFrom != nil {
		f.add("/permissions")
	}
	if in.Name != nil {
		validateRoleName(&f, *in.Name)
	}
	if in.Description != nil {
		validateRoleDescription(&f, *in.Description)
	}
	var perms []string
	if in.Permissions != nil {
		perms = validateRolePermissions(&f, *in.Permissions)
	}
	if in.Nodes != nil {
		validateRoleNodes(&f, *in.Nodes)
	}
	if err := f.err(); err != nil {
		return Role{}, err
	}
	var out Role
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		out, err = r.update(ctx, actor, id, in, perms)
		if !errors.Is(err, errHoldersChanged) {
			break
		}
	}
	if errors.Is(err, errHoldersChanged) {
		return Role{}, errRoleConflict
	}
	if err != nil {
		return Role{}, err
	}
	invalidateAdmin(ctx)
	return out, nil
}

func (r *Roles) update(ctx context.Context, actor Subject, id string, in RoleInput, perms []string) (Role, error) {
	var out Role
	err := db.InTx(ctx, r.d.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		holders, err := q.RoleHolders(ctx, id)
		if err != nil {
			return fmt.Errorf("authz: role holders: %w", err)
		}
		r.Hooks.Run(ctx, HookRoleHolders)
		locked, err := r.d.Accounts.LockUsersForRoles(ctx, tx, append([]string{actor.UserID}, holders...))
		if err != nil {
			return err
		}
		row, err := q.LockRole(ctx, id)
		if db.IsNoRows(err) {
			return ErrRoleNotFound
		}
		if err != nil {
			return fmt.Errorf("authz: lock role: %w", err)
		}
		// An assignment that committed between the holder read and the
		// role lock added a holder whose row this transaction does not
		// hold: start again with the new set (lock order, D58).
		now, err := q.RoleHolders(ctx, id)
		if err != nil {
			return fmt.Errorf("authz: role holders: %w", err)
		}
		if !slices.Equal(holders, now) {
			return errHoldersChanged
		}
		r.Hooks.Run(ctx, HookRoleLocked)
		g, err := r.actorGrants(ctx, tx, actor, locked)
		if err != nil {
			return err
		}
		if err := requireAdmin(g, permissions.AdminRolesManage); err != nil {
			return err
		}
		before := roleOf(row.ID, row.Name, row.Description, row.Permissions, row.NodeIds, row.CreatedAt, int64(len(holders)))
		after := before
		var changed []string
		if in.Name != nil && *in.Name != before.Name {
			after.Name = *in.Name
			changed = append(changed, "name")
		}
		if in.Description != nil && *in.Description != before.Description {
			after.Description = *in.Description
			changed = append(changed, "description")
		}
		if in.PermissionsFrom != nil {
			var f fields
			perms = validateRolePermissions(&f, in.PermissionsFrom(slices.Clone(before.Permissions)))
			if err := f.err(); err != nil {
				return err
			}
		}
		grantsChanged := false
		if (in.Permissions != nil || in.PermissionsFrom != nil) && !slices.Equal(perms, before.Permissions) {
			after.Permissions = perms
			changed = append(changed, "permissions")
			grantsChanged = true
		}
		if in.Nodes != nil && !sameScope(*in.Nodes, before.Nodes) {
			after.Nodes = OnNodes(in.Nodes.NodeIDs...)
			after.Nodes.All = in.Nodes.All
			if after.Nodes.All {
				after.Nodes.NodeIDs = nil
			}
			changed = append(changed, "nodes")
			grantsChanged = true
		}
		if err := validateRoleCombination(after.Permissions, after.Nodes); err != nil {
			return err
		}
		if !HoldsRoleGrant(g, before.Permissions, before.Nodes) || !HoldsRoleGrant(g, after.Permissions, after.Nodes) {
			return ErrRolePermissionNotHeld
		}
		if len(changed) == 0 {
			out = before
			return nil
		}
		if grantsChanged {
			for _, h := range holders {
				if isHumanSelf(actor, h) {
					continue
				}
				ok, err := DominatesUser(ctx, tx, r.d.Logger, g, h, locked[h])
				if err != nil {
					return err
				}
				if !ok {
					return ErrRoleHolderNotDominated
				}
			}
			if in.Nodes != nil {
				if err := checkNodesExist(ctx, q, after.Nodes); err != nil {
					return err
				}
			}
		}
		if _, err := q.UpdateRole(ctx, store.UpdateRoleParams{
			ID: id, Name: after.Name, Description: after.Description, Permissions: after.Permissions,
			NodeIds: storedNodes(after.Nodes), Now: r.d.Clock.Now(),
		}); err != nil {
			if isUniqueViolation(err) {
				return ErrRoleNameTaken
			}
			return fmt.Errorf("authz: update role: %w", err)
		}
		props, err := activity.AdminRoleUpdateProperties{Changed: changed}.Build()
		if err != nil {
			return err
		}
		if err := r.record(ctx, tx, r.event(ctx, activity.AdminRoleUpdate, actor, locked, props, activity.Subject{Type: "role", ID: id})); err != nil {
			return err
		}
		if grantsChanged && len(holders) > 0 {
			if err := r.d.Accounts.RevokeUsers(ctx, tx, holders); err != nil {
				return err
			}
		}
		out = after
		return nil
	})
	return out, err
}

// Delete deletes a role without holders (admin.roles.manage, the grant
// rule; role_in_use while anyone holds it).
func (r *Roles) Delete(ctx context.Context, actor Subject, id string) error {
	if err := r.authorize(ctx, actor, permissions.AdminRolesManage); err != nil {
		return err
	}
	if !ids.Valid(ids.Role, id) {
		return ErrRoleNotFound
	}
	err := db.InTx(ctx, r.d.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := r.d.Accounts.LockUsersForRoles(ctx, tx, []string{actor.UserID})
		if err != nil {
			return err
		}
		row, err := q.LockRole(ctx, id)
		if db.IsNoRows(err) {
			return ErrRoleNotFound
		}
		if err != nil {
			return fmt.Errorf("authz: lock role: %w", err)
		}
		r.Hooks.Run(ctx, HookRoleLocked)
		g, err := r.actorGrants(ctx, tx, actor, locked)
		if err != nil {
			return err
		}
		if err := requireAdmin(g, permissions.AdminRolesManage); err != nil {
			return err
		}
		role := roleOf(row.ID, row.Name, row.Description, row.Permissions, row.NodeIds, row.CreatedAt, 0)
		if !HoldsRoleGrant(g, role.Permissions, role.Nodes) {
			return ErrRolePermissionNotHeld
		}
		holders, err := q.RoleHolders(ctx, id)
		if err != nil {
			return fmt.Errorf("authz: role holders: %w", err)
		}
		if len(holders) > 0 {
			return ErrRoleInUse
		}
		if _, err := q.DeleteRole(ctx, id); err != nil {
			if isForeignKeyViolation(err) {
				return ErrRoleInUse
			}
			return fmt.Errorf("authz: delete role: %w", err)
		}
		props, err := activity.AdminRoleDeleteProperties{Name: role.Name}.Build()
		if err != nil {
			return err
		}
		return r.record(ctx, tx, r.event(ctx, activity.AdminRoleDelete, actor, locked, props, activity.Subject{Type: "role", ID: id}))
	})
	if err != nil {
		return err
	}
	invalidateAdmin(ctx)
	return nil
}

// AssignRoles is SetUserRoles in its own transaction.
func (r *Roles) AssignRoles(ctx context.Context, actor Subject, userID string, roleIDs []string) (RoleChange, error) {
	var out RoleChange
	err := db.InTx(ctx, r.d.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = r.SetUserRoles(ctx, tx, actor, userID, roleIDs)
		return err
	})
	if err != nil {
		return RoleChange{}, err
	}
	return out, nil
}

// SetUserRoles replaces the roles of userID by roleIDs inside tx
// (admin.users.manage, D5): nobody changes their own roles (for an API
// key: its creator's); at most MaxRolesPerUser; the actor must hold every
// permission of each added or removed role on every node it covers. A
// change records admin:user.role-assign and admin:user.role-remove per
// role and revokes the user (D6, S-03); an unchanged set does nothing.
// The dominance over the target (D25) is the caller's (auth.Admin,
// TASK-0155). tx must hold no auth.users lock yet, or already hold the
// actor's (the key's creator's) and the target's rows as one ascending
// set; this takes them FOR UPDATE.
func (r *Roles) SetUserRoles(ctx context.Context, tx pgx.Tx, actor Subject, userID string, roleIDs []string) (RoleChange, error) {
	if err := r.authorize(ctx, actor, permissions.AdminUsersManage); err != nil {
		return RoleChange{}, err
	}
	if userID == actorUser(actor) {
		return RoleChange{}, ErrRoleSelf
	}
	var f fields
	seen := map[string]bool{}
	for i, id := range roleIDs {
		if !ids.Valid(ids.Role, id) || seen[id] {
			f.add("/role_ids/" + strconv.Itoa(i))
		}
		seen[id] = true
	}
	if err := f.err(); err != nil {
		return RoleChange{}, err
	}
	if len(roleIDs) > MaxRolesPerUser {
		return RoleChange{}, ErrRoleLimit
	}
	q := store.New(tx)
	locked, err := r.d.Accounts.LockUsersForRoles(ctx, tx, []string{actor.UserID, userID})
	if err != nil {
		return RoleChange{}, err
	}
	if _, ok := locked[userID]; !ok {
		return RoleChange{}, errRoleUserGone
	}
	g, err := r.actorGrants(ctx, tx, actor, locked)
	if err != nil {
		return RoleChange{}, err
	}
	if err := requireAdmin(g, permissions.AdminUsersManage); err != nil {
		return RoleChange{}, err
	}
	current, err := q.UserRoleIDs(ctx, userID)
	if err != nil {
		return RoleChange{}, fmt.Errorf("authz: user roles: %w", err)
	}
	var change RoleChange
	for _, id := range roleIDs {
		if !slices.Contains(current, id) {
			change.Added = append(change.Added, id)
		}
	}
	for _, id := range current {
		if !seen[id] {
			change.Removed = append(change.Removed, id)
		}
	}
	slices.Sort(change.Added)
	if len(change.Added) == 0 && len(change.Removed) == 0 {
		return RoleChange{}, nil
	}
	rows, err := q.LockRolesForShare(ctx, append(slices.Clone(change.Added), change.Removed...))
	if err != nil {
		return RoleChange{}, fmt.Errorf("authz: lock roles: %w", err)
	}
	r.Hooks.Run(ctx, HookRoleLocked)
	found := map[string]store.LockRolesForShareRow{}
	for _, row := range rows {
		found[row.ID] = row
	}
	for _, id := range change.Added {
		if _, ok := found[id]; !ok {
			f.add("/role_ids/" + strconv.Itoa(slices.Index(roleIDs, id)))
		}
	}
	if err := f.err(); err != nil {
		return RoleChange{}, err
	}
	for _, row := range rows {
		role := roleOf(row.ID, row.Name, "", row.Permissions, row.NodeIds, time.Time{}, 0)
		if !HoldsRoleGrant(g, role.Permissions, role.Nodes) {
			return RoleChange{}, ErrRolePermissionNotHeld
		}
	}
	now := r.d.Clock.Now()
	for _, id := range change.Removed {
		if _, err := q.DeleteUserRole(ctx, store.DeleteUserRoleParams{UserID: userID, RoleID: id}); err != nil {
			return RoleChange{}, fmt.Errorf("authz: remove role: %w", err)
		}
		ev := r.event(ctx, activity.AdminUserRoleRemove, actor, locked, map[string]any{},
			activity.Subject{Type: "user", ID: userID}, activity.Subject{Type: "role", ID: id})
		if err := r.record(ctx, tx, ev); err != nil {
			return RoleChange{}, err
		}
	}
	for _, id := range change.Added {
		if err := q.InsertUserRole(ctx, store.InsertUserRoleParams{UserID: userID, RoleID: id, CreatedAt: now}); err != nil {
			return RoleChange{}, fmt.Errorf("authz: assign role: %w", err)
		}
		ev := r.event(ctx, activity.AdminUserRoleAssign, actor, locked, map[string]any{},
			activity.Subject{Type: "user", ID: userID}, activity.Subject{Type: "role", ID: id})
		if err := r.record(ctx, tx, ev); err != nil {
			return RoleChange{}, err
		}
	}
	if err := r.d.Accounts.RevokeUsers(ctx, tx, []string{userID}); err != nil {
		return RoleChange{}, err
	}
	invalidateAdmin(ctx)
	return change, nil
}

// DominatesUser reports whether the actor's grants dominate the user
// targetID (D25, D52), read through dbtx: the target's admin grants (its
// root flag targetRoot, its roles) and its server-scope access — owning a
// server or holding subuser grants on it counts as holding
// admin.servers.read and every key of serverKeys on that server's node.
func DominatesUser(ctx context.Context, dbtx DBTX, logger *slog.Logger, actor AdminGrants, targetID string, targetRoot bool, serverKeys ...permissions.Permission) (bool, error) {
	if logger == nil {
		logger = slog.Default()
	}
	target, err := adminGrantsFor(ctx, dbtx, logger, Subject{UserID: targetID, RootAdmin: targetRoot})
	if err != nil {
		return false, err
	}
	if !Dominates(actor, target) {
		return false, nil
	}
	if actor.root {
		return true, nil
	}
	nodes, err := store.New(dbtx).UserServerNodes(ctx, targetID)
	if err != nil {
		return false, fmt.Errorf("authz: server access: %w", err)
	}
	keys := append([]permissions.Permission{permissions.AdminServersRead}, serverKeys...)
	for _, n := range nodes {
		for _, k := range keys {
			if !actor.Nodes(k).Covers(n) {
				return false, nil
			}
		}
	}
	return true, nil
}

// authorize is the operation's permission before any transaction, through
// the request's grant source.
func (r *Roles) authorize(ctx context.Context, actor Subject, p permissions.Permission) error {
	err := r.d.Authz.Check(ctx, actor, p, Admin())
	if errors.Is(err, ErrDenied) {
		return errRoleForbidden
	}
	return err
}

// actorGrants reads the actor's admin grants inside tx under its user row
// lock, with the root flag read under it (never the request's).
func (r *Roles) actorGrants(ctx context.Context, tx pgx.Tx, actor Subject, locked map[string]bool) (AdminGrants, error) {
	root, ok := locked[actor.UserID]
	if !ok {
		return AdminGrants{}, errRoleForbidden
	}
	s := Subject{UserID: actor.UserID, RootAdmin: root}
	if actor.Key != nil {
		k := *actor.Key
		k.ownerRoot = root
		s = Subject{UserID: actor.UserID, Key: &k}
	}
	return adminGrantsFor(ctx, tx, r.d.Logger, s)
}

func requireAdmin(g AdminGrants, p permissions.Permission) error {
	if err := CheckAdmin(g, p, ""); err != nil {
		if errors.Is(err, ErrDenied) {
			return errRoleForbidden
		}
		return err
	}
	return nil
}

// actorUser is the account an actor's self rules apply to: the user, or
// an API key's creator. It refuses (no self-assignment); it never exempts.
func actorUser(s Subject) string { return s.UserID }

// isHumanSelf reports whether userID is the actor itself acting through
// its own session, the only actor that trivially dominates userID. An API
// key carries its creator's user ID but narrower grants and never the
// creator's root flag (D25, D30), so a key is compared with its creator
// like with any other holder (D52; rv0091 P2).
func isHumanSelf(actor Subject, userID string) bool {
	return actor.Key == nil && actor.UserID != "" && actor.UserID == userID
}

// record appends a role event inside tx.
func (r *Roles) record(ctx context.Context, tx pgx.Tx, ev activity.Event) error {
	if r.d.Recorder == nil {
		return nil
	}
	if err := r.d.Recorder.Record(ctx, tx, ev); err != nil {
		return fmt.Errorf("authz: record %s: %w", ev.Name, err)
	}
	return nil
}

// event is a role event of actor with the request's origin: a user actor
// (marked admin when root), or the API key.
func (r *Roles) event(ctx context.Context, name activity.Name, actor Subject, locked map[string]bool, props map[string]any, subjects ...activity.Subject) activity.Event {
	c := ClientFrom(ctx)
	a := activity.Actor{Kind: activity.UserActor, ID: actor.UserID, IsAdmin: locked[actor.UserID]}
	if actor.Key != nil {
		a = activity.Actor{Kind: activity.APIKeyActor, ID: actor.Key.ID()}
	}
	return activity.Event{Name: name, Actor: a, Subjects: subjects, Properties: props, IP: c.IP, UserAgent: eventUserAgent(c.UserAgent)}
}

// roleOf builds a Role from stored values (keys in catalog order).
func roleOf(id, name, desc string, perms, nodeIDs []string, created time.Time, users int64) Role {
	scope := AllNodes()
	if nodeIDs != nil {
		scope = OnNodes(nodeIDs...)
	}
	return Role{ID: id, Name: name, Description: desc, Permissions: catalogOrder(perms), Nodes: scope, UserCount: users, CreatedAt: created}
}

// catalogOrder sorts keys in catalog order (unknown keys last, sorted).
func catalogOrder(keys []string) []string {
	rank := map[string]int{}
	for i, p := range permissions.All() {
		rank[string(p)] = i
	}
	out := slices.Clone(keys)
	slices.SortFunc(out, func(a, b string) int {
		ra, oka := rank[a]
		rb, okb := rank[b]
		switch {
		case oka && okb:
			return ra - rb
		case oka:
			return -1
		case okb:
			return 1
		}
		return strings.Compare(a, b)
	})
	if out == nil {
		out = []string{}
	}
	return out
}

func storedNodes(s NodeScope) []string {
	if s.All {
		return nil
	}
	return OnNodes(s.NodeIDs...).NodeIDs
}

func sameScope(a, b NodeScope) bool {
	if a.All || b.All {
		return a.All == b.All
	}
	return slices.Equal(OnNodes(a.NodeIDs...).NodeIDs, OnNodes(b.NodeIDs...).NodeIDs)
}

// fields collects the 422 pointers of a role input.
type fields struct{ ptrs []string }

func (f *fields) add(ptr string) { f.ptrs = append(f.ptrs, ptr) }

func (f *fields) err() error {
	if len(f.ptrs) == 0 {
		return nil
	}
	out := make([]problem.FieldError, 0, len(f.ptrs))
	for _, p := range f.ptrs {
		out = append(out, problem.Field(p, apierrors.ValidationFailed))
	}
	return problem.Validation(out...)
}

func validateRoleName(f *fields, name string) {
	n := utf8.RuneCountInString(name)
	if n < 1 || n > MaxRoleNameRunes || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		f.add("/name")
	}
}

func validateRoleDescription(f *fields, desc string) {
	if utf8.RuneCountInString(desc) > MaxRoleDescriptionLen || !utf8.ValidString(desc) || strings.ContainsRune(desc, 0) {
		f.add("/description")
	}
}

// validateRolePermissions checks the keys of D1 (1–64, unique, admin-scope
// keys grantable to admin_role) and returns them in catalog order.
func validateRolePermissions(f *fields, keys []string) []string {
	if len(keys) < 1 || len(keys) > MaxRolePermissions {
		f.add("/permissions")
		return nil
	}
	seen := map[string]bool{}
	for i, k := range keys {
		if !adminRoleGrantable[permissions.Permission(k)] || seen[k] {
			f.add("/permissions/" + strconv.Itoa(i))
		}
		seen[k] = true
	}
	return catalogOrder(keys)
}

// validateRoleNodes checks the shape of a node scope: all with no node
// IDs, or 1–256 unique node IDs.
func validateRoleNodes(f *fields, s NodeScope) {
	if s.All {
		if len(s.NodeIDs) != 0 {
			f.add("/nodes/node_ids")
		}
		return
	}
	if len(s.NodeIDs) < 1 || len(s.NodeIDs) > MaxRoleNodes {
		f.add("/nodes/node_ids")
		return
	}
	seen := map[string]bool{}
	for i, n := range s.NodeIDs {
		if !ids.Valid(ids.Node, n) || seen[n] {
			f.add("/nodes/node_ids/" + strconv.Itoa(i))
		}
		seen[n] = true
	}
}

// validateRoleCombination refuses node-independent keys in a
// node-restricted role (D4).
func validateRoleCombination(perms []string, s NodeScope) error {
	if s.All {
		return nil
	}
	for _, k := range perms {
		if !NodeScoped(permissions.Permission(k)) {
			return problem.Validation(problem.Field("/nodes", apierrors.ValidationFailed))
		}
	}
	return nil
}

// checkNodesExist refuses node IDs that name no node (422).
func checkNodesExist(ctx context.Context, q *store.Queries, s NodeScope) error {
	if s.All {
		return nil
	}
	have, err := q.ExistingNodes(ctx, s.NodeIDs)
	if err != nil {
		return fmt.Errorf("authz: nodes: %w", err)
	}
	var f fields
	for i, n := range s.NodeIDs {
		if _, ok := slices.BinarySearch(have, n); !ok {
			f.add("/nodes/node_ids/" + strconv.Itoa(i))
		}
	}
	return f.err()
}

func isUniqueViolation(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "23503"
}
