package servers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// patchAlloc sends an AllocationUpdateRequest.
func (w *aw) patchAlloc(id string, body map[string]any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/" + id, Cookie: w.admin, Body: body})
}

func (w *aw) mustPatchAlloc(id string, body map[string]any) (out allocFlags) {
	w.t.Helper()
	res := w.patchAlloc(id, body)
	wantStatus(w.t, "update allocation", res, http.StatusOK, "")
	res.JSON(w.t, &out)
	return out
}

type allocFlags struct {
	ID       string  `json:"id"`
	IP       string  `json:"ip"`
	Alias    *string `json:"alias"`
	ShowPort *bool   `json:"show_port"`
	IsLocked *bool   `json:"is_locked"`
}

func (w *aw) wantFlags(what string, a allocFlags, alias string, show, locked bool) {
	w.t.Helper()
	if str(a.Alias) != alias || a.ShowPort == nil || *a.ShowPort != show || a.IsLocked == nil || *a.IsLocked != locked {
		w.t.Fatalf("%s: alias %s, show_port %v, is_locked %v, want %s %v %v", what, str(a.Alias), a.ShowPort, a.IsLocked, alias, show, locked)
	}
}

// roleUser is a user with one admin role on the given nodes.
func (w *aw) roleUser(name string, scope authz.NodeScope, perms ...permissions.Permission) (paneltest.User, string) {
	w.t.Helper()
	root := w.p.CreateUser("root-"+name, true)
	subj := authz.Subject{UserID: root.ID, RootAdmin: true}
	keys := make([]string, 0, len(perms))
	for _, p := range perms {
		keys = append(keys, string(p))
	}
	role, err := w.p.App.Roles.Create(context.Background(), subj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		w.t.Fatal(err)
	}
	u := w.p.CreateUser(name, false)
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), subj, u.ID, []string{role.ID}); err != nil {
		w.t.Fatal(err)
	}
	return u, w.p.Login(u)
}

// TASK-0537 AC-01: the flags default to a shown port and no lock, an absent
// flag keeps its value, and only a change is recorded.
func TestAllocationFlags(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25566")
	id := w.alloc("10.0.0.1", 25565)
	srv := w.mustCreateWith(explicit(id), nil)

	before := activitytest.LastID(t, w.p.Pool)
	w.wantFlags("defaults", w.mustPatchAlloc(id, map[string]any{"alias": nil}), "<nil>", true, false)
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminAllocationUpdate, activitytest.After(before)); n != 0 {
		t.Fatalf("an unchanged allocation recorded %d events", n)
	}
	w.wantFlags("both", w.mustPatchAlloc(id, map[string]any{"alias": "play", "show_port": false, "is_locked": true}), "play", false, true)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminAllocationUpdate, activitytest.After(before), activitytest.HasSubject("allocation", id))
	w.wantFlags("absent flags keep", w.mustPatchAlloc(id, map[string]any{"alias": "play"}), "play", false, true)

	// The user's reads carry both flags.
	var client struct {
		Data []allocFlags `json:"data"`
	}
	res := w.client(w.admin, http.MethodGet, srv, "", nil)
	wantStatus(t, "server allocations", res, http.StatusOK, "")
	res.JSON(t, &client)
	if len(client.Data) != 1 {
		t.Fatalf("server allocations: %s", res.Body)
	}
	w.wantFlags("server allocations", client.Data[0], "play", false, true)
	var list struct {
		Data []struct {
			Primary *allocFlags `json:"primary_allocation"`
		} `json:"data"`
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: w.admin})
	wantStatus(t, "server list", res, http.StatusOK, "")
	res.JSON(t, &list)
	if len(list.Data) != 1 || list.Data[0].Primary == nil {
		t.Fatalf("server list: %s", res.Body)
	}
	w.wantFlags("server list", *list.Data[0].Primary, "play", false, true)

	for _, bad := range []map[string]any{
		{"show_port": true},
		{"alias": nil, "show_port": nil},
		{"alias": nil, "is_locked": "yes"},
	} {
		wantStatus(t, "bad update", w.patchAlloc(id, bad), http.StatusUnprocessableEntity, "validation_failed")
	}
}

// TASK-0537 AC-01, negative case 1: the owner and a subuser cannot remove a
// locked allocation from their server, an admin of the server's allocations
// can; the freed allocation is unlocked for its next holder.
func TestLockedAllocationRemoval(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25569")
	ids := make([]string, 0, 5)
	for port := 25565; port < 25570; port++ {
		ids = append(ids, w.alloc("10.0.0.1", port))
	}
	owner, ownerS := w.user("owner")
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	admin, adminS := w.roleUser("alloc-admin", authz.OnNodes(w.d.NodeID), permissions.AdminServersAllocations)
	foreign, foreignS := w.roleUser("foreign-admin", authz.OnNodes(other.NodeID), permissions.AdminServersAllocations)
	sub := w.p.CreateUser("sub", false)
	srv := w.mustCreateWith(explicit(ids[0], ids[1], ids[2], ids[3]), map[string]any{"owner_id": owner.ID})
	for _, u := range []paneltest.User{sub, admin, foreign} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + "/subusers", Cookie: ownerS,
			Body: map[string]any{"email": u.Email, "permissions": []permissions.Permission{permissions.ServerAllocationsDelete}}})
		wantStatus(t, "subuser", res, http.StatusCreated, "")
	}
	for _, id := range ids[1:3] {
		w.mustPatchAlloc(id, map[string]any{"alias": nil, "is_locked": true})
	}
	for name, cookie := range map[string]string{"owner": ownerS, "subuser": w.p.Login(sub), "admin of another node": foreignS} {
		wantStatus(t, name+" removes a locked allocation", w.client(cookie, http.MethodDelete, srv, "/"+ids[1], nil), http.StatusForbidden, "forbidden")
	}
	if got := w.desired(srv); len(got) != 4 {
		t.Fatalf("a refused removal changed the server: %v", got)
	}
	wantStatus(t, "owner removes an unlocked one", w.client(ownerS, http.MethodDelete, srv, "/"+ids[3], nil), http.StatusNoContent, "")
	wantStatus(t, "admin removes a locked one", w.client(adminS, http.MethodDelete, srv, "/"+ids[1], nil), http.StatusNoContent, "")
	wantStatus(t, "admin route", w.build(srv, map[string]any{"remove_ids": []string{ids[2]}}), http.StatusOK, "")
	for _, id := range ids[1:3] {
		w.wantFlags("freed", w.mustPatchAlloc(id, map[string]any{"alias": nil}), "<nil>", true, false)
	}
}

// TASK-0537: a transfer holds its source allocations until it is final. A
// revert gives them back with their lock, a finished transfer frees them
// without it.
func TestTransferSourceAllocationLock(t *testing.T) {
	for name, reverted := range map[string]bool{"committed": false, "reverted": true} {
		t.Run(name, func(t *testing.T) {
			w := newTW(t)
			w.exec("UPDATE infra.allocations SET is_locked = true WHERE id = $1", w.srcAlloc)
			id := w.mustStart()
			w.toVerified(id)
			w.advance(id)
			w.wantState("commit", id, servers.TransferCommitting)
			locked := func() bool {
				t.Helper()
				return w.n("SELECT count(*) FROM infra.allocations WHERE id = $1 AND is_locked", w.srcAlloc) == 1
			}
			if !locked() {
				t.Fatal("the source lost its lock while a revert is possible")
			}
			commit := w.cmd(id, "commit_command_id")
			if !reverted {
				w.result(w.dst, commit, "", func(r *daemonv1.CommandResult) {
					r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
				})
				w.advance(id)
				w.wantState("committed", id, servers.TransferCommitted)
				if locked() {
					t.Fatal("the freed source allocation is still locked")
				}
				return
			}
			w.result(w.dst, commit, "not_found", nil)
			w.advance(id)
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
			wantStatus(t, "revert", res, http.StatusAccepted, "")
			w.advance(id)
			w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
			w.advance(id)
			w.sourceReleased(id)
			w.wantState("reverted", id, servers.TransferReverted)
			if !locked() {
				t.Fatal("the reverted server's allocation lost its lock")
			}
		})
	}
}

// moveIP sends an AllocationBulkIPUpdate.
func (w *aw) moveIP(cookie string, body map[string]any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + w.d.NodeID + "/allocations/ip", Cookie: cookie, Body: body})
}

func (w *aw) wantMoved(what, from, to string, want int) {
	w.t.Helper()
	res := w.moveIP(w.admin, map[string]any{"old_ip": from, "new_ip": to})
	wantStatus(w.t, what, res, http.StatusOK, "")
	var out struct {
		Updated int `json:"updated"`
	}
	res.JSON(w.t, &out)
	if out.Updated != want {
		w.t.Fatalf("%s: %d updated, want %d", what, out.Updated, want)
	}
}

func (w *aw) count(sql string, args ...any) (n int) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// ips counts the node's allocations per address.
func (w *aw) ips(ip string) int {
	return w.count("SELECT count(*) FROM infra.allocations WHERE node_id = $1 AND ip = $2", w.d.NodeID, ip)
}

// TASK-0537 AC-02: every free allocation of the old address moves in one
// transaction and keeps its ID, alias and flags; a conflict or a holder
// moves none.
func TestBulkAllocationIPChange(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565-25567")
	id := w.alloc("10.0.0.1", 25566)
	w.mustPatchAlloc(id, map[string]any{"alias": "play", "show_port": false, "is_locked": true})

	before := activitytest.LastID(t, w.p.Pool)
	w.wantMoved("free", "10.0.0.1", "10.0.0.2", 3)
	if w.ips("10.0.0.1") != 0 || w.alloc("10.0.0.2", 25566) != id {
		t.Fatal("the allocation did not keep its ID")
	}
	w.wantFlags("moved", w.mustPatchAlloc(id, map[string]any{"alias": "play"}), "play", false, true)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminAllocationIpChange, activitytest.After(before), activitytest.HasSubject("node", w.d.NodeID))

	before = activitytest.LastID(t, w.p.Pool)
	w.wantMoved("nothing on the address", "10.0.0.1", "10.0.0.3", 0)
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminAllocationIpChange, activitytest.After(before)); n != 0 {
		t.Fatalf("moving nothing recorded %d events", n)
	}
	w.wantMoved("to IPv6", "10.0.0.2", "2001:db8::1", 3)
	w.wantMoved("to the IPv4 wildcard", "2001:db8::1", "0.0.0.0", 3)
	w.wantMoved("back", "0.0.0.0", "10.0.0.1", 3)

	conflict := func(what, from, to string) {
		t.Helper()
		n := w.ips(from)
		wantStatus(t, what, w.moveIP(w.admin, map[string]any{"old_ip": from, "new_ip": to}), http.StatusConflict, "allocation_conflict")
		if w.ips(from) != n {
			t.Fatalf("%s moved some allocations", what)
		}
	}
	w.mustAllocs("10.0.0.4", "25567")
	conflict("same address and port", "10.0.0.1", "10.0.0.4")
	conflict("wildcard over a concrete port", "10.0.0.1", "0.0.0.0")
	w.mustAllocs("0.0.0.0", "26000")
	w.mustAllocs("2001:db8::2", "26000")
	conflict("concrete under a wildcard port", "2001:db8::2", "10.0.0.5")

	srv := w.mustCreateWith(explicit(id), nil)
	res := w.moveIP(w.admin, map[string]any{"old_ip": "10.0.0.1", "new_ip": "10.0.0.9"})
	wantStatus(t, "assigned", res, http.StatusConflict, "allocation_in_use")
	var p struct {
		Conflicts []string `json:"conflicts"`
	}
	res.JSON(t, &p)
	if !slices.Equal(p.Conflicts, []string{id}) || w.ips("10.0.0.9") != 0 || w.primary(srv) != "10.0.0.1:25566" {
		t.Fatalf("assigned: conflicts %v, %d moved", p.Conflicts, w.ips("10.0.0.9"))
	}
}

// TASK-0537 AC-02: addresses must be canonical and allowed, and the change
// needs admin.nodes.manage on the node (S-01).
func TestBulkAllocationIPChangeRefusals(t *testing.T) {
	t.Parallel()
	w := newAW(t, nil)
	w.mustAllocs("10.0.0.1", "25565")
	for what, body := range map[string]map[string]any{
		"no new_ip":         {"old_ip": "10.0.0.1"},
		"no old_ip":         {"new_ip": "10.0.0.2"},
		"same address":      {"old_ip": "10.0.0.1", "new_ip": "10.0.0.1"},
		"link-local":        {"old_ip": "10.0.0.1", "new_ip": "169.254.169.254"},
		"hostname":          {"old_ip": "10.0.0.1", "new_ip": "node.example.test"},
		"not canonical":     {"old_ip": "10.0.0.1", "new_ip": "2001:DB8::1"},
		"old not canonical": {"old_ip": "2001:db8:0::1", "new_ip": "10.0.0.2"},
		"unknown member":    {"old_ip": "10.0.0.1", "new_ip": "10.0.0.2", "ports": []string{}},
	} {
		wantStatus(t, what, w.moveIP(w.admin, body), http.StatusUnprocessableEntity, "validation_failed")
	}
	body := map[string]any{"old_ip": "10.0.0.1", "new_ip": "10.0.0.2"}
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	_, reader := w.roleUser("reader", authz.AllNodes(), permissions.AdminNodesRead)
	_, foreign := w.roleUser("foreign", authz.OnNodes(other.NodeID), permissions.AdminNodesManage)
	wantStatus(t, "reader", w.moveIP(reader, body), http.StatusForbidden, "forbidden")
	wantStatus(t, "admin of another node", w.moveIP(foreign, body), http.StatusNotFound, "not_found")
	if w.ips("10.0.0.1") != 1 {
		t.Fatal("a refused change moved an allocation")
	}
}
