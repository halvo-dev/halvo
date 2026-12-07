package main

import (
	"maps"
	"slices"
	"testing"
	"time"

	activity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/shared/ids"
)

// G2-GAP-2 (T-P07, docs/security/walkthrough/g2-panel-daemon.md): every
// event whose action queues a NodeLink command in servers.commands carries
// the command's ID, so actor -> event -> command_id -> daemon result is
// traceable. It is required where the action always queues one and
// optional where it queues one only sometimes (a suspension of an offline
// server; a console command typed over the daemon's WebSocket). A node never
// reports one: the link is the panel's own record.
func TestG2CommandIDLink(t *testing.T) {
	want := map[activity.Name]bool{ // name -> optional
		activity.ServerPowerStart: false, activity.ServerPowerStop: false, activity.ServerPowerRestart: false, activity.ServerPowerKill: false,
		activity.ServerReinstall: false, activity.AdminServerCreate: false, activity.AdminServerDelete: false, activity.AdminServerResources: false,
		activity.AdminServerSuspend: true, activity.ServerConsoleCommand: true,
	}
	got := map[activity.Name]bool{}
	for _, name := range activity.All() {
		d, _ := activity.Describe(name)
		if p, ok := d.Properties["command_id"]; ok {
			if p.Type != "id" || p.Prefix != string(ids.Command) {
				t.Errorf("%s.command_id = %+v", name, p)
			}
			got[name] = p.Optional
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("command_id on %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	cmd := ids.New(ids.Command)
	if activity.ValidateProperties(activity.ServerPowerStart, map[string]any{"source": "api"}) == nil {
		t.Fatal("power event without command_id accepted")
	}
	for _, bad := range []string{ids.New(ids.Server), cmd + "x", ""} {
		if activity.ValidateProperties(activity.ServerPowerStart, map[string]any{"command_id": bad, "source": "api"}) == nil {
			t.Errorf("command_id %q accepted", bad)
		}
	}
	if activity.ValidateProperties(activity.AdminServerSuspend, map[string]any{}) != nil ||
		activity.ValidateProperties(activity.AdminServerSuspend, map[string]any{"command_id": cmd}) != nil {
		t.Fatal("suspend with and without command_id")
	}
	srv, user := ids.New(ids.Server), ids.New(ids.User)
	node := activity.Event{
		Name: activity.ServerConsoleCommand, Actor: activity.Actor{Kind: activity.UserActor, ID: user}, ServerID: srv,
		Subjects: []activity.Subject{{Type: "server", ID: srv}}, ReportedByNode: true, OccurredAt: time.Unix(1_700_000_000, 0),
		Properties: map[string]any{"length": int64(4), "source": "websocket"},
	}
	if err := activity.ValidateEvent(node); err != nil {
		t.Fatalf("node console event: %v", err)
	}
	node.Properties = map[string]any{"command_id": cmd, "length": int64(4), "source": "websocket"}
	if activity.ValidateEvent(node) == nil {
		t.Fatal("node-reported command_id accepted")
	}
}
