package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"golang.org/x/sys/unix"
)

const panelOrigin = "https://panel.example"

// countingRoots is the instrumented root registry of AC-23: it counts every
// acquisition and serves one real fs root.
type countingRoots struct {
	serverID     string
	root         *fs.Root
	acquisitions atomic.Int64
	held         atomic.Int64
	err          error
}

func (c *countingRoots) Acquire(_ context.Context, id string) (*fs.Root, func(), error) {
	c.acquisitions.Add(1)
	if c.err != nil {
		return nil, nil, c.err
	}
	if id != c.serverID {
		return nil, nil, runtime.Failure("not_found")
	}
	c.held.Add(1)
	var once sync.Once
	return c.root, func() { once.Do(func() { c.held.Add(-1) }) }, nil
}

func (c *countingRoots) Usage(string) (int64, int64, time.Time, bool) {
	_, used, at := c.root.UsageState()
	return used, c.root.QuotaBytes(), at, true
}

// countingBody counts request body bytes the handler reads (AC-23).
type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type filesHarness struct {
	t         testing.TB
	dir       string // the server-dir entry of the server: data/ and recovery/
	data      string
	root      *fs.Root
	roots     *countingRoots
	db        *store.Store
	authority *revocation.Authority
	ops       *fileops.Manager
	files     *Files
	handler   http.Handler
	bodyBytes atomic.Int64
	signer    *tokens.DataPathSigner
	keys      tokens.KeySet
	nodeID    string
	serverID  string
	userID    string
	logs      *syncBuffer
	server    *httptest.Server
	quota     int64
	fixture   *tokens.NegativeFixture
	before    func(data string)
	// denylist (SPEC-0014 D36) is compiled into source for the root.
	denylist []string
	source   *fs.DenylistSource
}

func beforeOpen(fn func(data string)) harnessOption { return func(h *filesHarness) { h.before = fn } }

func testOwner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

type harnessOption func(*filesHarness)

func withQuota(q int64) harnessOption { return func(h *filesHarness) { h.quota = q } }

func newFilesHarness(t testing.TB, options ...harnessOption) *filesHarness {
	t.Helper()
	h := &filesHarness{t: t, quota: 1 << 30, logs: &syncBuffer{}}
	for _, o := range options {
		o(h)
	}
	h.dir = t.TempDir()
	h.data = filepath.Join(h.dir, "data")
	recovery := filepath.Join(h.dir, "recovery")
	for _, d := range []string{h.data, recovery} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h.db = db
	h.serverID, h.userID, h.nodeID = ids.New(ids.Server), ids.New(ids.User), ids.New(ids.Node)
	if h.fixture != nil {
		h.serverID, h.userID, h.nodeID = h.fixture.ServerID, h.fixture.UserID, h.fixture.NodeID
	}
	logger := slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if h.before != nil {
		h.before(h.data)
	}
	if h.denylist != nil {
		list, e := fs.CompileDenylist(h.denylist)
		if e != nil {
			t.Fatal(e)
		}
		h.source = fs.NewDenylistSource()
		h.source.Set(list)
	}
	h.root, err = fs.New(context.Background(), h.data, fs.Config{Denylist: h.source, QuotaBytes: h.quota, Options: fs.Options{Owner: testOwner(), MinFreeBytes: 1}, RecoveryDir: recovery, TempManifest: db.Manifest(), RootID: h.serverID, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.root.Close(context.Background()) })
	h.roots = &countingRoots{serverID: h.serverID, root: h.root}
	h.authority, err = revocation.New(context.Background(), db, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.authority.Close)
	h.authority.HelloApplied()
	h.ops = &fileops.Manager{Store: db, Manifest: db.Manifest(), Roots: h.roots, Authority: h.authority, Limits: archive.DefaultLimits(), Logger: logger}
	h.ops.Start(context.Background())
	t.Cleanup(h.ops.Close)
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.keys = tokens.KeySet{"current": pub}
	if h.fixture != nil {
		h.keys = h.fixture.Keys
	}
	verifier, err := tokens.NewDataPathVerifier(h.nodeID, h.keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.signer, err = tokens.NewDataPathSigner("current", secret.FromBytes(key))
	if err != nil {
		t.Fatal(err)
	}
	h.files = &Files{Verifier: verifier, Authority: h.authority, Roots: h.roots, Ops: h.ops, Origin: panelOrigin, SingleUse: db.SingleUse(), Logger: logger}
	h.handler = h.wrap(Handler(NewConsole(verifier, nil, panelOrigin), h.files))
	return h
}

// wrap counts body bytes below every route class.
func (h *filesHarness) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = countingBody{ReadCloser: r.Body, n: &h.bodyBytes}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *filesHarness) start() *httptest.Server {
	if h.server == nil {
		h.server = httptest.NewServer(h.handler)
		h.t.Cleanup(h.server.Close)
	}
	return h.server
}

func (h *filesHarness) token(scope tokens.Scope, perms ...string) string {
	h.t.Helper()
	return h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: scope, Perms: perms, AuthVersion: 1, GrantGeneration: 1})
}

func (h *filesHarness) tokenFor(req tokens.DataPathRequest) string {
	h.t.Helper()
	tok, _, err := h.signer.Sign(req, time.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	return tok.Reveal()
}

// readToken is a files.read token as the panel issues it: 60 s, so it also
// serves the single-use download routes (DownloadTokenLifetime).
func readToken(h *filesHarness) string {
	h.t.Helper()
	return h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesRead,
		Perms: []string{tokens.PermFilesReadContent}, AuthVersion: 1, GrantGeneration: 1, Lifetime: DownloadTokenLifetime})
}
func writeToken(h *filesHarness) string {
	return h.token(tokens.ScopeFilesWrite, tokens.PermFilesCreate, tokens.PermFilesUpdate, tokens.PermFilesDelete, tokens.PermFilesArchive, tokens.PermFilesReadContent)
}

func (h *filesHarness) url(p string) string {
	return h.start().URL + "/api/servers/" + h.serverID + "/fs" + p
}

type reqOpt func(*http.Request)

func header(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

// response is a finished response: do has read and closed its body.
type response struct {
	StatusCode int
	Header     http.Header
}

func (h *filesHarness) do(method, p, token string, body io.Reader, opts ...reqOpt) (response, []byte) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, h.url(p), body)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(req)
	}
	res, err := h.start().Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return response{StatusCode: res.StatusCode, Header: res.Header}, b
}

// write puts a file into the tenant tree directly (test setup only).
func (h *filesHarness) write(name, content string) {
	h.t.Helper()
	p := filepath.Join(h.data, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *filesHarness) reconcile() {
	h.t.Helper()
	if _, err := h.root.DiskUsage(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *filesHarness) noHostPath(b []byte) {
	h.t.Helper()
	if strings.Contains(string(b), h.dir) || strings.Contains(string(b), os.TempDir()) {
		h.t.Fatalf("response contains a host path: %s", b)
	}
}

// pipeHarness serves the handler over in-memory connections, so deadlines
// run inside a synctest bubble and every connection can carry its own
// client address.
type pipeHarness struct {
	bubble    bool
	listener  *memoryListener
	server    *http.Server
	done      chan struct{}
	transport *http.Transport
}

func (h *filesHarness) pipe() *pipeHarness {
	return h.pipeBehind(func(inner net.Listener) (net.Listener, http.Handler) { return inner, h.handler })
}

// pipeBehind is pipe with a listener and a handler of the test.
func (h *filesHarness) pipeBehind(behind func(inner net.Listener) (net.Listener, http.Handler)) *pipeHarness {
	p := &pipeHarness{bubble: true, listener: &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}, done: make(chan struct{})}
	listener, handler := behind(p.listener)
	p.server = &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { defer close(p.done); _ = p.server.Serve(listener) }()
	p.transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return p.raw(nil), nil }}
	h.t.Cleanup(p.close)
	return p
}

// raw returns the client end of a new connection from ip.
func (p *pipeHarness) raw(ip net.IP) net.Conn {
	client, server := net.Pipe()
	p.listener.connections <- addressedConn{Conn: server, remote: ip}
	return client
}

func (p *pipeHarness) client() *http.Client { return &http.Client{Transport: p.transport} }

func (p *pipeHarness) close() {
	_ = p.server.Close()
	_ = p.listener.Close()
	p.transport.CloseIdleConnections()
	<-p.done
	if p.bubble {
		synctest.Sleep(time.Second) // lingering-close sleeps of closed connections
	}
}
