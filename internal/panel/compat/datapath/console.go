package datapath

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Console opens the console of a server on its node for the bridge (D28).
// origin is the origin of the panel, the only one that the node takes. The
// handshake carries no credential: the caller sends the console token of its
// user as the first message, within the 5 seconds that the node waits for it,
// and again when it renews the token.
//
// The handshake counts as a call of the key, of its user and of the node, the
// open connection does not: the bridge has limits of its own (D29). The caller
// closes the connection. The errors are those of Do; a node that has too many
// consoles open is a *Refusal with rate_limited.
func (c *Client) Console(ctx context.Context, subj authz.Subject, nodeID, serverID, origin string) (*websocket.Conn, error) {
	release, err := c.takeKey(ctx, subj)
	if err != nil {
		return nil, err
	}
	defer release()
	const operation = "console"
	conn, err := c.connect(ctx, subj, nodeID, operation)
	if err != nil {
		return nil, err
	}
	defer conn.end()
	socket, err := conn.target.DialWebSocket(conn.ctx, "/api/servers/"+url.PathEscape(serverID)+"/console", http.Header{"Origin": {origin}}, safehttp.MaxPeerMessageBytes)
	var refused *safehttp.HandshakeError
	switch {
	case err == nil:
		return socket, nil
	case !errors.As(err, &refused):
		return nil, conn.failed(err)
	case refused.Status == http.StatusTooManyRequests:
		return nil, &Refusal{problem.RateLimited(slotWait)}
	}
	c.logger.LogAttrs(ctx, slog.LevelError, "a node refused a call of the panel", slog.String("node_id", nodeID), slog.String("operation", operation), slog.Int("status", refused.Status))
	return nil, problem.New(apierrors.Internal, "datapath: a node opened no console")
}
