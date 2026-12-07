package backups_test

import (
	"net/http"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TASK-0222 (SPEC-0006 D115, audit J-09): moving an orphaned gateway
// repository off a lost node, then creating a server from its backup on the
// destination, which admits the replace restore there (D45).

func moveRepository(p *paneltest.Panel, cookie, repo string, body map[string]any) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/backup-repositories/" + repo + "/move", Cookie: cookie, Body: body})
}

func wantProblem(t *testing.T, what string, res paneltest.Response, status int, code string) {
	t.Helper()
	if res.Status != status || res.Code() != code {
		t.Fatalf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

func (w *world) str(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := w.p.Pool.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// createFromBackupOn creates a server from backup on node, answers its
// CreateServer command as the node's daemon and returns the server.
func (w *world) createFromBackupOn(t *testing.T, cookie string, d *paneltest.Daemon, backup string) string {
	t.Helper()
	body := reviewCreateBody(w, backup)
	body["node_id"] = d.NodeID
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: body})
	if res.Status != http.StatusCreated {
		t.Fatalf("create from backup on %s: %d %s", d.NodeID, res.Status, res.Body)
	}
	var server openapi.Server
	res.JSON(t, &server)
	create := w.str(t, `SELECT id FROM servers.commands WHERE server_id=$1 AND action='create'`, server.Id)
	var epoch int64
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT enrollment_epoch FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.NodeLink.Process(t.Context(), d.NodeID, epoch, paneltest.Result(create, "")); err != nil {
		t.Fatal(err)
	}
	return server.Id
}

// wantRestoreAdmitted asserts that server got the D45 replace restore of
// backup in place of its install script.
func (w *world) wantRestoreAdmitted(t *testing.T, server, backup string) {
	t.Helper()
	var provisioning, state, mode, restored string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT s.provisioning, s.restore_state, r.mode, r.backup_id FROM servers.servers s JOIN backups.restores r ON r.id=s.restore_id WHERE s.id=$1`, server).
		Scan(&provisioning, &state, &mode, &restored); err != nil {
		t.Fatalf("no restore for %s: %v", server, err)
	}
	if provisioning == "failed" || state != "pending" || mode != "replace" || restored != backup {
		t.Fatalf("restore: provisioning=%s state=%s mode=%s backup=%s", provisioning, state, mode, restored)
	}
	var operations int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.operation_commands WHERE server_id=$1 AND operation='restore'`, server).Scan(&operations); err != nil || operations != 1 {
		t.Fatalf("restore operations %d: %v", operations, err)
	}
}

// rotations counts the epoch rotation jobs of repo that have not run yet
// (River keeps one per repository: a queued one already covers the move).
func (w *world) rotations(t *testing.T, repo string) int {
	t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM river_job WHERE kind='backups.infrastructure' AND args->>'operation'='epoch_rotate' AND args->>'repository_id'=$1 AND state IN ('available','pending','scheduled','retryable')`, repo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (w *world) wantMoved(t *testing.T, rotationsBefore int, res paneltest.Response, repo, from, to string) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("move: %d %s", res.Status, res.Body)
	}
	var out openapi.BackupRepositoryMoveResult
	res.JSON(t, &out)
	if out.RepositoryId != repo || out.NodeId != to || out.PreviousNodeId != from || out.TargetId != w.target {
		t.Fatalf("move result %+v", out)
	}
	var node string
	var ready, previous bool
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT node_id, credential_ready, credential_previous IS NOT NULL FROM backups.repositories WHERE id=$1`, repo).Scan(&node, &ready, &previous); err != nil {
		t.Fatal(err)
	}
	// D7: the destination's credential is pending until the gateway wrote
	// and probed it; the probe then revokes the previous node's credential.
	if node != to || ready || !previous {
		t.Fatalf("repository node=%s ready=%v previous=%v", node, ready, previous)
	}
	if after := w.rotations(t, repo); after != max(rotationsBefore, 1) {
		t.Fatalf("queued rotation jobs %d → %d", rotationsBefore, after)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminBackupRepositoryMove, activitytest.HasSubject("backup_target", w.target), activitytest.HasSubject("node", to),
		activitytest.Props(map[string]any{"repository_id": repo, "source_node_id": from}))
}

// AC-01, AC-02, AC-03: the decommission of TASK-0218 (keep_backups) orphans
// the server's gateway repository; the root admin in sudo mode moves it to
// another node (refusals first), a create from its backup there admits the
// restore, and the lost node can then be deleted.
// TASK-0222 AC-01
// TASK-0222 AC-02
// TASK-0222 AC-03
func TestMoveRepositoryFromDecommissionToRestore(t *testing.T) {
	w, b, cmd := readyReviewBackup(t, 5)
	repo := cmd.GetBackupServer().Repository.RepositoryId
	lost := w.node
	dest := w.p.EnrollNode("destination")
	dest.MustHello(t)
	root := w.p.CreateUser("mover", true)
	sudo := w.p.SudoLogin(root)

	// The route class: a session without sudo; the repository still
	// belongs to a server on an online node.
	wantProblem(t, "no sudo", moveRepository(w.p, w.cookie, repo, map[string]any{"node_id": dest.NodeID}), http.StatusForbidden, "sudo_required")
	wantProblem(t, "owned", moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), http.StatusConflict, "conflict")

	// TASK-0218: the node is lost and decommissioned; the server is purged
	// with its backups kept, its gateway repository orphaned.
	w.p.Clock.Advance(infra.OnlineWindow + time.Second)
	dest.MustHello(t)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + lost + "/decommission", Cookie: sudo, Body: map[string]any{"confirm_name": "backups", "keep_backups": true}})
	if res.Status != http.StatusOK {
		t.Fatalf("decommission: %d %s", res.Status, res.Body)
	}
	if got := w.str(t, `SELECT coalesce(server_id,'orphan') || ' ' || node_id FROM backups.repositories WHERE id=$1`, repo); got != "orphan "+lost {
		t.Fatalf("after the decommission: %s", got)
	}

	// Refusals: request shape, destination, node-local repository.
	wantProblem(t, "unknown field", moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID, "force": true}), http.StatusUnprocessableEntity, "validation_failed")
	wantProblem(t, "bad node id", moveRepository(w.p, sudo, repo, map[string]any{"node_id": "x"}), http.StatusUnprocessableEntity, "validation_failed")
	wantProblem(t, "unknown node", moveRepository(w.p, sudo, repo, map[string]any{"node_id": ids.New(ids.Node)}), http.StatusNotFound, "not_found")
	wantProblem(t, "unknown repository", moveRepository(w.p, sudo, ids.New(ids.BackupRepository), map[string]any{"node_id": dest.NodeID}), http.StatusNotFound, "not_found")
	wantProblem(t, "same node", moveRepository(w.p, sudo, repo, map[string]any{"node_id": lost}), http.StatusConflict, "conflict")
	local, localRepo := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository)
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.targets(id,name,kind,created_at) VALUES($1,'local','node_local',now())`, local); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,'srv_x','x',$2,$3,$1,'\x00','u','\x00','ready',1073741824,now())`, localRepo, local, lost); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, "node-local", moveRepository(w.p, sudo, localRepo, map[string]any{"node_id": dest.NodeID}), http.StatusConflict, "conflict")
	// Only the refusal matters here; the fixture would keep the node bound.
	if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM backups.repositories WHERE id=$1`, localRepo); err != nil {
		t.Fatal(err)
	}
	deleteNode := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/nodes/" + lost, Cookie: sudo})
	}
	wantProblem(t, "delete with a bound repository", deleteNode(), http.StatusConflict, "conflict")
	if got := w.str(t, `SELECT node_id FROM backups.repositories WHERE id=$1`, repo); got != lost {
		t.Fatalf("a refused move changed the repository: %s", got)
	}

	w.wantMoved(t, w.rotations(t, repo), moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), repo, lost, dest.NodeID)
	wantProblem(t, "again", moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), http.StatusConflict, "conflict")

	server := w.createFromBackupOn(t, sudo, dest, b.Id)
	w.wantRestoreAdmitted(t, server, b.Id)

	// Nothing is bound to the lost node any more: it can be deleted.
	if res := deleteNode(); res.Status != http.StatusNoContent {
		t.Fatalf("delete the lost node: %d %s", res.Status, res.Body)
	}
}

// AC-01: a node that is not decommissioned but unseen for at least
// LostNodeAfter counts as lost. Before that the move is refused and a
// create from the orphaned backup on another node is the wrong node (D36);
// after the move it admits the restore (AC-03).
// TASK-0222 AC-01
// TASK-0222 AC-03
func TestMoveRepositoryFromNodeUnseenBeyondThreshold(t *testing.T) {
	w, b, cmd := readyReviewBackup(t, 5)
	repo := cmd.GetBackupServer().Repository.RepositoryId
	lost := w.node
	dest := w.p.EnrollNode("destination")
	dest.MustHello(t)
	root := w.p.CreateUser("mover", true)

	// The server is deleted with its backups kept (D29): an orphan.
	deleted := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/servers/" + w.server + "?keep_backups=true", Cookie: w.cookie})
	if deleted.Status != http.StatusAccepted {
		t.Fatalf("delete: %d %s", deleted.Status, deleted.Body)
	}
	var queued openapi.CommandQueued
	deleted.JSON(t, &queued)
	if _, err := w.p.App.NodeLink.Process(t.Context(), lost, 1, paneltest.Result(queued.CommandId, "")); err != nil {
		t.Fatal(err)
	}
	if got := w.str(t, `SELECT coalesce(server_id,'orphan') FROM backups.repositories WHERE id=$1`, repo); got != "orphan" {
		t.Fatalf("not orphaned: %s", got)
	}

	sudo := w.p.SudoLogin(root)
	wantProblem(t, "online", moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), http.StatusConflict, "conflict")
	body := reviewCreateBody(w, b.Id)
	body["node_id"] = dest.NodeID
	wrong := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: sudo, Body: body})
	wantProblem(t, "create on another node", wrong, http.StatusConflict, "backup_wrong_node")

	w.p.Clock.Advance(backups.LostNodeAfter - time.Minute)
	dest.MustHello(t)
	sudo = w.p.SudoLogin(root)
	wantProblem(t, "below the threshold", moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), http.StatusConflict, "conflict")

	w.p.Clock.Advance(time.Minute)
	dest.MustHello(t)
	sudo = w.p.SudoLogin(root)
	w.wantMoved(t, w.rotations(t, repo), moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID}), repo, lost, dest.NodeID)

	server := w.createFromBackupOn(t, sudo, dest, b.Id)
	w.wantRestoreAdmitted(t, server, b.Id)
}
