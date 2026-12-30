package core

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/connlimit"
)

// Keys checks a key (D5 to D11): *auth.Service.
type Keys interface {
	AuthenticateCompatKey(ctx context.Context, in auth.KeyRequest) (auth.APIKey, error)
}

// Failures counts the failed keys of one address, never those of all (S-09).
type Failures interface {
	Allow(ctx context.Context, subject string) (ok bool, retry time.Duration, err error)
}

// Servers finds the server that a client route names: *servers.Service, which
// shows a subject only what it may see.
type Servers interface {
	Get(ctx context.Context, subject authz.Subject, id string) (servers.Server, error)
}

// Identities translates the {server} of a client route into a native ID. ok
// is false for one that no server has or ever had.
type Identities interface {
	ServerID(ctx context.Context, reference string) (id string, ok bool, err error)
}

// Limits of requests with a key that does not work (D9): per address, or per
// /64 network with IPv6, and minute.
const (
	FailuresClass  = "compat.auth_failed.ip"
	FailuresPerIP  = 60
	FailuresWindow = time.Minute
)

// maintenanceRetryAfter is the Retry-After while the panel updates itself, as
// natively.
const maintenanceRetryAfter = 30 * time.Second

// Updating refuses a call while the panel updates itself.
func Updating() *problem.Error {
	p := problem.New(apierrors.Maintenance, "")
	p.RetryAfter = maintenanceRetryAfter
	return p
}

var errUnauthenticated = problem.New(apierrors.TokenInvalid, "")

// refuseKey is the answer to a key that does not work. Beyond the limit of the
// address it says so; a key that works is never refused for its address.
func (a *API) refuseKey(ctx context.Context, ip netip.Addr) error {
	ok, retry, err := a.cfg.Failures.Allow(ctx, addressSubject(ip))
	switch {
	case err != nil:
		return err
	case !ok:
		return problem.RateLimited(retry)
	}
	return errUnauthenticated
}

// addressSubject is the subject of a limit per address: the address with IPv4,
// its /64 network with IPv6.
func addressSubject(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		network, _ := ip.Prefix(64)
		return network.String()
	}
	return ip.String()
}

// authenticate checks the key of a request on route: the lookup by its
// identifier and the comparison of the hash, the address, the expiry, the
// owner, the request limit that the key shares with its native requests, its
// kind and the second factor of its owner, in this order (D5 to D11). With a
// key that works the connection stays until the request ends (TASK-0738).
func (a *API) authenticate(ctx context.Context, w http.ResponseWriter, r *http.Request, presented Presented, route *compat.Route) (auth.APIKey, error) {
	client := auth.Client{IP: authhttp.ClientIP(r), UserAgent: r.UserAgent()}
	class, wrongKind := permissions.ClassApplication, compat.ConditionAccountKeyOnApplication
	if isClientRoute(route) {
		class, wrongKind = permissions.ClassClient, compat.ConditionApplicationKeyOnClient
	}
	key, err := a.cfg.Keys.AuthenticateCompatKey(ctx, auth.KeyRequest{
		Presented: presented.Key, Client: client, Class: class, CreatorAllowed: a.creatorAllowed,
	})
	switch problem.CodeOf(err) {
	case apierrors.TokenInvalid:
		return auth.APIKey{}, a.refuseKey(ctx, client.IP)
	case apierrors.ApiKeyNotAllowed:
		return auth.APIKey{}, Fail(err, wrongKind, compat.ErrorValues{})
	case apierrors.ApiKeyIpDenied:
		return auth.APIKey{}, Fail(err, "", compat.ErrorValues{IP: client.IP.Unmap().String()})
	case apierrors.RateLimited:
		// Only here the count is known: a key over its limit has nothing left.
		w.Header().Set("X-RateLimit-Remaining", "0")
		if limit := a.showLimit(ctx, w, route); limit != nil {
			return auth.APIKey{}, limit
		}
	}
	if err == nil && !connlimit.KeepForUser(ctx, key.User.ID) {
		panic(http.ErrAbortHandler) // the connection is closed: change nothing
	}
	return key, err
}

// creatorAllowed reports whether the creator of an application key may still
// have one: without admin.api_keys.manage the key ends (D7).
func (a *API) creatorAllowed(ctx context.Context, creator auth.User) (bool, error) {
	err := a.cfg.Authz.Check(ctx, authz.Subject{UserID: creator.ID, RootAdmin: creator.RootAdmin}, permissions.AdminApiKeysManage, authz.Admin())
	if errors.Is(err, authz.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

// showLimit tells the requests per minute of a key on route.
func (a *API) showLimit(ctx context.Context, w http.ResponseWriter, route *compat.Route) error {
	limit, err := a.cfg.Settings.RateLimit(ctx, isClientRoute(route))
	if err != nil {
		return err
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
	return nil
}

func isClientRoute(route *compat.Route) bool { return strings.HasPrefix(route.Path, clientPrefix) }

// subjectOf is the subject of a key: its scopes within what its owner holds.
func subjectOf(key auth.APIKey) authz.Subject {
	kind := authz.AccountKey
	if key.Kind == auth.KeyApplication {
		kind = authz.ApplicationKey
	}
	return authz.NewKeySubject(key.User.ID, key.ID, kind, key.Scopes, key.User.RootAdmin)
}

// serverParam is the parameter of a client route that names a server.
const serverParam = "server"

// filtered are the client routes that have a server permission and no server:
// their handler lists only the servers that pass authz.Check for it.
var filtered = map[string]bool{"C01": true}

// stateless are the client routes that answer in every state of the server.
var stateless = map[string]bool{"C18": true}

// checkable refuses a route whose permissions nothing would check.
func checkable(route *compat.Route) error {
	named := strings.Contains(route.Path, "/{"+serverParam+"}")
	for _, p := range permissionsOf(route) {
		d, ok := permissions.Describe(p)
		switch {
		case !ok:
			return errors.New("compat: route " + route.ID + ": unknown permission " + string(p))
		case !isClientRoute(route) && d.Scope != permissions.AdminScope,
			isClientRoute(route) && d.Scope != permissions.ServerScope,
			isClientRoute(route) && !named && !filtered[route.ID]:
			return errors.New("compat: route " + route.ID + ": nothing checks " + string(p))
		}
	}
	return nil
}

func permissionsOf(route *compat.Route) []permissions.Permission {
	all := append([]permissions.Permission(nil), route.Permissions...)
	for _, c := range route.Conditional {
		all = append(all, c.Permission)
	}
	return all
}

// authorize looks up the server of a client route and checks the permissions
// of the route, for the upstream 403 before anything happens (D8). The native
// service checks every changed field again.
func (a *API) authorize(ctx context.Context, call *Call) error {
	route := call.Route
	if reference, ok := call.Params[serverParam]; ok && isClientRoute(route) {
		server, err := a.server(ctx, call.Subject, reference)
		if err != nil {
			return err
		}
		if !stateless[route.ID] {
			if err := serverState(server); err != nil {
				return err
			}
		}
		call.Server = &server
	}
	if filtered[route.ID] {
		return nil
	}
	for _, p := range route.Permissions {
		if err := call.Require(ctx, p); err != nil {
			return err
		}
	}
	if len(route.Permissions) > 0 || len(route.Conditional) == 0 {
		return nil
	}
	// The request decides which permission it needs. A key without any of them
	// is refused before the request is read.
	var err error
	for _, c := range route.Conditional {
		if err = call.Require(ctx, c.Permission); err == nil {
			return nil
		}
	}
	return err
}

// server finds the server of a client route. One that does not exist and one
// that the subject may not see have the same answer (T-A07).
func (a *API) server(ctx context.Context, subject authz.Subject, reference string) (servers.Server, error) {
	missing := fail(apierrors.NotFound, compat.ConditionServerNotAccessible, compat.ErrorValues{})
	id, ok, err := a.cfg.Identities.ServerID(ctx, reference)
	if err != nil {
		return servers.Server{}, err
	}
	if !ok {
		return servers.Server{}, missing
	}
	server, err := a.cfg.Servers.Get(ctx, subject, id)
	if problem.CodeOf(err) == apierrors.NotFound {
		return servers.Server{}, missing
	}
	return server, err
}

// serverState refuses a server in one of the states in which the other panels
// answer nothing but its details, in their order.
func serverState(s servers.Server) error {
	switch {
	case s.SuspendedAt != nil:
		return problem.New(apierrors.ServerSuspended, "")
	case s.NodeMaintenance:
		return problem.New(apierrors.NodeMaintenance, "")
	case s.InstallState == servers.InstallPending, s.InstallState == servers.InstallRunning, s.InstallState == servers.InstallFailed:
		return problem.New(apierrors.ServerInstalling, "")
	case s.RestoreState != nil && *s.RestoreState != "failed": // a failed one stays stored until the next restore
		return problem.New(apierrors.ServerRestoring, "")
	case s.Transferring:
		return problem.New(apierrors.ServerTransferring, "")
	}
	return nil
}

// Require checks one permission of the key: on the server of the call, or for
// an application key on the panel, where a permission with a node scope must
// be held on at least one node.
func (c *Call) Require(ctx context.Context, p permissions.Permission) error {
	var err error
	switch {
	case !isClientRoute(c.Route):
		err = nodescope.Held(ctx, c.authz, c.Subject, p)
	case c.Server != nil:
		s := c.Server
		err = c.authz.Check(ctx, c.Subject, p, authz.ServerState(s.ID, s.OwnerID, s.SuspendedAt != nil, s.DeletionState != nil))
	default:
		err = authz.ErrDenied
	}
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "")
	}
	return err
}
