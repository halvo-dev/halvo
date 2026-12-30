package application_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC: SPEC-0016 AC-06 (A17, A18)
func TestAllocations(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.exec(`DELETE FROM infra.allocations WHERE port = 25580`)
		w.replay("A17/create") // the one that is missing; the others exist
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE node_id = $1`, w.nodes[0]); n != 11 {
			t.Fatalf("%d allocations", n)
		}
		free := answer(t, w.call("A16", http.MethodGet, "/nodes/1/allocations?filter[port]=25580", nil), http.StatusOK).list()
		if len(free) != 1 || free[0].int("id") != 17 { // 11 was the one before
			t.Fatalf("the new allocation: %v", free)
		}
		w.replay("A18/assigned")
		answer(t, w.call("A18", http.MethodDelete, "/nodes/1/allocations/17", nil), http.StatusNoContent)
		refused(t, w.call("A18", http.MethodDelete, "/nodes/1/allocations/17", nil), http.StatusNotFound, "NotFoundHttpException", "")
		refused(t, w.call("A18", http.MethodDelete, "/nodes/2/allocations/5", nil), http.StatusNotFound, "NotFoundHttpException", "")
		refused(t, w.call("A17", http.MethodPost, "/nodes/1/allocations", map[string]any{"ip": "192.0.2.10", "ports": []string{"70000"}}),
			http.StatusUnprocessableEntity, "ValidationException", "ports.0")
		if got := answer(t, w.call("A16", http.MethodGet, "/nodes/1/allocations?filter[server_id]=1", nil), http.StatusOK).list(); len(got) != 2 {
			t.Errorf("allocations of the first server: %v", got)
		}
		if got := answer(t, w.call("A16", http.MethodGet, "/nodes/1/allocations?filter[server_id]=99", nil), http.StatusOK).list(); len(got) != 0 {
			t.Errorf("allocations of a server that is not there: %v", got)
		}

		answer(t, w.call("A17", http.MethodPost, "/nodes/1/allocations", map[string]any{"ip": "192.0.2.77", "alias": "play.example.com", "ports": []string{"3000"}}), http.StatusNoContent)
		named := func() object {
			t.Helper()
			list := answer(t, w.call("A16", http.MethodGet, "/nodes/1/allocations?filter[ip]=192.0.2.77", nil), http.StatusOK).list()
			if len(list) != 1 {
				t.Fatalf("the allocation with an alias: %v", list)
			}
			return list[0]
		}
		if got := named(); got.text("alias") != "play.example.com" || got["assigned"] != false {
			t.Errorf("a new allocation: %v", got)
		}
		// The node still holds it for a server that gave it back.
		w.exec(`UPDATE infra.allocations SET hold_server_id = $1, hold_state = 'running', hold_container_id = 'c1', hold_generation = 1 WHERE ip = '192.0.2.77'`, w.servers[0])
		if got := named(); got["assigned"] != true {
			t.Errorf("a held allocation: %v", got)
		}
	})
}

// An answer about servers shows the allocations of the nodes that the user may
// read, and leaves out the others.
//
// AC: SPEC-0016 AC-03
func TestAttackAllocationsByID(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		ids := make([]string, 2)
		for i := range ids {
			w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM infra.allocations WHERE node_id = $1 ORDER BY id LIMIT 1`, w.nodes[i]).Scan(&ids[i]))
		}
		u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, permissions.AdminNodesRead)
		read := func(user paneltest.User, list ...string) (items map[string]compat.ApplicationAllocationItem, err error) {
			t.Helper()
			f := fixtures()[d.String()+" A16/list"]
			f.Replay(t, func(ctx context.Context, call *core.Call) (core.Reply, error) {
				items, err = application.New(w.services).AllocationsByID(ctx, call, list...)
				return core.Reply{}, err
			}, func(c *coretest.World) { w.hold(c, user, permissions.All()) })
			return items, err
		}
		all, err := read(w.root, ids[0], ids[1], ids[0])
		if err != nil || len(all) != 2 || all[ids[0]].Attributes.ID != w.number(identity.Allocation, ids[0]) {
			t.Fatalf("as the administrator: %v %v", all, err)
		}
		own, err := read(u, ids...)
		if _, ok := own[ids[1]]; err != nil || len(own) != 1 || !ok {
			t.Errorf("with a role on the second node: %v %v", own, err)
		}
	})
}
