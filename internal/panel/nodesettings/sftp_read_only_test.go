package nodesettings_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// SPEC-0010 AC-05 (panel part, D46; TASK-0090 N6): PATCH of the node's
// sftp_read_only stores it, bumps settings_revision and pushes
// ApplyNodeSettings carrying NodeSettings.sftp_read_only = 11; the node's
// sftp_read_only_state is pending in both directions until the node
// acknowledges that revision, then applied (true) or off (false); a later
// unrelated revision or a re-enrollment does not fake an application.
// AC: SPEC-0010 AC-05
func TestSftpReadOnlyPanelPart(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	d := p.EnrollNode("ro")
	d.MustHello(t)
	s := p.App.NodeSettings
	var sent []nodesettings.Snapshot
	var commands []string
	s.Send = func(_ context.Context, _ string, command string, _ time.Time, snap nodesettings.Snapshot) error {
		sent, commands = append(sent, snap), append(commands, command)
		return nil
	}
	type node struct {
		SftpReadOnlyState string `json:"sftp_read_only_state"`
		Settings          struct {
			SftpReadOnly *bool `json:"sftp_read_only"`
		} `json:"settings"`
	}
	get := func() node {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie})
		var n node
		res.JSON(t, &n)
		if res.Status != http.StatusOK || n.Settings.SftpReadOnly == nil {
			t.Fatalf("get node: %d %s", res.Status, res.Body)
		}
		return n
	}
	patch := func(v any) node {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie, Body: map[string]any{
			"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil, "sftp_read_only": v,
		}})
		var n node
		res.JSON(t, &n)
		if res.Status != http.StatusOK {
			t.Fatalf("patch %v: %d %s", v, res.Status, res.Body)
		}
		return n
	}
	ack := func() {
		t.Helper()
		var epoch int64
		if err := p.Pool.QueryRow(t.Context(), `SELECT enrollment_epoch FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&epoch); err != nil {
			t.Fatal(err)
		}
		if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
			ok, err := s.AcknowledgeTx(t.Context(), tx, d.NodeID, epoch, commands[len(commands)-1], true)
			if err == nil && !ok {
				t.Fatal("the acknowledgement matched no delivery")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := get(); n.SftpReadOnlyState != nodesettings.SftpReadOnlyOff || *n.Settings.SftpReadOnly {
		t.Fatalf("default: %+v", n)
	}
	before := revision(t, p, d.NodeID)
	n := patch(true)
	if n.SftpReadOnlyState != nodesettings.SftpReadOnlyPending || !*n.Settings.SftpReadOnly {
		t.Fatalf("after PATCH true: %+v", n)
	}
	rev := revision(t, p, d.NodeID)
	if rev <= before || len(sent) == 0 || !sent[len(sent)-1].Settings.GetSftpReadOnly() || sent[len(sent)-1].Revision != rev {
		t.Fatalf("revision %d → %d, pushed %d snapshots", before, rev, len(sent))
	}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", []string{"sftp_read_only"}))
	// The node's Hello snapshot carries it too.
	if snap, err := s.WireSnapshot(t.Context(), d.NodeID); err != nil || !snap.GetSftpReadOnly() {
		t.Fatalf("snapshot: %v %v", snap, err)
	}
	ack()
	if n := get(); n.SftpReadOnlyState != nodesettings.SftpReadOnlyApplied {
		t.Fatalf("after the acknowledgement: %+v", n)
	}
	// An unchanged value bumps nothing and stays applied.
	pushed := len(sent)
	if n := patch(true); n.SftpReadOnlyState != nodesettings.SftpReadOnlyApplied || revision(t, p, d.NodeID) != rev || len(sent) != pushed {
		t.Fatalf("unchanged PATCH: %+v", n)
	}
	// null keeps it; a body of nulls only is 422 (NodeSettingsUpdate).
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie, Body: map[string]any{
		"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil, "sftp_read_only": nil,
	}})
	if res.Status != http.StatusUnprocessableEntity || !*get().Settings.SftpReadOnly {
		t.Fatalf("all null: %d %s", res.Status, res.Body)
	}
	// Off again: pending (the node may still be read-only) until acked.
	if n := patch(false); n.SftpReadOnlyState != nodesettings.SftpReadOnlyPending || *n.Settings.SftpReadOnly {
		t.Fatalf("after PATCH false: %+v", n)
	}
	if sent[len(sent)-1].Settings.GetSftpReadOnly() {
		t.Fatal("the push still says read-only")
	}
	ack()
	if n := get(); n.SftpReadOnlyState != nodesettings.SftpReadOnlyOff {
		t.Fatalf("after the second acknowledgement: %+v", n)
	}
	// A re-enrollment (new epoch) is pending until the new enrollment acks.
	patch(true)
	ack()
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET enrollment_epoch = enrollment_epoch + 1 WHERE id = $1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	if n := get(); n.SftpReadOnlyState != nodesettings.SftpReadOnlyPending {
		t.Fatalf("after re-enrollment: %+v", n)
	}
	// A wrong type is 422.
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID, Cookie: cookie, Body: map[string]any{
		"disk_overallocation_percent": nil, "memory_overallocation_percent": nil, "reserved_shared_cores": nil, "memory_reserve_mib": nil, "sftp_read_only": "yes",
	}})
	if res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("string value: %d %s", res.Status, res.Body)
	}
}
