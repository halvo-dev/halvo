// Package storetest has helpers for tests that use the daemon's store.
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Hold keeps a transaction of s open until release, as a commit does that waits
// for a slow disk: every other use of the database waits meanwhile.
func Hold(t testing.TB, s *store.Store) (release func()) {
	t.Helper()
	at := time.Now()
	op := store.ActivityOp{Name: "held", ServerID: "held", At: at}
	if err := s.AggregateActivity(t.Context(), []store.ActivityOp{op}, nil); err != nil {
		t.Fatal(err)
	}
	open, end, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.FlushActivityAggregates(context.Background(), at.Add(time.Hour), func(store.ActivityAggregate) (*daemonv1.ActivityEvent, error) {
			close(open)
			<-end
			return nil, errors.New("only held")
		})
	}()
	select {
	case <-open:
	case err := <-done:
		t.Fatal("the transaction did not stay open", err)
	}
	return func() {
		close(end)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}
