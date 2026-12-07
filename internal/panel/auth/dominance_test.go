package auth_test

import (
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
)

// grants builds AdminGrants from permission → nodes ("*" alone is every
// node).
func grants(m map[permissions.Permission][]string) auth.AdminGrants {
	g := auth.AdminGrants{Perms: map[permissions.Permission]auth.NodeScope{}}
	for p, nodes := range m {
		if len(nodes) == 1 && nodes[0] == "*" {
			g.Perms[p] = auth.NodeScope{All: true}
			continue
		}
		g.Perms[p] = auth.NodeScope{Nodes: nodes}
	}
	return g
}

// SPEC-0010 AC-09, D25, D27, D52 (TASK-0155), T-A04: the dominance rule
// compares (permission, node) pairs, never counts or names: a root target
// needs a human root actor; a key never dominates a root; two incomparable
// role sets refuse each other both ways; a node-restricted grant does not
// cover the same permission on every node; server-scope access needs
// admin.servers.read and the mutated class on every node of the target's
// servers.
// AC: SPEC-0010 AC-09
func TestAttackDominanceRule(t *testing.T) {
	all := []string{"*"}
	usersOnly := grants(map[permissions.Permission][]string{permissions.AdminUsersManage: all, permissions.AdminUsersRead: all})
	nodesAdmin := grants(map[permissions.Permission][]string{permissions.AdminNodesManage: all, permissions.AdminNodesRead: all})
	serversA := grants(map[permissions.Permission][]string{
		permissions.AdminUsersManage: all, permissions.AdminServersRead: {"node_a"}, permissions.AdminServersDetails: {"node_a"},
	})
	serversAB := grants(map[permissions.Permission][]string{
		permissions.AdminUsersManage: all, permissions.AdminServersRead: {"node_a", "node_b"}, permissions.AdminServersDetails: {"node_a", "node_b"},
	})
	nodesA := grants(map[permissions.Permission][]string{permissions.AdminNodesManage: {"node_a"}, permissions.AdminNodesRead: {"node_a"}})
	root := auth.AdminGrants{Root: true}
	none := auth.AdminGrants{}
	cases := []struct {
		name      string
		actor     auth.AdminGrants
		humanRoot bool
		target    auth.AdminGrants
		nodes     []string
		class     auth.DominanceClass
		want      bool
	}{
		{"human root over root", root, true, root, nil, auth.ClassCredentials, true},
		{"root grants without a human session over root", root, false, root, nil, auth.ClassCredentials, false},
		{"key-like actor over root", usersOnly, false, root, nil, auth.ClassCredentials, false},
		{"root over anyone", root, true, serversAB, []string{"node_a", "node_b"}, auth.ClassDeletion, true},
		{"users-only over a plain user", usersOnly, false, none, nil, auth.ClassCredentials, true},
		{"users-only over a nodes admin", usersOnly, false, nodesAdmin, nil, auth.ClassCredentials, false},
		{"nodes admin over users-only", nodesAdmin, false, usersOnly, nil, auth.ClassCredentials, false},
		{"node-A scope over the all-nodes scope", nodesA, false, nodesAdmin, nil, auth.ClassCredentials, false},
		{"all-nodes scope over node A", nodesAdmin, false, nodesA, nil, auth.ClassCredentials, true},
		{"users-only over a server owner", usersOnly, false, none, []string{"node_a"}, auth.ClassCredentials, false},
		{"servers on A over an owner on A", serversA, false, none, []string{"node_a"}, auth.ClassCredentials, true},
		{"servers on A over an owner on A and B", serversA, false, none, []string{"node_a", "node_b"}, auth.ClassCredentials, false},
		{"servers on A and B over an owner on A and B", serversAB, false, none, []string{"node_a", "node_b"}, auth.ClassCredentials, true},
		{"details class does not cover suspension", serversAB, false, none, []string{"node_a"}, auth.ClassSuspension, false},
		{"servers on A over servers on A and B", serversA, false, serversAB, nil, auth.ClassCredentials, false},
		{"empty actor over a plain user", none, false, none, nil, auth.ClassCredentials, true},
	}
	for _, c := range cases {
		if got := auth.Dominates(c.actor, c.humanRoot, c.target, c.nodes, c.class); got != c.want {
			t.Errorf("%s: dominates = %v, want %v", c.name, got, c.want)
		}
	}
}

// SPEC-0010 D30, D27, SPEC-0009 D17, D20 (TASK-0155): an application key's
// grants are its scopes expanded under the implications, intersected per
// permission and node scope with the creator's grants; never root; nothing
// once the creator lacks admin.api_keys.manage.
func TestAttackKeyGrants(t *testing.T) {
	root := auth.AdminGrants{Root: true}
	k := auth.KeyGrants(root, []string{string(permissions.AdminUsersManage)})
	if k.Root || !k.HasAll(permissions.AdminUsersManage) || !k.HasAll(permissions.AdminUsersRead) || len(k.Perms) != 2 {
		t.Fatalf("root creator, users.manage key: %+v", k)
	}
	restricted := grants(map[permissions.Permission][]string{
		permissions.AdminApiKeysManage: {"*"}, permissions.AdminServersSuspend: {"node_a"}, permissions.AdminServersRead: {"node_a"},
	})
	k = auth.KeyGrants(restricted, []string{string(permissions.AdminServersSuspend), string(permissions.AdminNodesManage)})
	if s := k.Scope(permissions.AdminServersRead); s.All || !s.Has("node_a") || s.Has("node_b") {
		t.Fatalf("servers.read of a node-A creator: %+v", s)
	}
	if !k.Scope(permissions.AdminNodesManage).Empty() || !k.Scope(permissions.AdminServersDelete).Empty() {
		t.Fatalf("a key scope widened the creator: %+v", k)
	}
	noManage := grants(map[permissions.Permission][]string{permissions.AdminUsersManage: {"*"}})
	if k := auth.KeyGrants(noManage, []string{string(permissions.AdminUsersManage)}); len(k.Perms) != 0 {
		t.Fatalf("creator without admin.api_keys.manage: %+v", k)
	}
}
