package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime/cgroup"
)

// Only a request to Docker that ended without an answer leaves its effect open,
// and the runtime says so. A time limit alone does not: that of the work on a
// cgroup ends a start for good.
//
// Task: TASK-0759 AC-01, AC-02
func TestUnanswered(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"no error":              {nil, false},
		"a request":             {fmt.Errorf("start: %w", fmt.Errorf("%w: Post: %w", ErrUnanswered, context.DeadlineExceeded)), true},
		"an earlier request":    {fmt.Errorf("%w: name in use", ErrUnanswered), true},
		"another time limit":    {fmt.Errorf("Post: %w", context.DeadlineExceeded), false},
		"that of a connection":  {&net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, false},
		"that of the cgroup":    {errors.Join(cgroup.ErrOccupied, context.DeadlineExceeded), false},
		"the caller gave up":    {context.Canceled, false},
		"a code of the catalog": {Failure("image_unavailable"), false},
		"Docker is away":        {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, false},
	} {
		if got := Unanswered(c.err); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
