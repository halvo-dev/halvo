package client_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The routes for the addresses of a server answer as recorded, one after the
// other as the recording made them, and the native service records them.
//
// Task: TASK-0531 AC-01
func TestAllocationsAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.freeAddress()
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		w.replay(t, "C51/create", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerAllocationCreate, by...)
		w.replay(t, "C51/limit", w.owner, nil)
		w.replay(t, "C52/notes", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerAllocationUpdate, by...)
		w.replay(t, "C54/primary", w.owner, nil)
		w.replay(t, "C53/primary", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerAllocationPrimary, by...)
		w.replay(t, "C54/delete", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerAllocationDelete, by...)

		got := w.get(t, w.owner, w.path("Alpha")+"/network/allocations").list()
		if len(got) != 2 || got[0]["id"] != 1.0 || got[0]["is_default"] != false || got[1]["id"] != 2.0 || got[1]["is_default"] != true || got[1]["notes"] != "Voice chat" {
			t.Errorf("list: %v", got)
		}
	})
}

// freeAddress leaves the node of Alpha the one free address that the recorded
// panel added next: port 25600 with the number 17.
func (w *world) freeAddress() {
	w.t.Helper()
	w.exec(`DELETE FROM infra.allocations WHERE server_id IS NULL AND node_id = $1`, w.nodes[0].NodeID)
	w.exec(`UPDATE servers.servers SET allocation_limit = 3 WHERE id = $1`, w.servers["Alpha"])
	w.exec(`UPDATE infra.nodes SET auto_allocation_enabled = true, auto_allocation_port_start = 25600, auto_allocation_port_end = 25600 WHERE id = $1`, w.nodes[0].NodeID)
	ip := w.get(w.t, w.owner, w.path("Alpha")).attributes()["relationships"].(map[string]any)["allocations"].(map[string]any)["data"].([]any)[0].(map[string]any)["attributes"].(map[string]any)["ip"].(string)
	_, err := w.App.Servers.CreateNodeAllocations(w.t.Context(), paneltest.Subject(w.admin), w.nodes[0].NodeID, servers.NodeAllocationInput{IP: ip, Ports: []string{"25600"}}, nil)
	w.must(err)
}

// An allocation is one of the server in the path: another number is not found,
// and nothing changes. An administrator's lock is no permission to remove.
//
// Task: TASK-0531 AC-01 (S-01, S-04, T-A07)
func TestAllocationsOfAnotherServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		before := w.count(`SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL`)
		for name, number := range map[string]string{"of a stranger": "4", "of another server of the owner": "3", "of nobody": "9", "that is none": "999", "too large": "99999999999999999999"} {
			path := w.path("Alpha") + "/network/allocations/" + number
			for route, res := range map[string]paneltest.Response{
				"notes":   w.send(t, w.owner, http.MethodPost, path, map[string]any{"notes": "mine"}),
				"primary": w.send(t, w.owner, http.MethodPost, path+"/primary", nil),
				"delete":  w.send(t, w.owner, http.MethodDelete, path, nil),
			} {
				if res.Status != http.StatusNotFound {
					t.Errorf("%s, an address %s: %d %s", route, name, res.Status, res.Body)
				}
			}
		}
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL`); n != before {
			t.Errorf("%d addresses in use, %d before", n, before)
		}
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE notes IS NOT NULL`); n != 0 {
			t.Errorf("%d addresses with notes", n)
		}

		second, _, err := w.ids.NativeID(t.Context(), identity.Allocation, 2)
		w.must(err)
		w.exec(`UPDATE infra.allocations SET is_locked = true WHERE id = $1`, second)
		refused(t, "a locked address", w.send(t, w.owner, http.MethodDelete, w.path("Alpha")+"/network/allocations/2", nil), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		for name, notes := range map[string]any{"a control character": "a\x01b", "too long": string(make([]byte, 300))} {
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/network/allocations/2", map[string]any{"notes": notes}); res.Status != http.StatusUnprocessableEntity {
				t.Errorf("notes with %s: %d %s", name, res.Status, res.Body)
			}
		}
	})
}

// grant replaces the permissions of a subuser.
func (w *world) grant(server string, u paneltest.User, list ...string) {
	w.t.Helper()
	w.exec(`UPDATE authz.subusers SET permissions = $3 WHERE server_id = $1 AND user_id = $2`, w.servers[server], u.ID, list)
}
