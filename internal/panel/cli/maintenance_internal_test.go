package cli

import (
	"context"
	"errors"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0135 review L3 (SPEC-0014 D24, D64): a failing prune job is left
// out of jobs and fails the run, and admin:maintenance.cleanup is recorded
// anyway; with no finished job it is recorded with an empty jobs list.
func TestCleanupRecordsFailures(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	m := p.App.ActivityMaintenance
	boom := errors.New("pruner failed")
	m.Pruners = append(m.Pruners, activity.Pruner{Name: "broken", Prune: func(context.Context, time.Time) (int64, error) { return 0, boom }})
	before := activitytest.LastID(t, p.Pool)
	res, err := cleanupAndRecord(ctx, p.App, p.Clock)
	if !errors.Is(err, boom) {
		t.Fatalf("error %v", err)
	}
	for _, j := range res.Jobs {
		if j == "broken" {
			t.Fatal("the failed job is listed")
		}
	}
	ev := activitytest.AssertOne(t, p.Pool, genactivity.AdminMaintenanceCleanup, activitytest.After(before), activitytest.Actor(genactivity.SystemActor, ""))
	if jobs, _ := ev.Properties["jobs"].([]any); len(jobs) != len(res.Jobs) || len(jobs) == 0 {
		t.Fatalf("jobs %v, want %v", ev.Properties["jobs"], res.Jobs)
	}
	// Every job failed (no finished job): the event is recorded with an
	// empty jobs list.
	before = activitytest.LastID(t, p.Pool)
	if err := recordCleanup(ctx, p.App, m.Pool, app.CleanupResult{}); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMaintenanceCleanup, activitytest.After(before),
		activitytest.Props(map[string]any{"jobs": []string{}, "deleted_rows": 0}))
}
