//go:build !halvo_e2e

package datapath

import (
	"context"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// dialNode connects to a node by the key that it reported. Without a key there
// is no connection.
func dialNode(ctx context.Context, rawURL string, spki []byte) (*safehttp.Peer, error) {
	return safehttp.PinnedPeer(ctx, rawURL, spki)
}
