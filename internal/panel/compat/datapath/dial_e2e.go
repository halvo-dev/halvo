//go:build halvo_e2e

package datapath

import (
	"context"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// dialNode in halvo_e2e builds also reaches the node of an E2E run that was
// started with --dev: on the literal loopback address of its public URL,
// without TLS and so without a key (TASK-0698). A release does not contain
// this file.
func dialNode(ctx context.Context, rawURL string, spki []byte) (*safehttp.Peer, error) {
	return safehttp.NewTestPeer(ctx, rawURL, spki)
}
