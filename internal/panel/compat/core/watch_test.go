package core_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The connections of a key end within five seconds after it, those of another
// key stay, and one check serves all connections of a key.
//
// Task: TASK-0527 AC-02 (S-03)
func TestWatchEndsConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var deleted, away atomic.Bool
		var checks atomic.Int64
		watch := core.NewWatch(paneltest.NewLogs().Logger(), func(_ context.Context, key auth.APIKey) error {
			checks.Add(1)
			switch {
			case key.ID == "key_1" && deleted.Load():
				return auth.ErrKeyInvalid
			case away.Load():
				return errors.New("no database")
			}
			return nil
		})
		first, releaseFirst := watch.Hold(t.Context(), auth.APIKey{ID: "key_1", AuthVersion: 1})
		second, releaseSecond := watch.Hold(t.Context(), auth.APIKey{ID: "key_1", AuthVersion: 1})
		other, releaseOther := watch.Hold(t.Context(), auth.APIKey{ID: "key_2", AuthVersion: 1})
		ends := func(ctx context.Context, within time.Duration) error {
			timer := time.NewTimer(within)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-timer.C:
				return nil
			}
		}
		if err := ends(first, time.Minute); err != nil {
			t.Fatalf("a connection of a valid key ended: %v", err)
		}
		if n := checks.Load(); n > 2*25 {
			t.Fatalf("%d checks in a minute for two keys", n)
		}
		// One failed check is no refusal.
		away.Store(true)
		if err := ends(first, 5*time.Second); err != nil {
			t.Fatalf("ended with the first failure: %v", err)
		}
		away.Store(false)
		if err := ends(first, time.Minute); err != nil {
			t.Fatalf("ended after the database came back: %v", err)
		}
		deleted.Store(true)
		start := time.Now()
		for _, ctx := range []context.Context{first, second} {
			if err := ends(ctx, 5*time.Second); !errors.Is(err, core.ErrKeyEnded) {
				t.Fatalf("a connection outlived its key: %v", err)
			}
		}
		if took := time.Since(start); took >= 5*time.Second {
			t.Fatalf("ended after %s", took)
		}
		if err := ends(other, time.Minute); err != nil {
			t.Fatalf("a connection of another key ended: %v", err)
		}
		// Without a database nothing can say that the key still works.
		away.Store(true)
		if err := ends(other, 20*time.Second); !errors.Is(err, core.ErrKeyEnded) {
			t.Fatalf("a connection outlived the checks of its key: %v", err)
		}
		releaseFirst()
		releaseSecond()
		releaseOther()
		releaseOther()
		// A new connection of the same key is checked again.
		away.Store(false)
		again, release := watch.Hold(t.Context(), auth.APIKey{ID: "key_1", AuthVersion: 1})
		if err := ends(again, 5*time.Second); !errors.Is(err, core.ErrKeyEnded) {
			t.Fatalf("the new connection stays: %v", err)
		}
		release()
		ctx, cancel := context.WithCancel(t.Context())
		third, release := watch.Hold(ctx, auth.APIKey{ID: "key_3", AuthVersion: 1})
		cancel()
		if err := ends(third, time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("the end of the request: %v", err)
		}
		release()
	})
}
