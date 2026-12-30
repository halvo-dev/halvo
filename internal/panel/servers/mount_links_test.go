package servers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

func (w *mw) free(name string) string {
	return w.mount(map[string]any{"name": name, "target_path": "/mnt/" + name})
}

func (w *mw) links(mount string) infra.Mount {
	w.t.Helper()
	m, err := w.p.App.Infra.GetMount(w.t.Context(), nil, mount, "")
	if err != nil {
		w.t.Fatal(err)
	}
	return m
}

// The permission of every function for the servers and the links of a mount,
// and what a refusal leaves behind.
//
// Task: TASK-0529 (S-01)
func TestAttackMountLinksDecideThePermission(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	reader := delegate(t, w.p, w.root, "reader", allNodes(), "admin.mounts.read", "admin.servers.read")
	blind := delegate(t, w.p, w.root, "blind", allNodes(), "admin.mounts.manage")
	noMounts := delegate(t, w.p, w.root, "servers", allNodes(), "admin.servers.read")
	if err := s.AddMountServers(t.Context(), root, mount, []string{srv}); err != nil {
		t.Fatal(err)
	}
	_, err := s.MountServers(t.Context(), noMounts, mount)
	wantProblem(t, "list without the mounts", err, apierrors.Forbidden)
	_, err = s.MountServers(t.Context(), blind, mount)
	wantProblem(t, "list without the servers", err, apierrors.Forbidden)
	wantProblem(t, "add as a reader", s.AddMountServers(t.Context(), reader, mount, []string{srv}), apierrors.Forbidden)
	wantProblem(t, "add without the servers", s.AddMountServers(t.Context(), blind, mount, []string{srv}), apierrors.Forbidden)
	wantProblem(t, "remove as a reader", s.RemoveMountServer(t.Context(), reader, mount, srv), apierrors.Forbidden)
	wantProblem(t, "remove without the servers", s.RemoveMountServer(t.Context(), blind, mount, srv), apierrors.Forbidden)
	_, err = s.ChangeMountLinks(t.Context(), reader, mount, infra.MountLinks{AddNodes: []string{w.d.NodeID}})
	wantProblem(t, "links as a reader", err, apierrors.Forbidden)
	wantProblem(t, "delete as a reader", s.DeleteUnusedMount(t.Context(), reader, mount), apierrors.Forbidden)
	if got := w.enabled(srv); !slices.Equal(got, []string{mount}) || len(w.links(mount).NodeIDs) != 0 {
		t.Errorf("a refusal changed something: %v %+v", got, w.links(mount))
	}

	// admin.servers.read for another node shows no server of this one.
	mixed := delegate(t, w.p, w.root, "mixed", onNodes(w.otherNode), "admin.servers.read")
	addRole(t, w.p, w.root, mixed, "mixed mounts", allNodes(), "admin.mounts.read")
	if got, err := s.MountServers(t.Context(), mixed, mount); err != nil || len(got) != 0 {
		t.Errorf("servers of another node: %v %v", got, err)
	}
	if got, err := s.MountServers(t.Context(), reader, mount); err != nil || !slices.Equal(got, []string{srv}) {
		t.Errorf("servers: %v %v", got, err)
	}
	_, err = s.MountServers(t.Context(), reader, ids.New(ids.Mount))
	wantProblem(t, "a missing mount", err, apierrors.NotFound)
}

// Adding a server keeps its other mounts and is all or nothing for several
// servers; removing one is quiet when the server has not got the mount.
//
// Task: TASK-0529 (SPEC-0016 A62, A66, A71)
func TestMountServers(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	one, two := w.newServer(), w.newServer()
	kept, maps, inner := w.free("kept"), w.free("maps"), w.mount(map[string]any{"name": "inner", "target_path": "/mnt/maps/inner"})
	elsewhere := w.mount(map[string]any{"name": "elsewhere", "target_path": "/mnt/elsewhere", "node_ids": []string{w.otherNode}})
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	okStatus(t, "kept", w.setMounts(one, kept), 200)
	gen := w.gen(one)
	if err := s.AddMountServers(t.Context(), root, maps, []string{two, one, two}); err != nil {
		t.Fatal(err)
	}
	if got := w.enabled(one); !slices.Equal(got, sorted(kept, maps)) || w.gen(one) != gen+1 {
		t.Errorf("mounts %v, generation %d after %d", got, w.gen(one), gen)
	}
	if err := s.AddMountServers(t.Context(), root, maps, []string{one}); err != nil || w.gen(one) != gen+1 {
		t.Errorf("a second time: %v, generation %d after %d", err, w.gen(one), gen)
	}
	wantProblem(t, "a mount of another node", s.AddMountServers(t.Context(), root, elsewhere, []string{one}), apierrors.MountNotAllowed)
	wantProblem(t, "an overlap", s.AddMountServers(t.Context(), root, inner, []string{one}), apierrors.MountInvalid)
	wantProblem(t, "a missing mount", s.AddMountServers(t.Context(), root, ids.New(ids.Mount), []string{one}), apierrors.NotFound)
	if err := s.RemoveMountServer(t.Context(), root, maps, one); err != nil {
		t.Fatal(err)
	}
	// Only one of the two servers can have it now.
	wantProblem(t, "one of two", s.AddMountServers(t.Context(), root, inner, []string{one, two}), apierrors.MountInvalid)
	if a, b := w.enabled(one), w.enabled(two); !slices.Equal(a, []string{kept}) || !slices.Equal(b, []string{maps}) {
		t.Errorf("mounts %v and %v", a, b)
	}
	events := len(activitytest.Events(t, w.p.Pool, genactivity.AdminServerMounts))
	if err := s.RemoveMountServer(t.Context(), root, maps, one); err != nil {
		t.Errorf("a mount that the server has not got: %v", err)
	}
	if n := len(activitytest.Events(t, w.p.Pool, genactivity.AdminServerMounts)); n != events || events != 4 {
		t.Errorf("%d events, then %d, want 4", events, n)
	}
	w.transferring(two)
	wantProblem(t, "during a transfer", s.RemoveMountServer(t.Context(), root, maps, two), apierrors.ServerTransferring)
}

// A server gets at most 32 mounts through this way, too.
//
// Task: TASK-0529
func TestAddMountServersLimit(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv := w.newServer()
	var list []string
	for i := range infra.MaxServerMounts {
		list = append(list, w.free(fmt.Sprintf("m%02d", i)))
	}
	okStatus(t, "32 mounts", w.setMounts(srv, list...), 200)
	wantProblem(t, "the 33rd", w.p.App.Servers.AddMountServers(t.Context(), paneltest.Subject(w.root), w.free("more"), []string{srv}), apierrors.MountInvalid)
}

// An empty list allows every node or egg. The last entry therefore stays, and
// the first one must not take the mount away from a server.
//
// Task: TASK-0529 (S-01, SPEC-0016 A64, A65, A69, A70)
func TestAttackMountLinksNeverOpenAMount(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	change := func(l infra.MountLinks) error {
		_, err := s.ChangeMountLinks(t.Context(), root, mount, l)
		return err
	}
	if err := s.AddMountServers(t.Context(), root, mount, []string{srv}); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, "a first node without the server", change(infra.MountLinks{AddNodes: []string{w.otherNode}}), apierrors.Conflict)
	wantProblem(t, "a first egg without the server", change(infra.MountLinks{AddEggs: []string{w.eggB}}), apierrors.Conflict)
	wantProblem(t, "a missing node", change(infra.MountLinks{AddNodes: []string{ids.New(ids.Node)}}), apierrors.ValidationFailed)
	if m := w.links(mount); len(m.NodeIDs)+len(m.EggIDs) != 0 || len(w.enabled(srv)) != 1 {
		t.Fatalf("a refusal changed something: %+v", m)
	}
	for _, l := range []infra.MountLinks{{AddNodes: []string{w.d.NodeID}}, {AddEggs: []string{w.eggA}}, {AddNodes: []string{w.otherNode, w.d.NodeID}}, {AddEggs: []string{w.eggB}}} {
		if err := change(l); err != nil {
			t.Fatalf("%+v: %v", l, err)
		}
	}
	if m := w.links(mount); !slices.Equal(m.NodeIDs, sorted(w.d.NodeID, w.otherNode)) || !slices.Equal(m.EggIDs, sorted(w.eggA, w.eggB)) {
		t.Fatalf("links: %+v", m)
	}
	if err := change(infra.MountLinks{RemoveNodes: []string{w.otherNode}, RemoveEggs: []string{w.eggB}}); err != nil {
		t.Fatal(err)
	}
	if err := change(infra.MountLinks{RemoveNodes: []string{w.otherNode}}); err != nil {
		t.Errorf("a node that is not linked: %v", err)
	}
	wantProblem(t, "the last node", change(infra.MountLinks{RemoveNodes: []string{w.d.NodeID}}), apierrors.Conflict)
	wantProblem(t, "the last egg", change(infra.MountLinks{RemoveEggs: []string{w.eggA}}), apierrors.Conflict)
	if m := w.links(mount); !slices.Equal(m.NodeIDs, []string{w.d.NodeID}) || !slices.Equal(m.EggIDs, []string{w.eggA}) || len(w.enabled(srv)) != 1 {
		t.Errorf("links: %+v, server: %v", m, w.enabled(srv))
	}
}

// Task: TASK-0529 (SPEC-0016 A68)
func TestDeleteUnusedMount(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	if err := s.AddMountServers(t.Context(), root, mount, []string{srv}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUnusedMount(t.Context(), root, mount); !errors.Is(err, servers.ErrMountInUse) || len(w.enabled(srv)) != 1 {
		t.Errorf("a mount of a server: %v, %v", err, w.enabled(srv))
	}
	if err := s.RemoveMountServer(t.Context(), root, mount, srv); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUnusedMount(t.Context(), root, mount); err != nil {
		t.Error(err)
	}
	wantProblem(t, "a second time", s.DeleteUnusedMount(t.Context(), root, mount), apierrors.NotFound)
}

// Two changes of the same mount or the same server at the same time both
// count, because each reads the state under its lock.
//
// Task: TASK-0529
func TestMountLinksKeepAParallelChange(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	one, two := w.newServer(), w.newServer()
	maps, packs := w.free("maps"), w.free("packs")
	root := paneltest.Subject(w.root)
	third, _ := w.p.CreateNode("third")

	s, ready, release := pausedService(t, w.p, "INSERT INTO servers.server_mounts")
	errFirst, errSecond := raceNodeLock(t, w.p, ready, release,
		func() error { return s.AddMountServers(context.Background(), root, maps, []string{one, two}) },
		func() error {
			return w.p.App.Servers.AddMountServers(context.Background(), root, packs, []string{two, one})
		})
	if errFirst != nil || errSecond != nil {
		t.Fatalf("servers: %v, %v", errFirst, errSecond)
	}
	for _, srv := range []string{one, two} {
		if got := w.enabled(srv); !slices.Equal(got, sorted(maps, packs)) {
			t.Errorf("mounts of a server: %v", got)
		}
	}

	links := func(l infra.MountLinks) error {
		_, err := w.p.App.Servers.ChangeMountLinks(context.Background(), root, maps, l)
		return err
	}
	if err := links(infra.MountLinks{AddNodes: []string{w.d.NodeID}}); err != nil {
		t.Fatal(err)
	}
	// The transaction of this change belongs to infra, so that is what gets
	// the pool with the pause: in the hook that locks the servers of the mount.
	s, ready, release = pausedMounts(t, w.p, lockMounted)
	errFirst, errSecond = raceNodeLock(t, w.p, ready, release,
		func() error {
			_, err := s.ChangeMountLinks(context.Background(), root, maps, infra.MountLinks{AddNodes: []string{w.otherNode}})
			return err
		},
		func() error { return links(infra.MountLinks{AddNodes: []string{third}}) })
	if errFirst != nil || errSecond != nil {
		t.Fatalf("nodes: %v, %v", errFirst, errSecond)
	}
	if got := w.links(maps).NodeIDs; !slices.Equal(got, sorted(w.d.NodeID, w.otherNode, third)) {
		t.Errorf("nodes of the mount: %v", got)
	}
}

// A server that gets the mount while the mount is being deleted: one of the
// two is refused.
//
// Task: TASK-0529
func TestDeleteUnusedMountVersusAddServer(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	root := paneltest.Subject(w.root)
	s, ready, release := pausedService(t, w.p, "INSERT INTO servers.server_mounts")
	errAdd, errDelete := raceNodeLock(t, w.p, ready, release,
		func() error { return s.AddMountServers(context.Background(), root, mount, []string{srv}) },
		func() error { return w.p.App.Servers.DeleteUnusedMount(context.Background(), root, mount) })
	if errAdd != nil || !errors.Is(errDelete, servers.ErrMountInUse) || !slices.Equal(w.enabled(srv), []string{mount}) {
		t.Fatalf("add: %v, delete: %v, mounts: %v", errAdd, errDelete, w.enabled(srv))
	}
}

// A server that moves has the mount on both nodes: a first node that leaves
// out one of them is refused.
//
// Task: TASK-0529 (SPEC-0016 A65)
func TestFirstNodeOfAMountDuringATransfer(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	if err := s.AddMountServers(t.Context(), root, mount, []string{srv}); err != nil {
		t.Fatal(err)
	}
	w.transferring(srv)
	for what, node := range map[string]string{"source": w.d.NodeID, "target": w.otherNode} {
		_, err := s.ChangeMountLinks(t.Context(), root, mount, infra.MountLinks{AddNodes: []string{node}})
		wantProblem(t, "only the "+what, err, apierrors.Conflict)
	}
	if _, err := s.ChangeMountLinks(t.Context(), root, mount, infra.MountLinks{AddNodes: []string{w.d.NodeID, w.otherNode}}); err != nil {
		t.Fatal(err)
	}
	if m := w.links(mount); len(m.NodeIDs) != 2 || len(w.enabled(srv)) != 1 {
		t.Errorf("links: %+v, server: %v", m, w.enabled(srv))
	}
}

// The last but one node leaves the list of a mount while the last one is
// deleted: the mount keeps a node or goes with it, and is never open to all.
//
// Task: TASK-0529 (S-01)
func TestAttackNodeDeletionVersusMountLinks(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"links", "deletion"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			srv := w.newServer()
			mount := w.mount(map[string]any{"name": "shared", "target_path": "/mnt/shared", "user_mountable": true, "node_ids": []string{w.otherNode, w.d.NodeID}})
			root := paneltest.Subject(w.root)
			links := func(s *servers.Service) func() error {
				return func() error {
					_, err := s.ChangeMountLinks(context.Background(), root, mount, infra.MountLinks{RemoveNodes: []string{w.d.NodeID}})
					return err
				}
			}
			remove := func(s *servers.Service) func() error {
				return func() error { return s.DeleteNode(context.Background(), root, w.otherNode) }
			}
			if first == "links" {
				s, ready, release := pausedMounts(t, w.p, lockMounted)
				errLinks, errDelete := raceNodeLock(t, w.p, ready, release, links(s), remove(w.p.App.Servers))
				wantNoError(t, map[string]error{"links": errLinks, "deletion": errDelete})
				if _, err := w.p.App.Infra.GetMount(t.Context(), nil, mount, ""); problem.CodeOf(err) != apierrors.NotFound {
					t.Errorf("the mount without a node: %v", err)
				}
			} else {
				s, ready, release := pausedService(t, w.p, "DELETE FROM infra.mount_nodes WHERE node_id")
				errDelete, errLinks := raceNodeLock(t, w.p, ready, release, remove(s), links(w.p.App.Servers))
				wantNoError(t, map[string]error{"deletion": errDelete})
				wantProblem(t, "the last node", errLinks, apierrors.Conflict)
				if m := w.links(mount); !slices.Equal(m.NodeIDs, []string{w.d.NodeID}) {
					t.Errorf("nodes of the mount: %v", m.NodeIDs)
				}
				return
			}
			if res := w.toggle(w.ownerSession, srv, mount, true); res.Status == http.StatusOK {
				t.Errorf("the owner of a server on the removed node enables the mount: %s", res.Body)
			}
		})
	}
}

// A server that was removed by force is not listed any more, and it does not
// hold back a change of the mount either.
//
// Task: TASK-0529
func TestMountOfAServerRemovedByForce(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, linked, deleted := w.newServer(), w.free("linked"), w.free("deleted")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	for _, mount := range []string{linked, deleted} {
		if err := s.AddMountServers(t.Context(), root, mount, []string{srv}); err != nil {
			t.Fatal(err)
		}
	}
	if err := forceDelete(s, root, srv); err != nil {
		t.Fatal(err)
	}
	if got := w.enabled(srv); len(got) != 2 {
		t.Fatalf("mounts of the removed server: %v, want both", got)
	}
	if got, err := s.MountServers(t.Context(), root, linked); err != nil || len(got) != 0 {
		t.Errorf("servers: %v %v", got, err)
	}
	if _, err := s.ChangeMountLinks(t.Context(), root, linked, infra.MountLinks{AddNodes: []string{w.otherNode}}); err != nil {
		t.Errorf("a first node: %v", err)
	}
	if err := s.DeleteUnusedMount(t.Context(), root, deleted); err != nil {
		t.Errorf("delete: %v", err)
	}
}

// Servers in a deletion or a transfer, and a mount whose row stays for the node
// that the server moves to.
//
// Task: TASK-0529
func TestMountServersInOtherStates(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	mount := w.free("maps")

	deleting := w.newServer()
	w.exec(`UPDATE servers.servers SET deletion_state='pending' WHERE id=$1`, deleting)
	wantProblem(t, "add to a server in a deletion", s.AddMountServers(t.Context(), root, mount, []string{deleting}), apierrors.ServerDeleting)

	moving := w.newServer()
	if err := s.AddMountServers(t.Context(), root, mount, []string{moving}); err != nil {
		t.Fatal(err)
	}
	w.transferring(moving)
	if _, err := s.UpdateMount(t.Context(), root, mount, infra.MountInput{NodeIDs: &[]string{w.otherNode}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.MountServers(t.Context(), root, mount); err != nil || len(got) != 0 {
		t.Errorf("servers with a row that does not apply: %v %v", got, err)
	}
	if err := s.DeleteUnusedMount(t.Context(), root, mount); !errors.Is(err, servers.ErrMountInUse) {
		t.Errorf("delete the mount of a server in a transfer: %v", err)
	}
	wantProblem(t, "add during a transfer", s.AddMountServers(t.Context(), root, w.free("other"), []string{moving}), apierrors.ServerTransferring)
}

// A permission that is revoked after the first check counts under the lock.
//
// Task: TASK-0529 (S-01)
func TestAttackMountServersRecheckRevokedGrants(t *testing.T) {
	for _, tc := range []struct {
		name string
		keep string // the permission that stays
		add  bool
	}{
		{"add, mounts revoked", "admin.servers.read", true},
		{"add, servers revoked", "admin.mounts.manage", true},
		{"remove, mounts revoked", "admin.servers.read", false},
		{"remove, servers revoked", "admin.mounts.manage", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTW(t)
			root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			name, source, target := "shared", "/srv/halvo/mounts/shared", "/mnt/shared"
			mount, err := w.p.App.Infra.CreateMount(t.Context(), root, infra.MountInput{Name: &name, SourcePath: &source, TargetPath: &target})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.add {
				if err := w.p.App.Servers.AddMountServers(t.Context(), root, mount.ID, []string{w.srv}); err != nil {
					t.Fatal(err)
				}
			}
			u, _ := adminDelegate(t, w, []string{"admin.mounts.manage", "admin.servers.read"}, authz.AllNodes())
			kept, scope := "kept", authz.AllNodes()
			role, err := w.p.App.Roles.Create(t.Context(), root, authz.RoleInput{Name: &kept, Permissions: &[]string{tc.keep}, Nodes: &scope})
			if err != nil {
				t.Fatal(err)
			}
			ready, proceed := pauseAdmin(w)
			done := make(chan error, 1)
			go func() {
				ctx, subj := authz.WithGrantCache(context.Background()), authz.Subject{UserID: u.ID}
				if tc.add {
					done <- w.p.App.Servers.AddMountServers(ctx, subj, mount.ID, []string{w.srv})
				} else {
					done <- w.p.App.Servers.RemoveMountServer(ctx, subj, mount.ID, w.srv)
				}
			}()
			paneltest.Wait(t, ready)
			if _, err := w.p.App.Roles.AssignRoles(t.Context(), root, u.ID, []string{role.ID}); err != nil {
				t.Fatal(err)
			}
			before := adminServerSnapshot(w)
			proceed()
			wantProblem(t, "revoked meanwhile", paneltest.Outcome(t, done), apierrors.Forbidden)
			if after := adminServerSnapshot(w); after != before {
				t.Error("a refused change wrote")
			}
		})
	}
}

// The servers are locked in ID order, whatever the order of the request is.
//
// Task: TASK-0529
func TestAddMountServersLocksServersInOrder(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	list := []string{w.newServer(), w.newServer()}
	slices.Sort(list)
	mount := w.free("maps")
	s, ready, release := pausedServiceAt(t, w.p, "-- name: LockServer ", 2)
	errAdd, errOther := raceNodeLock(t, w.p, ready, release,
		func() error {
			return s.AddMountServers(context.Background(), paneltest.Subject(w.root), mount, []string{list[1], list[0]})
		},
		func() error {
			_, err := w.p.Pool.Exec(context.Background(), `SELECT id FROM servers.servers WHERE id = ANY($1) ORDER BY id FOR UPDATE`, list)
			return err
		})
	wantNoError(t, map[string]error{"add": errAdd, "the other": errOther})
}

// Task: TASK-0529 (S-07)
func TestMountListsAreBounded(t *testing.T) {
	t.Parallel()
	w := newMW(t)
	srv, mount := w.newServer(), w.free("maps")
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	many := func(n int, prefix ids.Prefix) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = ids.New(prefix)
		}
		return out
	}
	if err := s.AddMountServers(t.Context(), root, mount, slices.Repeat([]string{srv}, servers.MaxMountServers+1)); err != nil {
		t.Errorf("one server many times: %v", err)
	}
	wantProblem(t, "too many servers", s.AddMountServers(t.Context(), root, mount, many(servers.MaxMountServers+1, ids.Server)), apierrors.ValidationFailed)
	if _, err := s.ChangeMountLinks(t.Context(), root, mount, infra.MountLinks{AddNodes: slices.Repeat([]string{w.d.NodeID}, infra.MaxMountRestrictions+1)}); err != nil {
		t.Errorf("one node many times: %v", err)
	}
	for what, l := range map[string]infra.MountLinks{
		"nodes": {AddNodes: many(infra.MaxMountRestrictions+1, ids.Node)}, "removed nodes": {RemoveNodes: many(infra.MaxMountRestrictions+1, ids.Node)},
		"eggs": {AddEggs: many(infra.MaxMountRestrictions+1, ids.Egg)}, "removed eggs": {RemoveEggs: many(infra.MaxMountRestrictions+1, ids.Egg)},
	} {
		_, err := s.ChangeMountLinks(t.Context(), root, mount, l)
		wantProblem(t, "too many "+what, err, apierrors.ValidationFailed)
	}
}
