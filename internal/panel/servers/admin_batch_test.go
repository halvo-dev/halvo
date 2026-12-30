package servers_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// admin is a user with a role that holds perms on the nodes, or on all.
func (w *lw) adminWith(name string, nodes authz.NodeScope, perms ...permissions.Permission) authz.Subject {
	w.t.Helper()
	ctx, root := context.Background(), paneltest.Subject(w.root)
	keys := make([]string, len(perms))
	for i, p := range perms {
		keys[i] = string(p)
	}
	role, err := w.p.App.Roles.Create(ctx, root, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &nodes})
	if err != nil {
		w.t.Fatal(err)
	}
	user := w.p.CreateUser(name, false)
	if err := w.p.App.AdminUsers.SetRoles(ctx, root, user.ID, []string{role.ID}); err != nil {
		w.t.Fatal(err)
	}
	return paneltest.Subject(user)
}

// The records of several servers say what the single reads say, with the values
// of an open resource update, and what the egg and the node add.
//
// Task: TASK-0528 AC-01
func TestAdminRecords(t *testing.T) {
	w, shell := newShellWorld(t)
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	const token = "marker-of-the-hidden-value"
	own := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": shell, "startup_command": ownLine, "backup_limit": 3, "database_limit": 2,
		"variables": []map[string]any{{"env_name": "SECRET_TOKEN", "value": token}}})
	plain := w.ownedServer(nil)
	w.exec(`INSERT INTO infra.node_tags (node_id, tag) VALUES ($1, 'west'), ($1, 'east')`, w.d.NodeID)
	w.exec(`UPDATE servers.servers SET custom_image = 'example.test/own:1', oom_killer = false, io_weight = 70, restore_state = 'running' WHERE id = $1`, plain)

	records := func(ids ...string) map[string]servers.AdminRecord {
		t.Helper()
		out, err := s.AdminRecords(t.Context(), root, ids)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := records(own, plain, own, ids.New(ids.Server), "nonsense")
	if len(got) != 2 {
		t.Fatalf("%d records", len(got))
	}
	a, b := got[own], got[plain]
	view, err := s.AdminServer(t.Context(), root, own)
	if err != nil {
		t.Fatal(err)
	}
	if a.Server.Name != view.Server.Name || a.Server.Limits != view.Server.Limits || a.Server.OwnerID != w.owner.ID || a.Server.BackupLimit != 3 || a.Server.DatabaseLimit != 2 ||
		a.Server.IOWeight != view.Server.IOWeight || a.Server.Lifecycle != view.Server.Lifecycle || a.Server.InstallState != view.Server.InstallState {
		t.Errorf("record %+v\nview %+v", a.Server, view.Server)
	}
	if !slices.Equal(a.Argv, []string{ownLine}) || a.Image != a.Definition.Images[0].Ref || !slices.Equal(a.NodeTags, []string{"east", "west"}) {
		t.Errorf("startup %q, image %q, tags %q", a.Argv, a.Image, a.NodeTags)
	}
	if len(a.Values) != len(a.Definition.Variables) || a.Values["SECRET_TOKEN"].Reveal() != token || strings.Contains(fmt.Sprintf("%v %+v", a.Values, a), token) {
		t.Errorf("values %v", a.Values)
	}
	for _, v := range view.Variables {
		if a.Values[v.EnvName].Reveal() != v.Value.Reveal() {
			t.Errorf("%s differs from the single read", v.EnvName)
		}
	}
	if a.Server.RestoreState != nil || b.Server.RestoreState == nil || *b.Server.RestoreState != "running" {
		t.Errorf("restore states %v and %v", a.Server.RestoreState, b.Server.RestoreState)
	}
	w.exec(`UPDATE servers.servers SET restore_state = NULL WHERE id = $1`, plain)
	if b.Image != "example.test/own:1" || b.Server.IOWeight != 70 || b.Server.Lifecycle.OOMKiller || len(b.Argv) == 0 || b.Server.EggID != eggs.TestServerEggID {
		t.Errorf("the other record %+v", b)
	}

	// While an update is open the record has what was asked for.
	if err := s.UpdateBuild(t.Context(), root, plain, servers.BuildChange{MemoryMiB: ptr[int32](768), CPUPercent: ptr[int32](0), IOWeight: ptr[int32](80)}); err != nil {
		t.Fatal(err)
	}
	if now := records(plain)[plain].Server; now.Limits.MemoryMiB != 768 || !now.Limits.UnlimitedCPU || now.IOWeight != 80 || now.Limits.DiskMiB != b.Server.Limits.DiskMiB {
		t.Errorf("during the update: %+v, weight %d", now.Limits, now.IOWeight)
	}
	w.exec(`UPDATE servers.resource_updates SET state = 'failed', error_code = 'internal_error', finished_at = now() WHERE server_id = $1`, plain)
	if now := records(plain)[plain].Server; now.Limits != b.Server.Limits || now.IOWeight != 70 {
		t.Errorf("after a refused update: %+v, weight %d", now.Limits, now.IOWeight)
	}

	w.exec(`UPDATE servers.servers SET deletion_state = 'forced' WHERE id = $1`, plain)
	if got := records(own, plain); len(got) != 1 {
		t.Error("a server that was removed by force is still there")
	}
	if _, err := s.AdminRecords(t.Context(), root, make([]string, servers.MaxAdminRecords+1)); err == nil {
		t.Error("the bound of one read is not checked")
	}
}

// The index has every server once, in the order of the IDs, with the image that
// the records have.
//
// Task: TASK-0528 AC-01
func TestAdminIndex(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	s, root := w.p.App.Servers, paneltest.Subject(w.root)
	var want []string
	for i := range 5 {
		want = append(want, w.ownedServer(map[string]any{"name": fmt.Sprintf("Server %d", i), "description": "text", "external_id": fmt.Sprintf("ext-%d", i)}))
	}
	w.exec(`UPDATE servers.servers SET custom_image = 'example.test/own:1' WHERE id = $1`, want[1])
	w.exec(`UPDATE servers.servers SET deletion_state = 'forced' WHERE id = $1`, want[4])
	want = want[:4]
	slices.Sort(want)
	var got []servers.AdminIndexItem
	for after := ""; ; {
		page, next, err := s.AdminIndex(t.Context(), root, servers.AdminIndexQuery{After: after, Limit: 3, Images: true})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page...)
		if after = next; after == "" {
			break
		}
	}
	records, err := s.AdminRecords(t.Context(), root, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("%d servers, want %d", len(got), len(want))
	}
	for i, it := range got {
		r := records[want[i]]
		if it.ID != want[i] || it.Name != r.Server.Name || it.Description != "text" || it.OwnerID != w.owner.ID || it.NodeID != w.d.NodeID ||
			it.EggID != r.Server.EggID || *it.ExternalID != *r.Server.ExternalID || it.Image != r.Image {
			t.Errorf("%d: %+v", i, it)
		}
	}
	if list, _, err := s.AdminIndex(t.Context(), root, servers.AdminIndexQuery{Limit: 1}); err != nil || len(list) != 1 || list[0].Image != "" {
		t.Errorf("without images: %+v, %v", list, err)
	}
	other := w.p.CreateUser("other", false)
	w.exec(`UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, want[2], other.ID)
	for name, tt := range map[string]struct {
		owners []string
		want   int
	}{"one owner": {[]string{other.ID}, 1}, "both": {[]string{other.ID, w.owner.ID}, 4}, "none": {[]string{}, 0}} {
		if list, _, err := s.AdminIndex(t.Context(), root, servers.AdminIndexQuery{Limit: 100, Owners: tt.owners}); err != nil || len(list) != tt.want {
			t.Errorf("%s: %+v, %v", name, list, err)
		}
	}
}

// Neither read shows a server on a node outside the grant, and the members need
// the permission to read users, too.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackAdminBatchPermissions(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	s, ctx := w.p.App.Servers, t.Context()
	srv := w.ownedServer(nil)
	guest, _ := w.user("guest")
	member := w.member(srv, guest, string(permissions.ServerConsoleRead), "server.unknown")
	other := w.p.EnrollNode("node-2")

	all := w.adminWith("all", authz.AllNodes(), permissions.AdminServersRead, permissions.AdminUsersRead)
	elsewhere := w.adminWith("elsewhere", authz.OnNodes(other.NodeID), permissions.AdminServersRead)
	users := w.adminWith("users", authz.AllNodes(), permissions.AdminUsersRead)
	reader := w.adminWith("reader", authz.AllNodes(), permissions.AdminServersRead)
	for name, tt := range map[string]struct {
		subject         authz.Subject
		servers         int
		denied, members bool
	}{
		"everything":          {subject: all, servers: 1, members: true},
		"another node":        {subject: elsewhere},
		"only users":          {subject: users, denied: true},
		"only servers":        {subject: reader, servers: 1},
		"the owner":           {subject: paneltest.Subject(w.owner), denied: true},
		"nobody":              {subject: authz.Subject{}, denied: true},
		"a key without scope": {subject: authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.ApplicationKey, []string{string(permissions.AdminNodesRead)}, true), denied: true},
	} {
		check := func(what string, n int, err error) {
			t.Helper()
			if tt.denied && problem.CodeOf(err) != apierrors.Forbidden || !tt.denied && (err != nil || n != tt.servers) {
				t.Errorf("%s, %s: %d, %v", name, what, n, err)
			}
		}
		records, err := s.AdminRecords(ctx, tt.subject, []string{srv})
		check("records", len(records), err)
		index, _, err := s.AdminIndex(ctx, tt.subject, servers.AdminIndexQuery{Limit: 10})
		check("index", len(index), err)
		members, err := s.AdminMembers(ctx, tt.subject, []string{srv})
		if tt.members != (err == nil) || err != nil && problem.CodeOf(err) != apierrors.Forbidden {
			t.Errorf("%s, members: %v", name, err)
		}
		if tt.members && (len(members[srv]) != 1 || members[srv][0].ID != member || members[srv][0].UserID != guest.ID || len(members[srv][0].Permissions) != 2) {
			t.Errorf("%s, members: %+v", name, members)
		}
	}
	w.exec(`UPDATE servers.servers SET deletion_state = 'forced' WHERE id = $1`, srv)
	if members, err := s.AdminMembers(ctx, all, []string{srv}); err != nil || len(members) != 0 {
		t.Errorf("members of a removed server: %+v, %v", members, err)
	}
	if _, err := s.AdminMembers(ctx, all, make([]string, servers.MaxAdminRecords+1)); err == nil {
		t.Error("the bound of one read of members is not checked")
	}
}

// The number of statements does not grow with the number of servers.
//
// Task: TASK-0528 AC-01
func TestAdminBatchStatements(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	var queries atomic.Int64
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(string) { queries.Add(1) })
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	root := paneltest.Subject(w.root)
	cost := func(ids []string) int64 {
		t.Helper()
		queries.Store(0)
		_, errRecords := s.AdminRecords(t.Context(), root, ids)
		_, _, errIndex := s.AdminIndex(t.Context(), root, servers.AdminIndexQuery{Limit: 100, Images: true})
		_, errMembers := s.AdminMembers(t.Context(), root, ids)
		if err := errors.Join(errRecords, errIndex, errMembers); err != nil {
			t.Fatal(err)
		}
		return queries.Load()
	}
	list := []string{w.ownedServer(nil)}
	one := cost(list)
	for range 4 {
		list = append(list, w.ownedServer(nil))
	}
	if five := cost(list); five != one {
		t.Errorf("%d statements for one server, %d for five", one, five)
	}
}

// Task: TASK-0528 negative case 1
func TestAttackServerEgg(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	s, ctx := w.p.App.Servers, t.Context()
	record, err := s.AdminServer(ctx, paneltest.Subject(w.root), w.ownedServer(nil))
	if err != nil {
		t.Fatal(err)
	}
	egg := record.Server.EggID
	creator := w.adminWith("creator", authz.AllNodes(), permissions.AdminServersCreate)
	if def, err := s.ServerEgg(ctx, creator, permissions.AdminServersCreate, egg); err != nil || len(def.Images) == 0 {
		t.Errorf("who may create: %d images, %v", len(def.Images), err)
	}
	if _, err := s.ServerEgg(ctx, creator, permissions.AdminServersCreate, ids.New(ids.Egg)); problem.CodeOf(err) != apierrors.NotFound {
		t.Errorf("no egg: %v", err)
	}
	for name, subj := range map[string]authz.Subject{"another permission": creator, "the owner": paneltest.Subject(w.owner), "nobody": {}} {
		if def, err := s.ServerEgg(ctx, subj, permissions.AdminServersStartup, egg); problem.CodeOf(err) != apierrors.Forbidden || len(def.Images) != 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}
