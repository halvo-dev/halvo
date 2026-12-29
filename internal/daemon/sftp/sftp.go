//go:build linux || darwin

// Package sftp is the daemon's SSH/SFTP server (SPEC-0003 § 5, D12–D14,
// D41, D46, S-08). It accepts password and public-key authentication
// (SPEC-0009 D21, D22, D42, D67), both checked by the panel (Authenticator);
// a key is approved locally by type and size, and reaches the panel only
// after its signature over the session ID was verified (keyauth.go). It
// accepts only one "session" channel with the "sftp"
// subsystem, and serves every SFTP request through internal/daemon/fs on the
// server's root (Roots). Packets are framed and bounded before
// github.com/pkg/sftp sees them; buffered write data is bounded per session
// and per node with backpressure; retained requests and maximal responses
// also have byte/request caps per session, IP and node. Every session holds
// a panel lease and an authorization lease (D27) and is registered with the
// Authorizer before its credential is checked (D28). In the node's read-only
// mode (NodeSettings.sftp_read_only, SPEC-0010 D29, D46; readonly.go) every
// write request is refused with permission denied, open sessions and write
// handles included. The node settings also hold two connection limits and the
// key-only mode, in which no password reaches the panel (access.go).
//
// Every OPEN and OPENDIR drains the session's request pipeline (see framer):
// pkg/sftp v1.13.12 would otherwise race on a freshly published handle. On
// open-heavy traffic this costs about 15 % (BenchmarkSmallFileOpens: ≈ 5 450
// against ≈ 6 400 files/s on 8 parallel streams); bulk reads and writes on
// open handles are unaffected (BenchmarkLargeRead).
//
// Time comes from the time package; tests use testing/synctest.
package sftp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Config configures a Server.
type Config struct {
	HostKey            ssh.Signer    // from platform (TASK-0023); must be ssh-ed25519
	Limits             Limits        // § Limits; zero fields take DefaultLimits()
	RenewInterval      time.Duration // panel lease renewal, 5 min
	AuthzLeaseInterval time.Duration // authorization lease, 60 s (D27)
	Logger             *slog.Logger
	// Activity receives every completed write, create, rename and delete
	// for the per-minute aggregation (SPEC-0008 D10). Nil records nothing.
	Activity Activity
}

// Activity is the node activity recorder (internal/daemon/activity). It is
// called after an operation succeeded, never with file content.
type Activity interface {
	SFTP(name gen.Name, serverID, userID, ip, path string)
}

// Limits are the SFTP limits of SPEC-0003 § Limits.
type Limits struct {
	HandshakeTimeout time.Duration // handshake + auth + admission, 10 s
	MaxAuthAttempts  int           // 3

	PreAuthPerIP   int // 8 per client IP (IPv6 /64); Access may replace it
	PreAuthPerNet  int // 64 per IPv4 /24 and IPv6 /48, at least the one per IP
	PreAuthPerNode int // 256; at the cap the address with the most loses its oldest

	SessionsPerUserServer int // 4; Access may replace it
	SessionsPerIP         int // 32, at least the one per user and server
	SessionsPerNode       int // 512

	MaxHandles     int           // 64 open handles per session
	MaxPacket      int           // 34 000 bytes (length prefix)
	PacketTimeout  time.Duration // a packet must arrive within 30 s of its first byte
	ReorderPackets int           // 64 packets ahead per write handle
	ReorderBytes   int64         // 4 MiB ahead per write handle
	SessionBuffer  int64         // 8 MiB buffered write data per session
	NodeBuffer     int64         // 256 MiB per node
	// BufferFairShare caps one session at NodeBuffer / BufferFairShare, so
	// no single session can exhaust the node budget (8).
	BufferFairShare int
	// BufferStall closes a session that stays at its own limit, waits for
	// buffer room, or holds a parked chunk this long (30 s).
	BufferStall time.Duration

	// Inflight credits cover raw/parsed requests and maximal responses until
	// ordered output completes. Reorder copies have their separate budgets.
	InflightSessionBytes         int64 // 8 MiB
	InflightIPBytes              int64 // 32 MiB shared excess per IPv4 or IPv6 /64
	InflightNodeBytes            int64 // 64 MiB shared excess, plus guaranteed session floors
	InflightRequestsPerSession   int   // 128
	InflightRequestsPerIP        int   // 512
	InflightRequestsPerNode      int   // 4096
	InflightSessionFloorBytes    int64 // 128 KiB, outside the shared pool
	InflightSessionFloorRequests int   // 8, outside the shared pool

	IdleTimeout       time.Duration // 15 min without an SFTP packet
	KeepaliveInterval time.Duration // 30 s
	KeepaliveMissed   int           // 3
	MaxLifetime       time.Duration // 24 h
	LeaseBatch        int           // ≤ 1 000 leases per RenewSftpSessions call
}

// DefaultLimits returns the limits of § Limits.
func DefaultLimits() Limits {
	return Limits{
		HandshakeTimeout: 10 * time.Second, MaxAuthAttempts: 3,
		PreAuthPerIP: 8, PreAuthPerNet: 64, PreAuthPerNode: 256,
		SessionsPerUserServer: 4, SessionsPerIP: 32, SessionsPerNode: 512,
		MaxHandles: 64, MaxPacket: 34_000, PacketTimeout: 30 * time.Second,
		ReorderPackets: 64, ReorderBytes: 4 << 20, SessionBuffer: 8 << 20, NodeBuffer: 256 << 20, BufferFairShare: 8, BufferStall: 30 * time.Second,
		InflightSessionBytes: 8 << 20, InflightIPBytes: 32 << 20, InflightNodeBytes: 64 << 20,
		InflightRequestsPerSession: 128, InflightRequestsPerIP: 512, InflightRequestsPerNode: 4096,
		InflightSessionFloorBytes: 128 << 10, InflightSessionFloorRequests: 8,
		IdleTimeout: 15 * time.Minute, KeepaliveInterval: 30 * time.Second, KeepaliveMissed: 3,
		MaxLifetime: 24 * time.Hour, LeaseBatch: 1000,
	}
}

func (l Limits) normalized() Limits {
	d := DefaultLimits()
	pick := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	pickD := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	pick64 := func(v *int64, def int64) {
		if *v <= 0 {
			*v = def
		}
	}
	pickD(&l.HandshakeTimeout, d.HandshakeTimeout)
	pick(&l.MaxAuthAttempts, d.MaxAuthAttempts)
	pick(&l.PreAuthPerIP, d.PreAuthPerIP)
	pick(&l.PreAuthPerNet, d.PreAuthPerNet)
	pick(&l.PreAuthPerNode, d.PreAuthPerNode)
	pick(&l.SessionsPerUserServer, d.SessionsPerUserServer)
	pick(&l.SessionsPerIP, d.SessionsPerIP)
	pick(&l.SessionsPerNode, d.SessionsPerNode)
	pick(&l.MaxHandles, d.MaxHandles)
	pick(&l.MaxPacket, d.MaxPacket)
	pickD(&l.PacketTimeout, d.PacketTimeout)
	pick(&l.ReorderPackets, d.ReorderPackets)
	pick64(&l.ReorderBytes, d.ReorderBytes)
	pick64(&l.SessionBuffer, d.SessionBuffer)
	pick64(&l.NodeBuffer, d.NodeBuffer)
	pick(&l.BufferFairShare, d.BufferFairShare)
	pickD(&l.BufferStall, d.BufferStall)
	pick64(&l.InflightSessionBytes, d.InflightSessionBytes)
	pick64(&l.InflightIPBytes, d.InflightIPBytes)
	pick64(&l.InflightNodeBytes, d.InflightNodeBytes)
	pick(&l.InflightRequestsPerSession, d.InflightRequestsPerSession)
	pick(&l.InflightRequestsPerIP, d.InflightRequestsPerIP)
	pick(&l.InflightRequestsPerNode, d.InflightRequestsPerNode)
	pick64(&l.InflightSessionFloorBytes, d.InflightSessionFloorBytes)
	pick(&l.InflightSessionFloorRequests, d.InflightSessionFloorRequests)
	// Division bounds the aggregate floor without overflowing on overrides.
	l.InflightSessionFloorBytes = min(l.InflightSessionFloorBytes, l.InflightSessionBytes, l.InflightNodeBytes/int64(l.SessionsPerNode))
	l.InflightSessionFloorRequests = min(l.InflightSessionFloorRequests, l.InflightRequestsPerSession, l.InflightRequestsPerNode/l.SessionsPerNode)
	pickD(&l.IdleTimeout, d.IdleTimeout)
	pickD(&l.KeepaliveInterval, d.KeepaliveInterval)
	pick(&l.KeepaliveMissed, d.KeepaliveMissed)
	pickD(&l.MaxLifetime, d.MaxLifetime)
	pick(&l.LeaseBatch, d.LeaseBatch)
	return l
}

// Authenticator checks SFTP credentials with the panel (NodeLink
// AuthenticateSftp, AuthenticateSftpKey and RenewSftpSessions, implemented by
// the daemon).
type Authenticator interface {
	Authenticate(ctx context.Context, c Credentials) (Grant, error)       // ErrAuthFailed, ErrRateLimited, ErrUnavailable
	AuthenticateKey(ctx context.Context, c KeyCredentials) (Grant, error) // ErrAuthFailed, ErrRateLimited, ErrUnavailable
	Renew(ctx context.Context, leases []Lease) ([]Renewal, error)         // ErrUnavailable
}

// KeyCredentials are one public-key attempt whose signature the server has
// already verified (SPEC-0009 D42). KeyBlob is the SSH wire-format public key
// (at most MaxKeyBlob bytes); Fingerprint is its SHA-256 fingerprint computed
// by the daemon, the only form of the key that is logged.
type KeyCredentials struct {
	Username, ServerID string
	KeyType            string
	KeyBlob            []byte
	Fingerprint        string
	ClientIP           netip.Addr
}

// AuthMethod is how a grant was authenticated (SPEC-0009 D42). A session
// keeps it for its lifetime and sends it in every lease renewal.
type AuthMethod uint8

const (
	AuthPassword  AuthMethod = iota + 1 // NodeLink SFTP_AUTH_METHOD_PASSWORD
	AuthPublicKey                       // NodeLink SFTP_AUTH_METHOD_PUBLIC_KEY
)

func (m AuthMethod) String() string {
	switch m {
	case AuthPassword:
		return "password"
	case AuthPublicKey:
		return "public_key"
	}
	return "unknown"
}

// Credentials are one password attempt. Password is a secret (S-13): it is
// never logged and renders as [redacted].
type Credentials struct {
	Username, ServerID string
	Password           secret.Secret
	ClientIP           netip.Addr
}

// Perms are the file rights of a session.
type Perms struct{ Read, ReadContent, Create, Update, Delete bool }

// Grant is a successful authentication. A password grant has AuthPassword
// and no key fields; a key grant has AuthPublicKey, the panel's sshk_ ID of
// the matched key and the key's fingerprint (SPEC-0009 D42).
type Grant struct {
	UserID, ServerID                string
	Perms                           Perms
	AuthenticatedAt, LeaseExpiresAt time.Time
	AuthVersion, GrantGeneration    uint64
	AuthMethod                      AuthMethod
	SSHKeyID, KeyFingerprint        string
}

// Lease is one live session in a RenewSftpSessions call. AuthMethod,
// SSHKeyID and KeyFingerprint are those of the session's first grant
// (SPEC-0009 D42).
type Lease struct {
	SessionID, UserID, ServerID  string
	AuthenticatedAt              time.Time
	AuthVersion, GrantGeneration uint64
	AuthMethod                   AuthMethod
	SSHKeyID, KeyFingerprint     string
}

// Renewal is the panel's answer for one Lease.
type Renewal struct {
	SessionID      string
	Valid          bool
	Perms          Perms
	LeaseExpiresAt time.Time
}

// Roots acquires the fs root of a server for the lifetime of a session.
type Roots interface {
	Acquire(ctx context.Context, serverID string) (*fs.Root, func(), error)
}

// UsageSource reports the last reconciled usage of a server (statvfs).
type UsageSource interface {
	Usage(serverID string) (used, quota int64, reconciledAt time.Time, ok bool)
}

// Authorizer checks credentials against the revocation watermark and
// freshness (D27, D28); the daemon implements it. Register comes first, then
// Check (again after the session's slots are taken); Close must be called
// within 1 s of a matching revocation and may be called at any time, also
// during admission. The server calls the returned unregister exactly once.
type Authorizer interface {
	Register(s SessionInfo) (unregister func())
	Check(s SessionInfo) error // nil, ErrRevoked or ErrStale
}

// SessionInfo identifies a session for the Authorizer.
type SessionInfo struct {
	SessionID, UserID, ServerID  string
	AuthVersion, GrantGeneration uint64
	Close                        func(reason error)
}

var (
	ErrAuthFailed  = errors.New("sftp: authentication failed")
	ErrRateLimited = errors.New("sftp: authentication rate limited")
	ErrUnavailable = errors.New("sftp: panel unavailable")
	ErrRevoked     = errors.New("sftp: session revoked")
	ErrStale       = errors.New("sftp: authorization state not fresh")
)

// Reasons a session is closed (logged; never sent to the client in detail).
var (
	errLeaseInvalid  = errors.New("sftp: panel lease invalid")
	errLeaseExpired  = errors.New("sftp: panel lease expired")
	errLifetime      = errors.New("sftp: session lifetime reached")
	errIdle          = errors.New("sftp: session idle")
	errKeepalive     = errors.New("sftp: keepalive lost")
	errPacketTooBig  = errors.New("sftp: packet length above the limit")
	errPacketTimeout = errors.New("sftp: packet not complete in time")
	errBufferStall   = errors.New("sftp: write buffer full without progress")
	errParkedTooLong = errors.New("sftp: out-of-order write data parked too long")
	errShutdown      = errors.New("sftp: server shutting down")
	errClientClosed  = errors.New("sftp: client closed")
	errPanic         = errors.New("sftp: connection handler panicked")
)

// Server is the SFTP server of one node.
type Server struct {
	cfg    Config
	lim    Limits
	auth   Authenticator
	roots  Roots
	usage  UsageSource
	authz  Authorizer
	logger *slog.Logger

	mu         sync.Mutex
	preauth    map[*preauthConn]struct{}
	preauthSeq uint64
	perIP      map[string]int // pre-auth per client IP (/64)
	perNet     map[string]int // pre-auth per /24 or /48
	sessions   map[string]*session
	slotsUS    map[string]int // sessions per (user, server)
	slotsIP    map[string]int // sessions per client IP (/64)
	writers    map[string]*writeStream
	held       map[string]chan struct{} // paths with a setstat under way (holdPath)
	copying    map[string]*copySlot     // servers with a copy of kept content under way
	copyWait   time.Duration            // how long a close waits for that place
	access     Access                   // of the node settings (SetAccess)

	budgets  *budgets
	inflight *inflightBudget
	ro       readOnlyGate // SPEC-0010 D29, D46

	// hooks for tests (nil in production)
	afterRegister func(SessionInfo)
	afterCheck    func(*session)
	delivered     func(n int)
	inGate        func(op string) // inside an admitted mutation (Filecmd method, "Close" publication)
	// inside a handler, handle method, the read loop or the response path
	// (TASK-0336 panic injection); atomic: tests swap it while sessions run.
	inHandler atomic.Pointer[func(op string)]
}

// testHook runs the inHandler test hook (nil in production).
func (s *Server) testHook(op string) {
	if hook := s.inHandler.Load(); hook != nil {
		(*hook)(op)
	}
}

// New validates cfg and returns a Server.
func New(cfg Config, a Authenticator, r Roots, u UsageSource, z Authorizer) (*Server, error) {
	if cfg.HostKey == nil || cfg.HostKey.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("sftp: the host key must be an ssh-ed25519 signer")
	}
	if a == nil || r == nil || u == nil || z == nil {
		return nil, errors.New("sftp: authenticator, roots, usage source and authorizer are required")
	}
	if cfg.RenewInterval <= 0 {
		cfg.RenewInterval = 5 * time.Minute
	}
	if cfg.AuthzLeaseInterval <= 0 {
		cfg.AuthzLeaseInterval = 60 * time.Second
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	lim := cfg.Limits.normalized()
	return &Server{
		cfg: cfg, lim: lim, auth: a, roots: r, usage: u, authz: z, logger: logger,
		preauth: map[*preauthConn]struct{}{}, perIP: map[string]int{}, perNet: map[string]int{},
		sessions: map[string]*session{}, slotsUS: map[string]int{}, slotsIP: map[string]int{},
		writers: map[string]*writeStream{}, held: map[string]chan struct{}{}, copying: map[string]*copySlot{}, copyWait: copyWait,
		budgets:  newBudgets(lim.SessionBuffer, lim.NodeBuffer, lim.BufferFairShare),
		inflight: newInflightBudget(lim),
	}, nil
}

// HostKeyFingerprint is "SHA256:<base64 without padding>" of the host key.
func (s *Server) HostKeyFingerprint() string { return ssh.FingerprintSHA256(s.cfg.HostKey.PublicKey()) }

// Serve accepts connections on ln until ctx ends or ln fails; it then closes
// every session and returns. It returns nil only when ctx ended; any accept
// failure while ctx is live, net.ErrClosed included, is returned so the
// supervisor notices that SFTP stopped.
func (s *Server) Serve(parent context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.renewLoop(ctx)
	}()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	var err error
	for {
		var c net.Conn
		c, err = ln.Accept()
		if err != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, c)
		}()
	}
	cancel()
	s.closeAll(errShutdown)
	wg.Wait()
	if parent.Err() != nil {
		return nil
	}
	return fmt.Errorf("sftp: accept: %w", err)
}

func (s *Server) closeAll(reason error) {
	s.mu.Lock()
	var all []*session
	for _, ss := range s.sessions {
		all = append(all, ss)
	}
	var pre []*preauthConn
	for p := range s.preauth {
		pre = append(pre, p)
	}
	s.mu.Unlock()
	for _, ss := range all {
		ss.close(reason)
	}
	for _, p := range pre {
		_ = p.conn.Close()
	}
}

// ipKeys returns the per-IP key (IPv6 /64) and the per-network key (IPv4
// /24, IPv6 /48) of a client address.
func ipKeys(a netip.Addr) (ip, network string) {
	a = a.Unmap()
	if !a.IsValid() {
		return "invalid", "invalid"
	}
	if a.Is4() {
		p, _ := a.Prefix(24)
		return a.String(), p.String()
	}
	p64, _ := a.Prefix(64)
	p48, _ := a.Prefix(48)
	return p64.String(), p48.String()
}

func remoteAddr(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}
