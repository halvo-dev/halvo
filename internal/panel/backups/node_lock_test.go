package backups_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// pausedPool is a pool on the panel's database that holds back the nth query
// matching match until release closes; ready closes when a transaction got
// there.
func pausedPool(p *paneltest.Panel, nth int64, match func(sql string) bool) (pool *pgxpool.Pool, ready <-chan struct{}, release chan<- struct{}) {
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	return p.TracedPool(func(sql string) {
		if match(sql) && seen.Add(1) == nth {
			close(at)
			<-open
		}
	}), at, open
}

func containing(part string) func(string) bool {
	return func(sql string) bool { return strings.Contains(sql, part) }
}

// raceLocks runs first until its pause, then second until it waits for a lock
// or is done, then releases first. It returns both outcomes; a deadlock,
// returned or logged by the panel, fails the test.
func raceLocks(t *testing.T, p *paneltest.Panel, ready <-chan struct{}, release chan<- struct{}, first, second func() error) (errFirst, errSecond error) {
	t.Helper()
	firstDone, secondDone, done := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() { firstDone <- first() }()
	paneltest.Wait(t, ready)
	go func() { secondDone <- second(); close(done) }()
	p.WaitReadyOrBlocked(t, done)
	close(release)
	errFirst, errSecond = paneltest.Outcome(t, firstDone), paneltest.Outcome(t, secondDone)
	for what, err := range map[string]error{"first": errFirst, "second": errSecond} {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			t.Errorf("%s transaction: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
		}
	}
	if strings.Contains(p.Logs.String(), "deadlock detected") {
		t.Error("the panel logged a deadlock")
	}
	return errFirst, errSecond
}

// A stop holds its server row and then inserts its command, whose foreign
// key locks the node row FOR KEY SHARE. A backup download takes the node row
// first and then waits for the server row; its node lock must let the stop
// through.
// Task: TASK-0632 AC-01
func TestStopVersusBackupDownloadLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.server); err != nil {
		t.Fatal(err)
	}
	deps := w.p.App.Servers.Deps
	pool, ready, release := pausedPool(w.p, 1, containing("-- name: InsertCommand "))
	deps.Pool = pool
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	var res paneltest.Response
	errStop, _ := raceLocks(t, w.p, ready, release,
		func() error {
			_, err := s.Power(context.Background(), w.subj, w.server, servers.ActionStop)
			return err
		},
		func() error {
			res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/backups/" + b.Id + "/download", Cookie: w.cookie})
			return nil
		})
	if errStop != nil {
		t.Errorf("stop: %v", errStop)
	}
	if res.Status != http.StatusAccepted {
		t.Errorf("download: %d %s", res.Status, res.Body)
	}
}

// A lease holds the repository row and then inserts a row that references the
// node. The move of a repository takes both nodes first and then the
// repository, so its node lock must let the lease through.
// Task: TASK-0632 AC-02
func TestRepositoryLeaseVersusMoveLockOrder(t *testing.T) {
	w, _, cmd := readyReviewBackup(t, 5)
	repo := cmd.GetBackupServer().Repository.RepositoryId
	dest := w.p.EnrollNode("destination")
	sudo := w.p.SudoLogin(w.p.CreateUser("mover", true))
	w.p.Clock.Advance(infra.OnlineWindow + time.Second)
	dest.MustHello(t)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.node + "/decommission", Cookie: sudo,
		Body: map[string]any{"confirm_name": "backups", "keep_backups": true}})
	if res.Status != http.StatusOK {
		t.Fatalf("decommission: %d %s", res.Status, res.Body)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repository_leases SET ended_at=now(),state='ended'`); err != nil {
		t.Fatal(err)
	}
	r, err := w.s.Repository(t.Context(), w.p.Pool, repo)
	if err != nil {
		t.Fatal(err)
	}
	pool, ready, release := pausedPool(w.p, 1, containing("INSERT INTO backups.repository_leases"))
	errLease, _ := raceLocks(t, w.p, ready, release,
		func() error {
			return db.InTx(context.Background(), pool, func(tx pgx.Tx) error {
				_, err := w.s.AcquireLeaseTx(context.Background(), tx, backups.Lease{RepositoryID: r.ID, NodeID: r.NodeID, Epoch: r.Epoch, Kind: "exclusive",
					AttemptID: ids.New(ids.Command), Duration: 10 * time.Minute, CommandExpiresAt: w.p.Clock.Now()})
				return err
			})
		},
		func() error {
			res = moveRepository(w.p, sudo, repo, map[string]any{"node_id": dest.NodeID})
			return nil
		})
	if errLease != nil {
		t.Errorf("lease: %v", errLease)
	}
	// The move decides after the lease committed.
	wantProblem(t, "move", res, http.StatusConflict, "backup_repository_busy")
	if n := w.str(t, `SELECT node_id FROM backups.repositories WHERE id=$1`, repo); n != r.NodeID {
		t.Errorf("the repository moved to %s although it is leased", n)
	}
}

// The binding of a node to a target takes the node and then the target. A row
// that references both (a profile location) can lock them the other way round
// through its foreign keys, so the node lock of the binding must let it
// through.
// Task: TASK-0632 AC-02
func TestBindTargetVersusForeignKeysLockOrder(t *testing.T) {
	w := setup(t)
	pool, ready, release := pausedPool(w.p, 1, containing("SELECT id FROM backups.targets WHERE id=$1 FOR UPDATE"))
	deps := w.s.Deps
	deps.Pool = pool
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	errBind, errInsert := raceLocks(t, w.p, ready, release,
		func() error { return s.BindTarget(context.Background(), w.subj, w.node, &w.target) },
		func() error {
			_, err := w.p.Pool.Exec(context.Background(), `INSERT INTO backups.profile_locations(location,target_id,node_id,created_at) VALUES($1||'/'||$2,$1,$2,now())`, w.target, w.node)
			return err
		})
	if errBind != nil || errInsert != nil {
		t.Errorf("binding: %v, location: %v", errBind, errInsert)
	}
}

// localTarget creates a node-local target and binds the nodes to it.
func (w *world) localTarget(t *testing.T, nodes ...string) string {
	t.Helper()
	target, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if err := w.s.BindTarget(t.Context(), w.subj, node, &target.Id); err != nil {
			t.Fatal(err)
		}
	}
	return target.Id
}

// The new profile locations of several nodes lock the nodes in ID order and
// before the target, like every other transaction that takes several nodes.
// Task: TASK-0632 AC-02
func TestProfileLocationsLockNodesInOrder(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	nodes := []string{w.node, w.p.EnrollNode("second").NodeID}
	slices.Sort(nodes)
	target := w.localTarget(t, nodes...)
	// The physical order of the rows is the reverse of the ID order.
	for _, id := range slices.Backward(nodes) {
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET name=name WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := w.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM infra.nodes WHERE id=$1 FOR UPDATE`, nodes[0]); err != nil {
		t.Fatal(err)
	}
	w.s.Sender = &operationSender{}
	written, done := make(chan error, 1), make(chan struct{})
	go func() { written <- w.s.WriteProfiles(context.Background()); close(done) }()
	w.p.WaitReadyOrBlocked(t, done)
	for what, query := range map[string][2]string{
		"the second node": {`SELECT 1 FROM infra.nodes WHERE id=$1 FOR UPDATE NOWAIT`, nodes[1]},
		"the target":      {`SELECT 1 FROM backups.targets WHERE id=$1 FOR UPDATE NOWAIT`, target},
	} {
		if _, err := w.p.Pool.Exec(t.Context(), query[0], query[1]); err != nil {
			t.Errorf("%s is locked before the first node: %v", what, err)
		}
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := paneltest.Outcome(t, written); err != nil {
		t.Fatal(err)
	}
	if n := w.str(t, `SELECT count(*)::text FROM backups.profile_locations WHERE target_id=$1`, target); n != "2" {
		t.Errorf("%s locations, want 2", n)
	}
}

// The deletion of a node takes the node row and then, through the cascade, its
// profile locations, so the next chunk of a profile takes them in that order.
// Task: TASK-0632 AC-02
func TestProfileChunkVersusNodeDeleteLockOrder(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	node := w.p.EnrollNode("empty").NodeID // no servers, so it can be deleted
	w.localTarget(t, node)
	w.p.Clock.Advance(infra.OnlineWindow + time.Second)
	sender := &operationSender{}
	pool, ready, release := pausedPool(w.p, 2, func(sql string) bool {
		return strings.Contains(sql, "FROM infra.nodes WHERE id=$1") && strings.Contains(sql, "FOR SHARE") ||
			strings.Contains(sql, "FROM backups.profile_locations WHERE location=$1 FOR UPDATE")
	})
	deps := w.s.Deps
	deps.Pool, deps.Sender = pool, sender
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	// The chunk holds the first of the two rows and is about to lock the
	// other one.
	errWrite, errDelete := raceLocks(t, w.p, ready, release,
		func() error { return s.WriteProfiles(context.Background()) },
		func() error { return w.p.App.Servers.DeleteNode(context.Background(), w.subj, node) })
	if errWrite != nil || errDelete != nil {
		t.Errorf("profile: %v, node deletion: %v", errWrite, errDelete)
	}
	if sender.cmd.GetWriteProfileChunk() == nil || sender.node != node {
		t.Errorf("no chunk was sent to the node: %v", sender.cmd)
	}
}

// The deletion of an account locks the servers of its memberships and then
// the user row, so a backup download takes the user after the server.
// Task: TASK-0635 AC-01
func TestBackupDownloadVersusAccountDeletionLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	user := w.p.CreateUser("member", false)
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), w.server, user.ID, []string{"server.backups.read", "server.backups.download"}); err != nil {
		t.Fatal(err)
	}
	sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.p.Login(user)))
	if err != nil {
		t.Fatal(err)
	}
	// The second of the two rows is about to be locked.
	pool, ready, release := pausedPool(w.p, 2, func(sql string) bool {
		return strings.Contains(sql, "FOR UPDATE OF s") || strings.Contains(sql, "-- name: LockUserForShare ")
	})
	deps := w.s.Deps
	deps.Pool = pool
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	errDownload, errDelete := raceLocks(t, w.p, ready, release,
		func() error {
			_, err := s.CreateDownload(auth.WithSession(context.Background(), sess), authz.Subject{UserID: user.ID}, w.server, b.Id)
			return err
		},
		func() error { return w.p.App.Auth.Admin().Delete(context.Background(), auth.SystemAdmin(), user.ID) })
	if errDownload != nil || errDelete != nil {
		t.Errorf("download: %v, account deletion: %v", errDownload, errDelete)
	}
}

// The result of the first restore of a server that starts on completion writes
// the server row twice: the consumed start and the end of the restore.
// PostgreSQL then locks the egg through the unchanged foreign key, while an egg
// update holds the egg and waits for the server row.
// Task: TASK-0635 AC-01
func TestRestoreResultVersusEggUpdateLockOrder(t *testing.T) {
	w := opsWorld(t, 5)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	r, err := w.s.Restore(t.Context(), w.subj, w.server, b.Id, "replace", true)
	if err != nil {
		t.Fatal(err)
	}
	cmd := operationID(t, w, r.Id)
	_ = w.s.DeliverOperation(t.Context(), cmd)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET from_backup_id=$2,start_on_completion=true WHERE id=$1`, w.server, b.Id); err != nil {
		t.Fatal(err)
	}
	var egg string
	var version int64
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT e.id,e.version FROM eggs.eggs e JOIN servers.servers s ON s.egg_id=e.id WHERE s.id=$1`, w.server).Scan(&egg, &version); err != nil {
		t.Fatal(err)
	}
	result := paneltest.ResultMsg(cmd, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Restore = &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_DONE}
	pool, ready, release := pausedPool(w.p, 1, containing("UPDATE servers.servers SET restore_state=NULL"))
	errResult, errEgg := raceLocks(t, w.p, ready, release,
		func() error {
			return db.InTx(context.Background(), pool, func(tx pgx.Tx) error {
				_, err := w.s.ApplyOperationResultTx(context.Background(), tx, w.node, 1, result)
				return err
			})
		},
		func() error {
			def := paneltest.EggDefinition()
			def.Name = "Renamed egg"
			_, err := w.p.App.Eggs.Update(context.Background(), w.subj, egg, version, def)
			return err
		})
	if errResult != nil || errEgg != nil {
		t.Errorf("restore result: %v, egg update: %v", errResult, errEgg)
	}
	if n := w.str(t, `SELECT count(*)::text FROM servers.servers WHERE id=$1 AND restore_state IS NULL AND NOT start_on_completion`, w.server); n != "1" {
		t.Error("the restore did not end or the start was not consumed")
	}
}
