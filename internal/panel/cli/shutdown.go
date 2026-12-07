package cli

import (
	"context"
	"log/slog"
	"time"
)

// shutdownGrace bounds the HTTP server's graceful shutdown: requests in
// flight may finish within it.
const shutdownGrace = 10 * time.Second

// streamCloser ends the panel's long-lived streams at once
// (nodelink.MemRegistry). The NodeLink streams never end on their own, so
// without it a stopping panel waits the whole shutdownGrace for them
// (TASK-0301: about 10 s of every panel update's restart).
type streamCloser interface{ Shutdown() int }

// serverShutdowner is the HTTP server's graceful shutdown.
type serverShutdowner interface{ Shutdown(context.Context) error }

// stopServing stops the panel's HTTP server: it first closes the
// long-lived streams (registry, when it is a streamCloser; the nodes get
// Unavailable and reconnect to the restarted panel with their backoff), then
// shuts the server down gracefully within grace. The log line gives the
// time it took (the update timeline reads it from the journal).
func stopServing(ctx context.Context, srv serverShutdowner, registry any, grace time.Duration, logger *slog.Logger) {
	start := time.Now()
	closed := 0
	if sc, ok := registry.(streamCloser); ok {
		closed = sc.Shutdown()
	}
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	err := srv.Shutdown(shutCtx)
	took := time.Since(start).Round(time.Millisecond).String()
	if err != nil {
		logger.Warn("panel HTTP server stopped at its deadline", "node_streams_closed", closed, "duration", took, "error", err.Error())
		return
	}
	logger.Info("panel HTTP server stopped", "node_streams_closed", closed, "duration", took)
}
