package icon

import (
	"context"
	"errors"
	"testing"
)

// Finished work also ends its context, so a caller that looks late finds both
// signals. The result must win every time: otherwise a busy machine refuses
// valid pictures at random.
func TestFinishedResultWins(t *testing.T) {
	t.Parallel()
	work, cancel := context.WithCancel(t.Context())
	cancel()
	for range 200 {
		done := make(chan result, 1)
		done <- result{icon: Icon{Width: 16}}
		if got, err := await(t.Context(), work, done); err != nil || got.Width != 16 {
			t.Fatalf("finished work: %v, %v", got, err)
		}
	}
	if _, err := await(t.Context(), work, make(chan result)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("work past its deadline: %v", err)
	}
}
