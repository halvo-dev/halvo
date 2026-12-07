package jobs

import (
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/authz"
)

func FuzzRevocationScheduling(f *testing.F) {
	// The delivery state machine finishes accepted/expired commands, retries
	// pending commands, and clamps retries near expiry to at least one second.
	for _, retry := range []int64{-1, 0, int64(time.Second - 1), int64(time.Second), int64(authz.RevocationResendAfter), 1<<63 - 1} {
		f.Add(false, retry)
		f.Add(true, retry)
	}
	f.Fuzz(func(t *testing.T, done bool, retry int64) {
		err := deliveryResult(authz.DeliveryOutcome{Done: done, Retry: time.Duration(retry)})
		if done {
			if err != nil {
				t.Fatal("completed command scheduled again")
			}
			return
		}
		var snooze *river.JobSnoozeError
		if !errors.As(err, &snooze) || snooze.Duration < time.Second {
			t.Fatalf("pending command lacks bounded snooze: %v", err)
		}
		if retry >= int64(time.Second) && int64(snooze.Duration) != retry {
			t.Fatal("positive retry was changed")
		}
	})
}
