package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz/store"
)

// Node-scoped admin grants (SPEC-0010 D1, D4, D27, D30, § Permission
// implications; P-PERM-02, T-A04, S-01).
//
// An admin role is a set of admin-scope keys and the nodes it grants on.
// Grants are kept per (permission, NodeScope): every role contributes its
// stored keys expanded under the catalog implications (a *.manage key
// includes its *.read key, a fine-grained server key includes
// admin.servers.read), each with the role's node scope, and the scopes of
// one permission are merged across roles (union of the node sets; one
// unrestricted role makes the permission unrestricted). A permission is
// never combined with another permission's nodes: admin.servers.read on
// node A plus admin.nodes.manage on node B grants no server read on node B
// (D27). A node-independent permission (users, roles, eggs, settings, …:
// every key without node_scoped in the catalog) is granted only by an
// unrestricted role (D4).
//
// A root admin holds every admin permission everywhere; a role never
// grants root (P-PERM-01). An application key holds its creator's current
// grants narrowed to its scopes per permission (apikey.go, D30): the key's
// scopes are expanded first, then each held permission keeps exactly the
// creator's node scope of that permission.
//
// Check on an admin resource decides with these grants: the resource's
// NodeID names the node it belongs to, an empty NodeID is node-independent
// and needs the permission unrestricted (AdminNode, Admin). Lists filter
// by the allowed nodes in SQL (NodeFilterSQL), never fetch-then-filter.

// NodeScope is the set of nodes one admin permission is held on: every
// node (All, which includes the node-independent resources) or exactly
// NodeIDs (sorted, unique). The zero NodeScope holds nothing.
type NodeScope struct {
	All     bool
	NodeIDs []string
}

// AllNodes is the unrestricted scope.
func AllNodes() NodeScope { return NodeScope{All: true} }

// OnNodes is the scope of exactly nodeIDs (sorted and deduplicated; no
// node is the empty scope).
func OnNodes(nodeIDs ...string) NodeScope {
	out := slices.Clone(nodeIDs)
	slices.Sort(out)
	return NodeScope{NodeIDs: slices.Compact(out)}
}

// Empty reports whether s holds on no node at all.
func (s NodeScope) Empty() bool { return !s.All && len(s.NodeIDs) == 0 }

// Covers reports whether s includes the resource of nodeID; an empty
// nodeID is a node-independent resource, which only All covers.
func (s NodeScope) Covers(nodeID string) bool {
	if s.All {
		return true
	}
	if nodeID == "" {
		return false
	}
	_, found := slices.BinarySearch(s.NodeIDs, nodeID)
	return found
}

// Includes reports whether s covers every node of o (s ⊇ o).
func (s NodeScope) Includes(o NodeScope) bool {
	if s.All {
		return true
	}
	if o.All {
		return false
	}
	for _, n := range o.NodeIDs {
		if !s.Covers(n) {
			return false
		}
	}
	return true
}

// union merges two scopes of the same permission.
func (s NodeScope) union(o NodeScope) NodeScope {
	if s.All || o.All {
		return AllNodes()
	}
	return OnNodes(append(slices.Clone(s.NodeIDs), o.NodeIDs...)...)
}

// clone returns a copy that shares no slice with s.
func (s NodeScope) clone() NodeScope {
	return NodeScope{All: s.All, NodeIDs: slices.Clone(s.NodeIDs)}
}

// AdminGrants are a subject's effective admin grants per permission
// (D27). The zero AdminGrants holds nothing.
type AdminGrants struct {
	root bool
	m    map[permissions.Permission]NodeScope
}

// clone returns a copy that shares no map or slice with g.
func (g AdminGrants) clone() AdminGrants {
	out := AdminGrants{root: g.root}
	if g.m != nil {
		out.m = make(map[permissions.Permission]NodeScope, len(g.m))
		for p, sc := range g.m {
			out.m[p] = sc.clone()
		}
	}
	return out
}

// Root reports whether the grants are a root admin's (every admin
// permission everywhere). An API key's grants are never root.
func (g AdminGrants) Root() bool { return g.root }

// Nodes returns the scope g holds p on; a permission that is not an
// admin-scope catalog key is held nowhere.
func (g AdminGrants) Nodes(p permissions.Permission) NodeScope {
	if !adminKeySet[p] {
		return NodeScope{}
	}
	if g.root {
		return AllNodes()
	}
	return g.m[p].clone()
}

// Permissions returns every admin permission g holds on at least one node,
// in catalog order.
func (g AdminGrants) Permissions() []permissions.Permission {
	out := make([]permissions.Permission, 0, len(adminKeys))
	for _, p := range adminKeys {
		if !g.Nodes(p).Empty() {
			out = append(out, p)
		}
	}
	return out
}

// on returns the permissions g holds on the resource of nodeID (empty:
// node-independent), in catalog order: the grant set of Check.
func (g AdminGrants) on(nodeID string) []permissions.Permission {
	out := make([]permissions.Permission, 0, len(adminKeys))
	for _, p := range adminKeys {
		if g.Nodes(p).Covers(nodeID) {
			out = append(out, p)
		}
	}
	return out
}

// CheckAdmin returns nil if g holds the admin permission p on the
// resource of nodeID and ErrDenied if not (D27). An empty nodeID is a
// node-independent resource (or a decision over every node) and needs p
// unrestricted. p must be an admin-scope catalog key.
func CheckAdmin(g AdminGrants, p permissions.Permission, nodeID string) error {
	if !adminKeySet[p] {
		return fmt.Errorf("authz: %q is not an admin permission", p)
	}
	if !g.Nodes(p).Covers(nodeID) {
		return ErrDenied
	}
	return nil
}

// ErrOtherNode refuses an admin resource of a node the subject does not
// hold the permission on, while it holds it on other nodes: the caller
// answers 404 not_found, as for a resource that does not exist (D4,
// P-PERM-04).
var ErrOtherNode = errors.New("authz: the resource belongs to a node outside the grant")

// CheckAdminNode decides an admin permission on the resource of nodeID
// (empty: node-independent) for a request (D4): nil if s holds p there;
// ErrOtherNode if s holds p only on other nodes (callers answer 404);
// ErrDenied if s holds p nowhere or the resource is node-independent and
// the grant restricted (callers answer 403).
func (a *Authorizer) CheckAdminNode(ctx context.Context, s Subject, p permissions.Permission, nodeID string) error {
	if !adminKeySet[p] {
		return fmt.Errorf("authz: %q is not an admin permission", p)
	}
	g, err := a.AdminGrants(ctx, s)
	if err != nil {
		return err
	}
	sc := g.Nodes(p)
	switch {
	case sc.Covers(nodeID):
		return nil
	case nodeID != "" && !sc.Empty():
		return ErrOtherNode
	default:
		return ErrDenied
	}
}

// Dominates reports whether actor holds every (permission, node) target
// holds (D25): a root target needs a root actor (an API key's grants are
// never root, so a key never dominates a root admin); otherwise, for every
// admin permission, the actor's scope includes the target's. Counts or
// role names are never compared.
func Dominates(actor, target AdminGrants) bool {
	if actor.root {
		return true
	}
	if target.root {
		return false
	}
	for _, p := range adminKeys {
		if !actor.Nodes(p).Includes(target.Nodes(p)) {
			return false
		}
	}
	return true
}

// HoldsRoleGrant reports whether actor may create, change, delete, assign
// or remove a role of the stored keys perms on scope (the grant rule of
// D5): for every key of the role, its implications included, the actor
// holds it unrestricted or on every node the role covers. An unknown key
// is held by nobody.
func HoldsRoleGrant(actor AdminGrants, perms []string, scope NodeScope) bool {
	keys := make([]permissions.Permission, 0, len(perms))
	for _, k := range perms {
		p := permissions.Permission(k)
		if !adminKeySet[p] {
			return false
		}
		keys = append(keys, p)
	}
	for _, p := range permissions.Expand(keys...) {
		if !actor.Nodes(p).Includes(scope) {
			return false
		}
	}
	return true
}

// columnName is a (schema-qualified) SQL column a node filter may name.
var columnName = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*){0,2}$`)

// NodeFilterSQL returns the WHERE fragment and its arguments that keep the
// rows of a list query whose node column is in scope (D4, D27: the filter
// runs in SQL, never fetch-then-filter): TRUE for an unrestricted scope,
// FALSE for an empty one, else `column = ANY($n::text[])` with the node
// IDs as the one argument. Its placeholder is $1, or $firstPlaceholder
// when given (the number of the caller's arguments before it plus one).
// column is a constant of the caller (an identifier, optionally
// schema-qualified); anything else panics, it never comes from a request.
func NodeFilterSQL(scope NodeScope, column string, firstPlaceholder ...int) (string, []any) {
	if !columnName.MatchString(column) {
		panic(fmt.Sprintf("authz: NodeFilterSQL: invalid column %q", column))
	}
	n := 1
	if len(firstPlaceholder) > 0 {
		n = firstPlaceholder[0]
	}
	if n < 1 {
		panic("authz: NodeFilterSQL: placeholder numbers start at 1")
	}
	switch {
	case scope.All:
		return "TRUE", nil
	case len(scope.NodeIDs) == 0:
		return "FALSE", nil
	}
	return "(" + column + " = ANY($" + strconv.Itoa(n) + "::text[]))", []any{slices.Clone(scope.NodeIDs)}
}

// adminKeySet is the admin-scope catalog; adminRoleGrantable the keys a
// role may store (admin scope with admin_role in grantable_to, D1).
var (
	adminKeySet        = keySet(adminKeys)
	adminRoleGrantable = grantableToAdminRoles()
)

func keySet(keys []permissions.Permission) map[permissions.Permission]bool {
	out := make(map[permissions.Permission]bool, len(keys))
	for _, p := range keys {
		out[p] = true
	}
	return out
}

func grantableToAdminRoles() map[permissions.Permission]bool {
	out := map[permissions.Permission]bool{}
	for _, p := range adminKeys {
		if d, ok := permissions.Describe(p); ok && slices.Contains(d.GrantableTo, permissions.AdminRole) {
			out[p] = true
		}
	}
	return out
}

// GrantableToAdminRoles reports whether key may be stored in a role (D1).
func GrantableToAdminRoles(key permissions.Permission) bool { return adminRoleGrantable[key] }

// NodeScoped reports whether the admin permission p can be granted on
// single nodes (§ Permission implications, the catalog's node_scoped);
// every other admin permission is node-independent.
func NodeScoped(p permissions.Permission) bool {
	d, ok := permissions.Describe(p)
	return ok && d.Scope == permissions.AdminScope && d.NodeScoped
}

// rootAdminGrants are a root admin's grants.
func rootAdminGrants() AdminGrants { return AdminGrants{root: true} }

// flatAdminGrants are the grants of a flat grant set (a GrantSource
// without node scopes, e.g. a test fake): every admin permission of held
// unrestricted.
func flatAdminGrants(held []permissions.Permission) AdminGrants {
	g := AdminGrants{m: map[permissions.Permission]NodeScope{}}
	for _, p := range held {
		if adminKeySet[p] {
			g.m[p] = AllNodes()
		}
	}
	return g
}

// roleGrant is one held role: its stored keys and nodes (nil: all).
type roleGrant struct {
	id      string
	keys    []string
	nodeIDs []string
}

// roleGrants merges roles into the grants of D27. A stored key that is
// unknown or not grantable to roles is ignored and logged, never granted;
// a node-independent key of a node-restricted role (refused by the role
// writer, so only a foreign row) grants nothing.
func roleGrants(ctx context.Context, logger *slog.Logger, roles []roleGrant) AdminGrants {
	g := AdminGrants{m: map[permissions.Permission]NodeScope{}}
	for _, r := range roles {
		scope := AllNodes()
		if r.nodeIDs != nil {
			scope = OnNodes(r.nodeIDs...)
		}
		keys := make([]permissions.Permission, 0, len(r.keys))
		for _, k := range r.keys {
			p := permissions.Permission(k)
			if !adminRoleGrantable[p] {
				logger.WarnContext(ctx, "ignoring a stored role permission that is not a grantable admin key", "role_id", r.id, "permission", truncateKey(k))
				continue
			}
			keys = append(keys, p)
		}
		for _, p := range permissions.Expand(keys...) {
			if !adminKeySet[p] || scope.Empty() || (!scope.All && !NodeScoped(p)) {
				continue
			}
			if have, ok := g.m[p]; ok {
				g.m[p] = have.union(scope)
			} else {
				g.m[p] = scope.clone()
			}
		}
	}
	return g
}

// adminGrantsFor computes the effective admin grants of s without the
// cache, reading role rows through dbtx (a transaction re-reads under its
// own locks): root, the user's roles, or for an API key subject its
// owner's grants narrowed to the key.
func adminGrantsFor(ctx context.Context, dbtx DBTX, logger *slog.Logger, s Subject) (AdminGrants, error) {
	if !s.Authenticated() {
		return AdminGrants{}, nil
	}
	if s.Key != nil {
		base, err := adminGrantsFor(ctx, dbtx, logger, s.owner())
		if err != nil {
			return AdminGrants{}, err
		}
		return s.Key.narrowAdmin(base), nil
	}
	if s.RootAdmin {
		return rootAdminGrants(), nil
	}
	rows, err := store.New(dbtx).UserRoleGrants(ctx, s.UserID)
	if err != nil {
		return AdminGrants{}, fmt.Errorf("authz: role grants: %w", err)
	}
	roles := make([]roleGrant, 0, len(rows))
	for _, r := range rows {
		roles = append(roles, roleGrant{id: r.ID, keys: r.Permissions, nodeIDs: r.NodeIds})
	}
	return roleGrants(ctx, logger, roles), nil
}

// AdminGrantSource is a GrantSource that also yields node-scoped admin
// grants (Grants does; a flat fake does not).
type AdminGrantSource interface {
	AdminGrants(ctx context.Context, s Subject) (AdminGrants, error)
}

// AdminGrants implements AdminGrantSource. Inside a request with
// WithGrantCache the grants are read once per subject (D20).
func (g *Grants) AdminGrants(ctx context.Context, s Subject) (AdminGrants, error) {
	c := cacheFrom(ctx)
	if c != nil {
		if held, ok := c.getAdmin(s); ok {
			return held, nil
		}
	}
	held, err := adminGrantsFor(ctx, g.db, g.logger, s)
	if err != nil {
		return AdminGrants{}, err
	}
	if c != nil {
		c.putAdmin(s, held)
	}
	return held, nil
}

// AdminGrants returns the effective admin grants of s (D27): the source's
// node-scoped grants when it has them, else its flat set on the
// node-independent admin resource held unrestricted; for an API key
// subject its owner's grants narrowed to the key (apikey.go).
func (a *Authorizer) AdminGrants(ctx context.Context, s Subject) (AdminGrants, error) {
	if !s.Authenticated() {
		return AdminGrants{}, nil
	}
	owner := s
	if s.Key != nil {
		owner = s.owner()
	}
	var base AdminGrants
	if src, ok := a.grants.(AdminGrantSource); ok {
		g, err := src.AdminGrants(ctx, owner)
		if err != nil {
			return AdminGrants{}, fmt.Errorf("authz: admin grants: %w", err)
		}
		base = g
	} else {
		held, err := a.grants.Grants(ctx, owner, Admin())
		if err != nil {
			return AdminGrants{}, fmt.Errorf("authz: admin grants: %w", err)
		}
		// A flat source may withhold a key even from a root admin (the
		// permission matrix's fakes): such grants are exactly its set and
		// not root; a root admin with the whole admin catalog stays root.
		base = flatAdminGrants(held)
		if owner.RootAdmin && len(base.m) == len(adminKeys) {
			base = rootAdminGrants()
		}
	}
	if s.Key != nil {
		return s.Key.narrowAdmin(base), nil
	}
	return base, nil
}
