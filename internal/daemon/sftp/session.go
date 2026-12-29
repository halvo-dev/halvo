//go:build linux || darwin

package sftp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// session is one authenticated SFTP connection (state active until closed).
type session struct {
	srv      *Server
	id       string
	conn     *ssh.ServerConn
	clientIP netip.Addr
	ipKey    string
	usKey    string
	info     SessionInfo
	ctx      context.Context
	cancel   context.CancelCauseFunc

	// The first grant's method and key (SPEC-0009 D42); immutable, sent in
	// every lease renewal.
	authMethod     AuthMethod
	sshKeyID       string
	keyFingerprint string

	mu             sync.Mutex
	perms          Perms
	authAt         time.Time
	leaseExpiresAt time.Time
	handles        int
	closed         bool
	serving        bool // RequestServer owns workers/queues; guarded by mu
	cancelDone     bool // cancellation and write-stream abort completed
	finalizing     bool
	requestChannel ssh.Channel
	reason         error
	slotted        bool // holds its node, IP and (user, server) slots (guarded by srv.mu)

	root        *fs.Root
	releaseRoot func()
	unregister  func()

	timers     []*time.Timer
	idle       *time.Timer
	leaseT     *time.Timer
	done       chan struct{}
	buffered   int64       // write data held in reorder windows (guarded by srv.budgets)
	budgetDone bool        // the session's budget was released (guarded by srv.budgets)
	released   uint64      // releases of the session's budget (guarded by srv.budgets)
	flight     flightUsage // guarded by srv.inflight.mu
	flightDone bool        // no further admission after close; guarded by srv.inflight.mu

	calls callGate // handler calls and handles in flight (panic containment)
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return "sftp_" + hex.EncodeToString(b[:])
}

// admit runs § 5.4: register the session with the Authorizer, then check the
// grant against the watermark (register-then-check, D28), then take the
// session slots and acquire the server's root.
func (s *Server) admit(ctx context.Context, conn *ssh.ServerConn, g Grant, clientIP netip.Addr) (*session, error) {
	ipKey, _ := ipKeys(clientIP)
	ss := &session{
		srv: s, id: newSessionID(), conn: conn, clientIP: clientIP, ipKey: ipKey,
		usKey: g.UserID + "\x00" + g.ServerID,
		perms: g.Perms, authAt: g.AuthenticatedAt, leaseExpiresAt: g.LeaseExpiresAt,
		authMethod: g.AuthMethod, sshKeyID: g.SSHKeyID, keyFingerprint: g.KeyFingerprint,
		done: make(chan struct{}),
	}
	// SPEC-0014 D15, D36: SFTP never bypasses the egg file denylist, whatever
	// the caller's context carries.
	ss.ctx, ss.cancel = context.WithCancelCause(fs.EnforceDenylist(ctx))
	ss.info = SessionInfo{
		SessionID: ss.id, UserID: g.UserID, ServerID: g.ServerID,
		AuthVersion: g.AuthVersion, GrantGeneration: g.GrantGeneration,
		Close: func(reason error) { go ss.close(reason) },
	}
	unregister := s.authz.Register(ss.info)
	var once sync.Once
	ss.unregister = func() { once.Do(unregister) } // admit and close may both call it
	if s.afterRegister != nil {
		s.afterRegister(ss.info)
	}
	if err := s.authz.Check(ss.info); err != nil {
		ss.unregister()
		return nil, err
	}
	if s.afterCheck != nil {
		s.afterCheck(ss)
	}
	if !g.LeaseExpiresAt.After(time.Now()) {
		ss.unregister()
		return nil, errLeaseExpired
	}
	// Take the slots under s.mu while the session is provably open; close
	// releases them through ss.slotted on every later path.
	s.mu.Lock()
	if err := s.refuseSessionLocked(ss); err != nil {
		s.mu.Unlock()
		ss.unregister()
		return nil, err
	}
	ss.mu.Lock()
	if ss.closed {
		reason := ss.reason
		ss.mu.Unlock()
		s.mu.Unlock()
		ss.unregister()
		return nil, reason
	}
	ss.slotted = true
	s.sessions[ss.id] = ss
	s.slotsIP[ipKey]++
	s.slotsUS[ss.usKey]++
	ss.mu.Unlock()
	s.mu.Unlock()
	// Re-check after the slots are visible (D28, D42/D43): a revocation
	// that raced the first Check either closed the session above, or is
	// seen now, or will find it registered and close it.
	if err := s.authz.Check(ss.info); err != nil {
		ss.close(err)
		return nil, err
	}
	root, release, err := s.roots.Acquire(ss.ctx, g.ServerID)
	if err == nil && !root.RecoveryActive() {
		release() // writes would run without the D44/D48 recovery area
		err = fs.ErrNoRecovery
	}
	if err != nil {
		ss.close(err)
		return nil, err
	}
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		release()
		return nil, ss.reason
	}
	ss.root, ss.releaseRoot = root, release
	ss.mu.Unlock()
	return ss, nil
}

// activity reports one completed operation of this session (SPEC-0008 D10).
func (ss *session) activity(name gen.Name, p string) {
	if a := ss.srv.cfg.Activity; a != nil {
		ip := ""
		if ss.clientIP.IsValid() {
			ip = ss.clientIP.Unmap().WithZone("").String()
		}
		a.SFTP(name, ss.info.ServerID, ss.info.UserID, ip, p)
	}
}

// run serves the channels until the session ends.
func (ss *session) run(chans <-chan ssh.NewChannel) {
	s := ss.srv
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return
	}
	ss.timers = append(ss.timers,
		time.AfterFunc(s.lim.MaxLifetime, func() { ss.close(errLifetime) }),
	)
	ss.idle = time.AfterFunc(s.lim.IdleTimeout, func() { ss.close(errIdle) })
	ss.leaseT = time.AfterFunc(time.Until(ss.leaseExpiresAt), func() { ss.close(errLeaseExpired) })
	ss.mu.Unlock()
	go ss.keepalive()
	go ss.authzLease()
	go func() {
		_ = ss.conn.Wait()
		ss.close(errClientClosed)
	}()
	s.logger.Info("sftp session opened", "session_id", ss.id, "user_id", ss.info.UserID, "server_id", ss.info.ServerID, "client_ip", ss.clientIP.String(),
		"auth_method", ss.authMethod.String(), "ssh_key_id", ss.sshKeyID, "key_fingerprint", ss.keyFingerprint)
	started := false
	for nc := range chans {
		if nc.ChannelType() != "session" || started {
			_ = nc.Reject(ssh.Prohibited, "only one session channel")
			continue
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			continue
		}
		started = true
		go ss.channel(ch, reqs)
	}
	ss.close(errClientClosed)
	<-ss.done
}

// channel accepts only the "sftp" subsystem; shell, exec, pty, env, X11,
// agent forwarding and every other request are refused.
// A panic here closes only this session (T-D03).
func (ss *session) channel(ch ssh.Channel, reqs <-chan *ssh.Request) {
	serving := false
	defer func() {
		if r := recover(); r != nil {
			ss.recovered("channel", r)
			ss.close(errPanic)
			_ = ch.Close()
		}
	}()
	for req := range reqs {
		ss.srv.testHook("channel")
		ok := !serving && req.Type == "subsystem" && isSFTPSubsystem(req.Payload)
		if req.WantReply {
			_ = req.Reply(ok, nil)
		}
		if ok {
			serving = true
			go ss.serveSFTP(ch)
		}
	}
	if !serving {
		_ = ch.Close()
	}
}

func isSFTPSubsystem(payload []byte) bool {
	return len(payload) == 4+4 && string(payload) == "\x00\x00\x00\x04sftp"
}

// serveSFTP serves the subsystem with every handler, and every handle it
// returns, wrapped in panic containment (contain.go).
func (ss *session) serveSFTP(ch ssh.Channel) {
	h := newSafeHandlers(&handlers{ss: ss})
	ss.serveRequests(ch, sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h})
}

// serveRequests runs pkg/sftp's request server until the channel ends. A
// panic on this goroutine (pkg/sftp's packet decoding) closes only this
// session: it then waits for handler calls still in flight on pkg/sftp's
// workers and closes the handles they left open before the session's root
// and slots are released.
func (ss *session) serveRequests(ch ssh.Channel, handlers sftp.Handlers) {
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		_ = ch.Close()
		return
	}
	ss.serving = true
	ss.requestChannel = ch
	ss.mu.Unlock()
	rw := newFramer(ss, ch)
	defer func() {
		if r := recover(); r != nil {
			ss.recovered("serve", r)
			ss.exitStatus(ch, errPanic, errPanic)
			ss.close(errPanic)
			ss.calls.stop()
		}
		rw.stopOutputTimer()
		ss.mu.Lock()
		ss.serving = false
		ss.requestChannel = nil
		ss.mu.Unlock()
		ss.close(errClientClosed)
		ss.finishClose()
	}()
	rs := sftp.NewRequestServer(rw, handlers, sftp.WithRSMaxTxPacket(32<<10))
	err := rs.Serve() // after a clean end every response is written (framer.Read)
	ss.exitStatus(ch, err, errClientClosed)
	_ = rs.Close()
	if ss.conn != nil {
		// The client ends the connection once it has read the status. Ending
		// it here at once would make ssh report a lost connection.
		t := time.AfterFunc(clientEndWait, func() { ss.close(errClientClosed) })
		defer t.Stop()
		<-ss.ctx.Done()
	}
}

// clientEndWait is how long the client has to read the exit status, and to end
// the connection after it. The session keeps its slot meanwhile.
const clientEndWait = 5 * time.Second

// exitStatus tells the client how the subsystem ended (RFC 4254 § 6.10): 0
// when the client ended it with no handle open, else 1. scp passes it on as
// its own exit status and fails without one. A client that does not read
// loses the connection for reason.
func (ss *session) exitStatus(ch ssh.Channel, err, reason error) {
	status := struct{ Status uint32 }{}
	if err != nil && !errors.Is(err, io.EOF) {
		status.Status = 1
	}
	t := time.AfterFunc(clientEndWait, func() { ss.close(reason) })
	defer t.Stop()
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&status)) // fails when the connection is gone
}

// touch records SFTP activity for the idle timeout.
func (ss *session) touch() {
	ss.mu.Lock()
	if !ss.closed && ss.idle != nil {
		ss.idle.Reset(ss.srv.lim.IdleTimeout)
	}
	ss.mu.Unlock()
}

// keepalive sends keepalive@openssh.com every interval, at most one at a
// time (x/crypto serializes global requests, so a second one would only
// queue behind an unanswered one); every interval that ends with the request
// still unanswered counts as missed, and KeepaliveMissed in a row close the
// session.
func (ss *session) keepalive() {
	lim := ss.srv.lim
	missed := 0
	t := time.NewTicker(lim.KeepaliveInterval)
	defer t.Stop()
	var answered chan struct{} // the request in flight; nil if none
	for {
		select {
		case <-ss.ctx.Done():
			return
		case <-t.C:
		}
		if answered != nil {
			select {
			case <-answered:
				missed = 0
			default:
				missed++
				if missed >= lim.KeepaliveMissed {
					ss.close(errKeepalive)
					return
				}
				continue
			}
		}
		a := make(chan struct{})
		answered = a
		go func() {
			if _, _, err := ss.conn.SendRequest("keepalive@openssh.com", true, nil); err == nil {
				close(a)
			}
		}()
	}
}

// authzLease re-checks the credential against the watermark and freshness
// every AuthzLeaseInterval (D27).
func (ss *session) authzLease() {
	t := time.NewTicker(ss.srv.cfg.AuthzLeaseInterval)
	defer t.Stop()
	for {
		select {
		case <-ss.ctx.Done():
			return
		case <-t.C:
			if err := ss.srv.authz.Check(ss.info); err != nil {
				ss.close(err)
				return
			}
		}
	}
}

// renewLoop renews the panel lease of every live session every
// RenewInterval in batches of at most LeaseBatch (§ 5.8). A failed call
// keeps every lease until its expiry.
func (s *Server) renewLoop(ctx context.Context) {
	t := time.NewTicker(s.cfg.RenewInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.renewAll(ctx)
		}
	}
}

func (s *Server) renewAll(ctx context.Context) {
	s.mu.Lock()
	live := make([]*session, 0, len(s.sessions))
	for _, ss := range s.sessions {
		live = append(live, ss)
	}
	s.mu.Unlock()
	for start := 0; start < len(live); start += s.lim.LeaseBatch {
		batch := live[start:min(start+s.lim.LeaseBatch, len(live))]
		leases := make([]Lease, 0, len(batch))
		byID := make(map[string]*session, len(batch))
		for _, ss := range batch {
			ss.mu.Lock()
			leases = append(leases, Lease{SessionID: ss.id, UserID: ss.info.UserID, ServerID: ss.info.ServerID,
				AuthenticatedAt: ss.authAt, AuthVersion: ss.info.AuthVersion, GrantGeneration: ss.info.GrantGeneration,
				AuthMethod: ss.authMethod, SSHKeyID: ss.sshKeyID, KeyFingerprint: ss.keyFingerprint})
			ss.mu.Unlock()
			byID[ss.id] = ss
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		renewals, err := s.auth.Renew(rctx, leases)
		cancel()
		if err != nil {
			s.logger.Warn("sftp lease renewal failed; leases kept until expiry", "sessions", len(leases), "error", err.Error())
			continue
		}
		for _, r := range renewals {
			ss := byID[r.SessionID]
			if ss == nil {
				continue
			}
			delete(byID, r.SessionID)
			if !r.Valid {
				ss.close(errLeaseInvalid)
				continue
			}
			ss.renewed(r)
		}
	}
}

func (ss *session) renewed(r Renewal) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.closed {
		return
	}
	ss.perms = r.Perms
	if r.LeaseExpiresAt.After(ss.leaseExpiresAt) {
		ss.leaseExpiresAt = r.LeaseExpiresAt
		if ss.leaseT != nil {
			ss.leaseT.Reset(time.Until(r.LeaseExpiresAt))
		}
	}
}

func (ss *session) currentPerms() Perms {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.perms
}

// close ends the session (idempotent): every write stream is aborted (its
// temporary file removed through fs), every handle and the root are
// released, slots and buffer budget are freed and the session unregistered.
func (ss *session) close(reason error) {
	ss.mu.Lock()
	if ss.closed {
		ss.mu.Unlock()
		return
	}
	ss.closed = true
	ss.reason = reason
	for _, t := range append(ss.timers, ss.idle, ss.leaseT) {
		if t != nil {
			t.Stop()
		}
	}
	ch := ss.requestChannel
	ss.mu.Unlock()
	ss.cancel(reason)
	if ss.conn != nil {
		_ = ss.conn.Close()
	}
	if ch != nil {
		_ = ch.Close()
	}
	s := ss.srv
	for _, w := range s.streamsOf(ss) {
		w.abort()
	}
	ss.mu.Lock()
	ss.cancelDone = true
	ss.mu.Unlock()
	ss.finishClose()
}

// A canceled connection still consumes its session slot/floor until every
// request worker has returned. Reconnection cannot recycle live credits.
func (ss *session) finishClose() {
	ss.mu.Lock()
	if !ss.cancelDone || ss.serving || ss.finalizing {
		ss.mu.Unlock()
		return
	}
	ss.finalizing = true
	reason := ss.reason
	ss.mu.Unlock()
	s := ss.srv
	s.inflight.closeSession(ss)
	s.budgets.releaseSession(ss)
	s.mu.Lock()
	if ss.slotted {
		ss.slotted = false
		delete(s.sessions, ss.id)
		if s.slotsIP[ss.ipKey]--; s.slotsIP[ss.ipKey] <= 0 {
			delete(s.slotsIP, ss.ipKey)
		}
		if s.slotsUS[ss.usKey]--; s.slotsUS[ss.usKey] <= 0 {
			delete(s.slotsUS, ss.usKey)
		}
	}
	s.mu.Unlock()
	ss.mu.Lock()
	release := ss.releaseRoot
	ss.releaseRoot = nil
	ss.mu.Unlock()
	if release != nil {
		release()
	}
	if ss.unregister != nil {
		ss.unregister()
	}
	close(ss.done)
	s.logger.Info("sftp session closed", "session_id", ss.id, "user_id", ss.info.UserID, "server_id", ss.info.ServerID, "reason", reasonText(reason))
}

func reasonText(err error) string {
	if err == nil {
		return "closed"
	}
	return err.Error()
}

// openHandle counts a handle against MaxHandles.
func (ss *session) openHandle() bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.closed || ss.handles >= ss.srv.lim.MaxHandles {
		return false
	}
	ss.handles++
	return true
}

func (ss *session) closeHandle() {
	ss.mu.Lock()
	ss.handles--
	ss.mu.Unlock()
}
