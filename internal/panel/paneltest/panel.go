package paneltest

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// ReleaseKey signs the test panels' releases (SPEC-0012; a throwaway key,
// never a production one).
var ReleaseKey = releasetest.NewKeyFromSeed([32]byte{'h', 'a', 'l', 'v', 'o'}, releasetest.LittleEndianID(0x0114011401140114))

// Epoch is the default start of the injected clock.
var Epoch = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

// Logs is a slog handler that captures every record as JSON (AC-15).
type Logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
	h   slog.Handler
}

// NewLogs returns a capturing handler.
func NewLogs() *Logs {
	l := &Logs{}
	l.h = slog.NewJSONHandler(lockedWriter{l}, &slog.HandlerOptions{Level: slog.LevelDebug})
	return l
}

type lockedWriter struct{ l *Logs }

func (w lockedWriter) Write(p []byte) (int, error) { return w.l.buf.Write(p) }

// Logger returns a logger writing into l.
func (l *Logs) Logger() *slog.Logger { return slog.New(l.handler()) }

func (l *Logs) handler() slog.Handler { return &lockedHandler{l: l, h: l.h} }

// String returns everything logged so far.
func (l *Logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type lockedHandler struct {
	l *Logs
	h slog.Handler
}

func (h *lockedHandler) Enabled(ctx context.Context, lv slog.Level) bool { return h.h.Enabled(ctx, lv) }
func (h *lockedHandler) Handle(ctx context.Context, r slog.Record) error {
	h.l.mu.Lock()
	defer h.l.mu.Unlock()
	return h.h.Handle(ctx, r)
}
func (h *lockedHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &lockedHandler{l: h.l, h: h.h.WithAttrs(as)}
}
func (h *lockedHandler) WithGroup(n string) slog.Handler {
	return &lockedHandler{l: h.l, h: h.h.WithGroup(n)}
}

// Options configure a test panel.
type Options struct {
	Grants authz.GrantSource
	// Hasher defaults to FastHasher; pass auth.Argon2id{} to test the
	// production cost.
	Hasher    auth.Hasher
	Registry  nodelink.Registry
	Heartbeat time.Duration
	Workers   int
	Clock     *clock.Manual
	// EggFetch configures the URL import client (fake resolver, dialer,
	// root CAs); it is still a safehttp public client.
	EggFetch safehttp.PublicConfig
	// Integrations configures the client of the paste target and of telemetry
	// in the same way (app.Options.Integrations).
	Integrations safehttp.PublicConfig
	// Resolver resolves allocation hostnames (SPEC-0005 D2).
	Resolver infra.Resolver
	// DBURL, if set, is an existing migrated database (migration tests)
	// instead of a fresh one.
	DBURL secret.Secret
	// Wait replaces the subuser response-floor wait (SPEC-0005 D52); nil
	// records the requested durations in Panel.Waits and returns at once,
	// so no test sleeps for the floor.
	Wait func(ctx context.Context, d time.Duration) error
	// SessionRate is the session request limit per user and minute
	// (SPEC-0009 D19, app.Options.SessionRate); nil is UnlimitedSessions,
	// because the manual clock never ends a minute on its own.
	SessionRate func(ctx context.Context) (int, error)
	// LogDir is the panel log directory (SPEC-0010 D50, TASK-0093); empty
	// uses a fresh temporary directory.
	LogDir string
	// Statfs replaces the disk check's file system statistics.
	Statfs func(path string) (free, total uint64, err error)
	// LiveLimit is the per-IP limit of GET /health/live; 0 is none (the
	// manual clock never ends a minute, as for SessionRate).
	LiveLimit int
	// TASK-0116 (SPEC-0012): EggIndexChecker verifies egg index signatures
	// (nil: the built-in keys, none in tests); SetupTLS replaces the TLS
	// check of the setup routes (nil: only TLS requests).
	EggIndexChecker eggindex.Checker
	SetupTLS        func(*http.Request) bool
	// Env is the panel's environment for the settings (app.Options.Env); nil
	// sets nothing.
	Env func(string) string
	// Updates configures the SPEC-0012 self-update (TASK-0114); empty
	// Paths use fresh temporary directories, never the fixed system ones.
	Updates app.UpdateOptions
}

// UnlimitedSessions is the default session rate of test panels: 0 counts
// nothing (app.Options.SessionRate).
func UnlimitedSessions(context.Context) (int, error) { return 0, nil }

// Panel is a running test panel.
type Panel struct {
	T         testing.TB
	Pool      *pgxpool.Pool
	DBURL     secret.Secret
	Clock     *clock.Manual
	App       *app.App
	URL       string
	Logs      *Logs
	Signing   *keys.SigningKey
	KeyPath   string
	HTTP      *http.Client // HTTP/1.1, REST
	H2C       *http.Client // HTTP/2 cleartext, NodeLink
	PublicURL *url.URL
	// TracedServices is set on copies made for lock-order tests: a servers
	// service on a traced pool.
	TracedServices *servers.Service
	// Waits records the response-floor waits of the default Options.Wait.
	Waits *Waits
	// LogFiles and Redactor are the panel log directory and its redaction
	// (SPEC-0010 D12, D34; TASK-0093): every record of the panel's logger
	// is also redacted into the daily files; Logs keeps the raw records.
	LogFiles *logs.Files
	Redactor *logredact.Redactor
	// Logger is the panel's logger (raw into Logs, redacted into LogFiles).
	Logger   *slog.Logger
	listener net.Listener
}

// Waits records floor waits (safe for concurrent use).
type Waits struct {
	mu sync.Mutex
	d  []time.Duration
}

// Wait records d and returns at once.
func (w *Waits) Wait(_ context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.d = append(w.d, d)
	return nil
}

// Take returns the recorded waits and clears them.
func (w *Waits) Take() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.d
	w.d = nil
	return out
}

// New starts a panel on a fresh database, listening on 127.0.0.1 in dev
// mode through the shared httpserver configuration.
func New(t testing.TB, o Options) *Panel {
	t.Helper()
	ctx := context.Background()
	p := &Panel{T: t, Logs: NewLogs(), Clock: o.Clock, Waits: &Waits{}}
	if o.Wait == nil {
		o.Wait = p.Waits.Wait
	}
	if o.SessionRate == nil {
		o.SessionRate = UnlimitedSessions
	}
	if p.Clock == nil {
		p.Clock = clock.NewManual(Epoch)
	}
	if o.Hasher == nil {
		o.Hasher = FastHasher{}
	}
	p.DBURL = o.DBURL
	if p.DBURL.IsZero() {
		p.DBURL = DatabaseURL(t)
	}
	p.Pool = PoolFor(t, p.DBURL)
	p.KeyPath = filepath.Join(t.TempDir(), "master.key")
	logDir := o.LogDir
	if logDir == "" {
		logDir = filepath.Join(t.TempDir(), "logs")
	}
	var err error
	if p.LogFiles, err = logs.Open(logDir, p.Clock); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.LogFiles.Close() })
	p.Redactor = logredact.New()
	logger := slog.New(slog.NewMultiHandler(p.Logs.handler(), logs.NewFileHandler(p.LogFiles, slog.LevelDebug, p.Redactor)))
	p.Logger = logger
	if err := keys.Bootstrap(ctx, p.Pool, p.KeyPath, p.Clock, logger); err != nil {
		t.Fatal(err)
	}
	if p.Signing, err = keys.LoadSigning(ctx, p.Pool, p.KeyPath); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	if p.listener, err = lc.Listen(ctx, "tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	p.URL = "http://" + p.listener.Addr().String()
	p.PublicURL, _ = url.Parse(p.URL)
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	upd := o.Updates
	// SPEC-0012 (TASK-0114): test panels verify releases with ReleaseKey on
	// their clock, run on linux/amd64 noble as version 1.1.0 and pass the
	// host facts of the preflight, unless a test replaces them.
	if upd.Verifier == nil {
		clk := p.Clock
		upd.Verifier = func() (*release.Verifier, error) {
			return release.NewVerifier([]release.PublicKey{ReleaseKey.PublicKey()}, release.WithClock(clk.Now))
		}
	}
	if upd.Platform == nil {
		upd.Platform = &updates.Platform{OS: "linux", Arch: "amd64", Distro: "noble"}
	}
	if upd.Statfs == nil {
		upd.Statfs = func(string) (uint64, error) { return 1 << 40, nil }
	}
	if upd.PgDumpMajor == nil {
		upd.PgDumpMajor = func(context.Context) (int, error) { return 99, nil }
	}
	if upd.Installed == "" {
		upd.Installed = "1.1.0"
	}
	if upd.Paths == (updates.Paths{}) {
		dir := t.TempDir()
		upd.Paths = updates.Paths{RequestDir: filepath.Join(dir, "requests"), PublicDir: filepath.Join(dir, "public"),
			StateDir: filepath.Join(dir, "index"), DiskDir: dir}
		for _, d := range []string{upd.Paths.RequestDir, upd.Paths.PublicDir} {
			if err := os.MkdirAll(d, 0o755); err != nil { //nolint:gosec // the public directory is world-readable by design (SPEC-0012 D39)
				t.Fatal(err)
			}
		}
	}
	p.App, err = app.New(app.Options{
		PanelListeners: []string{p.listener.Addr().String()},
		Pool:           p.Pool, Clock: p.Clock, Logger: logger, PublicURL: p.PublicURL, Dev: true, Signing: p.Signing, Master: master,
		Hasher: o.Hasher, Grants: o.Grants, Registry: o.Registry, Workers: o.Workers, Heartbeat: o.Heartbeat,
		EggFetch: o.EggFetch, Integrations: o.Integrations, StateDir: filepath.Join(filepath.Dir(p.KeyPath), "state"), Resolver: o.Resolver, Wait: o.Wait, SessionRate: o.SessionRate,
		Admin:           app.AdminOptions{LogFiles: p.LogFiles, Redactor: p.Redactor, DataDir: filepath.Dir(p.KeyPath), Statfs: o.Statfs, LiveLimit: liveLimit(o.LiveLimit)},
		EggIndexChecker: o.EggIndexChecker, SetupTLS: o.SetupTLS, Updates: upd, Env: o.Env,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Match serve's startup refresher; request/snapshot paths never discover.
	if err := p.App.NodeSettings.RefreshProtection(ctx); err != nil {
		t.Fatal(err)
	}
	// Close does not wait for requests that are still answered. One of them
	// could write to the log while its directory is removed.
	var serving sync.RWMutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !serving.TryRLock() {
			return // the test is over
		}
		defer serving.RUnlock()
		p.App.Handler.ServeHTTP(w, r)
	})
	srv, err := httpserver.New(httpserver.Config{Handler: handler, Dev: true, Logger: logger,
		RequestBuffer: httpserver.PanelRequestBuffer, ConnectionBuffer: httpserver.PanelConnectionBuffer})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(p.listener) }()
	t.Cleanup(func() {
		_ = srv.Close()
		ended := make(chan struct{})
		go func() { serving.Lock(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Log("a request goes on after the end of the test")
		}
	})
	if o.Workers > 0 {
		if err := p.App.Jobs.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = p.App.Jobs.Stop(stop)
		})
	}
	p.HTTP = &http.Client{Timeout: 30 * time.Second}
	h2 := new(http.Protocols)
	h2.SetUnencryptedHTTP2(true)
	p.H2C = &http.Client{Transport: &http.Transport{Protocols: h2, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}
	t.Cleanup(p.H2C.CloseIdleConnections)
	return p
}

// User is a created user with its password.
type User struct {
	ID       string
	Username string
	Email    string
	Password string
	Root     bool
}

// CreateUser creates a user through the auth service.
func (p *Panel) CreateUser(name string, root bool) User {
	p.T.Helper()
	u := User{Username: name, Email: name + "@example.test", Password: "correct horse battery " + name, Root: root}
	created, err := p.App.Auth.CreateUser(context.Background(), u.Username, u.Email, secret.New(u.Password), root)
	if err != nil {
		p.T.Fatal(err)
	}
	u.ID = created.ID
	return u
}

// Response is a recorded HTTP response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into v.
func (r Response) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
}

// Code returns the problem code of an error response.
func (r Response) Code() string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.Body, &p)
	return p.Code
}

// Request is one REST call.
type Request struct {
	Method  string
	Path    string
	Body    any // string, []byte or a value to marshal
	Cookie  string
	Headers map[string]string
}

// Do sends a REST request.
func (p *Panel) Do(r Request) Response {
	p.T.Helper()
	var body io.Reader
	switch b := r.Body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	case []byte:
		body = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			p.T.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), r.Method, p.URL+r.Path, body)
	if err != nil {
		p.T.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.Cookie != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-halvo_session", Value: r.Cookie, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	res, err := p.HTTP.Do(req)
	if err != nil {
		p.T.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		p.T.Fatal(err)
	}
	return Response{Status: res.StatusCode, Header: res.Header, Body: data}
}

// Login logs u in and returns the session cookie value.
func (p *Panel) Login(u User) string {
	p.T.Helper()
	res := p.Do(Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": u.Username, "password": u.Password}})
	if res.Status != http.StatusOK {
		p.T.Fatalf("login %s: %d %s", u.Username, res.Status, res.Body)
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	p.T.Fatal("login set no session cookie")
	return ""
}

// SudoLogin logs u in and enters sudo mode by password (SPEC-0009 D9);
// it returns the rotated session cookie. Root-only settings (D49, D84)
// and the account mutations need it.
func (p *Panel) SudoLogin(u User) string {
	p.T.Helper()
	cookie := p.Login(u)
	res := p.Do(Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if res.Status != http.StatusOK {
		p.T.Fatalf("sudo %s: %d %s", u.Username, res.Status, res.Body)
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			return c.Value
		}
	}
	p.T.Fatal("sudo set no session cookie")
	return ""
}

// CreateServer creates a server on nodeID through the API as the admin
// session and returns its ID and create command ID.
func (p *Panel) CreateServer(adminCookie, nodeID string, owner string) (serverID, commandID string) {
	p.T.Helper()
	body := map[string]any{"name": "srv", "node_id": nodeID, "egg": "halvo-test-server",
		"limits": map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048}}
	if owner != "" {
		body["owner_id"] = owner
	}
	res := p.Do(Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: adminCookie, Body: body})
	if res.Status != http.StatusCreated {
		p.T.Fatalf("create server: %d %s", res.Status, res.Body)
	}
	var s struct {
		ID          string `json:"id"`
		LastCommand struct {
			ID string `json:"id"`
		} `json:"last_command"`
	}
	res.JSON(p.T, &s)
	return s.ID, s.LastCommand.ID
}

// ServerRow is the stored state of a server and its last command.
type ServerRow struct {
	Provisioning, RuntimeState string
	ProvisioningError          *string
	CommandStatus              *string
	CommandError               *string
}

// Server reads the stored state of a server.
func (p *Panel) Server(id string) ServerRow {
	p.T.Helper()
	var r ServerRow
	err := p.Pool.QueryRow(context.Background(), `SELECT s.provisioning, s.runtime_state, s.provisioning_error_code, c.status, c.error_code
		FROM servers.servers s LEFT JOIN servers.commands c ON c.id = s.last_command_id WHERE s.id = $1`, id).
		Scan(&r.Provisioning, &r.RuntimeState, &r.ProvisioningError, &r.CommandStatus, &r.CommandError)
	if err != nil {
		p.T.Fatal(err)
	}
	return r
}

// Command reads the status and error code of a command.
func (p *Panel) Command(id string) (status string, code *string) {
	p.T.Helper()
	if err := p.Pool.QueryRow(context.Background(), "SELECT status, error_code FROM servers.commands WHERE id = $1", id).Scan(&status, &code); err != nil {
		p.T.Fatal(err)
	}
	return status, code
}

// Cursor reads the event cursor of a node.
func (p *Panel) Cursor(nodeID string) (epoch, seq int64) {
	p.T.Helper()
	if err := p.Pool.QueryRow(context.Background(), "SELECT epoch, seq FROM nodelink.event_cursors WHERE node_id = $1", nodeID).Scan(&epoch, &seq); err != nil {
		p.T.Fatal(err)
	}
	return epoch, seq
}

// Snapshot returns a text dump of every domain table, to assert that a
// rejected message changed nothing.
func (p *Panel) Snapshot() string {
	p.T.Helper()
	var b strings.Builder
	for _, q := range []string{
		"SELECT coalesce(string_agg(s::text, '|' ORDER BY s.id), '') FROM servers.servers s",
		"SELECT coalesce(string_agg(c::text, '|' ORDER BY c.id), '') FROM servers.commands c",
		"SELECT coalesce(string_agg(e::text, '|' ORDER BY e.node_id), '') FROM nodelink.event_cursors e",
		"SELECT coalesce(string_agg(n.id || n.enrollment_epoch || encode(coalesce(n.public_key, ''), 'hex'), '|' ORDER BY n.id), '') FROM infra.nodes n",
	} {
		var s string
		if err := p.Pool.QueryRow(context.Background(), q).Scan(&s); err != nil {
			p.T.Fatal(err)
		}
		b.WriteString(s)
		b.WriteString("\n")
	}
	return b.String()
}

type queryHook func(sql string)

func (h queryHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	h(d.SQL)
	return ctx
}

func (queryHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TracedPool returns a second pool on the panel's database that calls hook
// before every query (lock-order tests pause a transaction at a named sqlc
// query with it).
func (p *Panel) TracedPool(hook func(sql string)) *pgxpool.Pool {
	p.T.Helper()
	cfg := p.Pool.Config()
	cfg.ConnConfig.Tracer = queryHook(hook)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		p.T.Fatal(err)
	}
	p.T.Cleanup(pool.Close)
	return pool
}

// Wait waits for ch to close (lock-order test barriers).
func Wait(t testing.TB, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("barrier not reached within 10 s")
	}
}

// Outcome waits for one error from ch.
func Outcome(t testing.TB, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(15 * time.Second):
		t.Fatal("operation did not finish within 15 s")
		return nil
	}
}

// WaitReadyOrBlocked waits until ready closes or some session of the
// panel's database waits for a row lock: with a correct lock order the
// second transaction blocks before it reaches its barrier.
func (p *Panel) WaitReadyOrBlocked(t testing.TB, ready <-chan struct{}) {
	t.Helper()
	Eventually(t, 10*time.Second, "the barrier or a lock wait", func() bool {
		select {
		case <-ready:
			return true
		default:
		}
		var waiting int
		if err := p.Pool.QueryRow(context.Background(),
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting > 0
	})
}

// liveLimit maps the paneltest default (0: no limit) to app.AdminOptions.
func liveLimit(n int) int {
	if n == 0 {
		return -1
	}
	return n
}
