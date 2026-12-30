package datapath

import (
	"context"
	"io"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Peer is what a client dials.
type Peer = peer

// SetDial replaces safehttp.PinnedPeer, which refuses the loopback address.
func (c *Client) SetDial(dial func(ctx context.Context, rawURL string, spki []byte) (Peer, error)) {
	c.dial = dial
}

// Dial dials as a call does.
func (c *Client) Dial(ctx context.Context, rawURL string, spki []byte) (*safehttp.Peer, error) {
	p, err := c.dial(ctx, rawURL, spki)
	pinned, _ := p.(*safehttp.Peer)
	return pinned, err
}

// Busy is the number of keys, of users on a node, and of nodes with a call.
func (c *Client) Busy() [3]int {
	count := func(s *slots) int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.names)
	}
	return [3]int{count(c.keys), count(c.users), count(c.busy)}
}

// MaxDepth is maxDepth.
const MaxDepth = maxDepth

// RefusalOf is refusalOf.
func RefusalOf(endpoint datapath.Endpoint, call Call, body io.ReadCloser) (string, error) {
	return refusalOf(endpoint, call, body)
}
