package servers_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// createMount creates a mount through the API and returns its ID.
func (w *tw) createMount(body map[string]any) string {
	w.t.Helper()
	body["source_path"] = "/srv/halvo/mounts/x"
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: w.admin, Body: body})
	if res.Status != http.StatusCreated {
		w.t.Fatalf("create mount: %d %s", res.Status, res.Body)
	}
	var m struct {
		ID string `json:"id"`
	}
	res.JSON(w.t, &m)
	return m.ID
}

func (w *tw) patchMount(id string, body map[string]any) {
	w.t.Helper()
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/mounts/" + id, Cookie: w.admin, Body: body}); res.Status != http.StatusOK {
		w.t.Fatalf("update mount: %d %s", res.Status, res.Body)
	}
}

func (w *tw) setMounts(ids ...string) {
	w.t.Helper()
	if res := w.p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/servers/" + w.srv + "/mounts", Cookie: w.admin,
		Body: map[string]any{"mount_ids": ids}}); res.Status != http.StatusOK {
		w.t.Fatalf("set mounts: %d %s", res.Status, res.Body)
	}
}

// mountRows are the mounts that are enabled on the server, in ID order.
func (w *tw) mountRows() []string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), `SELECT mount_id FROM servers.server_mounts WHERE server_id=$1 ORDER BY mount_id`, w.srv)
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// specOn is the spec that the node of d gets for the server.
func (w *tw) specOn(d *paneltest.Daemon) *daemonv1.ServerSpec {
	w.t.Helper()
	res, err := d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: w.srv})
	if err != nil {
		w.t.Fatal(err)
	}
	return res.GetServer()
}

// mountIDs are the mounts of a spec, in ID order.
func mountIDs(spec *daemonv1.ServerSpec) []string {
	var out []string
	for _, m := range spec.GetMounts() {
		out = append(out, m.GetMountId())
	}
	slices.Sort(out)
	return out
}

// SPEC-0011 D19, D49 (TASK-0106 review F1, F3, F5): PrepareTransferIn
// carries the mounts that fit the target node only; a mount narrowed after
// the prepare bumps the generation past the prepared spec's, so the target
// re-reads the current spec at its first start; when the transfer is
// committed the rows that do not apply on the target are pruned, and a
// later widening does not bring them back next to an overlapping mount.
func TestMountsAcrossTransfer(t *testing.T) {
	w := newTW(t)
	both := w.createMount(map[string]any{"name": "both", "target_path": "/mnt/both", "node_ids": []string{w.src.NodeID, w.dst.NodeID}})
	srcOnly := w.createMount(map[string]any{"name": "source only", "target_path": "/mnt/src", "node_ids": []string{w.src.NodeID}})
	late := w.createMount(map[string]any{"name": "late", "target_path": "/mnt/late", "node_ids": []string{w.src.NodeID, w.dst.NodeID}})
	w.setMounts(both, srcOnly, late)

	stream := w.dst.Connect(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	spec := w.deliver(stream, prep).GetPrepareTransferIn().GetServerSpec()
	if got, want := mountIDs(spec), sorted(both, late); !slices.Equal(got, want) {
		t.Fatalf("PrepareTransferIn mounts %v, want %v (the source-only mount must be absent)", got, want)
	}
	// Narrowed after the prepare: the rows stay (D29), the generation moves
	// past the prepared spec's.
	w.patchMount(late, map[string]any{"node_ids": []string{w.src.NodeID}})
	var gen int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT generation FROM servers.servers WHERE id=$1`, w.srv).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	if uint64(gen) <= spec.GetGeneration() { //nolint:gosec // generation ≥ 1
		t.Fatalf("generation %d not past the prepared spec's %d", gen, spec.GetGeneration())
	}
	if got := w.mountRows(); len(got) != 3 {
		t.Fatalf("a transferring server's rows changed: %v", got)
	}

	w.toVerified(id)
	w.advance(id)
	w.wantState("committing", id, servers.TransferCommitting)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", func(r *daemonv1.CommandResult) {
		r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
	})
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	if got := w.mountRows(); !slices.Equal(got, []string{both}) {
		t.Fatalf("rows after the commit %v, want only %s", got, both)
	}
	spec = w.specOn(w.dst)
	// The commit raises the generation once more (TASK-0535).
	if got := mountIDs(spec); !slices.Equal(got, []string{both}) || spec.GetGeneration() != uint64(gen)+1 { //nolint:gosec // ≥ 1
		t.Fatalf("target spec mounts %v at generation %d, want [%s] at %d", got, spec.GetGeneration(), both, gen+1)
	}

	// An overlapping mount on the target, then a widening of the pruned
	// source-only mount: it does not come back.
	inner := w.createMount(map[string]any{"name": "inner", "target_path": "/mnt/src/inner"})
	w.setMounts(both, inner)
	w.patchMount(srcOnly, map[string]any{"node_ids": []string{}})
	if got := w.mountRows(); !slices.Equal(got, sorted(both, inner)) {
		t.Fatalf("rows after the widening %v", got)
	}
}

// A mount that is changed during a transfer stays on the server as long as it
// applies on the source or on the target, whichever of them the server is on:
// it follows to the target, and a revert brings it back to the source.
//
// Task: TASK-0681 AC-02
func TestMountsChangedDuringATransferFollowTheServer(t *testing.T) {
	t.Parallel()
	for _, revert := range []bool{false, true} {
		t.Run(fmt.Sprintf("revert %v", revert), func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			source, target := []string{w.src.NodeID}, []string{w.dst.NodeID}
			onBoth := w.createMount(map[string]any{"name": "both", "target_path": "/mnt/both"})
			onSource := w.createMount(map[string]any{"name": "source", "target_path": "/mnt/source"})
			onTarget := w.createMount(map[string]any{"name": "target", "target_path": "/mnt/target"})
			nowhere := w.createMount(map[string]any{"name": "nowhere", "target_path": "/mnt/nowhere"})
			w.setMounts(onBoth, onSource, onTarget, nowhere)
			// Two changes each: the first restricts the mount to one node, the
			// second finds it like that.
			change := func(what string) {
				t.Helper()
				w.patchMount(onTarget, map[string]any{"node_ids": target})
				w.patchMount(onSource, map[string]any{"node_ids": source})
				for _, id := range []string{onBoth, onSource, onTarget} {
					w.patchMount(id, map[string]any{"description": what})
				}
				if got, want := w.mountRows(), sorted(onBoth, onSource, onTarget); !slices.Equal(got, want) {
					t.Errorf("%s: rows %v, want %v", what, got, want)
				}
			}
			id := w.mustStart()
			w.patchMount(nowhere, map[string]any{"node_ids": []string{w.p.EnrollNode("third").NodeID}})
			change("on the source")
			w.toVerified(id)
			w.advance(id)
			w.wantState("committing", id, servers.TransferCommitting)
			change("on the target, before it confirmed")
			node, want := w.dst, sorted(onBoth, onTarget)
			if revert {
				w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
				w.advance(id)
				w.wantState("commit failed", id, servers.TransferCommitFailed)
				change("on the target, after the failure")
				wantStatus(t, "revert", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin}), http.StatusAccepted, "")
				w.advance(id)
				w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
				w.advance(id)
				w.sourceReleased(id)
				w.wantState("reverted", id, servers.TransferReverted)
				node, want = w.src, sorted(onBoth, onSource)
			} else {
				w.result(w.dst, w.cmd(id, "commit_command_id"), "", func(r *daemonv1.CommandResult) {
					r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
				})
				w.advance(id)
				w.wantState("committed", id, servers.TransferCommitted)
			}
			if got := w.mountRows(); !slices.Equal(got, want) {
				t.Errorf("rows after the transfer %v, want %v", got, want)
			}
			if got := mountIDs(w.specOn(node)); !slices.Equal(got, want) {
				t.Errorf("mounts in the spec %v, want %v", got, want)
			}
		})
	}
}
