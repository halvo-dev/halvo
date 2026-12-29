//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
)

const testPassword = "correct-horse-battery-staple"

// pipeListener hands out net.Pipe connections with a chosen remote address,
// so the whole SSH stack runs inside a synctest bubble.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2022} }

type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// dial connects a new buffered in-memory connection from ip.
func (l *pipeListener) dial(t testing.TB, ip string) net.Conn {
	t.Helper()
	server, client := bufPipe()
	select {
	case l.conns <- addrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}:
	case <-l.done:
		t.Fatal("listener closed")
	}
	return client
}

// bufPipe is like net.Pipe, but each direction buffers up to 64 writes, so
// both SSH peers can send their version line first. Deadlines are
// channel-based and work on the fake clock of a synctest bubble.
func bufPipe() (net.Conn, net.Conn) {
	ab, ba := make(chan []byte, 64), make(chan []byte, 64)
	closed := make(chan struct{})
	once := new(sync.Once)
	a := &bufConn{in: ba, out: ab, closed: closed, once: once, rd: newDeadline(), wd: newDeadline()}
	b := &bufConn{in: ab, out: ba, closed: closed, once: once, rd: newDeadline(), wd: newDeadline()}
	return a, b
}

type deadline struct {
	mu      sync.Mutex
	at      time.Time
	changed chan struct{}
}

func newDeadline() *deadline { return &deadline{changed: make(chan struct{})} }

func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	d.at = t
	close(d.changed)
	d.changed = make(chan struct{})
	d.mu.Unlock()
}

func (d *deadline) wait() (<-chan time.Time, <-chan struct{}, func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.at.IsZero() {
		return nil, d.changed, func() {}
	}
	t := time.NewTimer(time.Until(d.at))
	return t.C, d.changed, func() { t.Stop() }
}

type bufConn struct {
	in, out  chan []byte
	pending  []byte
	closed   chan struct{}
	once     *sync.Once
	rd, wd   *deadline
	readMu   sync.Mutex
	writeMux sync.Mutex
}

func (c *bufConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for len(c.pending) == 0 {
		fire, changed, stop := c.rd.wait()
		select {
		case b := <-c.in:
			c.pending = b
		case <-c.closed:
			stop()
			select {
			case b := <-c.in:
				c.pending = b
			default:
				return 0, io.EOF
			}
		case <-fire:
			stop()
			return 0, os.ErrDeadlineExceeded
		case <-changed:
		}
		stop()
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *bufConn) Write(p []byte) (int, error) {
	c.writeMux.Lock()
	defer c.writeMux.Unlock()
	b := append([]byte(nil), p...)
	for {
		select {
		case <-c.closed:
			return 0, io.ErrClosedPipe
		default:
		}
		fire, changed, stop := c.wd.wait()
		select {
		case c.out <- b:
			stop()
			return len(p), nil
		case <-c.closed:
			stop()
			return 0, io.ErrClosedPipe
		case <-fire:
			stop()
			return 0, os.ErrDeadlineExceeded
		case <-changed:
			stop()
		}
	}
}

func (c *bufConn) Close() error                       { c.once.Do(func() { close(c.closed) }); return nil }
func (c *bufConn) LocalAddr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2022} }
func (c *bufConn) RemoteAddr() net.Addr               { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000} }
func (c *bufConn) SetReadDeadline(t time.Time) error  { c.rd.set(t); return nil }
func (c *bufConn) SetWriteDeadline(t time.Time) error { c.wd.set(t); return nil }
func (c *bufConn) SetDeadline(t time.Time) error      { c.rd.set(t); c.wd.set(t); return nil }

// fakePanel is the Authenticator.
type fakePanel struct {
	mu        sync.Mutex
	users     map[string]string // username → user ID
	perms     Perms
	authCalls int
	renewErr  error
	renew     func(Lease) Renewal
	renewals  [][]Lease
	av, gg    uint64
	// SPEC-0009: keys by fingerprint (username, sshk_ ID); keyOnly users
	// fail every password (D23); keyCreds records every key attempt.
	keys     map[string]fakeKey
	keyOnly  map[string]bool
	keyCalls int
	keyCreds []KeyCredentials
	keyGrant func(*Grant) // mutates a key grant before it is returned
	pwGrant  func(*Grant) // mutates a password grant before it is returned
}

type fakeKey struct{ username, id string }

func (p *fakePanel) Authenticate(_ context.Context, c Credentials) (Grant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authCalls++
	id, ok := p.users[c.Username]
	if !ok || c.Password.Reveal() != testPassword || p.keyOnly[c.Username] {
		return Grant{}, ErrAuthFailed
	}
	now := time.Now()
	g := Grant{UserID: id, ServerID: c.ServerID, Perms: p.perms, AuthenticatedAt: now, LeaseExpiresAt: now.Add(10 * time.Minute), AuthVersion: max(p.av, 1), GrantGeneration: max(p.gg, 1), AuthMethod: AuthPassword}
	if p.pwGrant != nil {
		p.pwGrant(&g)
	}
	return g, nil
}

func (p *fakePanel) AuthenticateKey(_ context.Context, c KeyCredentials) (Grant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authCalls++
	p.keyCalls++
	c.KeyBlob = bytes.Clone(c.KeyBlob)
	p.keyCreds = append(p.keyCreds, c)
	pub, err := ssh.ParsePublicKey(c.KeyBlob)
	if err != nil || pub.Type() != c.KeyType || ssh.FingerprintSHA256(pub) != c.Fingerprint {
		return Grant{}, ErrAuthFailed
	}
	k, ok := p.keys[c.Fingerprint]
	id, known := p.users[c.Username]
	if !ok || !known || k.username != c.Username {
		return Grant{}, ErrAuthFailed
	}
	now := time.Now()
	g := Grant{UserID: id, ServerID: c.ServerID, Perms: p.perms, AuthenticatedAt: now, LeaseExpiresAt: now.Add(10 * time.Minute), AuthVersion: max(p.av, 1), GrantGeneration: max(p.gg, 1),
		AuthMethod: AuthPublicKey, SSHKeyID: k.id, KeyFingerprint: c.Fingerprint}
	if p.keyGrant != nil {
		p.keyGrant(&g)
	}
	return g, nil
}

// addKey registers pub as a key of username and returns its sshk_ ID.
func (p *fakePanel) addKey(username string, pub ssh.PublicKey) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.keys == nil {
		p.keys = map[string]fakeKey{}
	}
	id := ids.New(ids.SSHKey)
	p.keys[ssh.FingerprintSHA256(pub)] = fakeKey{username: username, id: id}
	return id
}

func (p *fakePanel) keyAttempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keyCalls
}

func (p *fakePanel) Renew(_ context.Context, leases []Lease) ([]Renewal, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.renewals = append(p.renewals, leases)
	if p.renewErr != nil {
		return nil, p.renewErr
	}
	out := make([]Renewal, 0, len(leases))
	for _, l := range leases {
		if p.renew != nil {
			out = append(out, p.renew(l))
			continue
		}
		out = append(out, Renewal{SessionID: l.SessionID, Valid: true, Perms: p.perms, LeaseExpiresAt: time.Now().Add(10 * time.Minute)})
	}
	return out, nil
}

func (p *fakePanel) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.authCalls
}

// fakeAuthorizer keeps a watermark per user and the registered sessions.
type fakeAuthorizer struct {
	mu        sync.Mutex
	watermark map[string]uint64
	stale     bool
	sessions  map[string]SessionInfo
}

func newAuthorizer() *fakeAuthorizer {
	return &fakeAuthorizer{watermark: map[string]uint64{}, sessions: map[string]SessionInfo{}}
}

func (a *fakeAuthorizer) Register(s SessionInfo) func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessions[s.SessionID] = s
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.sessions, s.SessionID)
	}
}

func (a *fakeAuthorizer) Check(s SessionInfo) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.AuthVersion < a.watermark[s.UserID] {
		return ErrRevoked
	}
	if a.stale {
		return ErrStale
	}
	return nil
}

// revoke raises the watermark first, then closes every matching session
// (raise-then-scan, D28).
func (a *fakeAuthorizer) revoke(userID string, av uint64) {
	a.mu.Lock()
	a.watermark[userID] = av
	var hit []SessionInfo
	for _, s := range a.sessions {
		if s.UserID == userID && s.AuthVersion < av {
			hit = append(hit, s)
		}
	}
	a.mu.Unlock()
	for _, s := range hit {
		s.Close(ErrRevoked)
	}
}

func (a *fakeAuthorizer) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sessions)
}

type fakeUsage struct {
	used, quota int64
	ok          bool
}

func (u fakeUsage) Usage(string) (int64, int64, time.Time, bool) {
	return u.used, u.quota, time.Now(), u.ok
}

// manifest is an in-memory fs.TempManifest.
type manifest struct {
	mu   sync.Mutex
	rows map[string]fs.TempRecord
}

func (m *manifest) Reserve(_ context.Context, root, name string, kind fs.TempKind) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rows[name]; ok {
		return fs.ErrExists
	}
	m.rows[name] = fs.TempRecord{RootID: root, Name: name, Kind: kind}
	return nil
}

func (m *manifest) Confirm(_ context.Context, _, name string, id, parent fs.Identity, created time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[name]
	r.ID, r.ParentID, r.Created = id, parent, created
	m.rows[name] = r
	return nil
}

func (m *manifest) Forget(_ context.Context, _, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, name)
	return nil
}

func (m *manifest) List(context.Context, string) ([]fs.TempRecord, error) { return nil, nil }

func (m *manifest) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

// fakeRoots serves one fs root per server.
type fakeRoots struct {
	mu       sync.Mutex
	root     *fs.Root
	acquired int
	err      error
}

func (r *fakeRoots) Acquire(context.Context, string) (*fs.Root, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, nil, r.err
	}
	r.acquired++
	return r.root, func() {
		r.mu.Lock()
		r.acquired--
		r.mu.Unlock()
	}, nil
}

func (r *fakeRoots) held() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.acquired
}

func owner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

// syncBuffer collects log output.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type harness struct {
	t        testing.TB
	srv      *Server
	ln       *pipeListener
	panel    *fakePanel
	authz    *fakeAuthorizer
	roots    *fakeRoots
	man      *manifest
	dir      string
	area     string
	serverID string
	userID   string
	logs     *syncBuffer
	served   chan error
	cancel   context.CancelFunc
	// deny is the server's denylist source (loaded, empty).
	deny *fs.DenylistSource
	// serveCtx wraps the context Serve runs on (withServeContext).
	serveCtx func(context.Context) context.Context
}

type option func(*Config, *harness)

func withLimits(f func(*Limits)) option {
	return func(c *Config, _ *harness) { f(&c.Limits) }
}

func withServeContext(f func(context.Context) context.Context) option {
	return func(_ *Config, h *harness) { h.serveCtx = f }
}

func newHarness(t testing.TB, quota int64, opts ...option) *harness {
	t.Helper()
	if quota == 0 {
		quota = 64 << 20
	}
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t: t, ln: newPipeListener(), authz: newAuthorizer(), man: &manifest{rows: map[string]fs.TempRecord{}},
		dir: t.TempDir(), serverID: ids.New(ids.Server), userID: ids.New(ids.User), logs: &syncBuffer{},
	}
	h.panel = &fakePanel{users: map[string]string{"alice": h.userID}, perms: Perms{Read: true, ReadContent: true, Create: true, Update: true, Delete: true}}
	h.area = h.dir + ".recovery"
	if err := os.Mkdir(h.area, 0700); err != nil {
		t.Fatal(err)
	}
	h.deny = fs.NewDenylistSource()
	h.deny.Set(nil)
	root, err := fs.New(context.Background(), h.dir, fs.Config{QuotaBytes: quota, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, TempManifest: h.man, RootID: h.serverID, RecoveryDir: h.area, Denylist: h.deny})
	if err != nil {
		t.Fatal(err)
	}
	h.roots = &fakeRoots{root: root}
	cfg := Config{HostKey: signer, Logger: slog.New(slog.NewTextHandler(h.logs, nil))}
	for _, o := range opts {
		o(&cfg, h)
	}
	h.srv, err = New(cfg, h.panel, h.roots, fakeUsage{used: 1 << 20, quota: quota, ok: true}, h.authz)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if h.serveCtx != nil {
		ctx = h.serveCtx(ctx)
	}
	h.cancel = cancel
	h.served = make(chan error, 1)
	go func() { h.served <- h.srv.Serve(ctx, h.ln) }()
	t.Cleanup(h.stop)
	return h
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.cancel = nil
	if err := <-h.served; err != nil {
		h.t.Errorf("Serve: %v", err)
	}
	_ = h.roots.root.Close(context.Background())
}

func (h *harness) username() string { return "alice." + h.serverID }

func clientConfig(user, password string) *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test server with a random key
		Timeout:         time.Minute,
	}
}

// connect opens an SSH client from ip.
func (h *harness) connect(ip string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	h.t.Helper()
	c := h.ln.dial(h.t, ip)
	conn, chans, reqs, err := ssh.NewClientConn(c, "halvo.test:2022", cfg)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// sftpClient opens an SFTP client for alice.
func (h *harness) sftpClient(opts ...sftp.ClientOption) (*ssh.Client, *sftp.Client) {
	h.t.Helper()
	sc, err := h.connect("192.0.2.10", clientConfig(h.username(), testPassword))
	if err != nil {
		h.t.Fatal(err)
	}
	c, err := sftp.NewClient(sc, opts...)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = c.Close(); _ = sc.Close() })
	return sc, c
}

func (h *harness) put(name, data string) {
	h.t.Helper()
	if err := os.WriteFile(h.dir+"/"+name, []byte(data), 0600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) read(name string) string {
	h.t.Helper()
	b, err := os.ReadFile(h.dir + "/" + name) //nolint:gosec // test temp dir
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func (h *harness) sessions() int {
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	return len(h.srv.sessions)
}

// statusCode returns the SFTP status code of err (0 if none).
func statusCode(err error) uint32 {
	var se *sftp.StatusError
	switch {
	case errors.As(err, &se):
		return se.Code
	case errors.Is(err, os.ErrNotExist): // the client maps these two codes
		return codeNoSuchFile
	case errors.Is(err, os.ErrPermission):
		return codePermission
	}
	return 0
}

const (
	codeNoSuchFile  = 2
	codePermission  = 3
	codeFailure     = 4
	codeUnsupported = 8
	codeQuota       = 15
)

func wantCode(t testing.TB, what string, err error, code uint32) {
	t.Helper()
	if got := statusCode(err); got != code {
		t.Fatalf("%s: status %d (%v), want %d", what, got, err, code)
	}
}

// degradedRoot opens a second root on dir whose initial scan fails.
func degradedRoot(t testing.TB, dir string, m *manifest, serverID string) *fs.Root {
	t.Helper()
	r, err := fs.New(context.Background(), dir, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, Limits: fs.Limits{WalkEntries: 2}, TempManifest: m, RootID: serverID, RecoveryDir: dir + ".recovery"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r
}
