package cli

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"
)

type fakeStreams struct{ closed bool }

func (s *fakeStreams) Shutdown() int { s.closed = true; return 2 }

type fakeServer struct {
	streams        *fakeStreams
	closedBefore   bool
	deadlineWithin time.Duration
}

func (s *fakeServer) Shutdown(ctx context.Context) error {
	s.closedBefore = s.streams.closed
	if d, ok := ctx.Deadline(); ok {
		s.deadlineWithin = time.Until(d)
	}
	return nil
}

// TASK-0301: the long-lived NodeLink streams close before the HTTP server
// shuts down, and the graceful shutdown stays bounded by its grace.
// Task: TASK-0301 AC-03
func TestStopServingClosesStreamsFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		streams := &fakeStreams{}
		srv := &fakeServer{streams: streams}
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // SIGTERM: the serve context is already done
		stopServing(ctx, srv, streams, shutdownGrace, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if !srv.closedBefore {
			t.Fatal("the HTTP server shut down before the streams were closed")
		}
		if srv.deadlineWithin <= 0 || srv.deadlineWithin > shutdownGrace {
			t.Fatalf("shutdown deadline %v, want within (0, %v]", srv.deadlineWithin, shutdownGrace)
		}
	})
}

// A registry without Shutdown (another implementation) still shuts the
// server down.
func TestStopServingWithoutStreamCloser(t *testing.T) {
	srv := &fakeServer{streams: &fakeStreams{}}
	stopServing(t.Context(), srv, struct{}{}, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if srv.deadlineWithin <= 0 {
		t.Fatal("server not shut down")
	}
}
