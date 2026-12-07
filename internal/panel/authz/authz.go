// Package authz is the only authorization decision point of the panel
// (S-01, P-PERM-01/03/04, 01 §7). Permissions come only from
// contracts/permissions.yaml (gen/permissions). It is a security-critical
// path (S-16).
//
// M1 grants: a root admin has every permission; a server owner has every
// server.* permission on their own server; nobody else has any. The grant
// set comes from a GrantSource so tests can inject fake grant sets.
//
// M3 grants (Grants, SPEC-0005 D15): root admins, owners and subusers
// (stored ∩ grantable keys plus the implicit server.details.read), with the
// suspension and deletion rules; memoized per request (WithGrantCache, D20).
// Subusers is the only writer of subuser rows and enforces the granting
// rule (D16), the limits (D18, D52) and the S-03 revocation (D19).
//
// M5 admin roles (SPEC-0010 D1–D6, D27, D30; admingrants.go, roles.go):
// non-root users hold admin permissions through roles, per (permission,
// NodeScope) with the catalog implications expanded; Roles is the only
// writer of roles and assignments and enforces the grant rule (D5), the
// limits (D1, D24) and the S-03 revocation (D6).
package authz

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/halvo/halvo/gen/permissions"
)

// ErrDenied is returned when the subject lacks the permission.
var ErrDenied = errors.New("authz: permission denied")

// Subject is the caller of a request. The zero Subject is anonymous.
// Key is set for a request authenticated by an API key (apikey.go); such
// a subject never has RootAdmin.
type Subject struct {
	UserID    string
	RootAdmin bool
	Key       *KeyGrant
}

// Authenticated reports whether s is a logged-in user.
func (s Subject) Authenticated() bool { return s.UserID != "" }

// Resource is what a permission is checked against. Suspended and
// Deleting carry the server state of the M3 grant model (SPEC-0005 D15);
// the zero state is a normal server. NodeID is the node an admin resource
// belongs to (SPEC-0010 D4, D27): the node itself, its servers, their
// backups, databases and allocations; empty is node-independent (users,
// roles, eggs, settings, …), which only an unrestricted grant covers.
type Resource struct {
	Scope     permissions.Scope
	ServerID  string
	OwnerID   string
	Suspended bool
	Deleting  bool // any deletion state
	NodeID    string
}

// Admin is the node-independent resource of admin.* permissions: only a
// root admin or an unrestricted role grant covers it (SPEC-0010 D4).
func Admin() Resource { return Resource{Scope: permissions.AdminScope} }

// AdminNode is the admin resource that belongs to nodeID (SPEC-0010 D4,
// D27): a node-restricted role covers it when the role's nodes include
// nodeID. An empty nodeID is Admin().
func AdminNode(nodeID string) Resource {
	return Resource{Scope: permissions.AdminScope, NodeID: nodeID}
}

// Server is the resource of server.* permissions on one server.
func Server(serverID, ownerID string) Resource {
	return Resource{Scope: permissions.ServerScope, ServerID: serverID, OwnerID: ownerID}
}

// ServerState is Server with the state of D15: a suspended server grants
// non-root subjects only server.details.read, a server in any deletion
// state grants nobody any server.* permission (SPEC-0005 D15, D55).
func ServerState(serverID, ownerID string, suspended, deleting bool) Resource {
	return Resource{Scope: permissions.ServerScope, ServerID: serverID, OwnerID: ownerID, Suspended: suspended, Deleting: deleting}
}

// GrantSource returns the permissions a subject holds on a resource.
type GrantSource interface {
	Grants(ctx context.Context, s Subject, r Resource) ([]permissions.Permission, error)
}

// M1Grants is the M1 grant model.
type M1Grants struct{}

// Grants implements GrantSource.
func (g M1Grants) Grants(ctx context.Context, s Subject, r Resource) ([]permissions.Permission, error) {
	if !s.Authenticated() {
		return nil, nil
	}
	if s.Key != nil {
		base, err := g.Grants(ctx, s.owner(), r)
		return s.Key.narrow(r.Scope, base), err
	}
	if s.RootAdmin {
		return permissions.All(), nil
	}
	if r.Scope == permissions.ServerScope && r.OwnerID != "" && r.OwnerID == s.UserID {
		var out []permissions.Permission
		for _, p := range permissions.All() {
			if d, ok := permissions.Describe(p); ok && d.Scope == permissions.ServerScope {
				out = append(out, p)
			}
		}
		return out, nil
	}
	return nil, nil
}

// Authorizer decides with one GrantSource.
type Authorizer struct {
	grants GrantSource
}

// New returns an Authorizer; a nil source uses M1Grants.
func New(grants GrantSource) *Authorizer {
	if grants == nil {
		grants = M1Grants{}
	}
	return &Authorizer{grants: grants}
}

// Check returns nil if s holds p on r, ErrDenied if not, and another error
// if the check itself failed (fail closed). p must be a catalog permission
// of r's scope.
func (a *Authorizer) Check(ctx context.Context, s Subject, p permissions.Permission, r Resource) error {
	d, ok := permissions.Describe(p)
	if !ok {
		return fmt.Errorf("authz: unknown permission %q", p)
	}
	if d.Scope != r.Scope {
		return fmt.Errorf("authz: permission %q needs a %s resource, got %q", p, d.Scope, r.Scope)
	}
	if !s.Authenticated() {
		return ErrDenied
	}
	held, err := a.held(ctx, s, r)
	if err != nil {
		return fmt.Errorf("authz: grants: %w", err)
	}
	if !slices.Contains(held, p) {
		return ErrDenied
	}
	return nil
}

// held returns the grants of s on r: the source's set, and for an API key
// subject its owner's set narrowed to the key (apikey.go), so every
// GrantSource (fakes included) yields the key's grants.
func (a *Authorizer) held(ctx context.Context, s Subject, r Resource) ([]permissions.Permission, error) {
	if s.Key == nil {
		return a.grants.Grants(ctx, s, r)
	}
	base, err := a.grants.Grants(ctx, s.owner(), r)
	if err != nil {
		return nil, err
	}
	return s.Key.narrow(r.Scope, base), nil
}

// Has is Check reduced to allowed or not; errors count as denied.
func (a *Authorizer) Has(ctx context.Context, s Subject, p permissions.Permission, r Resource) bool {
	return a.Check(ctx, s, p, r) == nil
}

type subjectKey struct{}

// WithSubject stores the authenticated subject in ctx.
func WithSubject(ctx context.Context, s Subject) context.Context {
	return context.WithValue(ctx, subjectKey{}, s)
}

// SubjectFrom returns the subject of ctx (anonymous if none).
func SubjectFrom(ctx context.Context) Subject {
	s, _ := ctx.Value(subjectKey{}).(Subject)
	return s
}

// Client is the network origin of an authenticated request, the IP and
// User-Agent of user-actor activity events (SPEC-0008 D1, D4).
type Client struct {
	IP        netip.Addr
	UserAgent string
}

type clientKey struct{}

// WithClient stores the request's origin in ctx (RequireSession).
func WithClient(ctx context.Context, c Client) context.Context {
	return context.WithValue(ctx, clientKey{}, c)
}

// ClientFrom returns the request's origin of ctx (zero if none).
func ClientFrom(ctx context.Context) Client {
	c, _ := ctx.Value(clientKey{}).(Client)
	return c
}
