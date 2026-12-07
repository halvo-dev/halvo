package fileops

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func TestRestoreDrainsParallelFileOperationAndAcceptsAfterRelease(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.write("a.txt", "hello")
	var fenced atomic.Bool
	h.m.Fenced = func(context.Context, string) bool { return fenced.Load() }
	started, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	h.hook = func(point string, _ *store.FileOperation) error {
		if point == "started" && first.CompareAndSwap(false, true) {
			close(started)
			<-release
		}
		return nil
	}
	h.m.Start(t.Context())
	op := h.op("compress", []string{"a.txt"}, "a.zip")
	h.submit(op)
	<-started
	canceled := make(chan struct{})
	h.m.mu.Lock()
	live := h.m.ops[op.ID]
	cancel := live.cancel
	live.cancel = func(reason error) { cancel(reason); close(canceled) }
	h.m.mu.Unlock()
	fenced.Store(true)
	done := make(chan error, 1)
	go func() { done <- h.m.DrainRestore(t.Context(), h.serverID) }()
	<-canceled
	select {
	case err := <-done:
		t.Fatal("restore drain returned with a held root", err)
	default:
	}
	if err := h.m.Submit(t.Context(), h.op("compress", []string{"a.txt"}, "b.zip")); runtime.Code(err) != "server_restoring" {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if result := h.wait(op.ID); result.State != store.OpCanceled {
		t.Fatal(result.State, result.ErrorType)
	}
	fenced.Store(false)
	if err := h.m.Submit(t.Context(), h.op("compress", []string{"a.txt"}, "b.zip")); err != nil {
		t.Fatal("completion left a tombstone", err)
	}
}
