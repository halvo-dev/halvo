package authz

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// DBTX is a pool or a transaction (the sqlc store interface).
type DBTX = db.DBTX

// Grants is the M3 grant model (SPEC-0005 D15) with the M5 admin roles
// (SPEC-0010 D27, admingrants.go): a root admin holds every permission of
// the resource's scope; a role holder the admin permissions of their roles
// on the admin resource's node; an owner every server.* permission;
// a subuser its stored set ∩ the keys grantable to subusers, plus the
// implicit server.details.read. On a suspended server non-root subjects
// hold only server.details.read; on a server in any deletion state nobody
// holds any server.* permission, root admins included (D55). Nobody else
// holds anything. A stored key that is unknown or not grantable (a key
// removed from the catalog later) is ignored and logged, never granted.
type Grants struct {
	db     DBTX
	logger *slog.Logger
}

// NewGrants returns the grant model reading subuser rows through db.
func NewGrants(db DBTX) *Grants { return &Grants{db: db, logger: slog.Default()} }

// WithLogger sets the logger of ignored stored keys and returns g.
func (g *Grants) WithLogger(l *slog.Logger) *Grants {
	if l != nil {
		g.logger = l
	}
	return g
}

// Grants implements GrantSource. Inside a request with WithGrantCache the
// set is read once per (subject, resource) (D20).
func (g *Grants) Grants(ctx context.Context, s Subject, r Resource) ([]permissions.Permission, error) {
	c := cacheFrom(ctx)
	if c != nil {
		if held, ok := c.get(s, r); ok {
			return held, nil
		}
	}
	held, err := grantsFor(ctx, g.db, g.logger, s, r)
	if err != nil {
		return nil, err
	}
	if c != nil {
		c.put(s, r, held)
	}
	return held, nil
}

// Catalog sets of the grant model, computed once from gen/permissions.
var (
	serverKeys       = scopeKeys(permissions.ServerScope)
	adminKeys        = scopeKeys(permissions.AdminScope)
	subuserGrantable = grantableToSubusers()
)

func scopeKeys(scope permissions.Scope) []permissions.Permission {
	var out []permissions.Permission
	for _, p := range permissions.All() {
		if d, ok := permissions.Describe(p); ok && d.Scope == scope {
			out = append(out, p)
		}
	}
	return out
}

// grantableToSubusers is the set a subuser row may store: server-scope keys
// with subuser in grantable_to, without the implicit server.details.read
// (it is never stored, D15).
func grantableToSubusers() map[permissions.Permission]bool {
	out := map[permissions.Permission]bool{}
	for _, p := range permissions.All() {
		d, ok := permissions.Describe(p)
		if ok && d.Scope == permissions.ServerScope && p != permissions.ServerDetailsRead && slices.Contains(d.GrantableTo, permissions.Subuser) {
			out[p] = true
		}
	}
	return out
}

// GrantableToSubusers reports whether key may be stored on a subuser row.
func GrantableToSubusers(key permissions.Permission) bool { return subuserGrantable[key] }

// grantsFor computes the grant set without the cache, reading the subuser
// row through dbtx (a transaction re-reads under its own locks).
func grantsFor(ctx context.Context, dbtx DBTX, logger *slog.Logger, s Subject, r Resource) ([]permissions.Permission, error) {
	if !s.Authenticated() {
		return nil, nil
	}
	if s.Key != nil {
		// An API key subject (apikey.go): its owner's grants narrowed to
		// the key, also for the callers that compute a set directly (the
		// granting rule of Subusers, D16).
		base, err := grantsFor(ctx, dbtx, logger, s.owner(), r)
		if err != nil {
			return nil, err
		}
		return s.Key.narrow(r.Scope, base), nil
	}
	switch r.Scope {
	case permissions.AdminScope:
		// SPEC-0010 D4, D27: root, or the user's roles per (permission,
		// NodeScope); the set on the resource's node (node-independent:
		// unrestricted grants only).
		g, err := adminGrantsFor(ctx, dbtx, logger, s)
		if err != nil {
			return nil, err
		}
		return g.on(r.NodeID), nil
	case permissions.ServerScope:
	default:
		return nil, nil
	}
	if r.Deleting || r.ServerID == "" {
		return nil, nil
	}
	if s.RootAdmin {
		return slices.Clone(serverKeys), nil
	}
	if r.OwnerID != "" && r.OwnerID == s.UserID {
		if r.Suspended {
			return []permissions.Permission{permissions.ServerDetailsRead}, nil
		}
		return slices.Clone(serverKeys), nil
	}
	stored, err := store.New(dbtx).SubuserGrant(ctx, store.SubuserGrantParams{ServerID: r.ServerID, UserID: s.UserID})
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("authz: subuser grant: %w", err)
	}
	if r.Suspended {
		return []permissions.Permission{permissions.ServerDetailsRead}, nil
	}
	return subuserSet(ctx, logger, r.ServerID, stored), nil
}

// subuserSet is stored ∩ grantable plus server.details.read, in catalog
// order. Ignored keys are logged with the server, never the user's email.
func subuserSet(ctx context.Context, logger *slog.Logger, serverID string, stored []string) []permissions.Permission {
	have := map[permissions.Permission]bool{permissions.ServerDetailsRead: true}
	for _, k := range stored {
		p := permissions.Permission(k)
		if !subuserGrantable[p] {
			logger.WarnContext(ctx, "ignoring a stored subuser permission that is not a grantable catalog key", "server_id", serverID, "permission", truncateKey(k))
			continue
		}
		have[p] = true
	}
	out := make([]permissions.Permission, 0, len(have))
	for _, p := range serverKeys {
		if have[p] {
			out = append(out, p)
		}
	}
	return out
}

// truncateKey bounds a stored key before it is logged.
func truncateKey(k string) string {
	if len(k) > 64 {
		return k[:64]
	}
	return k
}

// Per-request grant cache (D20).

type cacheKey struct {
	s Subject
	r Resource
}

type grantCache struct {
	mu    sync.Mutex
	m     map[cacheKey][]permissions.Permission
	admin map[Subject]AdminGrants
}

type cacheCtxKey struct{}

// WithGrantCache installs the per-request cache of D20: Grants reads each
// (subject, resource) once per request. A subuser change through Subusers
// drops the entries of its server, so the request's own re-checks read the
// new state. The HTTP middleware installs it for every request; the cache
// never outlives the request's context.
func WithGrantCache(ctx context.Context) context.Context {
	if cacheFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, cacheCtxKey{}, &grantCache{m: map[cacheKey][]permissions.Permission{}, admin: map[Subject]AdminGrants{}})
}

// WithoutGrantCache returns ctx without the request's grant cache: every
// grant read through it goes to its source (a locked transaction re-reads
// the committed grants under its own locks). Unlike WithGrantCache, which
// keeps an existing cache, it never reuses one (TASK-0228, PANEL-03);
// cancellation, deadline and every other value of ctx stay.
func WithoutGrantCache(ctx context.Context) context.Context {
	if cacheFrom(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, cacheCtxKey{}, (*grantCache)(nil))
}

func cacheFrom(ctx context.Context) *grantCache {
	c, _ := ctx.Value(cacheCtxKey{}).(*grantCache)
	return c
}

func (c *grantCache) get(s Subject, r Resource) ([]permissions.Permission, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.m[cacheKey{s, r}]
	return slices.Clone(held), ok
}

func (c *grantCache) put(s Subject, r Resource, held []permissions.Permission) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[cacheKey{s, r}] = slices.Clone(held)
}

func (c *grantCache) getAdmin(s Subject) (AdminGrants, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.admin[s]
	return held.clone(), ok
}

func (c *grantCache) putAdmin(s Subject, held AdminGrants) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.admin[s] = held.clone()
}

// invalidateAdmin drops every cached admin grant of ctx's cache: a role
// change through Roles may change any holder's grants, the actor's own
// included, so the request's own re-checks read the new state.
func invalidateAdmin(ctx context.Context) {
	c := cacheFrom(ctx)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.admin)
	for k := range c.m {
		if k.r.Scope == permissions.AdminScope {
			delete(c.m, k)
		}
	}
}

// invalidateServer drops every cached set of serverID in ctx's cache.
func invalidateServer(ctx context.Context, serverID string) {
	c := cacheFrom(ctx)
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if k.r.ServerID == serverID {
			delete(c.m, k)
		}
	}
}
