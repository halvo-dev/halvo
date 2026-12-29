package backups_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// The jobs of a target are unique, and many transactions add them. Before this
// task each did so in its own order, and two of them could wait for each other.
// The tests stop the first transaction behind its first entry and let the
// second one run into its jobs.

const (
	holdOperation     = `SELECT id FROM backups.operation_commands WHERE id=$1 FOR UPDATE`
	holdServerCommand = `SELECT id FROM servers.commands WHERE id=$1 FOR UPDATE`
)

// nextServer makes a further server of the node the one of the world.
func (w *world) nextServer(t *testing.T) {
	t.Helper()
	w.server, _ = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
	w.exec(t, `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, w.server)
}

// finishedBackup is the entry of a Hello that ends a backup of the server.
func (w *world) finishedBackup(t *testing.T, digit string) *daemonv1.CommandStatus {
	t.Helper()
	cmd := w.deliverBackup(t, w.createBackup(t, false))
	snapshot := strings.Repeat(digit, 64)
	result := paneltest.ResultMsg(cmd.CommandId, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.Backup = &daemonv1.BackupOutcome{SnapshotId: snapshot, BytesAdded: 10, TotalBytes: 100, Files: 2, Receipt: &daemonv1.BackupReceipt{
		AttemptId: cmd.GetBackupServer().AttemptId, SnapshotId: snapshot, Summary: []byte(`{"message_type":"summary","snapshot_id":"` + snapshot + `"}`)}}
	if err := os.MkdirAll(filepath.Join(w.root, cmd.GetBackupServer().Repository.RepositoryId), 0o700); err != nil {
		t.Fatal(err)
	}
	return &daemonv1.CommandStatus{CommandId: cmd.CommandId, Result: result}
}

// finishedUpdate is the entry of a Hello that ends a resource update of the
// next server, which has a repository.
func (w *world) finishedUpdate(t *testing.T) *daemonv1.CommandStatus {
	t.Helper()
	w.nextServer(t)
	w.repository(t)
	srv, err := w.p.App.Servers.Get(t.Context(), w.subj, w.server)
	if err != nil {
		t.Fatal(err)
	}
	limits := srv.Limits
	limits.DiskMiB += 1024
	id, err := w.p.App.Servers.UpdateResources(t.Context(), w.subj, w.server, servers.UpdateInput{ExpectedGeneration: srv.Generation, Limits: &limits})
	if err != nil {
		t.Fatal(err)
	}
	result := paneltest.ResultMsg(id, "")
	result.CompletedAt = timestamppb.New(w.p.Clock.Now())
	result.ResourceUpdate = &daemonv1.ResourceUpdateOutcome{}
	return &daemonv1.CommandStatus{CommandId: id, Result: result}
}

// secondTarget is a further gateway target; the next repository is on it.
func (w *world) secondTarget(t *testing.T) string {
	t.Helper()
	root, gateway := t.TempDir(), "https://second.example.test"
	second, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "second", Kind: openapi.GatewayDisk, Root: &root, GatewayURL: &gateway})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE backups.targets SET min_free_bytes=0`)
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &second.Id); err != nil {
		t.Fatal(err)
	}
	return second.Id
}

// freeRepository adds a repository beside another one that no entry reaches, so
// that the sweep finds one on the target.
func (w *world) freeRepository(t *testing.T, id, like string) {
	t.Helper()
	w.exec(t, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at,used_measured_at)
 SELECT $1,origin_server_id,origin_server_name,target_id,node_id,$1,server_key,$1,credential_password,'ready',bound_bytes,now(),now() FROM backups.repositories WHERE server_id=$2`, id, like)
}

// Task: TASK-0678 AC-01
func TestHelloOfTwoTargetsVersusSweepLockOrder(t *testing.T) {
	w, d := nodeWorld(t)
	entries := []*daemonv1.CommandStatus{w.finishedBackup(t, "a")}
	w.freeRepository(t, "brp_00000000000000000000000001", w.server)
	second := w.secondTarget(t)
	w.nextServer(t)
	entries = append(entries, w.finishedBackup(t, "b"))
	w.freeRepository(t, "brp_00000000000000000000000002", w.server)
	if w.target < second { // the entries come against the order of the targets
		entries[0], entries[1] = entries[1], entries[0]
	}
	w.exec(t, `DELETE FROM river_job`)
	held := entries[1].CommandId
	w.raceBehind(t, holdOperation, held, func() error { _, err := d.Hello(nil, entries); return err }, func() error {
		// The sweep passes the targets of the Hello by and does not wait, so
		// the race needs a wait after it.
		if err := w.s.Sweep(context.Background()); err != nil {
			return err
		}
		_, err := w.p.Pool.Exec(context.Background(), holdOperation, held)
		return err
	})
}

// The end of a check of another repository measures it and adds the jobs of the
// target in the other order than the Hello. The check must not run again.
//
// Task: TASK-0678 AC-01
func TestHelloVersusCheckOfTheSameTargetLockOrder(t *testing.T) {
	w, d := nodeWorld(t)
	backup := w.finishedBackup(t, "a")
	update := w.finishedUpdate(t)
	low := algoRepositories(t, w, 1)[0]
	if err := os.MkdirAll(filepath.Join(w.root, low), 0o700); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `DELETE FROM river_job`)
	w.raceBehind(t, holdServerCommand, update.CommandId,
		func() error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{backup, update})
			return err
		},
		func() error {
			return w.s.Work(context.Background(), backups.JobArgs{Operation: "check", RepositoryID: low})
		})
}

// Task: TASK-0678 AC-01
func TestTwoHellosOfTheSameTargetLockOrder(t *testing.T) {
	w, d := nodeWorld(t)
	backup := w.finishedBackup(t, "a")
	update := w.finishedUpdate(t)
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	w.node = other.NodeID
	w.nextServer(t)
	otherBackup := w.finishedBackup(t, "b")
	otherUpdate := w.finishedUpdate(t)
	w.exec(t, `DELETE FROM river_job`)
	w.raceBehind(t, holdOperation, backup.CommandId,
		func() error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{update, backup})
			return err
		},
		func() error {
			_, err := other.Hello(nil, []*daemonv1.CommandStatus{otherBackup, otherUpdate})
			return err
		})
}

// Two Hellos with results on the same two targets, in opposite orders: each must
// have both targets before its first entry, whatever kind they are.
//
// Task: TASK-0678 AC-01
func TestTwoHellosOfTwoTargetsLockOrder(t *testing.T) {
	for _, kind := range []string{"gateway_disk", "node_local"} {
		t.Run(kind, func(t *testing.T) { twoHellosOfTwoTargets(t, kind) })
	}
}

func twoHellosOfTwoTargets(t *testing.T, kind string) {
	w, d := nodeWorld(t)
	first := w.target
	entries := []*daemonv1.CommandStatus{w.finishedBackup(t, "a")}
	second := w.secondTarget(t)
	w.nextServer(t)
	entries = append(entries, w.finishedBackup(t, "b"))

	other := w.p.EnrollNode("other")
	other.MustHello(t)
	w.node = other.NodeID
	var others []*daemonv1.CommandStatus
	for i, target := range []string{second, first} {
		if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target); err != nil {
			t.Fatal(err)
		}
		w.nextServer(t)
		others = append(others, w.finishedBackup(t, string("cd"[i])))
	}
	if kind == "node_local" {
		w.exec(t, `UPDATE backups.targets SET kind='node_local',root=NULL,gateway_url=NULL`)
	}
	w.exec(t, `DELETE FROM river_job`)
	w.raceBehind(t, holdOperation, entries[1].CommandId,
		func() error { _, err := d.Hello(nil, entries); return err },
		func() error { _, err := other.Hello(nil, others); return err })
}

// A new backup limit changes the bounds of a server on every target it has
// repositories on, in ID order and whatever their kind is. The Hello of another
// node has a result on the higher target first and then one on the lower, which
// is node-local.
//
// Task: TASK-0678 AC-01
func TestHelloVersusBackupLimitLockOrder(t *testing.T) {
	w, d := nodeWorld(t)
	first := w.target
	entries := map[string]*daemonv1.CommandStatus{first: w.finishedBackup(t, "a")}
	second := w.secondTarget(t)
	w.nextServer(t)
	entries[second] = w.finishedBackup(t, "b")
	low, high := min(first, second), max(first, second)

	w.node = w.p.EnrollNode("other").NodeID
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &high); err != nil {
		t.Fatal(err)
	}
	w.nextServer(t)
	w.exec(t, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT 'brp_zzzzzzzzzzzzzzzzzzzzzzzzzz',server_id,origin_server_id,origin_server_name,$2,node_id,'z',server_key,'z',credential_password,'ready',bound_bytes,now() FROM backups.repositories WHERE id=$1`, w.repository(t).ID, low)
	w.exec(t, `UPDATE backups.targets SET kind='node_local',root=NULL,gateway_url=NULL WHERE id=$1`, low)
	w.exec(t, `DELETE FROM river_job`)
	w.raceBehind(t, holdOperation, entries[low].CommandId,
		func() error {
			_, err := d.Hello(nil, []*daemonv1.CommandStatus{entries[high], entries[low]})
			return err
		},
		func() error { return w.s.FeatureLimits(context.Background(), w.subj, w.server, 7) })
}

// A transfer changes the credentials on all targets of a server. It locks the
// targets in ID order, whatever the order of the repositories is.
//
// Task: TASK-0678 AC-01
func TestTransferStepLocksTargetsInOrder(t *testing.T) {
	for name, step := range map[string]func(w *world, tx pgx.Tx, node string) error{
		"commit": func(w *world, tx pgx.Tx, node string) error {
			return w.s.TransferCommitTx(context.Background(), tx, w.server, node, false)
		},
		"revert": func(w *world, tx pgx.Tx, node string) error {
			return w.s.TransferRevertTx(context.Background(), tx, w.server, node, w.node)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			targets := []string{w.target, w.secondTarget(t)}
			low, high := min(targets[0], targets[1]), max(targets[0], targets[1])
			first := w.repository(t).ID
			w.exec(t, `UPDATE backups.repositories SET target_id=$2 WHERE id=$1`, first, high)
			w.exec(t, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT 'brp_zzzzzzzzzzzzzzzzzzzzzzzzzz',server_id,origin_server_id,origin_server_name,$2,node_id,'z',server_key,'z',credential_password,'ready',bound_bytes,now() FROM backups.repositories WHERE id=$1`, first, low)
			node := w.p.EnrollNode("destination").NodeID

			tx, err := w.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // rolled back below
			if _, err := tx.Exec(t.Context(), `SELECT id FROM backups.targets WHERE id=$1 FOR UPDATE`, low); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error { return step(w, tx, node) })
			}()
			paneltest.Eventually(t, 10*time.Second, "the step waits", func() bool {
				if len(done) > 0 {
					t.Fatalf("the step did not wait: %v", <-done)
				}
				return w.str(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == "1"
			})
			if free := w.str(t, `SELECT count(*)::text FROM (SELECT id FROM backups.targets WHERE id=$1 FOR UPDATE SKIP LOCKED) x`, high); free != "1" {
				t.Error("the step holds the higher target and waits for the lower one")
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, done); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A Hello and the result of a backup wait for a target that the sweep holds, so
// the sweep ends its transaction after a few visits. It still visits everything
// in one run, and nothing twice.
//
// Task: TASK-0678 AC-03
func TestSweepHoldsItsTargetsForAFewVisits(t *testing.T) {
	w := setup(t)
	repositories := algoRepositories(t, w, 120)
	for i, repository := range repositories {
		target := "bkt_" + repository[4:]
		w.exec(t, `INSERT INTO backups.targets(id,name,kind,root,gateway_url,created_at) VALUES($1,$1,'gateway_disk',$2,'https://gateway.example.test',now())`, target, w.root+"/"+strconv.Itoa(i))
		w.exec(t, `UPDATE backups.repositories SET target_id=$2 WHERE id=$1`, repository, target)
	}
	w.exec(t, `UPDATE backups.repositories SET state='ready'`)
	const visits = `SELECT count(*)||' in '||count(DISTINCT xmin::text)||', '||max(event_seq)-min(event_seq)+1||' numbers, at most '||
 (SELECT max(n) FROM (SELECT count(*) AS n FROM backups.maintenance_results WHERE operation=$1 GROUP BY xmin::text) x) FROM backups.maintenance_results WHERE operation=$1`
	number := func() (n int) {
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT nextval('backups.maintenance_event_seq')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const total = "121" // the ones above and the repository and target of the world
	for range 2 {
		before := number()
		if err := w.s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Between the two numbers are the one of the start and the visits.
		if n := number() - before - 2; n != 2*121 {
			t.Errorf("%d visits in one run, want one of each repository and each target", n)
		}
		if got, want := w.str(t, visits, "sweep_repository"), total+" in 3, "+total+" numbers, at most 50"; got != want {
			t.Errorf("visits of repositories: %s, want %s", got, want)
		}
		if got, want := w.str(t, visits, "sweep_target"), total+" in 3, "+total+" numbers, at most 50"; got != want {
			t.Errorf("visits of targets: %s, want %s", got, want)
		}
	}
}

// Results come one after another and take the only target of the panel before
// every batch of the sweep. The sweep waits for its turn and still visits
// everything in one run.
//
// Task: TASK-0678 AC-03
func TestSweepWaitsForABusyTarget(t *testing.T) {
	w := setup(t)
	algoRepositories(t, w, 120)
	w.exec(t, `UPDATE backups.repositories SET state='ready'`)
	var held pgx.Tx
	results := 0
	deps := w.s.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		switch {
		case strings.Contains(sql, "OF t SKIP LOCKED") && held == nil:
			tx, err := w.p.Pool.Begin(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			var id string
			if err := tx.QueryRow(context.Background(), `SELECT id FROM backups.targets WHERE id=$1 FOR NO KEY UPDATE SKIP LOCKED`, w.target).Scan(&id); err != nil {
				_ = tx.Rollback(context.Background()) // the sweep has it
				return
			}
			held = tx
			results++
		case strings.HasPrefix(sql, "SELECT id FROM backups.targets WHERE id=$1 FOR NO KEY UPDATE") && held != nil:
			// The sweep goes to wait for it, and the result ends.
			_ = held.Rollback(context.Background())
			held = nil
		}
	})
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if held != nil {
		_ = held.Rollback(context.Background())
	}
	if got := w.str(t, `SELECT count(*)||' in '||count(DISTINCT xmin::text) FROM backups.maintenance_results WHERE operation='sweep_repository'`); got != "121 in 3" {
		t.Errorf("visits: %s, want 121 in 3", got)
	}
	if results < 3 {
		t.Errorf("the target was taken only %d times", results)
	}
}

// The sweep gives up waiting: it is a job among others, and a panel can have
// many targets that long transactions hold.
//
// Task: TASK-0678 AC-03
func TestSweepWaitsOnlyForAWhile(t *testing.T) {
	w := setup(t)
	for i, repository := range algoRepositories(t, w, 20) {
		target := "bkt_" + repository[4:]
		w.exec(t, `INSERT INTO backups.targets(id,name,kind,root,gateway_url,created_at) VALUES($1,$1,'gateway_disk',$2,'https://gateway.example.test',now())`, target, w.root+"/"+strconv.Itoa(i))
		w.exec(t, `UPDATE backups.repositories SET target_id=$2 WHERE id=$1`, repository, target)
	}
	waits := 0
	deps := w.s.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		if strings.HasPrefix(sql, "SELECT id FROM backups.targets WHERE id=$1 FOR NO KEY UPDATE") {
			waits++
		}
	})
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT id FROM backups.targets FOR NO KEY UPDATE`); err != nil {
			return err
		}
		return s.Sweep(t.Context())
	}); err != nil {
		t.Fatal(err)
	}
	// Half a second each, two seconds in all.
	if waits == 0 || waits > 4 {
		t.Errorf("the sweep waited for %d of 21 taken targets", waits)
	}
	if got := w.str(t, `SELECT count(*)::text FROM backups.maintenance_results`); got != "0" {
		t.Errorf("%s visits of taken targets", got)
	}
}

// The sweep passes by a target that somebody keeps, and the next run makes up
// for it.
//
// Task: TASK-0678 AC-03
func TestSweepPassesATakenTargetBy(t *testing.T) {
	w := setup(t)
	taken := algoRepositories(t, w, 1)[0]
	free := ids.New(ids.BackupTarget)
	w.exec(t, `INSERT INTO backups.targets(id,name,kind,root,gateway_url,created_at) VALUES($1,'free','gateway_disk',$2,'https://gateway.example.test',now())`, free, w.root+"/free")
	w.exec(t, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 SELECT 'brp_00000000000000000000000009',origin_server_id,origin_server_name,$2,node_id,'free',server_key,'free',credential_password,'ready',bound_bytes,now() FROM backups.repositories WHERE id=$1`, taken, free)
	visited := func(repository string) string {
		return w.str(t, `SELECT count(*)::text FROM backups.maintenance_results WHERE repository_id=$1 AND operation='sweep_repository'`, repository)
	}
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT id FROM backups.targets WHERE id=$1 FOR NO KEY UPDATE`, w.target); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		return w.s.Sweep(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if a, b := visited(taken), visited("brp_00000000000000000000000009"); a != "0" || b != "1" {
		t.Errorf("%s visits on the taken target, %s on the free one", a, b)
	}
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := visited(taken); got != "1" {
		t.Errorf("%s visits in the next run", got)
	}
}
