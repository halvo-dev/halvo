package backups_test

import (
	"slices"
	"testing"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0010 AC-17, D4, D27 (TASK-0092 review L4): the admin backup list
// keeps only the rows of the nodes the caller holds admin.backups.read on,
// in SQL: a node-A delegate sees node A's backups, never node B's — with
// and without node_id and across a page boundary — while root sees both.
// AC: SPEC-0010 AC-17
func TestAdminBackupListNodeFilterRows(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	repoA := w.repository(t)
	nodeB := w.p.EnrollNode("backups-b").NodeID
	repoB := ids.New(ids.BackupRepository)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT $2,origin_server_id,origin_server_name,target_id,$3,$2,server_key,$2,credential_password,'ready',bound_bytes,created_at FROM backups.repositories WHERE id=$1`, repoA.ID, repoB, nodeB); err != nil {
		t.Fatal(err)
	}
	var onA, onB []string
	for i := range 6 {
		repo, list := repoA.ID, &onA
		if i%2 == 1 {
			repo, list = repoB, &onB
		}
		id := ids.New(ids.Backup)
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,created_at) SELECT $1,id,server_id,'backup','succeeded',$3 FROM backups.repositories WHERE id=$2`, id, repo, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		*list = append(*list, id)
	}
	slices.Sort(onA)
	rootSubj := w.subj
	role, err := w.p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: ptr("A backups"), Permissions: &[]string{"admin.backups.read"},
		Nodes: &authz.NodeScope{NodeIDs: []string{w.node}}})
	if err != nil {
		t.Fatal(err)
	}
	delegate := w.p.CreateUser("abackups", false)
	if _, err := w.p.App.Roles.AssignRoles(ctx, rootSubj, delegate.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	sub := authz.Subject{UserID: delegate.ID}
	list := func(s authz.Subject, p openapi.ListAdminBackupsParams) []string {
		t.Helper()
		var out []string
		for {
			page, err := w.s.ListAdminBackups(ctx, s, p)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range page.Data {
				out = append(out, b.Id)
			}
			if page.NextCursor == nil {
				slices.Sort(out)
				return out
			}
			p.Cursor = page.NextCursor
		}
	}
	two := 2
	if got := list(sub, openapi.ListAdminBackupsParams{}); !slices.Equal(got, onA) {
		t.Fatalf("delegate: %v, want node A's %v", got, onA)
	}
	if got := list(sub, openapi.ListAdminBackupsParams{Limit: &two}); !slices.Equal(got, onA) {
		t.Fatalf("delegate paged by 2: %v, want %v", got, onA)
	}
	if got := list(sub, openapi.ListAdminBackupsParams{NodeId: &nodeB}); len(got) != 0 {
		t.Fatalf("delegate with node_id=B: %v, want none", got)
	}
	if got := list(sub, openapi.ListAdminBackupsParams{NodeId: &w.node, Limit: &two}); !slices.Equal(got, onA) {
		t.Fatalf("delegate with node_id=A: %v", got)
	}
	all := append(slices.Clone(onA), onB...)
	slices.Sort(all)
	if got := list(rootSubj, openapi.ListAdminBackupsParams{Limit: &two}); !slices.Equal(got, all) {
		t.Fatalf("root: %v, want every backup %v", got, all)
	}
	// A backup of node B is 404 for the delegate's node decisions.
	if _, err := w.s.AdminBackup(ctx, sub, onB[0]); err == nil {
		t.Fatal("the delegate read a node-B backup")
	}
}

func ptr[T any](v T) *T { return &v }
