package fileops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/store"
)

// AC-58 (D63): a file operation whose completion is delayed is canceled;
// CancelServer returns only once it has exited and released its root; new
// operations of the server fail server_deleting.
// AC: SPEC-0005 AC-58
func TestCancelServerWaitsForDelayedOperation(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.write("a.txt", "hello")
	started, release := make(chan struct{}), make(chan struct{})
	h.hook = func(point string, _ *store.FileOperation) error {
		if point == "started" {
			close(started)
			<-release
		}
		return nil
	}
	h.m.Start(context.Background())
	op := h.op("compress", []string{"a.txt"}, "a.zip")
	h.submit(op)
	<-started
	done := make(chan error, 1)
	go func() { done <- h.m.CancelServer(context.Background(), h.serverID) }()
	select {
	case err := <-done:
		t.Fatal("CancelServer returned while the operation still runs", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := h.wait(op.ID); got.State != store.OpCanceled {
		t.Fatal("state", got.State, got.ErrorType)
	}
	if err := h.m.Submit(context.Background(), h.op("compress", []string{"a.txt"}, "b.zip")); !errors.Is(err, ErrDeleting) {
		t.Fatal("submission after CancelServer", err)
	}
	// Idempotent.
	if err := h.m.CancelServer(context.Background(), h.serverID); err != nil {
		t.Fatal(err)
	}
}
