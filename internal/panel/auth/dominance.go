package auth

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The dominance rule of user management (SPEC-0010 D25, D27, D40, D52;
// T-A04, S-01).
//
// Every mutation of another user through auth.Admin compares the target's
// full effective grants with the actor's: the actor must hold every
// (permission, node) the target holds. The target's grants are
//
//   - root (a root target needs a human root actor, never a key or a role
//     holder),
//   - its role grants per permission and node scope, implications
//     expanded (AdminRoles, TASK-0091), and
//   - its server-scope access: for every server it owns or holds subuser
//     grants on (ServerAccess), admin.servers.read and the admin server key
//     of the mutated class (DominanceClass) on that server's node (D52).
//
// The actor's grants are a human root's everything, a human's role
// grants, or for an application key its scopes (expanded under the
// catalog implications) ∩ the creator's current grants per permission and
// node scope, and nothing once the creator lacks admin.api_keys.manage
// (SPEC-0009 D17, D20); a key never acts with the creator's root flag.
// Counts or role names are never compared.

// NodeScope is the node coverage of one admin permission (SPEC-0010 D27):
// every node, or the listed ones. The zero NodeScope covers nothing.
type NodeScope struct {
	All   bool
	Nodes []string
}

// Has reports whether the scope covers node.
func (n NodeScope) Has(node string) bool { return n.All || slices.Contains(n.Nodes, node) }

// Empty reports whether the scope covers no node.
func (n NodeScope) Empty() bool { return !n.All && len(n.Nodes) == 0 }

// Covers reports whether n covers every node o covers.
func (n NodeScope) Covers(o NodeScope) bool {
	if n.All {
		return true
	}
	if o.All {
		return false
	}
	for _, node := range o.Nodes {
		if !slices.Contains(n.Nodes, node) {
			return false
		}
	}
	return true
}

func (n NodeScope) clone() NodeScope { return NodeScope{All: n.All, Nodes: slices.Clone(n.Nodes)} }

// AdminGrants are effective admin grants (SPEC-0010 D27): Root (a human
// root admin holds every permission on every node) or per permission its
// node scope, implications expanded.
type AdminGrants struct {
	Root  bool
	Perms map[permissions.Permission]NodeScope
}

// Scope returns the node scope of p.
func (g AdminGrants) Scope(p permissions.Permission) NodeScope {
	if g.Root {
		return NodeScope{All: true}
	}
	return g.Perms[p]
}

// HasAll reports whether p is held on every node (the node-independent
// permissions, D4).
func (g AdminGrants) HasAll(p permissions.Permission) bool { return g.Scope(p).All }

// AdminRoles is the role side of the admin grants (TASK-0091, authz; wired
// in app.go). RoleGrants returns a user's role grants per permission and
// node scope with the catalog implications expanded (D27, D30); a
// permission without nodes is absent. RoleHolders lists the users holding
// any role (the admins of auth.mfa_required = admins, D8, and of
// AdminsWithoutFactor). Both read through dbtx; auth.Admin calls them
// after it locked the user rows (SPEC-0009 D58: users → roles →
// user_roles).
type AdminRoles interface {
	RoleGrants(ctx context.Context, dbtx db.DBTX, userID string) (map[permissions.Permission]NodeScope, error)
	RoleHolders(ctx context.Context, dbtx db.DBTX) ([]string, error)
}

// ServerAccess is the server-scope access of a user (authz.Subusers, wired
// in app.go): the nodes of every server the user owns or holds subuser
// grants on (D52), read in the caller's transaction, which holds the
// user's row FOR UPDATE.
type ServerAccess interface {
	ServerAccessNodes(ctx context.Context, tx pgx.Tx, userID string) ([]string, error)
}

// adminSeams are the wired role and server-access sources.
type adminSeams struct {
	roles  atomic.Pointer[AdminRoles]
	access atomic.Pointer[ServerAccess]
}

// SetAdminRoles wires the role grants (set once at startup). nil means no
// roles exist (before TASK-0091): only root admins hold admin grants.
func (s *Service) SetAdminRoles(r AdminRoles) {
	if r == nil {
		s.admin.roles.Store(nil)
		return
	}
	s.admin.roles.Store(&r)
}

// SetServerAccess wires the server-scope access of the dominance rule (set
// once at startup). Without it every admin mutation fails closed.
func (s *Service) SetServerAccess(a ServerAccess) {
	if a == nil {
		s.admin.access.Store(nil)
		return
	}
	s.admin.access.Store(&a)
}

// roleGrants returns the role grants of userID (none without AdminRoles).
func (s *Service) roleGrants(ctx context.Context, dbtx db.DBTX, userID string) (map[permissions.Permission]NodeScope, error) {
	r := s.admin.roles.Load()
	if r == nil {
		return map[permissions.Permission]NodeScope{}, nil
	}
	g, err := (*r).RoleGrants(ctx, dbtx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: role grants: %w", err)
	}
	out := make(map[permissions.Permission]NodeScope, len(g))
	for p, sc := range g {
		if d, ok := permissions.Describe(p); !ok || d.Scope != permissions.AdminScope || sc.Empty() {
			continue
		}
		out[p] = sc.clone()
	}
	return out, nil
}

// userGrants are the effective grants of a user as a human actor or
// target: everything for a root admin, else the role grants.
func (s *Service) userGrants(ctx context.Context, dbtx db.DBTX, userID string, root bool) (AdminGrants, error) {
	if root {
		return AdminGrants{Root: true}, nil
	}
	perms, err := s.roleGrants(ctx, dbtx, userID)
	if err != nil {
		return AdminGrants{}, err
	}
	return AdminGrants{Perms: perms}, nil
}

// keyGrants are an application key's effective grants: its scopes
// expanded under the catalog implications, then intersected per
// permission and node scope with the creator's current grants (D30); none
// once the creator lacks admin.api_keys.manage (SPEC-0009 D20). Never
// Root.
func keyGrants(creator AdminGrants, scopes []string) AdminGrants {
	out := AdminGrants{Perms: map[permissions.Permission]NodeScope{}}
	if !creator.HasAll(permissions.AdminApiKeysManage) {
		return out
	}
	keys := make([]permissions.Permission, 0, len(scopes))
	for _, s := range scopes {
		keys = append(keys, permissions.Permission(s))
	}
	for _, p := range permissions.Expand(keys...) {
		if d, ok := permissions.Describe(p); !ok || d.Scope != permissions.AdminScope {
			continue
		}
		if sc := creator.Scope(p); !sc.Empty() {
			out.Perms[p] = sc.clone()
		}
	}
	return out
}

// DominanceClass is the admin server key of a mutated class (D52): a
// target's server-scope access on a node requires admin.servers.read and
// this key there. Suspension needs admin.servers.suspend, deletion
// admin.servers.delete, every credential, factor, email, session and
// setup change admin.servers.details (the account details of the
// servers' users).
type DominanceClass = permissions.Permission

// The mutated classes of auth.Admin.
const (
	ClassCredentials DominanceClass = permissions.AdminServersDetails
	ClassSuspension  DominanceClass = permissions.AdminServersSuspend
	ClassDeletion    DominanceClass = permissions.AdminServersDelete
)

// ErrTargetNotDominated refuses a mutation of a user who holds a grant the
// actor lacks (D25, D52).
var ErrTargetNotDominated = problem.New(apierrors.TargetNotDominated, "This user holds permissions you do not hold.")

// dominates reports whether actor dominates the target: humanRoot says the
// actor is a human root admin (the only actor that dominates a root);
// target are its admin grants and serverNodes the nodes of its
// server-scope access, each requiring admin.servers.read and class.
func dominates(actor AdminGrants, humanRoot bool, target AdminGrants, serverNodes []string, class DominanceClass) bool {
	if target.Root {
		return humanRoot && actor.Root
	}
	if actor.Root {
		return true
	}
	for p, sc := range target.Perms {
		if !actor.Scope(p).Covers(sc) {
			return false
		}
	}
	for _, node := range serverNodes {
		if !actor.Scope(permissions.AdminServersRead).Has(node) || !actor.Scope(class).Has(node) {
			return false
		}
	}
	return true
}
