package backups_test

import (
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The throttle in force is readable for a user who may create backups.
//
// Task: TASK-0531 AC-01 (S-01)
func TestThrottleInForce(t *testing.T) {
	w := setup(t)
	w.s.ThrottleLimit, w.s.ThrottlePeriod = 2, 10*time.Minute
	if limit, period, err := w.s.Throttle(t.Context(), w.subj, w.server); err != nil || limit != 2 || period != 10*time.Minute {
		t.Fatalf("%d in %s, %v", limit, period, err)
	}
	stranger := paneltest.Subject(w.p.CreateUser("throttle-stranger", false))
	if _, _, err := w.s.Throttle(t.Context(), stranger, w.server); problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("a stranger: %v", err)
	}
}
