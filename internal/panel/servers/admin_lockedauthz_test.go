package servers_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

func adminDelegate(t *testing.T, w *tw, perms []string, scope authz.NodeScope) (paneltest.User, string) {
	t.Helper()
	u := w.p.CreateUser("delegate", false)
	name := "delegated server mutation"
	root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	role, err := w.p.App.Roles.Create(context.Background(), root, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), root, u.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	return u, w.p.Login(u)
}

func pauseAdmin(w *tw) (<-chan struct{}, func()) {
	ready, release := make(chan struct{}), make(chan struct{})
	var once, resume sync.Once
	w.p.App.Servers.Hooks.Set(func(_ context.Context, point string) {
		if point == servers.HookAdminChecked {
			once.Do(func() { close(ready); <-release })
		}
	})
	unblock := func() { resume.Do(func() { close(release) }) }
	w.t.Cleanup(func() { unblock(); w.p.App.Servers.Hooks.Set(nil) })
	return ready, unblock
}

// heldTransferCommit pauses the real transfer transaction after it switched
// node_id, while the server row lock still prevents an admin write.
type heldTransferCommit struct {
	servers.TransferBackups
	ready   chan struct{}
	release <-chan struct{}
}

func (h heldTransferCommit) TransferCommitTx(ctx context.Context, tx pgx.Tx, server, node string, take bool) error {
	if err := h.TransferBackups.TransferCommitTx(ctx, tx, server, node, take); err != nil {
		return err
	}
	close(h.ready)
	<-h.release
	return nil
}

// TASK-0184 acceptance criteria 01 and 02: locked node scope.
// AC: SPEC-0010 AC-17
func TestAttackAdminDetailsRechecksNodeAfterTransferCommit(t *testing.T) {
	w := newTW(t)
	delegate, cookie := adminDelegate(t, w, []string{"admin.servers.details"}, authz.OnNodes(w.src.NodeID))
	id := w.mustStart()
	w.toVerified(id)
	held, release := make(chan struct{}), make(chan struct{})
	var resume sync.Once
	unblock := func() { resume.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	w.p.App.Servers.TransferBackups = heldTransferCommit{w.p.App.Servers.TransferBackups, held, release}
	advanced := make(chan error, 1)
	go func() { advanced <- w.p.App.Servers.Advance(context.Background(), id) }()
	paneltest.Wait(t, held)
	// The unlocked precheck still sees A although the transfer's transaction
	// has already written B. Only the locked recheck can bind the decision.
	ready, proceed := pauseAdmin(w)
	before := adminDetailsSnapshot(w)
	done := make(chan paneltest.Response, 1)
	go func() {
		done <- w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.srv + "/details", Cookie: cookie,
			Body: map[string]any{"name": "taken", "owner_id": delegate.ID}})
	}()
	paneltest.Wait(t, ready)
	proceed()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	unblock()
	if err := paneltest.Outcome(t, advanced); err != nil {
		t.Fatal(err)
	}
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("the real transfer did not switch the node")
	}
	res := <-done
	wantStatus(t, "moved out of scope", res, http.StatusNotFound, "not_found")
	if after := adminDetailsSnapshot(w); after != before {
		t.Fatalf("refused owner change wrote server state: before %s, after %s", before, after)
	}
}

func adminDetailsSnapshot(w *tw) string {
	w.t.Helper()
	return w.str(`SELECT jsonb_build_object('name', name, 'owner_id', owner_id, 'grant_generation', grant_generation,
		'activity', (SELECT count(*) FROM activity.events WHERE server_id=s.id AND event='admin:server.details'))::text
		FROM servers.servers s WHERE s.id=$1`, w.srv)
}

func adminServerSnapshot(w *tw) string {
	w.t.Helper()
	return w.str(`SELECT jsonb_build_object('server', to_jsonb(s),
		'commands', (SELECT count(*) FROM servers.commands WHERE server_id=s.id),
		'activity', (SELECT count(*) FROM activity.events WHERE server_id=s.id),
		'mounts', (SELECT count(*) FROM servers.server_mounts WHERE server_id=s.id),
		'allocations', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM infra.allocations a WHERE server_id=s.id))::text
		FROM servers.servers s WHERE s.id=$1`, w.srv)
}

func startAdminTransfer(ctx context.Context, w *tw, subj authz.Subject) error {
	_, err := w.p.App.Servers.StartTransfer(ctx, subj, w.srv, servers.TransferInput{TargetNodeID: w.dst.NodeID,
		Allocations: servers.AllocationSelection{PrimaryID: w.allocID(w.dst.NodeID, 30000)}}, nil,
		func(servers.Transfer) ([]byte, error) { return []byte(`{}`), nil })
	return err
}

// TASK-0184 acceptance criteria 01 and 02: uncached admin grants.
// AC: SPEC-0010 AC-17
// AC: SPEC-0010 AC-02
func TestAttackAdminMutationsRecheckRevokedGrants(t *testing.T) {
	cases := []struct {
		name string
		perm string
		call func(context.Context, *tw, authz.Subject) error
		keep []string
	}{
		{"details", "admin.servers.details", func(ctx context.Context, w *tw, subj authz.Subject) error {
			name := "taken"
			_, err := w.p.App.Servers.UpdateDetails(ctx, subj, w.srv, servers.DetailsInput{Name: &name, OwnerID: &subj.UserID})
			return err
		}, nil},
		{"suspension", "admin.servers.suspend", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.SetSuspension(ctx, subj, w.srv, true)
			return err
		}, nil},
		{"install state", "admin.servers.reinstall", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.SetInstallState(ctx, subj, w.srv, false)
			return err
		}, nil},
		{"reinstall", "admin.servers.reinstall", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.Reinstall(ctx, subj, w.srv)
			return err
		}, nil},
		{"allocations", "admin.servers.allocations", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.UpdateAllocations(ctx, subj, w.srv, servers.BuildInput{ExpectedGeneration: 1})
			return err
		}, nil},
		{"resources", "admin.servers.resources", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.UpdateResources(ctx, subj, w.srv, servers.UpdateInput{ExpectedGeneration: 1})
			return err
		}, nil},
		{"startup", "admin.servers.startup", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.UpdateAdminStartup(ctx, subj, w.srv, servers.AdminStartupInput{ExpectedGeneration: 1})
			return err
		}, nil},
		{"mounts", "admin.mounts.manage", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.SetServerMounts(ctx, subj, w.srv, servers.MountsInput{MountIDs: []string{}})
			return err
		}, []string{"admin.servers.read"}},
		{"unlimited resources", "admin.servers.unlimited", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.UpdateResources(ctx, subj, w.srv, servers.UpdateInput{ExpectedGeneration: 1,
				Limits: &servers.Limits{MemoryMiB: 512, CPUPercent: 50, DiskMiB: 1024, UnlimitedDisk: true}})
			return err
		}, []string{"admin.servers.resources"}},
		{"deletion", "admin.servers.delete", func(ctx context.Context, w *tw, subj authz.Subject) error {
			_, err := w.p.App.Servers.DeleteServer(ctx, subj, w.srv, false, nil, func(string) ([]byte, error) { return []byte(`{}`), nil })
			return err
		}, nil},
		{"transfer", "admin.servers.transfer", startAdminTransfer, nil},
		{"transfer target", "admin.servers.transfer", startAdminTransfer, []string{"admin.servers.transfer"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newTW(t)
			// Mount management is node-independent; the server read remains
			// necessary as a second permission on the locked server.
			perms := append([]string{tc.perm, "admin.servers.read"}, tc.keep...)
			slices.Sort(perms)
			perms = slices.Compact(perms)
			u, _ := adminDelegate(t, w, perms, authz.AllNodes())
			root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
			keepRoles := []string{}
			if len(tc.keep) > 0 {
				name, scope := "retained permissions", authz.AllNodes()
				if tc.name == "transfer target" {
					scope = authz.OnNodes(w.src.NodeID)
				}
				role, err := w.p.App.Roles.Create(context.Background(), root, authz.RoleInput{Name: &name, Permissions: &tc.keep, Nodes: &scope})
				if err != nil {
					t.Fatal(err)
				}
				keepRoles = append(keepRoles, role.ID)
			}
			ready, proceed := pauseAdmin(w)
			done := make(chan error, 1)
			go func() { done <- tc.call(authz.WithGrantCache(context.Background()), w, authz.Subject{UserID: u.ID}) }()
			paneltest.Wait(t, ready)
			if _, err := w.p.App.Roles.AssignRoles(context.Background(), root, u.ID, keepRoles); err != nil {
				t.Fatal(err)
			}
			before := adminServerSnapshot(w)
			proceed()
			if err := paneltest.Outcome(t, done); problem.CodeOf(err) != apierrors.Forbidden {
				t.Fatalf("revoked permission: %v, want forbidden", err)
			}
			if after := adminServerSnapshot(w); after != before {
				t.Fatalf("refused mutation wrote server state: before %s, after %s", before, after)
			}
		})
	}
}
