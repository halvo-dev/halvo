//go:build linux || darwin

package sftp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/shared/ids"
)

// The algorithm lists of § 5.2: no CBC, SHA-1, DSA or RSA host keys.
var (
	keyExchanges = []string{ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519, "curve25519-sha256@libssh.org"}
	ciphers      = []string{ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM, ssh.CipherAES128GCM}
	macs         = []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM}
)

const serverVersion = "SSH-2.0-Halvo"

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,31}$`)

// splitUsername splits "<username>.<server_id>" at the last '.' and checks
// both halves before any panel call.
func splitUsername(full string) (user, serverID string, ok bool) {
	i := strings.LastIndexByte(full, '.')
	if i <= 0 || i == len(full)-1 {
		return "", "", false
	}
	user, serverID = full[:i], full[i+1:]
	if !usernamePattern.MatchString(user) || !ids.Valid(ids.Server, serverID) {
		return "", "", false
	}
	return user, serverID, true
}

// preauthConn is a connection that has not finished handshake, auth and
// admission.
type preauthConn struct {
	conn      net.Conn
	ip, net   string
	seq       uint64 // admission order; the lowest is the oldest
	releaseMu sync.Once
}

// admitPreauth takes the pre-auth slots of c: per IP and per network the
// connection is refused at the cap; per node evicteeLocked is closed.
func (s *Server) admitPreauth(c net.Conn) (*preauthConn, bool) {
	ip, network := ipKeys(remoteAddr(c))
	p := &preauthConn{conn: c, ip: ip, net: network}
	s.mu.Lock()
	s.preauthSeq++
	p.seq = s.preauthSeq
	if s.preauthFullLocked(ip, network) {
		s.mu.Unlock()
		return nil, false
	}
	var evicted *preauthConn
	if len(s.preauth) >= s.lim.PreAuthPerNode {
		evicted = s.evicteeLocked()
		s.releasePreauthLocked(evicted)
	}
	s.preauth[p] = struct{}{}
	s.perIP[ip]++
	s.perNet[network]++
	s.mu.Unlock()
	if evicted != nil {
		_ = evicted.conn.Close()
	}
	return p, true
}

// evicteeLocked is the connection that makes room on a full node: the oldest
// one of the address (IPv6: the /64) that holds the most. An address that
// fills the node evicts itself, not the one connection of somebody else.
func (s *Server) evicteeLocked() *preauthConn {
	var out *preauthConn
	for q := range s.preauth {
		if out == nil || s.perIP[q.ip] > s.perIP[out.ip] || s.perIP[q.ip] == s.perIP[out.ip] && q.seq < out.seq {
			out = q
		}
	}
	return out
}

func (s *Server) releasePreauthLocked(p *preauthConn) {
	if _, ok := s.preauth[p]; !ok {
		return
	}
	delete(s.preauth, p)
	if s.perIP[p.ip]--; s.perIP[p.ip] <= 0 {
		delete(s.perIP, p.ip)
	}
	if s.perNet[p.net]--; s.perNet[p.net] <= 0 {
		delete(s.perNet, p.net)
	}
}

func (s *Server) releasePreauth(p *preauthConn) {
	p.releaseMu.Do(func() {
		s.mu.Lock()
		s.releasePreauthLocked(p)
		s.mu.Unlock()
	})
}

// handle runs one TCP connection: pre-auth slots, handshake and
// authentication within HandshakeTimeout, admission, then the session.
// A panic on this goroutine (a crafted packet in the handshake or auth
// path, T-D03) is contained to this connection: see recoverConn.
func (s *Server) handle(ctx context.Context, c net.Conn) {
	var ss *session
	defer func() {
		if r := recover(); r != nil {
			s.recoverConn(r, c, ss)
		}
	}()
	p, ok := s.admitPreauth(c)
	if !ok {
		_ = c.Close()
		return
	}
	defer s.releasePreauth(p)
	clientIP := remoteAddr(c)
	_ = c.SetDeadline(time.Now().Add(s.lim.HandshakeTimeout))
	// The whole pre-auth phase (handshake, auth, admission) is bounded.
	deadline := time.AfterFunc(s.lim.HandshakeTimeout, func() { _ = c.Close() })

	auth := &connAuth{s: s, ctx: ctx, clientIP: clientIP}
	sconn, chans, reqs, err := ssh.NewServerConn(c, auth.config())
	if err != nil {
		deadline.Stop()
		_ = c.Close()
		return
	}
	if !auth.granted {
		deadline.Stop()
		_ = sconn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	grant := auth.grant
	ss, err = s.admit(ctx, sconn, grant, clientIP)
	if err != nil {
		deadline.Stop()
		s.logger.Info("sftp session refused", "client_ip", clientIP.String(), "server_id", grant.ServerID, "user_id", grant.UserID, "reason", err.Error())
		_ = sconn.Close()
		return
	}
	if !deadline.Stop() {
		ss.close(context.DeadlineExceeded)
		return
	}
	_ = c.SetDeadline(time.Time{})
	s.releasePreauth(p)
	ss.run(chans)
}

// recoverConn contains a panic of one connection's goroutine (T-D03): it
// logs at ERROR, closes the connection and its session (the deferred
// pre-auth release has already run) and returns, so Serve keeps serving
// every other connection. The log carries the panic's type, a runtime
// error's text and the call stack as function, file and line only: never
// the panic value or argument words, which may hold credentials.
func (s *Server) recoverConn(r any, c net.Conn, ss *session) {
	clientIP, panicType, stack := remoteAddr(c).String(), fmt.Sprintf("%T", r), panicStack()
	var runtimeError, sessionID, serverID, userID string
	if re, ok := r.(runtime.Error); ok {
		runtimeError = re.Error()
	}
	if ss != nil {
		sessionID, serverID, userID = ss.id, ss.info.ServerID, ss.info.UserID
	}
	s.logger.Error("sftp connection panic", "client_ip", clientIP, "panic_type", panicType, "runtime_error", runtimeError,
		"session_id", sessionID, "server_id", serverID, "user_id", userID, "stack", stack)
	if ss != nil {
		ss.close(errPanic)
	}
	_ = c.Close()
}

// panicStack is the stack of the panicking goroutine as "function
// file:line" lines, without argument values.
func panicStack() string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs) // runtime.Callers, panicStack, recoverConn
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s %s:%d\n", f.Function, f.File, f.Line)
		if !more {
			break
		}
	}
	return b.String()
}

func authReason(err error) string {
	switch {
	case errors.Is(err, ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	case err == nil, errors.Is(err, errInvalidGrant):
		return "invalid_grant"
	}
	return "invalid_credentials"
}
