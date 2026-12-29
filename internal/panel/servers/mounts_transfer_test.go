package servers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// SPEC-0011 D19, D49 (TASK-0106 review F1, F3, F5): PrepareTransferIn
// carries the mounts that fit the target node only; a mount narrowed after
// the prepare bumps the generation past the prepared spec's, so the target
// re-reads the current spec at its first start; when the transfer is
// committed the rows that do not apply on the target are pruned, and a
// later widening does not bring them back next to an overlapping mount.
func TestMountsAcrossTransfer(t *testing.T) {
	w := newTW(t)
	mount := func(body map[string]any) string {
		t.Helper()
		body["source_path"] = "/srv/halvo/mounts/x"
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: w.admin, Body: body})
		if res.Status != http.StatusCreated {
			t.Fatalf("create mount: %d %s", res.Status, res.Body)
		}
		var m struct {
			ID string `json:"id"`
		}
		res.JSON(t, &m)
		return m.ID
	}
	patch := func(id string, body map[string]any) {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/mounts/" + id, Cookie: w.admin, Body: body}); res.Status != http.StatusOK {
			t.Fatalf("update mount: %d %s", res.Status, res.Body)
		}
	}
	set := func(ids ...string) {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/servers/" + w.srv + "/mounts", Cookie: w.admin,
			Body: map[string]any{"mount_ids": ids}}); res.Status != http.StatusOK {
			t.Fatalf("set mounts: %d %s", res.Status, res.Body)
		}
	}
	enabled := func() []string {
		t.Helper()
		var out []string
		rows, err := w.p.Pool.Query(context.Background(), `SELECT mount_id FROM servers.server_mounts WHERE server_id=$1 ORDER BY mount_id`, w.srv)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		return out
	}
	mountIDs := func(spec *daemonv1.ServerSpec) []string {
		var out []string
		for _, m := range spec.GetMounts() {
			out = append(out, m.GetMountId())
		}
		slices.Sort(out)
		return out
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	both := mount(map[string]any{"name": "both", "target_path": "/mnt/both", "node_ids": []string{w.src.NodeID, w.dst.NodeID}})
	srcOnly := mount(map[string]any{"name": "source only", "target_path": "/mnt/src", "node_ids": []string{w.src.NodeID}})
	late := mount(map[string]any{"name": "late", "target_path": "/mnt/late", "node_ids": []string{w.src.NodeID, w.dst.NodeID}})
	set(both, srcOnly, late)

	stream := w.dst.Connect(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	spec := w.deliver(stream, prep).GetPrepareTransferIn().GetServerSpec()
	if got, want := mountIDs(spec), sorted(both, late); !slices.Equal(got, want) {
		t.Fatalf("PrepareTransferIn mounts %v, want %v (the source-only mount must be absent)", got, want)
	}
	// Narrowed after the prepare: the rows stay (D29), the generation moves
	// past the prepared spec's.
	patch(late, map[string]any{"node_ids": []string{w.src.NodeID}})
	var gen int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT generation FROM servers.servers WHERE id=$1`, w.srv).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	if uint64(gen) <= spec.GetGeneration() { //nolint:gosec // generation ≥ 1
		t.Fatalf("generation %d not past the prepared spec's %d", gen, spec.GetGeneration())
	}
	if got := enabled(); len(got) != 3 {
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
	if got := enabled(); !slices.Equal(got, []string{both}) {
		t.Fatalf("rows after the commit %v, want only %s", got, both)
	}
	res, err := w.dst.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: w.srv})
	if err != nil {
		t.Fatal(err)
	}
	// The commit raises the generation once more (TASK-0535).
	if got := mountIDs(res.GetServer()); !slices.Equal(got, []string{both}) || res.GetServer().GetGeneration() != uint64(gen)+1 { //nolint:gosec // ≥ 1
		t.Fatalf("target spec mounts %v at generation %d, want [%s] at %d", got, res.GetServer().GetGeneration(), both, gen+1)
	}

	// An overlapping mount on the target, then a widening of the pruned
	// source-only mount: it does not come back.
	inner := mount(map[string]any{"name": "inner", "target_path": "/mnt/src/inner"})
	set(both, inner)
	patch(srcOnly, map[string]any{"node_ids": []string{}})
	if got := enabled(); !slices.Equal(got, sorted(both, inner)) {
		t.Fatalf("rows after the widening %v", got)
	}
}
