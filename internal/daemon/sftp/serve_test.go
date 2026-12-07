package sftp

import (
	"context"
	"errors"
	"net"
	"testing"
)

var errListenerBroken = errors.New("listener broken")

// failingListener fails every Accept with a fixed error.
type failingListener struct {
	*pipeListener
	err error
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, l.err }

// DAEMON-03: a permanent accept failure while the daemon runs must surface to
// the supervisor instead of being reported as an orderly shutdown.
func TestServeReturnsPermanentAcceptError(t *testing.T) {
	h := newHarness(t, 0)
	for name, cause := range map[string]error{"sentinel": errListenerBroken, "closed": net.ErrClosed} {
		t.Run(name, func(t *testing.T) {
			ln := &failingListener{pipeListener: newPipeListener(), err: cause}
			err := h.srv.Serve(context.Background(), ln)
			if !errors.Is(err, cause) {
				t.Fatalf("Serve = %v, want %v", err, cause)
			}
		})
	}
}

// An accept failure caused by the shutdown itself stays a clean return.
func TestServeShutdownReturnsNil(t *testing.T) {
	h := newHarness(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	ln := newPipeListener()
	done := make(chan error, 1)
	go func() { done <- h.srv.Serve(ctx, ln) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve after cancel = %v, want nil", err)
	}
}
