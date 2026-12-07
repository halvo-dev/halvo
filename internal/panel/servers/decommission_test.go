package servers_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0218 (SPEC-0006 D114, SPEC-0011 D50, audit F-02): decommission and
// deletion of a lost node.

type decommissionResult struct {
	NodeID         string `json:"node_id"`
	ServersPurged  int    `json:"servers_purged"`
	ServersWaiting int    `json:"servers_waiting"`
	ServersKept    int    `json:"servers_kept"`
	Transfers      int    `json:"transfers_finished"`
	LocalLost      int    `json:"node_local_repositories_lost"`
}

func decommission(p *paneltest.Panel, cookie, nodeID string, body map[string]any) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + nodeID + "/decommission", Cookie: cookie, Body: body})
}

func mustDecommission(t *testing.T, p *paneltest.Panel, cookie, nodeID, name string) decommissionResult {
	t.Helper()
	res := decommission(p, cookie, nodeID, map[string]any{"confirm_name": name})
	if res.Status != http.StatusOK {
		t.Fatalf("decommission %s: %d %s", nodeID, res.Status, res.Body)
	}
	var out decommissionResult
	res.JSON(t, &out)
	return out
}

func deleteNode(p *paneltest.Panel, cookie, nodeID string) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/nodes/" + nodeID, Cookie: cookie})
}

// lose makes every node of the panel offline (no Hello within the window).
func lose(p *paneltest.Panel) { p.Clock.Advance(infra.OnlineWindow + 1) }

// AC-01, AC-02, AC-04, AC-05: the fence (root in sudo only, refused while
// online, typed name), the purge of every server of the node (a forced
// tombstone included) with its node-local repository lost, the returning
// daemon refused, the owner's account deletion and the node deletion.
// TASK-0218 AC-01
// TASK-0218 AC-02
// TASK-0218 AC-04
// TASK-0218 AC-05
func TestDecommissionLostNode(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25567")
	a1 := w.alloc("203.0.113.9", 25565)
	srv := w.mustCreateWith(explicit(a1), map[string]any{"owner_id": w.owner.ID})
	tomb := w.ownedServer(nil)
	w.mustDelete(tomb, true)
	// A node-local repository of srv with one backup (D114: lost).
	target, repo := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository)
	w.exec(`INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,'local','node_local',now())`, target)
	w.exec(`INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,$2,$2,'s',$3,$4,$1,'\x00','u','\x00','ready',1073741824,now())`, repo, srv, target, w.d.NodeID)
	w.exec(`INSERT INTO backups.backups(id,repository_id,server_id,name,state,created_at) VALUES($1,$2,$3,'b','succeeded',now())`, ids.New(ids.Backup), repo, srv)
	node := w.d.NodeID
	name := "res"
	sudo := w.p.SudoLogin(w.root)

	// The route class: a root session without sudo, a non-root admin.
	wantStatus(t, "no sudo", decommission(w.p, w.admin, node, map[string]any{"confirm_name": name}), http.StatusForbidden, "sudo_required")
	wantStatus(t, "delete with servers", deleteNode(w.p, sudo, node), http.StatusConflict, "conflict")
	wantStatus(t, "online", decommission(w.p, sudo, node, map[string]any{"confirm_name": name}), http.StatusConflict, "conflict")
	lose(w.p)
	wantStatus(t, "wrong name", decommission(w.p, sudo, node, map[string]any{"confirm_name": "other"}), http.StatusUnprocessableEntity, "validation_failed")
	wantStatus(t, "unknown field", decommission(w.p, sudo, node, map[string]any{"confirm_name": name, "force": true}), http.StatusUnprocessableEntity, "validation_failed")
	if w.count(`SELECT count(*) FROM servers.servers WHERE node_id=$1`, node) != 2 {
		t.Fatal("a refused decommission changed something")
	}
	epoch := w.d.Epoch

	got := mustDecommission(t, w.p, sudo, node, name)
	if got.ServersPurged != 2 || got.ServersWaiting != 0 || got.ServersKept != 0 || got.LocalLost != 1 || got.NodeID != node {
		t.Fatalf("result %+v", got)
	}
	if w.exists(srv) || w.exists(tomb) {
		t.Fatal("a server of the decommissioned node survived")
	}
	if w.count(`SELECT count(*) FROM backups.repositories WHERE id=$1`, repo) != 0 || w.count(`SELECT count(*) FROM backups.backups WHERE repository_id=$1`, repo) != 0 {
		t.Fatal("the node-local repository was not forgotten")
	}
	if h := w.hold(a1); h.Server != nil || h.State != nil {
		t.Fatalf("allocation still taken: %+v", h)
	}
	var newEpoch int64
	var keyless, decommissioned bool
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT enrollment_epoch, public_key IS NULL, decommissioned_at IS NOT NULL FROM infra.nodes WHERE id=$1`, node).
		Scan(&newEpoch, &keyless, &decommissioned); err != nil {
		t.Fatal(err)
	}
	if newEpoch != int64(epoch)+1 || !keyless || !decommissioned { //nolint:gosec // epoch ≥ 1
		t.Fatalf("fence: epoch %d→%d keyless %v decommissioned %v", epoch, newEpoch, keyless, decommissioned)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeDecommission, activitytest.HasSubject("node", node),
		activitytest.Actor(genactivity.UserActor, w.root.ID),
		activitytest.Props(map[string]any{"servers_purged": 2, "transfers_finished": 0, "node_local_repositories_lost": 1}))

	// The returning daemon is refused: no key, another epoch.
	if _, err := w.d.Hello(nil, nil); err == nil {
		t.Fatal("the fenced daemon's Hello was accepted")
	}
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_Heartbeat{Heartbeat: &daemonv1.Heartbeat{}}}); err == nil {
		t.Fatal("the fenced daemon's heartbeat was accepted")
	}
	var view struct {
		Status           string  `json:"status"`
		DecommissionedAt *string `json:"decommissioned_at"`
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + node, Cookie: w.admin})
	res.JSON(t, &view)
	if view.Status != "offline" || view.DecommissionedAt == nil {
		t.Fatalf("node view %s", res.Body)
	}
	// No new server on a decommissioned node.
	wantStatus(t, "create", w.create(map[string]any{"owner_id": w.owner.ID, "limits": limits(512, 50, 1024)}), http.StatusConflict, "conflict")
	// Repeating it is safe.
	if again := mustDecommission(t, w.p, sudo, node, name); again.ServersPurged != 0 || again.LocalLost != 0 {
		t.Fatalf("repeat %+v", again)
	}

	// AC-05: the owner deletes the account.
	ownerSudo := w.p.SudoLogin(w.owner)
	wantStatus(t, "account delete", w.do(ownerSudo, http.MethodDelete, "/api/client/account", map[string]any{"password": w.owner.Password}), http.StatusNoContent, "")

	// AC-04: the node, its allocations and its commands go.
	wantStatus(t, "delete node", deleteNode(w.p, sudo, node), http.StatusNoContent, "")
	for table, sql := range map[string]string{
		"node":        `SELECT count(*) FROM infra.nodes WHERE id=$1`,
		"allocations": `SELECT count(*) FROM infra.allocations WHERE node_id=$1`,
		"commands":    `SELECT count(*) FROM servers.commands WHERE node_id=$1`,
	} {
		if n := w.count(sql, node); n != 0 {
			t.Fatalf("%s left: %d", table, n)
		}
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeDelete, activitytest.HasSubject("node", node),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"name": name}))
	wantStatus(t, "delete again", deleteNode(w.p, sudo, node), http.StatusNotFound, "not_found")
}

// AC-01: a re-enrollment of a decommissioned node clears the mark; the new
// daemon works with a new key. AC-04: an online node that is not
// decommissioned is not deleted; a node-only mount goes with the node, a
// database host restricted to it refuses the deletion.
// TASK-0218 AC-01
// TASK-0218 AC-04
func TestDecommissionReenrollAndDeleteRules(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	sudo := w.p.SudoLogin(w.root)
	node := w.d.NodeID
	wantStatus(t, "online delete", deleteNode(w.p, sudo, node), http.StatusConflict, "conflict")
	lose(w.p)
	mustDecommission(t, w.p, sudo, node, "res")
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + node + "/enrollment-token", Cookie: sudo})
	if res.Status != http.StatusCreated {
		t.Fatalf("token: %d %s", res.Status, res.Body)
	}
	var enr struct {
		Token string `json:"token"`
	}
	res.JSON(t, &enr)
	d, _, err := w.p.EnrollWith(secret.New(enr.Token))
	if err != nil {
		t.Fatal(err)
	}
	d.MustHello(t)
	if w.count(`SELECT count(*) FROM infra.nodes WHERE id=$1 AND decommissioned_at IS NULL AND public_key IS NOT NULL`, node) != 1 {
		t.Fatal("re-enrollment kept the decommission mark")
	}

	lose(w.p)
	mustDecommission(t, w.p, sudo, node, "res")
	mountOnly, mountShared := ids.New(ids.Mount), ids.New(ids.Mount)
	other := w.p.EnrollNode("other")
	for _, m := range []string{mountOnly, mountShared} {
		w.exec(`INSERT INTO infra.mounts(id,name,source_path,target_path,created_at) VALUES($1,$1,'/srv/m','/mnt/m',now())`, m)
		w.exec(`INSERT INTO infra.mount_nodes(mount_id,node_id) VALUES($1,$2)`, m, node)
	}
	w.exec(`INSERT INTO infra.mount_nodes(mount_id,node_id) VALUES($1,$2)`, mountShared, other.NodeID)
	host := insertDatabaseHost(t, w.p, node)
	wantStatus(t, "host restricted to the node", deleteNode(w.p, sudo, node), http.StatusConflict, "conflict")
	w.exec(`INSERT INTO databases.host_nodes(host_id,node_id) VALUES($1,$2)`, host, other.NodeID)
	wantStatus(t, "delete", deleteNode(w.p, sudo, node), http.StatusNoContent, "")
	if w.count(`SELECT count(*) FROM infra.mounts WHERE id=$1`, mountOnly) != 0 {
		t.Fatal("a mount restricted to the deleted node survived (it would widen to every node)")
	}
	if w.count(`SELECT count(*) FROM infra.mount_nodes WHERE mount_id=$1`, mountShared) != 1 ||
		w.count(`SELECT count(*) FROM databases.host_nodes WHERE host_id=$1`, host) != 1 {
		t.Fatal("bindings of the other node changed")
	}
}

// insertDatabaseHost inserts a database host restricted to node.
func insertDatabaseHost(t *testing.T, p *paneltest.Panel, node string) string {
	t.Helper()
	id := ids.New(ids.DatabaseHost)
	err := db.InTx(context.Background(), p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `INSERT INTO databases.hosts(id,name,host,port,display_address,admin_user,credential_version,tls_mode,engine,version,grant_escape,created_at)
 VALUES($1,$1,'db.example.test',3306,'db.example.test:3306','root',1,'disabled','mysql','8.0','escaped',now())`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(context.Background(), `INSERT INTO databases.host_credentials(host_id,version,admin_user,password,created_at) VALUES($1,1,'root','\x00',now())`, id); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `INSERT INTO databases.host_nodes(host_id,node_id) VALUES($1,$2)`, id, node)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// AC-03: a transfer committed away from the lost source finishes (its
// cleanup record done with node_lost); the source can be deleted.
// TASK-0218 AC-03
func TestDecommissionCommittedTransferFinishes(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", func(r *daemonv1.CommandResult) {
		r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
	})
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	lose(w.p)
	sudo := w.p.SudoLogin(w.root)
	got := mustDecommission(t, w.p, sudo, w.src.NodeID, "source")
	if got.ServersPurged != 0 || got.Transfers != 1 {
		t.Fatalf("result %+v", got)
	}
	if r := w.str(`SELECT result FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2 AND done_at IS NOT NULL`, id, w.src.NodeID); r != "node_lost" {
		t.Fatalf("source record result %q", r)
	}
	w.advance(id)
	w.wantState("done", id, servers.TransferDone)
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("the transferred server moved")
	}
	wantStatus(t, "delete source", deleteNode(w.p, sudo, w.src.NodeID), http.StatusNoContent, "")
	if w.n(`SELECT count(*) FROM servers.transfers WHERE id=$1`, id) != 0 {
		t.Fatal("the terminal transfer of the deleted node was kept")
	}
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("the server lost its node")
	}
}

// AC-03: a transfer before its commit from the lost source ends failed;
// the server's purge waits for the living target's CancelTransfer and then
// completes, and the owner can delete the account (AC-05).
// TASK-0218 AC-03
// TASK-0218 AC-05
func TestDecommissionCancelsTransferAndWaitsForTarget(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	id := w.mustStart()
	lose(w.p)
	sudo := w.p.SudoLogin(w.root)
	got := mustDecommission(t, w.p, sudo, w.src.NodeID, "source")
	if got.ServersPurged != 0 || got.ServersWaiting != 1 || got.Transfers != 1 {
		t.Fatalf("result %+v", got)
	}
	w.wantState("canceling", id, servers.TransferCanceling)
	if r := w.str(`SELECT result FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, id, w.src.NodeID); r != "node_lost" {
		t.Fatalf("source record %q", r)
	}
	wantStatus(t, "delete while waiting", deleteNode(w.p, sudo, w.src.NodeID), http.StatusConflict, "conflict")
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.advance(id)
	w.wantState("failed", id, servers.TransferFailed)
	if err := w.p.App.Servers.SweepTransfers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.n(`SELECT count(*) FROM servers.servers WHERE id=$1`, w.srv) != 0 {
		t.Fatal("the waiting purge did not complete")
	}
	ownerSudo := w.p.SudoLogin(w.owner)
	res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account", Cookie: ownerSudo, Body: map[string]any{"password": w.owner.Password}})
	wantStatus(t, "account delete", res, http.StatusNoContent, "")
	wantStatus(t, "delete source", deleteNode(w.p, sudo, w.src.NodeID), http.StatusNoContent, "")
}

// AC-03: a commit on the lost target is reverted to the living source (the
// server is kept, not purged); the target can be deleted afterwards, and a
// revert onto a decommissioned source is refused.
// TASK-0218 AC-03
func TestDecommissionRevertsCommitOnLostTarget(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.wantState("committing", id, servers.TransferCommitting)
	lose(w.p)
	sudo := w.p.SudoLogin(w.root)
	got := mustDecommission(t, w.p, sudo, w.dst.NodeID, "target")
	if got.ServersKept != 1 || got.ServersPurged != 0 || got.Transfers != 1 {
		t.Fatalf("result %+v", got)
	}
	w.wantState("reverting", id, servers.TransferReverting)
	w.advance(id)
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("the server did not move back to the source")
	}
	if r := w.str(`SELECT target_cancel_state FROM servers.transfers WHERE id=$1`, id); r != "unknown" {
		t.Fatalf("target_cancel_state %q", r)
	}
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{State: daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING, FenceReleased: true}
	})
	w.advance(id)
	w.wantState("reverted", id, servers.TransferReverted)
	wantStatus(t, "delete target", deleteNode(w.p, sudo, w.dst.NodeID), http.StatusNoContent, "")
	if w.n(`SELECT count(*) FROM servers.servers WHERE id=$1 AND node_id=$2`, w.srv, w.src.NodeID) != 1 {
		t.Fatal("the reverted server is gone")
	}
}

// D114: an orphaned gateway repository of a decommissioned node serves a
// create from backup on another node (it is rebound there with a pending
// credential); before the decommission, and for a node-local repository,
// it is the wrong node. A node with a bound repository is not deleted.
// TASK-0218 AC-02
func TestDecommissionGatewayRepositoryAdoption(t *testing.T) {
	t.Parallel()
	w := newTW(t)
	target, repo, backup := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository), ids.New(ids.Backup)
	w.exec(`INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ($1, 'gw', 'gateway_disk', '/srv/b', 'https://gw.example:8443', now())`, target)
	w.exec(`INSERT INTO backups.repositories (id, origin_server_id, origin_server_name, target_id, node_id, path, server_key, credential_user, credential_password, credential_ready, state, bound_bytes, created_at)
 VALUES ($1, 'srv_x', 'x', $2, $3, 'p', '\x00', 'u', '\x00', true, 'ready', 1073741824, now())`, repo, target, w.src.NodeID)
	w.exec(`INSERT INTO backups.backups (id, repository_id, name, state, snapshot_id, created_at, finished_at) VALUES ($1, $2, 'ok', 'succeeded', repeat('b',64), now(), now())`, backup, repo)
	validate := func() error {
		return db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
			return w.p.App.Backups.ValidateSourceTx(context.Background(), tx, w.dst.NodeID, backup)
		})
	}
	if err := validate(); err == nil || !strings.Contains(err.Error(), "backup_wrong_node") {
		t.Fatalf("before the decommission: %v", err)
	}
	lose(w.p)
	sudo := w.p.SudoLogin(w.root)
	mustDecommission(t, w.p, sudo, w.src.NodeID, "source")
	wantStatus(t, "delete with a bound repository", deleteNode(w.p, sudo, w.src.NodeID), http.StatusConflict, "conflict")
	if err := validate(); err != nil {
		t.Fatalf("adoption: %v", err)
	}
	if got := w.str(`SELECT node_id FROM backups.repositories WHERE id=$1`, repo); got != w.dst.NodeID {
		t.Fatalf("repository node %s", got)
	}
	if w.n(`SELECT count(*) FROM backups.repositories WHERE id=$1 AND NOT credential_ready AND credential_previous IS NOT NULL`, repo) != 1 {
		t.Fatal("the adopted repository has no pending credential")
	}
	wantStatus(t, "delete", deleteNode(w.p, sudo, w.src.NodeID), http.StatusNoContent, "")
}
