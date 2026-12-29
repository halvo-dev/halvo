package servers_test

import (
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
)

// delegate is a new user with one role, which has perms on scope.
func delegate(t *testing.T, p *paneltest.Panel, root paneltest.User, name string, scope authz.NodeScope, perms ...string) authz.Subject {
	t.Helper()
	sub := paneltest.Subject(p.CreateUser(name, false))
	addRole(t, p, root, sub, name, scope, perms...)
	return sub
}

// addRole gives sub a new role besides those that it has.
func addRole(t *testing.T, p *paneltest.Panel, root paneltest.User, sub authz.Subject, name string, scope authz.NodeScope, perms ...string) {
	t.Helper()
	admin := paneltest.Subject(root)
	role, err := p.App.Roles.Create(t.Context(), admin, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(t.Context(), "INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())", sub.UserID, role.ID); err != nil {
		t.Fatal(err)
	}
}

func wantProblem(t *testing.T, what string, err error, code apierrors.Code) {
	t.Helper()
	if problem.CodeOf(err) != code {
		t.Errorf("%s: %v, want %q", what, err, code)
	}
}

func allNodes() authz.NodeScope { return authz.NodeScope{All: true} }

func onNodes(ids ...string) authz.NodeScope { return authz.NodeScope{NodeIDs: ids} }

// The node functions without a handler before them decide the permission
// themselves: 403 without it on any node, the 404 of a missing node on
// another one, and lists with the granted nodes only.
//
// Task: TASK-0529 (S-01, SPEC-0010 D4)
func TestAttackAdminNodesDecideThePermission(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	mine := w.node("mine", 4096, []string{"eu"}, "192.0.2.1", "25565").NodeID
	other := w.node("other", 4096, []string{"us"}, "192.0.2.2", "25565").NodeID
	s := w.p.App.Servers
	reads := map[string]func(authz.Subject, string) error{
		"AdminNode": func(sub authz.Subject, id string) error {
			n, err := s.AdminNode(t.Context(), sub, id)
			if err == nil && n.ID != id {
				t.Errorf("node %s, want %s", n.ID, id)
			}
			return err
		},
		"AdminNodeView": func(sub authz.Subject, id string) error { _, err := s.AdminNodeView(t.Context(), sub, id); return err },
		"AdminNodeDaemonSettings": func(sub authz.Subject, id string) error {
			_, err := s.AdminNodeDaemonSettings(t.Context(), sub, id)
			return err
		},
	}
	lists := map[string]func(authz.Subject) ([]string, error){
		"AdminNodes": func(sub authz.Subject) ([]string, error) {
			list, err := s.AdminNodes(t.Context(), sub, servers.NodeFilter{Limit: 10})
			return nodeIDs(list), err
		},
		"AdminDeployableNodes": func(sub authz.Subject) ([]string, error) {
			list, err := s.AdminDeployableNodes(t.Context(), sub, servers.DeployableFilter{Tags: []string{}, MemoryMiB: 1, Limit: 10})
			return nodeIDs(list), err
		},
		"AdminNodeTags": func(sub authz.Subject) ([]string, error) {
			tags, err := s.AdminNodeTags(t.Context(), sub)
			out := []string{}
			for id := range tags {
				out = append(out, id)
			}
			slices.Sort(out)
			return out, err
		},
	}
	nobody := delegate(t, w.p, w.root, "nobody", allNodes(), "admin.servers.read")
	limited := delegate(t, w.p, w.root, "limited", onNodes(mine), "admin.nodes.read", "admin.nodes.manage")
	reader := delegate(t, w.p, w.root, "reader", allNodes(), "admin.nodes.read")
	for name, read := range reads {
		wantProblem(t, name+" without the permission", read(nobody, mine), apierrors.Forbidden)
		wantProblem(t, name+" on another node", read(limited, other), apierrors.NotFound)
		for _, sub := range []authz.Subject{limited, reader} {
			if err := read(sub, mine); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	allocations := map[string]string{}
	for _, node := range []string{mine, other} {
		list, err := s.ListNodeAllocations(t.Context(), paneltest.Subject(w.root), node, infra.AllocationFilter{Limit: 1})
		if err != nil || len(list) != 1 {
			t.Fatalf("allocations of %s: %v %v", node, list, err)
		}
		allocations[node] = list[0].ID
	}
	asked := []string{allocations[mine], allocations[other], "alloc_missing"}
	_, err := s.AdminAllocations(t.Context(), nobody, asked)
	wantProblem(t, "AdminAllocations without the permission", err, apierrors.Forbidden)
	if got, err := s.AdminAllocations(t.Context(), limited, asked); err != nil || len(got) != 1 || got[allocations[mine]].NodeID != mine {
		t.Errorf("AdminAllocations with a grant for one node: %v %v", got, err)
	}
	if got, err := s.AdminAllocations(t.Context(), reader, asked); err != nil || len(got) != 2 {
		t.Errorf("AdminAllocations: %v %v", got, err)
	}
	both := []string{mine, other}
	slices.Sort(both)
	for name, list := range lists {
		_, err := list(nobody)
		wantProblem(t, name+" without the permission", err, apierrors.Forbidden)
		if got, err := list(limited); err != nil || !slices.Equal(got, []string{mine}) {
			t.Errorf("%s with a grant for one node: %v %v", name, got, err)
		}
		if got, err := list(reader); err != nil || !slices.Equal(got, both) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for what, sub := range map[string]authz.Subject{"a grant for one node": limited, "a reader": reader} {
		_, _, err := s.CreateNode(t.Context(), sub, "new", "https://new.example.com", infra.NodeProfileUpdate{})
		wantProblem(t, "create with "+what, err, apierrors.Forbidden)
		wantProblem(t, "MayCreateNode with "+what, s.MayCreateNode(t.Context(), sub), apierrors.Forbidden)
	}
	wantProblem(t, "MayManageNode without the permission", s.MayManageNode(t.Context(), reader, mine), apierrors.Forbidden)
	hidden, missing := s.MayManageNode(t.Context(), limited, other), s.MayManageNode(t.Context(), paneltest.Subject(w.root), "node_missing")
	wantProblem(t, "MayManageNode on another node", hidden, apierrors.NotFound)
	if missing == nil || hidden.Error() != missing.Error() {
		t.Errorf("another node: %v, no node: %v", hidden, missing)
	}
	if err := s.MayManageNode(t.Context(), limited, mine); err != nil {
		t.Errorf("MayManageNode: %v", err)
	}
	manager := delegate(t, w.p, w.root, "manager", allNodes(), "admin.nodes.manage")
	if err := s.MayCreateNode(t.Context(), manager); err != nil {
		t.Errorf("MayCreateNode: %v", err)
	}
	node, _, err := s.CreateNode(t.Context(), manager, "new", "https://new.example.com", infra.NodeProfileUpdate{})
	if err != nil || node.Name != "new" {
		t.Fatalf("create: %+v %v", node, err)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeCreate, activitytest.Actor(genactivity.UserActor, manager.UserID), activitytest.HasSubject("node", node.ID))
}

func nodeIDs(list []infra.Node) []string {
	out := []string{}
	for _, n := range list {
		out = append(out, n.ID)
	}
	return out
}

func (w *dw) tags(node string) []string {
	w.t.Helper()
	tags, err := w.p.App.Infra.NodeTags(w.t.Context(), nil, node)
	if err != nil {
		w.t.Fatal(err)
	}
	return tags
}

func (w *dw) wantTags(what string, want map[string][]string) {
	w.t.Helper()
	for node, tags := range want {
		if got := w.tags(node); !slices.Equal(got, tags) {
			w.t.Errorf("%s: %v, want %v", what, got, tags)
		}
	}
}
