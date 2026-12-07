package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Regression tests of the TASK-0105 cross-review (rv0105) and SPEC-0011 D49.

// Review H1: after a cancel the attempt's pending TransferOut and
// PrepareTransferIn are never delivered; a TransferOut the source took
// anyway (in flight at the cancel) reopens the source's cancel record, so
// another CancelTransfer releases its fence.
func TestTransferStaleOutAfterCancel(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	w.accept(w.dst, prep)
	w.advance(id)
	out := w.cmd(id, "out_command_id")
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel", res, http.StatusAccepted, "")
	w.advance(id)
	for _, c := range []string{out, prep} {
		if _, err := w.p.App.Servers.Deliver(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		if st := w.str(`SELECT status FROM servers.commands WHERE id=$1`, c); st == servers.StatusSent {
			t.Fatalf("stale %s delivered after the cancel", c)
		}
	}
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	first := w.cleanupCmd(id, w.src.NodeID)
	w.result(w.src, first, "", nil)
	w.advance(id)
	w.wantState("canceled", id, servers.TransferCanceled)
	// The source takes the stale TransferOut after all.
	w.accept(w.src, out)
	if w.str(`SELECT done_at::text FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, id, w.src.NodeID) != "" {
		t.Fatal("the source's cancel record was not reopened")
	}
	w.exec(`UPDATE servers.commands SET status='failed', error_code='command_lost' WHERE id=$1`, first)
	w.src.MustHello(t)
	if again := w.cleanupCmd(id, w.src.NodeID); again == first || w.str(`SELECT action FROM servers.commands WHERE id=$1`, again) != servers.ActionTransferCancel {
		t.Fatal("no new CancelTransfer for the source")
	}
}

// Review M1: a revert restores the primary the commit replaced, also when
// it is not the lowest allocation.
func TestTransferRevertRestoresPrimary(t *testing.T) {
	w := newTW(t)
	low, high := w.allocID(w.src.NodeID, 25565), w.allocID(w.src.NodeID, 25566)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.admin,
		Body: map[string]any{"name": "two", "node_id": w.src.NodeID, "egg": "halvo-test-server", "owner_id": w.owner.ID,
			"limits": limits(512, 50, 1024), "allocations": map[string]any{"primary_id": high, "additional_ids": []string{}}}})
	wantStatus(t, "create", res, http.StatusCreated, "")
	srv := serverID(t, res)
	w.exec(`UPDATE servers.servers SET provisioning='ready', runtime_state='offline' WHERE id=$1`, srv)
	// The world's server holds 25565; give it to the new server as its
	// second allocation.
	w.exec(`UPDATE servers.servers SET primary_allocation_id=NULL WHERE id=$1`, w.srv)
	w.exec(`UPDATE infra.allocations SET server_id=$2 WHERE id=$1`, low, srv)
	w.srv = srv
	id := w.mustStart()
	if w.n(`SELECT count(*) FROM infra.allocations WHERE hold_transfer_id=$1`, id) != 2 {
		t.Fatal("not as many target allocations as the server has")
	}
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	w.wantState("commit_failed", id, servers.TransferCommitFailed)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.advance(id)
	w.sourceReleased(id)
	w.wantState("reverted", id, servers.TransferReverted)
	if got := w.str(`SELECT primary_allocation_id FROM servers.servers WHERE id=$1`, srv); got != high {
		t.Fatalf("primary %s, want the previous %s", got, high)
	}
	if w.n(`SELECT count(*) FROM infra.allocations WHERE server_id=$1 AND node_id=$2`, srv, w.src.NodeID) != 2 {
		t.Fatal("source allocations not restored")
	}
}

// Review M2: deleting a server whose reverted transfer still has an open
// target cleanup record keeps the record: the target's next Hello still
// gets its CancelTransfer, and the purge runs only after it.
func TestTransferDeletedServerKeepsTargetCleanup(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "internal", nil)
	w.advance(id)
	w.p.Clock.Advance(10 * time.Minute)
	w.src.MustHello(t)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	// The source releases its fence, then the admin deletes the server.
	w.sourceReleased(id)
	w.wantState("reverted offline", id, servers.TransferReverted)
	res = w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/servers/" + w.srv + "?force=false", Cookie: w.admin})
	wantStatus(t, "delete", res, http.StatusAccepted, "")
	del := w.str(`SELECT id FROM servers.commands WHERE server_id=$1 AND action='delete' ORDER BY created_at DESC LIMIT 1`, w.srv)
	w.result(w.src, del, "", nil)
	if w.n(`SELECT count(*) FROM servers.servers WHERE id=$1 AND purge_after_cleanup`, w.srv) != 1 {
		t.Fatal("the purge did not wait for the target's cleanup record")
	}
	first := w.cleanupCmd(id, w.dst.NodeID)
	w.exec(`UPDATE servers.commands SET status='expired', error_code='command_expired' WHERE id=$1`, first)
	w.dst.MustHello(t)
	again := w.cleanupCmd(id, w.dst.NodeID)
	if again == first {
		t.Fatal("the target's Hello queued no CancelTransfer for the deleted server")
	}
	if w.n(`SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='delete' AND status IN ('pending','sent','accepted')`, w.srv) != 0 {
		t.Fatal("DeleteServer re-queued while the purge waits")
	}
	w.result(w.dst, again, "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	if err := w.p.App.Servers.SweepTransfers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.n(`SELECT count(*) FROM servers.servers WHERE id=$1`, w.srv) != 0 {
		t.Fatal("not purged after the cleanup")
	}
}

// SPEC-0011 D49: the conflict state ends at committed, start_on_completion
// fires then, and a source that never returns leaves the transfer committed
// without blocking the server.
func TestTransferConflictEndsAtCommitted(t *testing.T) {
	w := newTW(t)
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "start_on_completion": true})
	wantStatus(t, "start", res, http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers WHERE server_id=$1`, w.srv)
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferComplete, activitytest.HasSubject("transfer", id))
	if w.n(`SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='start' AND node_id=$2`, w.srv, w.dst.NodeID) != 1 {
		t.Fatal("start_on_completion did not fire at committed")
	}
	// The source never returns: the server is not in the conflict state.
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv, Cookie: w.admin})
	var view struct {
		Server struct {
			Transferring bool `json:"transferring"`
		} `json:"server"`
	}
	res.JSON(t, &view)
	if view.Server.Transferring {
		t.Fatal("still transferring after committed")
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/reinstall", Cookie: w.admin})
	if res.Code() == "server_transferring" {
		t.Fatalf("reinstall after committed: %s", res.Body)
	}
	// D25, D49: backups stay refused until the new credential is probed.
	w.exec(`INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at)
		VALUES ('bkt_01m834d12we2e8b2v8d8353hda', 'gw', 'gateway_disk', '/srv', 'https://gw.example.test', now())`)
	w.exec(`INSERT INTO backups.repositories (id, server_id, origin_server_id, origin_server_name, target_id, node_id, path, server_key,
		credential_user, credential_password, state, bound_bytes, created_at)
		VALUES ('brp_01m834d12we2e8b2v8d8353hda', $1, $1, 's', 'bkt_01m834d12we2e8b2v8d8353hda', $2, 'p', '\\x00', 'u', '\\x00', 'ready', 1073741824, now())`,
		w.srv, w.dst.NodeID)
	if err := transferstate.BackupConflict(context.Background(), w.p.Pool, w.srv); err == nil {
		t.Fatal("backups allowed before the credential probe")
	}
	if err := transferstate.Conflict(context.Background(), w.p.Pool, w.srv); err != nil {
		t.Fatal("other operations refused after committed")
	}
	w.exec(`UPDATE backups.repositories SET credential_ready=true WHERE id='brp_01m834d12we2e8b2v8d8353hda'`)
	if err := transferstate.BackupConflict(context.Background(), w.p.Pool, w.srv); err != nil {
		t.Fatalf("backups refused after the probe: %v", err)
	}
	w.advance(id)
	w.wantState("waits for the source", id, servers.TransferCommitted)
	// Deleting the source node's record (node deletion, D49) settles it.
	w.exec(`DELETE FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, id, w.src.NodeID)
	w.advance(id)
	w.wantState("done", id, servers.TransferDone)
}

// SPEC-0011 D24: a commit that only fails retryably ends commit_failed
// after CommitGiveUp (24 h).
func TestTransferCommitGiveUp(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	first := w.cmd(id, "commit_command_id")
	w.result(w.dst, first, "node_offline", nil)
	w.advance(id)
	w.wantState("retry scheduled", id, servers.TransferCommitting)
	w.p.Clock.Advance(2 * time.Minute)
	w.advance(id)
	second := w.cmd(id, "commit_command_id")
	if second == first {
		t.Fatal("no new CommitTransferIn")
	}
	w.p.Clock.Advance(servers.CommitGiveUp)
	w.result(w.dst, second, "node_offline", nil)
	w.advance(id)
	w.wantState("given up", id, servers.TransferCommitFailed)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferFail, activitytest.HasSubject("transfer", id), activitytest.Prop("commit_failed", true))
}

// SPEC-0011 D10, D30: after the first attempt and three retries the
// transfer fails and runs the cancel cleanup.
func TestTransferAttemptsExhausted(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	for attempt := 1; attempt <= servers.MaxTransferAttempts; attempt++ {
		if got := w.n(`SELECT attempt FROM servers.transfers WHERE id=$1`, id); got != attempt {
			t.Fatalf("attempt %d, want %d", got, attempt)
		}
		w.result(w.dst, w.cmd(id, "prepare_command_id"), "transfer_target_unavailable", nil)
		w.advance(id)
		if attempt < servers.MaxTransferAttempts {
			w.wantState("retry", id, servers.TransferPending)
			w.p.Clock.Advance(5 * time.Minute)
			w.dst.MustHello(t)
			w.src.MustHello(t)
			w.advance(id)
		}
	}
	w.wantState("failing", id, servers.TransferCanceling)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("failed", id, servers.TransferFailed)
}

// Review M3, D47(6): listTransfers filters the node scope in SQL with exact
// pages, and a caller restricted to the old node sees a finished transfer
// but not the server.
func TestTransferVisibilityByNode(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("done", id, servers.TransferDone)
	// Foreign transfers (between two other nodes) around the visible ones.
	other1, other2 := w.p.EnrollNode("other-a"), w.p.EnrollNode("other-b")
	foreign := w.server(w.src.NodeID, "")
	for i := range 5 {
		w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository,
			start_on_completion, created_at, finished_at) VALUES ($1, $2, $3, $4, 'canceled', false, false, now() - make_interval(mins => $5), now())`,
			ids.New(ids.Transfer), foreign, other1.NodeID, other2.NodeID, i)
	}
	mine := w.server(w.src.NodeID, "")
	for i := range 3 {
		w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository,
			start_on_completion, created_at, finished_at) VALUES ($1, $2, $3, $4, 'canceled', false, false, now() - make_interval(mins => $5), now())`,
			ids.New(ids.Transfer), mine, w.src.NodeID, other1.NodeID, 10+i)
	}
	// A caller with admin.servers.read on the source (the old node) only.
	reader := w.p.CreateUser("reader", false)
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	name, perms, scope := "old node reader", []string{"admin.servers.read"}, authz.OnNodes(w.src.NodeID)
	role, err := w.p.App.Roles.Create(context.Background(), rootSubj, authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), rootSubj, reader.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	cookie := w.p.Login(reader)
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv + "/transfer", Cookie: cookie})
	wantStatus(t, "old-node transfer record", res, http.StatusOK, "")
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv, Cookie: cookie})
	if res.Status == http.StatusOK {
		t.Fatalf("the server on the target is visible from the old node: %s", res.Body)
	}
	seen := map[string]bool{}
	path := "/api/application/transfers?limit=2"
	for pages := 0; ; pages++ {
		res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		var page struct {
			Data []struct {
				ID           string `json:"id"`
				SourceNodeID string `json:"source_node_id"`
				TargetNodeID string `json:"target_node_id"`
			} `json:"data"`
			NextCursor *string `json:"next_cursor"`
		}
		res.JSON(t, &page)
		for _, d := range page.Data {
			if d.SourceNodeID != w.src.NodeID && d.TargetNodeID != w.src.NodeID {
				t.Fatalf("foreign transfer %s listed", d.ID)
			}
			seen[d.ID] = true
		}
		if page.NextCursor == nil {
			break
		}
		if pages > 5 {
			t.Fatal("no end of the pages")
		}
		path = "/api/application/transfers?limit=2&cursor=" + *page.NextCursor
	}
	if len(seen) != 4 {
		t.Fatalf("%d visible transfers listed, want 4", len(seen))
	}
}
