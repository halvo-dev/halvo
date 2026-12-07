package backups_test

import (
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/backups"
)

func TestInfrastructureTimeoutMatchesOperation(t *testing.T) {
	w := &backups.Worker{}
	for _, op := range []string{"epoch_rotate", "credential_rotate", "gateway_sync", "gateway_refusals", "operation_deliver", "node_deliver", "measure", "scan"} {
		t.Run(op, func(t *testing.T) {
			if got := w.Timeout(&river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: op}}); got != 15*time.Minute {
				t.Fatalf("short operation rescue delayed by %s", got)
			}
		})
	}
	for _, op := range []string{"prune", "check", "sample"} {
		if got := w.Timeout(&river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: op}}); got < backups.ExclusiveDuration(op)+10*time.Minute || got > 7*time.Hour {
			t.Fatalf("%s: timeout %s must cover execution and follow-up without a 48h rescue delay", op, got)
		}
	}
	for _, tc := range []struct{ operation, lease string }{{"init", "init"}, {"forget_backup", "forget"}, {"delete_repository", "delete"}, {"recovery", "key"}, {"suspicious_delete", "suspicious_delete"}} {
		if got := w.Timeout(&river.Job[backups.JobArgs]{Args: backups.JobArgs{Operation: tc.operation}}); got < backups.ExclusiveDuration(tc.lease)+10*time.Minute || got > 3*time.Hour {
			t.Fatalf("%s: timeout %s does not match bounded work", tc.operation, got)
		}
	}
}
