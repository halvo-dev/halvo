package activity_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func imagePrune(at time.Time, removed, reclaimed int64) *daemonv1.ActivityEvent {
	return &daemonv1.ActivityEvent{Event: string(genactivity.NodeMaintenanceImagePrune), OccurredAt: timestamppb.New(at), Properties: []*daemonv1.ActivityProperty{
		{Key: "images_removed", Value: &daemonv1.ActivityProperty_I{I: removed}},
		{Key: "bytes_reclaimed", Value: &daemonv1.ActivityProperty_I{I: reclaimed}},
		{Key: "dry_run", Value: &daemonv1.ActivityProperty_B{B: false}},
	}}
}

func nodeCleanup(at time.Time) *daemonv1.ActivityEvent {
	return &daemonv1.ActivityEvent{Event: string(genactivity.NodeMaintenanceCleanup), OccurredAt: timestamppb.New(at), Properties: []*daemonv1.ActivityProperty{
		{Key: "install_containers", Value: &daemonv1.ActivityProperty_I{I: 2}},
		{Key: "temp_files", Value: &daemonv1.ActivityProperty_I{I: 7}},
		{Key: "journals", Value: &daemonv1.ActivityProperty_I{I: 0}},
	}}
}

// SPEC-0014 D24, D64 (NodeLink v1.10): the node:maintenance.* events carry
// no server_id and no user_id and are bound to the node of the
// authenticated stream (actor and subject). One that names a server or a
// user, names another node, carries unknown or negative counts, or any
// other node event without a server, is a terminal per-event reject (S-04).
func TestIngestNodeScopeMaintenanceEvents(t *testing.T) {
	w := newIngestWorld(t)
	now := w.p.Clock.Now()
	cleanup := nodeCleanup(now)
	prune := imagePrune(now.Add(-time.Millisecond), 3, 1<<40)
	withServer := imagePrune(now, 1, 1)
	withServer.ServerId = w.srv
	withForeignServer := imagePrune(now, 1, 1)
	withForeignServer.ServerId = w.foreign
	withUser := imagePrune(now, 1, 1)
	withUser.UserId = w.admin.ID
	otherNode := imagePrune(now, 1, 1)
	otherNode.Properties = append(otherNode.Properties, &daemonv1.ActivityProperty{Key: "node_id", Value: &daemonv1.ActivityProperty_S{S: "node_00000000000000000000000000"}})
	negative := imagePrune(now, -1, 1)
	missing := imagePrune(now, 1, 1)
	missing.Properties = missing.Properties[:2]
	crashNoServer := &daemonv1.ActivityEvent{Event: "server:crashed", OccurredAt: timestamppb.New(now), Properties: []*daemonv1.ActivityProperty{
		{Key: "exit_code", Value: &daemonv1.ActivityProperty_I{I: 137}},
		{Key: "exit_reason", Value: &daemonv1.ActivityProperty_S{S: "oom_killed"}},
		{Key: "buffered_line_count", Value: &daemonv1.ActivityProperty_I{I: 12}},
	}}
	consoleNoServer := paneltest.ConsoleActivity("", w.owner.ID, now, 4)
	panelOnly := imagePrune(now, 1, 1)
	panelOnly.Event = string(genactivity.AdminMaintenanceCleanup)
	panelOnly.Properties = nil

	batch := []*daemonv1.ActivityEvent{cleanup, prune, withServer, withForeignServer, withUser, otherNode, negative, missing, crashNoServer, consoleNoServer, panelOnly}
	ack := w.apply(paneltest.ActivityBatch(1, 1, 0, batch...))
	wantAck(t, ack, 1, 11, 3, 4, 5, 6, 7, 8, 9, 10, 11)

	rows, err := w.p.Pool.Query(context.Background(), `SELECT e.event, e.scope, e.actor_kind, coalesce(e.actor_id, ''), coalesce(e.server_id, ''), e.ip IS NULL,
		coalesce((SELECT string_agg(s.subject_type || '=' || s.subject_id, ',' ORDER BY s.position) FROM activity.event_subjects s
		          WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '')
		FROM activity.events e WHERE e.reported_by_node ORDER BY e.id`)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		Event, Scope, Kind, Actor, Server string
		NoIP                              bool
		Subjects                          string
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stored])
	if err != nil {
		t.Fatal(err)
	}
	subject := "node=" + w.d.NodeID
	want := []stored{
		{string(genactivity.NodeMaintenanceCleanup), "admin", "node", w.d.NodeID, "", true, subject},
		{string(genactivity.NodeMaintenanceImagePrune), "admin", "node", w.d.NodeID, "", true, subject},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stored %+v\nwant %+v", got, want)
	}

	// A replay after a daemon state restore is the same event (D51): the
	// identity dedup also holds without a server.
	again := proto.Clone(prune).(*daemonv1.ActivityEvent)
	wantAck(t, w.apply(paneltest.ActivityBatch(1, 12, 0, again)), 1, 12)
	if n := w.nodeEvents(); n != 2 {
		t.Fatalf("%d events after the replay", n)
	}

	// Visibility: the node-scope audit events are in the admin audit log
	// (admin.audit.read), filterable by the node subject; a client sees
	// them neither in its account activity nor on its server.
	vw := &visWorld{t: t, p: w.p}
	l, _ := vw.get(w.adminCk, "/api/application/activity?subject_type=node&subject_id="+w.d.NodeID, http.StatusOK)
	var maintenance []string
	for _, e := range l.Data {
		if strings.HasPrefix(e.Event, "node:") {
			maintenance = append(maintenance, e.Event)
		}
	}
	if !slices.Equal(maintenance, []string{string(genactivity.NodeMaintenanceCleanup), string(genactivity.NodeMaintenanceImagePrune)}) {
		t.Fatalf("admin node activity %q", events(l))
	}
	l, _ = vw.get(w.adminCk, "/api/application/activity?subject_type=node&subject_id="+otherNodeID(t, w), http.StatusOK)
	if strings.Contains(events(l), "node:maintenance") {
		t.Fatalf("node-scope events listed under another node: %q", events(l))
	}
	ownerCk := w.p.Login(w.owner)
	vw.get(ownerCk, "/api/application/activity", http.StatusForbidden)
	for _, path := range []string{"/api/client/account/activity", "/api/client/servers/" + w.srv + "/activity"} {
		l, body := vw.get(ownerCk, path, http.StatusOK)
		if strings.Contains(body, "node:maintenance") || strings.Contains(body, w.d.NodeID) {
			t.Fatalf("client sees node-scope events on %s: %s", path, events(l))
		}
	}
}

// otherNodeID is the node of the world's foreign server.
func otherNodeID(t *testing.T, w *ingestWorld) string {
	t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT node_id FROM servers.servers WHERE id = $1`, w.foreign).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
