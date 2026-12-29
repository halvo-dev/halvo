//go:build linux || darwin

package sftp

import (
	"errors"
	"net/netip"
)

// Access is what the node settings decide about new SFTP connections
// (NodeSettings fields 26 to 28; TASK-0574). A zero number keeps the default
// of Limits.
type Access struct {
	SessionsPerUserServer int  // open sessions of one user on one server
	PreAuthPerIP          int  // unauthenticated connections of one IPv4 address or IPv6 /64
	KeyOnly               bool // no password login, for any account
}

// Bounds of the settings (node_link.proto).
const (
	maxSessionsPerUserServer = 128
	maxPreAuthPerIP          = 256
)

var (
	errKeyOnly      = errors.New("sftp: the node accepts SSH keys only")
	errSessionLimit = errors.New("sftp: session limit reached")
)

// SetAccess applies the settings to every later connection, login attempt
// and session; it never ends an open session. After it returned with KeyOnly
// set, no password login becomes a session, one that was under way included
// (refuseSessionLocked), and every later attempt is refused without the panel.
// An attempt that passed that check just before may still ask the panel: the
// setting does not wait for a login that is under way.
func (s *Server) SetAccess(a Access) {
	a.SessionsPerUserServer = min(max(a.SessionsPerUserServer, 0), maxSessionsPerUserServer)
	a.PreAuthPerIP = min(max(a.PreAuthPerIP, 0), maxPreAuthPerIP)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = a
}

// keyOnly reports whether password logins are refused.
func (s *Server) keyOnly() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.access.KeyOnly
}

// preauthFullLocked reports whether the address or its network holds its
// share of unauthenticated connections. A limit per address above the fixed
// one per network raises that one too, otherwise the setting had no effect.
func (s *Server) preauthFullLocked(ip, network string) bool {
	perIP := s.lim.PreAuthPerIP
	if s.access.PreAuthPerIP > 0 {
		perIP = s.access.PreAuthPerIP
	}
	return s.perIP[ip] >= perIP || s.perNet[network] >= max(s.lim.PreAuthPerNet, perIP)
}

// refuseSessionLocked is the reason ss gets no session slot, or nil. The
// fixed limit per address follows a higher one per user and server, so that
// one user can reach it from one address.
func (s *Server) refuseSessionLocked(ss *session) error {
	if s.access.KeyOnly && ss.authMethod != AuthPublicKey {
		return errKeyOnly
	}
	perUser := s.lim.SessionsPerUserServer
	if s.access.SessionsPerUserServer > 0 {
		perUser = s.access.SessionsPerUserServer
	}
	if len(s.sessions) >= s.lim.SessionsPerNode || s.slotsIP[ss.ipKey] >= max(s.lim.SessionsPerIP, perUser) || s.slotsUS[ss.usKey] >= perUser {
		return errSessionLimit
	}
	return nil
}

// refusePassword logs a password attempt on a key-only node; the panel is
// not asked.
func (s *Server) refusePassword(clientIP netip.Addr, serverID string) {
	s.logger.Info("sftp authentication failed", "client_ip", clientIP.String(), "server_id", serverID, "auth_method", AuthPassword.String(), "key_fingerprint", "", "reason", "key_only")
}
