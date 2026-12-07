package app

import (
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// GA-05: the pool budget counts one connection per River worker, so the
// queue layout of `halvo serve` must not outgrow db.RiverWorkerBudget.
func TestRiverQueuesMatchPoolBudget(t *testing.T) {
	total := 0
	for name, q := range riverQueues(db.RiverWorkers) {
		if q.MaxWorkers < 1 {
			t.Fatalf("queue %q has MaxWorkers %d", name, q.MaxWorkers)
		}
		total += q.MaxWorkers
	}
	if total != db.RiverWorkerBudget {
		t.Fatalf("River workers = %d, db.RiverWorkerBudget = %d", total, db.RiverWorkerBudget)
	}
}
