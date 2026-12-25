package store

import (
	"context"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// SPEC-0004 D2, D48, D61, D73, D19: the new tables survive a reopen.
func TestResourceTablesDurable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Insert(ctx, "srv_a", 1000000); err != nil {
		t.Fatal(err)
	}
	if err = s.Insert(ctx, "srv_a", 1000000); err != nil {
		t.Fatal("idempotent insert failed:", err)
	}
	if err = s.Insert(ctx, "srv_a", 1000001); err == nil {
		t.Fatal("a second project for one key accepted")
	}
	if err = s.Insert(ctx, "srv_b", 1000000); err == nil {
		t.Fatal("one project for two keys accepted")
	}
	if err = s.SetNodeSettings(ctx, &daemonv1.NodeSettings{DiskOverallocationPercent: 50, ReservedSharedCores: 1, MemoryReserveMib: 1024}); err != nil {
		t.Fatal(err)
	}
	if err = s.SetQuotaRepair(ctx, "srv_a", "limit_differs"); err != nil {
		t.Fatal(err)
	}
	started := time.Unix(1700000000, 5)
	if err = s.SetRunningPlan(ctx, "srv_a", &RunningPlan{ContainerID: "c1", StartedAt: started, Weight: 400, BurstUs: 400000}); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordOOM(ctx, "srv_a", "c1", started, 1); err != nil {
		t.Fatal(err)
	}
	if err = s.SetMigration(ctx, "srv_a", &Migration{Phase: "copying", BytesTotal: 10}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if id, ok, err := s.Project(ctx, "srv_a"); err != nil || !ok || id != 1000000 {
		t.Fatalf("project %d %v %v", id, ok, err)
	}
	if all, err := s.Projects(ctx); err != nil || len(all) != 1 {
		t.Fatalf("projects %v %v", all, err)
	}
	if n, err := s.NodeSettings(ctx); err != nil || n.GetDiskOverallocationPercent() != 50 {
		t.Fatalf("settings %v %v", n, err)
	}
	if r, err := s.QuotaRepairs(ctx); err != nil || r["srv_a"] != "limit_differs" {
		t.Fatalf("repairs %v %v", r, err)
	}
	if p, err := s.RunningPlan(ctx, "srv_a"); err != nil || p == nil || !p.StartedAt.Equal(started) || p.Weight != 400 {
		t.Fatalf("plan %+v %v", p, err)
	}
	if ok, err := s.OOMObserved(ctx, "srv_a", "c1", started); err != nil || !ok {
		t.Fatalf("oom %v %v", ok, err)
	}
	if ok, _ := s.OOMObserved(ctx, "srv_a", "c2", started); ok {
		t.Fatal("oom of another container")
	}
	if m, err := s.Migration(ctx, "srv_a"); err != nil || m.Phase != "copying" {
		t.Fatalf("migration %+v %v", m, err)
	}
	if err = s.SetQuotaRepair(ctx, "srv_a", ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.QuotaRepairs(ctx); len(r) != 0 {
		t.Fatal("repair not cleared")
	}
}
