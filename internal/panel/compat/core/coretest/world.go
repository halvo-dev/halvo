// Package coretest is a compatible API without a panel behind it, and the
// answers that were recorded with the original panels (TASK-0617) to compare
// it with. Only tests import this package.
package coretest

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// KeyChars are the characters behind the prefix of a well-formed key.
var KeyChars = strings.Repeat("Aa0Bb1Cc2Dd3", 4)[:43]

// Settings are the settings of the API.
type Settings struct {
	Disabled bool
	Allowed  []string
	Err      error
}

// Enabled is compat.enabled.
func (s *Settings) Enabled(context.Context) (bool, error) { return !s.Disabled, s.Err }

// Origins is compat.cors_origins.
func (s *Settings) Origins(context.Context) ([]string, error) { return s.Allowed, s.Err }

// RateLimit is 240 requests for the client API and 600 for the other.
func (s *Settings) RateLimit(_ context.Context, client bool) (int, error) {
	return map[bool]int{true: 240, false: 600}[client], s.Err
}

// noKeys is a panel without keys, servers and failed keys.
type noKeys struct{}

func (noKeys) AuthenticateCompatKey(context.Context, auth.KeyRequest) (auth.APIKey, error) {
	return auth.APIKey{}, auth.ErrKeyInvalid
}
func (noKeys) Allow(context.Context, string) (bool, time.Duration, error) { return true, 0, nil }
func (noKeys) ServerID(context.Context, string) (string, bool, error)     { return "", false, nil }
func (noKeys) Get(context.Context, authz.Subject, string) (servers.Server, error) {
	return servers.Server{}, errors.New("no server")
}

// epoch is the time of the API. It is not the one of paneltest: only a test
// file may import that package (tools/attackcheck).
var epoch = time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

// Config is an API of a panel without keys, which logs nothing.
func Config(s *Settings, handlers map[string]core.HandlerFunc) core.Config {
	none := noKeys{}
	return core.Config{Logger: slog.New(slog.DiscardHandler), Clock: clock.NewManual(epoch), Settings: s, Handlers: handlers,
		Keys: none, Failures: none, Authz: authz.New(nil), Identities: none, Servers: none, Maintenance: func() bool { return false },
		PublicURL: func(context.Context) (*url.URL, error) { return url.Parse("https://panel.example.test") }}
}

// Pending is the answer of a handler whose answer a test does not look at.
func Pending(context.Context, *core.Call) (core.Reply, error) {
	return core.Reply{}, core.NotImplemented()
}

// Stubs answer every mapped route with 501.
func Stubs() map[string]core.HandlerFunc {
	handlers := map[string]core.HandlerFunc{}
	for _, r := range compat.Routes() {
		if r.Mapping != compat.NotApplicable {
			handlers[r.ID] = Pending
		}
	}
	return handlers
}

// World answers for the native services: one key of a root admin with chosen
// scopes, and one server.
type World struct {
	// Key is the key of every request, or KeyErr its refusal.
	Key    auth.APIKey
	KeyErr error
	// Asked are the requests to check a key.
	Asked []auth.KeyRequest
	// Failures are the failed keys by address, and Limit is how many of them
	// one may have.
	Failures map[string]int
	Limit    int
	// Server is the only one that there is.
	Server servers.Server
	// Client is the address of the client of a replay, if it matters.
	Client netip.Addr

	Settings *Settings
	// Config is the API in front of all this. A test may put services of a
	// whole panel into it.
	Config core.Config
}

// NewWorld returns a world whose key has no scopes yet (see Hold).
func NewWorld() *World {
	w := &World{Failures: map[string]int{}, Limit: 3, Server: servers.Server{ID: "srv_mine", OwnerID: "usr_other", InstallState: servers.InstallSkipped},
		Settings: &Settings{}}
	w.Config = Config(w.Settings, Stubs())
	w.Config.Keys, w.Config.Failures, w.Config.Identities, w.Config.Servers = w, w, w, w
	return w
}

// AuthenticateCompatKey admits Key on the routes of its kind.
func (w *World) AuthenticateCompatKey(_ context.Context, in auth.KeyRequest) (auth.APIKey, error) {
	w.Asked = append(w.Asked, in)
	if w.KeyErr != nil {
		return auth.APIKey{}, w.KeyErr
	}
	return w.Key, auth.AdmitKey(in.Class, w.Key.Kind)
}

// Allow counts a failed key.
func (w *World) Allow(_ context.Context, subject string) (bool, time.Duration, error) {
	w.Failures[subject]++
	return w.Failures[subject] <= w.Limit, 20 * time.Second, nil
}

// ServerID is the reference with the prefix of a native ID, for each but
// "unknown".
func (w *World) ServerID(_ context.Context, reference string) (string, bool, error) {
	return "srv_" + reference, reference != "unknown", nil
}

// Get returns Server.
func (w *World) Get(_ context.Context, _ authz.Subject, id string) (servers.Server, error) {
	if id != w.Server.ID {
		return servers.Server{}, problem.New(apierrors.NotFound, "")
	}
	return w.Server, nil
}

// Hold makes the key one of the kind with the scopes.
func (w *World) Hold(kind auth.KeyKind, scopes ...permissions.Permission) {
	list := []string{}
	for _, s := range scopes {
		list = append(list, string(s))
	}
	w.Key = auth.APIKey{ID: "key_1", Kind: kind, User: auth.User{ID: "usr_root", RootAdmin: true}, Scopes: list, AuthVersion: 1}
}

// Without returns every permission of a scope that does not include one of
// excluded.
func Without(scope permissions.Scope, excluded ...permissions.Permission) []permissions.Permission {
	var out []permissions.Permission
	for _, q := range permissions.All() {
		d, ok := permissions.Describe(q)
		if ok && d.Scope == scope && !slices.ContainsFunc(excluded, func(p permissions.Permission) bool { return slices.Contains(permissions.Expand(q), p) }) {
			out = append(out, q)
		}
	}
	return out
}

// Recorder accepts the deadlines of httpserver.REST.
type Recorder struct{ *httptest.ResponseRecorder }

// NewRecorder returns an empty one.
func NewRecorder() *Recorder { return &Recorder{ResponseRecorder: httptest.NewRecorder()} }

// SetReadDeadline does nothing.
func (Recorder) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline does nothing.
func (Recorder) SetWriteDeadline(time.Time) error { return nil }
