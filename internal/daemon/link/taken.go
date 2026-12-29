package link

import (
	"context"
	"sync"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// taken remembers that the node took something from the panel after its last
// event. Only the number of an event that the panel confirmed later shows that
// the panel was restored from a dump without it (restored), so one follows, also
// from a node where nothing happens (TASK-0717).
type taken struct {
	store *store.Store

	mu    sync.Mutex
	due   bool
	after uint64
}

// at is called when something of the panel has arrived: after is the last event
// that the panel may have confirmed before.
func (t *taken) at(after uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.due, t.after = true, after
}

// now is at for something that arrived just now.
func (t *taken) now(ctx context.Context) error {
	last, _, err := t.store.Cursor(ctx)
	if err == nil {
		t.at(last)
	}
	return err
}

// tell stores the event if none has followed yet.
func (t *taken) tell(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.due {
		return nil
	}
	if err := t.store.EventAfter(ctx, t.after); err != nil {
		return err
	}
	t.due = false
	return nil
}

// forgetVersions starts the revocation log again on a node without a server: it
// has no event to tell a restored panel from the one it knew. No session can be
// open there. The snapshot of the panel always names the root administrators, so
// such a node has versions again and takes a snapshot at every connection.
func (c *Client) forgetVersions(ctx context.Context, hello *daemonv1.HelloRequest) (bool, error) {
	if c.Revocations == nil || len(hello.GetServers()) > 0 || !c.Revocations.Versions() {
		return false, nil
	}
	if err := c.Revocations.Restart(ctx); err != nil {
		return false, connect.NewError(connect.CodeUnavailable, "revocation state not applied").WithCause(err)
	}
	return true, nil
}
