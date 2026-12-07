// Package nodescope applies the node-scoped admin grants of SPEC-0010 D4
// and D27 (TASK-0092) to the admin callers of the panel modules (infra,
// servers, backups, databases, activity): one decision shape for every
// node-bound admin resource and one list filter.
//
// A node-bound resource (a node, its servers and their backups, databases
// and allocations) is decided on its node: a subject that holds the
// permission on no node is 403 (ErrDenied) before the resource is looked
// up, so a non-admin learns nothing about existence; a subject that holds
// it on other nodes only is 404 (ErrOtherNode, P-PERM-04), like a resource
// that does not exist. Lists keep only the rows of the permitted nodes in
// SQL (authz.NodeFilterSQL), never fetch-then-filter.
package nodescope

import (
	"context"
	"errors"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
)

// Errors of the decisions; callers map them to their module's problems.
var (
	// ErrDenied: the subject holds the permission on no node (403).
	ErrDenied = authz.ErrDenied
	// ErrOtherNode: the resource is on a node outside the grant (404).
	ErrOtherNode = authz.ErrOtherNode
)

// Scope returns the nodes on which s holds the admin permission p;
// ErrDenied if none.
func Scope(ctx context.Context, a *authz.Authorizer, s authz.Subject, p permissions.Permission) (authz.NodeScope, error) {
	if a == nil {
		return authz.NodeScope{}, errors.New("nodescope: no authorizer")
	}
	g, err := a.AdminGrants(ctx, s)
	if err != nil {
		return authz.NodeScope{}, err
	}
	sc := g.Nodes(p)
	if sc.Empty() {
		return authz.NodeScope{}, ErrDenied
	}
	return sc, nil
}

// Check decides p on the node-bound resource whose node node returns
// (called only for a node-restricted grant; its error, such as the
// module's not-found, passes through): nil, ErrDenied or ErrOtherNode.
func Check(ctx context.Context, a *authz.Authorizer, s authz.Subject, p permissions.Permission, node func(context.Context) (string, error)) error {
	sc, err := Scope(ctx, a, s, p)
	if err != nil || sc.All {
		return err
	}
	id, err := node(ctx)
	if err != nil {
		return err
	}
	// The decision itself is authz's (TASK-0091): nil, ErrOtherNode for a
	// node outside the grant, ErrDenied for a node-independent resource.
	return a.CheckAdminNode(ctx, s, p, id)
}

// CheckNode is Check for a resource whose node is known.
func CheckNode(ctx context.Context, a *authz.Authorizer, s authz.Subject, p permissions.Permission, nodeID string) error {
	return Check(ctx, a, s, p, func(context.Context) (string, error) { return nodeID, nil })
}

// Independent decides p on a node-independent admin resource (users,
// roles, eggs, settings, backup targets, database hosts, webhooks, API
// keys; D4): only an unrestricted grant covers it (ErrDenied otherwise).
func Independent(ctx context.Context, a *authz.Authorizer, s authz.Subject, p permissions.Permission) error {
	if a == nil {
		return errors.New("nodescope: no authorizer")
	}
	err := a.CheckAdminNode(ctx, s, p, "")
	if errors.Is(err, ErrOtherNode) {
		return ErrDenied
	}
	return err
}

// Held decides p before its resource is known: a node-scoped permission
// (catalog node_scoped) must be held on at least one node, a
// node-independent one unrestricted; ErrDenied otherwise. A caller that
// passes must still decide the resource's own node (Check, CheckNode) or
// filter its list (Scope).
func Held(ctx context.Context, a *authz.Authorizer, s authz.Subject, p permissions.Permission) error {
	if authz.NodeScoped(p) {
		_, err := Scope(ctx, a, s, p)
		return err
	}
	return Independent(ctx, a, s, p)
}
