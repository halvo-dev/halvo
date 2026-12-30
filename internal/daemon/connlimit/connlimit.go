// Package connlimit is the daemon's policy for the shared connection cap
// (internal/shared/connlimit, SPEC-0014 D3, D-SYS-12): the HTTP data path
// gets 40 % of the descriptor limit and SFTP 20 %; the rest stays for files
// and Docker. Over the cap an HTTP connection waits up to one second for a
// slot and is then answered with 503; an SFTP connection is closed at once
// (S-08, S-09: the caps answer instead of exhausting descriptors).
package connlimit

import (
	"crypto/tls"
	"net"
	"net/netip"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
)

// Shares of the descriptor limit (D3).
const (
	HTTPPercent = 40
	SFTPPercent = 20
	// maxLimit bounds the limit the caps are computed from (RLIM_INFINITY
	// and very large hard limits).
	maxLimit = 1 << 20
	// HTTPWait is how long an HTTP connection over the cap waits (D3).
	HTTPWait = time.Second
	// HTTPIdle is how long an HTTP connection may stay without traffic
	// while the cap is full (the panel's pressure rule, review M2).
	HTTPIdle = 10 * time.Second
)

// Listener is the shared capped listener.
type Listener = connlimit.Listener

// Limits are the caps computed from the descriptor limit.
type Limits struct {
	// NoFile is the soft RLIMIT_NOFILE after raising it to the hard limit.
	NoFile uint64
	HTTP   int
	SFTP   int
}

// FromNoFile computes the caps of a descriptor limit.
func FromNoFile(n uint64) Limits {
	l := min(n, maxLimit)
	return Limits{NoFile: n, HTTP: max(1, int(l*HTTPPercent/100)), SFTP: max(1, int(l*SFTPPercent/100))}
}

// Raise lifts the soft RLIMIT_NOFILE to the hard limit (D3) and returns
// the caps of the resulting soft limit.
func Raise() (Limits, error) {
	n, err := connlimit.RaiseNoFile()
	if err != nil {
		return Limits{}, err
	}
	return FromNoFile(n), nil
}

// HTTPPerKey is the per-client share of the HTTP cap (S-08): one client
// cannot hold every slot with idle connections.
func HTTPPerKey(cap int) int { return max(64, cap/100) }

// HTTPPerProxy is the share of a trusted proxy (TASK-0583): all its visitors
// connect from its one address. The other half stays free of it.
func HTTPPerProxy(cap int) int { return max(HTTPPerKey(cap), cap/2) }

// HTTP is the data-path listener of D3: Cap = limits.HTTP, one second of
// waiting, then 503; one client (IPv4 address or IPv6 /64) holds at most
// HTTPPerKey(cap) connections, and an address that trusted reports
// HTTPPerProxy(cap); while the cap is full, connections idle for HTTPIdle are
// closed. trusted is asked for each new connection; nil trusts none. The panel
// and the other nodes share their address with the game servers on their hosts:
// the handler belongs into InProgress of the result, so that those do not keep
// them out with connections that they leave open (TASK-0726). With
// tlsConfig the 503 is sent over TLS (HTTP/1.1 only); nil answers in cleartext
// (--dev on loopback).
func HTTP(inner net.Listener, cap int, tlsConfig *tls.Config, trusted func(peer netip.Addr) bool) *Listener {
	return connlimit.New(inner, connlimit.Options{Cap: cap, Wait: HTTPWait, PerKey: HTTPPerKey(cap), IdleUnderPressure: HTTPIdle,
		Reject: connlimit.ServiceUnavailable(tlsConfig),
		Share: func(peer netip.Addr) int {
			if trusted != nil && trusted(peer) {
				return HTTPPerProxy(cap)
			}
			return HTTPPerKey(cap)
		}})
}

// SFTP is the SFTP listener of D3: over the cap the connection is closed;
// idle sessions are never closed for pressure.
func SFTP(inner net.Listener, cap int) *Listener {
	return connlimit.New(inner, connlimit.Options{Cap: cap})
}
