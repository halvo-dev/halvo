package servers_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/servers"
)

// TASK-0228 (PANEL-05): listServers enriches a page with a fixed number of
// queries. A caller with 1 owned and 1 member server and a caller with 12
// owned and 6 member servers cost the servers module the same number of
// SQL statements; the batched values still match the stored rows.
func TestListQueryCountIndependentOfPageSize(t *testing.T) {
	w := newLW(t)
	small, _ := w.user("small")
	large, _ := w.user("large")
	other, _ := w.user("other")
	own := func(u string) string { return w.mustCreateWith(nil, map[string]any{"owner_id": u}) }
	smallOwned := own(small.ID)
	w.member(own(other.ID), small)
	var largeOwned []string
	for range 12 {
		largeOwned = append(largeOwned, own(large.ID))
	}
	for range 6 {
		w.member(own(other.ID), large, "control.console")
	}
	w.exec(`UPDATE servers.servers SET backup_limit = 7, crash_policy_enabled = false WHERE id = $1`, largeOwned[3])
	w.exec(`UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1`, w.d.NodeID)

	var queries atomic.Int64
	traced := w.p.TracedPool(func(string) { queries.Add(1) })
	deps := w.p.App.Servers.Deps
	deps.Pool = traced
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	list := func(u string) []servers.Server {
		t.Helper()
		queries.Store(0)
		out, next, err := svc.List(authz.WithGrantCache(context.Background()), authz.Subject{UserID: u}, servers.ListFilter{Limit: 100})
		if err != nil || next != "" {
			t.Fatalf("list: %v (next %q)", err, next)
		}
		return out
	}
	smallList := list(small.ID)
	smallQueries := queries.Load()
	largeList := list(large.ID)
	largeQueries := queries.Load()
	if len(smallList) != 2 || len(largeList) != 18 {
		t.Fatalf("listed %d and %d servers, want 2 and 18", len(smallList), len(largeList))
	}
	if largeQueries != smallQueries {
		t.Fatalf("18 servers cost %d queries, 2 servers %d: the enrichment is per server", largeQueries, smallQueries)
	}

	members := 0
	for _, srv := range largeList {
		if !srv.NodeMaintenance || srv.Extra == nil {
			t.Fatalf("%s: maintenance %v, extra %v", srv.ID, srv.NodeMaintenance, srv.Extra)
		}
		switch srv.Access {
		case servers.AccessSubuser:
			members++
			if srv.SubuserID == nil || *srv.SubuserID == "" {
				t.Fatalf("%s: member without its membership ID", srv.ID)
			}
		case servers.AccessOwner:
			if srv.SubuserID != nil {
				t.Fatalf("%s: owner with a membership ID", srv.ID)
			}
		default:
			t.Fatalf("%s: access %s", srv.ID, srv.Access)
		}
		wantLimit, wantCrash := int64(0), true
		if srv.ID == largeOwned[3] {
			wantLimit, wantCrash = 7, false
		}
		if srv.BackupLimit != wantLimit || srv.CrashPolicy.Enabled != wantCrash || srv.Transferring || srv.ScheduleCount != 0 {
			t.Fatalf("%s: backup limit %d, crash policy %v, transferring %v, schedules %d", srv.ID, srv.BackupLimit, srv.CrashPolicy.Enabled, srv.Transferring, srv.ScheduleCount)
		}
	}
	if members != 6 {
		t.Fatalf("%d member servers, want 6", members)
	}
	// The dashboard's ListStates: the same visibility and order without
	// the view, still a fixed number of queries.
	queries.Store(0)
	states, next, err := svc.ListStates(authz.WithGrantCache(context.Background()), authz.Subject{UserID: large.ID}, "", 100)
	if err != nil || next != "" || len(states) != len(largeList) {
		t.Fatalf("states: %d servers, %v", len(states), err)
	}
	for i := range states {
		if states[i].ID != largeList[i].ID || states[i].RuntimeState != largeList[i].RuntimeState || states[i].Extra != nil {
			t.Fatalf("state %d: %s/%s, list %s/%s", i, states[i].ID, states[i].RuntimeState, largeList[i].ID, largeList[i].RuntimeState)
		}
	}
	if n := queries.Load(); n > 3 {
		t.Fatalf("ListStates of 18 servers cost %d queries", n)
	}
	if smallList[0].ID != smallOwned && smallList[1].ID != smallOwned {
		t.Fatal("the small caller's own server is missing")
	}
}
