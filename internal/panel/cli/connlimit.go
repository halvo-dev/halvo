package cli

import (
	"crypto/tls"
	"net"
	"net/netip"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// The panel's policy for the shared connection cap (internal/shared/
// connlimit; SPEC-0014 D3, D-SYS-12; TASK-0135): at start serve raises
// RLIMIT_NOFILE soft to hard and caps its HTTP listeners together at 40 %
// of the limit (the HTTPS listener and, with automatic TLS, the
// ACME/redirect listener); the rest stays for the database pool, log
// files, restic and the gateways. Over the cap a connection waits up to
// capWait for a slot and is then answered 503.
//
// Within the cap (review M2): one source network (an IPv4 address, an
// IPv6 /64) holds at most perSourcePercent of it, and while the cap is
// full, connections without traffic for pressureIdle (a stalled TLS
// handshake, an idle keep-alive) are closed to make room. All visitors behind a
// trusted proxy have its address, so such an address holds up to half of the
// cap, as on the nodes (TASK-0749); the other half stays free of it.
//
// Within the share of a source network (TASK-0738): the game servers of a node
// have its address, so when the share is used up, a new connection takes the
// place of the one that has been without a request of a node or of a logged-in
// user for the longest (connlimit.Listener.Identified).

const (
	// capPercent is the listeners' share of RLIMIT_NOFILE (D3).
	capPercent = 40
	// minCap and maxCap bound the cap of a tiny or an unlimited limit.
	minCap, maxCap = 16, 1 << 20
	// redirectShareDiv: the ACME/redirect listener gets 1/8 of the cap
	// (at least minCap), the HTTPS listener the rest.
	redirectShareDiv = 8
	// capWait is how long Accept waits for a free slot (D3).
	capWait = time.Second
	// perSourcePercent is one source network's share of the cap, at least
	// minPerSource connections.
	perSourcePercent, minPerSource = 10, 4
	// pressureIdle is how long a connection may stay without traffic while
	// the cap is full.
	pressureIdle = 10 * time.Second
	// minOverflow is the floor of the connections waiting for a slot or
	// being answered 503; beyond it a connection is closed at once.
	minOverflow = 32
)

// connCap is the listener cap for an RLIMIT_NOFILE soft limit (D3).
func connCap(limit uint64) int {
	if limit > maxCap*100/capPercent { // also an unlimited (RLIM_INFINITY) limit, without overflow
		return maxCap
	}
	c := limit * capPercent / 100
	if c < minCap {
		return minCap
	}
	return int(c)
}

// splitCap divides a cap between the HTTPS listener and the ACME/redirect
// listener (review M1); together they stay within it (above the floors).
func splitCap(total int) (main, redirect int) {
	redirect = max(minCap, total/redirectShareDiv)
	return max(minCap, total-redirect), redirect
}

// perSource is the share of one source network in a cap, and perProxy the one of
// a trusted proxy.
func perSource(limit int) int { return max(minPerSource, limit*perSourcePercent/100) }
func perProxy(limit int) int  { return max(perSource(limit), limit/2) }

// newLimitListener caps inner at limit connections (D3). With tlsConfig
// the 503 is answered inside TLS (the TLS layer sits above the cap). trusted
// is asked for each new connection whether its address is a trusted proxy; it
// must not block.
func newLimitListener(inner net.Listener, limit int, tlsConfig *tls.Config, trusted func(netip.Addr) bool) *connlimit.Listener {
	return connlimit.New(inner, connlimit.Options{
		Cap: limit, Wait: capWait, Overflow: max(minOverflow, limit/100),
		PerKey: perSource(limit), RejectOverKey: true, IdleUnderPressure: pressureIdle,
		Reject: connlimit.ServiceUnavailable(tlsConfig),
		Share: func(peer netip.Addr) int {
			if trusted(peer) {
				return perProxy(limit)
			}
			return perSource(limit)
		},
	})
}

// panelServer is the server of the panel with its listener, which caps inner at
// limit connections. Over the cap a connection waits for capWait and then gets
// 503 (D3).
func panelServer(inner net.Listener, limit int, trusted func(netip.Addr) bool, cfg httpserver.Config) (*httpserver.Server, *connlimit.Listener, error) {
	l := newLimitListener(inner, limit, cfg.TLSConfig, trusted)
	cfg.Handler = l.Identified(cfg.Handler)
	srv, err := httpserver.New(cfg)
	if err != nil {
		_ = l.Close()
		return nil, nil, err
	}
	return srv, l, nil
}
