// Package compat is the API that is compatible with Pterodactyl 1.15.3 and
// Pelican 1.0.0 (SPEC-0016, TASK-0527): integrations of these panels work with
// Halvo when they get a key in the format they know.
//
// It lives at the same paths as the native API (/api/client and
// /api/application). The prefix of the key decides which of the two answers
// (D1), so a native client never meets it and a compatible key never reaches a
// native operation.
package compat

import (
	"errors"
	"maps"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/client"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
)

// Module is the compatible API of a panel.
type Module struct {
	*core.API
	client *client.Handler
}

// Config are the dependencies of the module.
type Config struct {
	Services *core.Services
	Pool     *pgxpool.Pool
	// Maintenance reports whether the panel is updating itself.
	Maintenance func() bool
}

// New builds the module over the native services.
func New(cfg Config) (*Module, error) {
	s := cfg.Services
	if s == nil || cfg.Pool == nil || s.Auth == nil || s.Authz == nil || s.Settings == nil || s.Servers == nil || s.PublicURL == nil || s.Identity == nil || s.Files == nil {
		return nil, errors.New("compat: missing dependency")
	}
	failures, err := ratelimit.New(cfg.Pool, s.Clock, core.FailuresClass, core.FailuresPerIP, core.FailuresWindow)
	if err != nil {
		return nil, err
	}
	values := core.PanelSettings{Service: s.Settings}
	console, err := bridge.New(bridge.Config{
		Logger: s.Logger, Clock: s.Clock, Tickets: bridge.Store{Pool: cfg.Pool}, Keys: s.Auth, Servers: s.Servers, Nodes: s.Files, Authz: s.Authz,
		CheckKey: core.KeyCheck(cfg.Pool, s.Auth, s.Settings, gensettings.CompatWebsocketEnabled),
		Settings: bridge.PanelSettings{PanelSettings: values}, PublicURL: s.PublicURL, Maintenance: cfg.Maintenance,
	})
	if err != nil {
		return nil, err
	}
	m := &Module{client: client.New(s, console, cfg.Maintenance)}
	handlers := m.client.Routes()
	maps.Copy(handlers, application.New(s).Routes())
	m.API, err = core.New(core.Config{
		Logger: s.Logger, Clock: s.Clock, Settings: values, Handlers: handlers,
		Keys: s.Auth, Failures: failures, Authz: s.Authz, Identities: s.Identity, Servers: s.Servers, Maintenance: cfg.Maintenance, PublicURL: s.PublicURL,
	})
	return m, err
}

// Mount adds the paths outside of /api/: the WebSocket bridge (D28) and the
// links that integrations make into the web interface of the other panels
// (D36). A link that Halvo cannot resolve is a page of web like any other.
func (m *Module) Mount(mux *http.ServeMux, web http.Handler) {
	mux.HandleFunc("/compat/ws/", m.client.ServeBridge)
	link := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.client.ServeLink(w, r) {
			web.ServeHTTP(w, r)
		}
	})
	for _, pattern := range []string{"GET /server/{path...}", "GET /admin/servers/{path...}", "GET /admin/users/view/{id}"} {
		mux.Handle(pattern, link)
	}
}
