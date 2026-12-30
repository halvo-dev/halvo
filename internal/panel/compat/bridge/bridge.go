// Package bridge is the WebSocket of the console of a server for clients of
// Pterodactyl and Pelican (SPEC-0016 D28, D29). It speaks the event protocol
// of their daemon with the client and the native console protocol
// (contracts/ws) with the node. The client never gets a token of the node: it
// opens the bridge with a ticket, and the panel issues the console token for
// the user of the key itself.
//
// Nothing here decides about a permission. Every message of the client goes to
// the native service, which checks it with the grants of that moment, and
// while a connection is open the bridge asks again whether the key and the
// permission to read the console are still there (S-03).
package bridge

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Path is where the bridge answers; the UUID of the server follows.
const Path = "/compat/ws/servers/"

// Keys gives the key behind a ticket as it is now, after the checks of a
// request with it: *auth.Service.
type Keys interface {
	AdmitCompatKey(ctx context.Context, keyID, userID string, in auth.KeyRequest) (auth.APIKey, error)
}

// Servers are the native operations of a connection: *servers.Service.
type Servers interface {
	Get(ctx context.Context, subject authz.Subject, id string) (servers.Server, error)
	IssueConsoleToken(ctx context.Context, subject authz.Subject, serverID string) (servers.ConsoleToken, error)
	SendConsole(ctx context.Context, subject authz.Subject, serverID, line string, key *string) error
	Power(ctx context.Context, subject authz.Subject, serverID, action string) (string, error)
}

// Nodes opens the console of a server on its node: *datapath.Client.
type Nodes interface {
	Console(ctx context.Context, subject authz.Subject, nodeID, serverID, origin string) (*websocket.Conn, error)
}

// Authorizer is *authz.Authorizer.
type Authorizer interface {
	Check(ctx context.Context, subject authz.Subject, p permissions.Permission, r authz.Resource) error
}

// Settings are the settings of the bridge (D37).
type Settings interface {
	// Open reports whether the compatible API and its WebSocket are on.
	Open(ctx context.Context) (bool, error)
	// Origins are the browser origins that may use the API.
	Origins(ctx context.Context) ([]string, error)
}

// Config are the dependencies of a Bridge.
type Config struct {
	Logger    *slog.Logger
	Clock     clock.Clock
	Tickets   Tickets
	Keys      Keys
	CheckKey  func(ctx context.Context, key auth.APIKey) error // core.KeyCheck
	Servers   Servers
	Nodes     Nodes
	Authz     Authorizer
	Settings  Settings
	PublicURL func(ctx context.Context) (*url.URL, error)
	// Maintenance reports whether the panel is updating itself. Then nothing
	// is opened and no action is carried out; an open console stays.
	Maintenance func() bool
}

// Bridge answers Path.
type Bridge struct {
	Config
	watch      *core.Watch
	lobby      *lobby
	sockets    *sockets
	handshakes *handshakes
}

// New returns a Bridge.
func New(cfg Config) (*Bridge, error) {
	if cfg.Logger == nil || cfg.Clock == nil || cfg.Tickets == nil || cfg.Keys == nil || cfg.CheckKey == nil || cfg.Servers == nil ||
		cfg.Nodes == nil || cfg.Authz == nil || cfg.Settings == nil || cfg.PublicURL == nil || cfg.Maintenance == nil {
		return nil, errors.New("compat: the bridge misses a dependency")
	}
	return &Bridge{
		Config: cfg, watch: core.NewWatch(cfg.Logger, cfg.CheckKey), lobby: newLobby(), sockets: newSockets(), handshakes: newHandshakes(),
	}, nil
}

// ServeHTTP upgrades a request to a WebSocket and serves it until it ends. A
// path that names no server ID and a panel without the bridge have the same
// answer. Whether the server exists shows only to a client with a ticket.
func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reference, _ := strings.CutPrefix(r.URL.Path, Path)
	server, ok := identity.Native(ids.Server, reference)
	if !ok || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	open, err := b.Settings.Open(ctx)
	if err == nil && !open {
		http.NotFound(w, r)
		return
	}
	if b.Maintenance() {
		core.ServeUpdating(w)
		return
	}
	allowed := false
	if err == nil {
		allowed, err = b.allowsOrigin(ctx, r)
	}
	switch {
	case err != nil:
		b.Logger.LogAttrs(ctx, slog.LevelError, "compat console not opened", slog.String("error", err.Error()))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	case !allowed:
		http.Error(w, string(apierrors.CrossOriginRejected), http.StatusForbidden)
		return
	}
	client := auth.Client{IP: authhttp.ClientIP(r), UserAgent: r.UserAgent()}
	visit, ok := b.lobby.enter(client.IP)
	if !ok {
		w.Header().Set("Retry-After", "5")
		http.Error(w, string(apierrors.RateLimited), http.StatusTooManyRequests)
		return
	}
	defer visit.leave()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // allowsOrigin decided: programs may send any origin (D28)
		CompressionMode:    websocket.CompressionDisabled,
	})
	if err != nil {
		return // Accept has answered
	}
	conn.SetReadLimit(maxFrame)
	newSession(ctx, b, conn, server, client, visit).run()
}

// allowsOrigin is the check of D28: the ticket replaces the one of the other
// panels, because a program sends no origin or any. A browser cannot choose
// its origin; it must be one of compat.cors_origins, or the panel itself.
func (b *Bridge) allowsOrigin(ctx context.Context, r *http.Request) (bool, error) {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true, nil
	}
	if !isBrowser(r.Header) {
		return true, nil
	}
	if len(origins) > 1 {
		return false, nil
	}
	own, err := b.origin(ctx)
	if err != nil {
		return false, err
	}
	if origins[0] == own {
		return true, nil
	}
	listed, err := b.Settings.Origins(ctx)
	return slices.Contains(listed, origins[0]), err
}

// isBrowser recognizes a browser by what a page cannot change: the headers
// that name the kind of the request, and the start of the user agent.
func isBrowser(h http.Header) bool {
	return h.Get("Sec-Fetch-Mode") != "" || h.Get("Sec-Fetch-Site") != "" || strings.HasPrefix(h.Get("User-Agent"), "Mozilla/")
}

// origin is the origin of the panel, the only one that a node takes.
func (b *Bridge) origin(ctx context.Context) (string, error) {
	u, err := b.PublicURL(ctx)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}

// errRevoked ends a connection whose user may not read the console any more.
var errRevoked = errors.New("compat: the access to the console ended")

// access returns the server if the subject may read its console now, or
// errRevoked.
func (b *Bridge) access(ctx context.Context, subject authz.Subject, serverID string) (servers.Server, error) {
	open, err := b.Settings.Open(ctx)
	if err != nil {
		return servers.Server{}, err
	}
	if !open {
		return servers.Server{}, errRevoked
	}
	server, err := b.Servers.Get(ctx, subject, serverID)
	if err != nil {
		if problem.CodeOf(err) == apierrors.NotFound {
			err = errRevoked
		}
		return servers.Server{}, err
	}
	err = b.Authz.Check(ctx, subject, permissions.ServerConsoleRead,
		authz.ServerState(server.ID, server.OwnerID, server.SuspendedAt != nil, server.DeletionState != nil))
	if errors.Is(err, authz.ErrDenied) {
		err = errRevoked
	}
	return server, err
}

// remaining is the time from now to at.
func (b *Bridge) remaining(at time.Time) time.Duration { return at.Sub(b.Clock.Now()) }
