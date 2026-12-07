package activity_test

import (
	"context"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC-02 (D8, D23): the daily retention job keeps partitions ahead, drops
// expired months and prunes finished schedule runs (30 days) and webhook
// deliveries (webhooks.retention_days) with their own retention, never an
// open run or an in-flight delivery.
// AC: SPEC-0008 AC-02
func TestRetentionJobPrunesRunsAndDeliveries(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	d := p.EnrollNode("n")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, root.ID)
	now := p.Clock.Now()
	sched := ids.New(ids.Schedule)
	if _, err := p.Pool.Exec(ctx, `INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,created_at,updated_at)
		VALUES($1,$2,'s','@daily','UTC',false,false,$3,$4,$4)`, sched, srv, root.ID, now); err != nil {
		t.Fatal(err)
	}
	run := func(state string, finished *time.Time) string {
		id := ids.New(ids.ScheduleRun)
		if _, err := p.Pool.Exec(ctx, `INSERT INTO schedules.runs(id,schedule_id,schedule_ref,server_id,authority_user_id,schedule_version,only_when_online,kind,state,created_at,deadline,finished_at)
			VALUES($1,$2,$2,$3,$4,1,false,'manual',$5,$6,$6,$7)`, id, sched, srv, root.ID, state, now.AddDate(0, 0, -40), finished); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, recent := now.AddDate(0, 0, -31), now.AddDate(0, 0, -29)
	expired := run("succeeded", &old)
	kept := run("failed", &recent)
	open := run("running", nil)
	delivery := func(state string, created time.Time) string {
		id := ids.New(ids.WebhookDelivery)
		// A sending delivery holds a lease (00069 deliveries_lease).
		if _, err := p.Pool.Exec(ctx, `INSERT INTO webhooks.deliveries(id,event,occurred_at,payload,state,next_attempt_at,created_at,lease_id,lease_expires_at)
			VALUES($1,'server:backup.complete',$2,'\x7b7d',$3,$2,$2,CASE WHEN $3 = 'sending' THEN gen_random_uuid() END,CASE WHEN $3 = 'sending' THEN $2::timestamptz END)`, id, created, state); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldSent := delivery("sent", now.AddDate(0, 0, -31))
	oldSending := delivery("sending", now.AddDate(0, 0, -31))
	newSent := delivery("sent", now.AddDate(0, 0, -29))
	if err := p.App.ActivityMaintenance.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	exists := func(table, id string) bool {
		var ok bool
		if err := p.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1)`, id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if exists("schedules.runs", expired) || !exists("schedules.runs", kept) || !exists("schedules.runs", open) {
		t.Fatal("schedule runs pruned wrongly")
	}
	if exists("webhooks.deliveries", oldSent) || !exists("webhooks.deliveries", oldSending) || !exists("webhooks.deliveries", newSent) {
		t.Fatal("deliveries pruned wrongly")
	}
	// webhooks.retention_days applies: 7 days drops the 29-day-old one.
	if _, err := p.Pool.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at) VALUES ('webhooks.retention_days', '7', now())`); err != nil {
		t.Fatal(err)
	}
	if err := p.App.ActivityMaintenance.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if exists("webhooks.deliveries", newSent) {
		t.Fatal("webhooks.retention_days ignored")
	}
	// Partitions reach two months ahead of the clock.
	var ahead bool
	month := time.Date(now.Year(), now.Month()+activity.MonthsAhead, 1, 0, 0, 0, 0, time.UTC)
	if err := p.Pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "activity.events_p"+month.Format("200601")).Scan(&ahead); err != nil || !ahead {
		t.Fatalf("partition %s missing: %v", month.Format("2006-01"), err)
	}
	if activity.RetentionArgs.Kind(activity.RetentionArgs{}) != "activity.retention" || len(activity.Periodic()) != 1 {
		t.Fatal("retention job registration")
	}
}
