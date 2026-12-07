package cli

import (
	"crypto/tls"
	"net"
	"time"

	"github.com/halvo/halvo/internal/shared/connlimit"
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
// handshake, an idle keep-alive) are closed to make room.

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

// newLimitListener caps inner at limit connections (D3). With tlsConfig
// the 503 is answered inside TLS (the TLS layer sits above the cap).
func newLimitListener(inner net.Listener, limit int, tlsConfig *tls.Config) *connlimit.Listener {
	return connlimit.New(inner, connlimit.Options{
		Cap: limit, Wait: capWait, Overflow: max(minOverflow, limit/100),
		PerKey: max(minPerSource, limit*perSourcePercent/100), RejectOverKey: true, IdleUnderPressure: pressureIdle,
		Reject: connlimit.ServiceUnavailable(tlsConfig),
	})
}
