package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/shared/clientip"
)

// refusalLogInterval bounds the log lines about refused forwarding headers: a
// client behind the proxy can cause them as often as it likes.
const refusalLogInterval = time.Minute

// RealIP finds the client of every request behind the trusted proxies of cfg
// (SPEC-0017 D10). The per-IP limits, the activity and the logs of next use it.
// A trusted proxy whose forwarding headers name no client gets 400.
func RealIP(cfg clientip.Config, logger *slog.Logger, next http.Handler) http.Handler {
	var logged atomic.Int64
	return clientip.Middleware(cfg, func(w http.ResponseWriter, r *http.Request) {
		if now, last := time.Now().UnixNano(), logged.Load(); now-last >= int64(refusalLogInterval) && logged.CompareAndSwap(last, now) {
			logger.Warn("a request of a trusted proxy has invalid forwarding headers and is refused", "peer_ip", clientip.Peer(r).String())
		}
		baseHeaders(w)
		writeProblem(w, apierrors.BadRequest, nil, true)
	}, next)
}

// requestOrigin is the client and the socket peer of r. Without RealIP the
// client is the peer.
func requestOrigin(r *http.Request) clientip.ClientIP {
	if c, ok := clientip.FromContext(r.Context()); ok {
		return c
	}
	peer := clientip.Peer(r)
	return clientip.ClientIP{Client: peer, Peer: peer}
}

// limitKey is what the per-IP limits count a client by: its IPv4 address or its
// IPv6 /64 (S-08).
func limitKey(client netip.Addr) (string, error) {
	switch {
	case !client.IsValid():
		return "", errors.New("api: no client address")
	case client.Is6():
		return netip.PrefixFrom(client, 64).Masked().String(), nil
	}
	return client.String(), nil
}

// eventIP is the client address in the activity events of r.
func eventIP(r *http.Request) string { return activity.ClientIP(requestOrigin(r).Client.String()) }

// requestLogger names the client of r in a log line, with the socket peer next
// to it: behind a proxy they differ.
func (f *Files) requestLogger(r *http.Request) *slog.Logger {
	from := requestOrigin(r)
	return f.logger().With("client_ip", from.Client.String(), "peer_ip", from.Peer.String())
}
