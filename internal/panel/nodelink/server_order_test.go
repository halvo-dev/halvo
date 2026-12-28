package nodelink_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Task: TASK-0641. A Hello and a resource report reach several servers in one
// transaction, in the order the daemon lists them. The node row does not hold
// back an egg update, which locks the servers of its egg in ID order
// (internal/panel/doc.go): against it, only the order of the server rows
// counts.

// orderWorld is a node with two servers of one egg, and a second node.
type orderWorld struct {
	*nodeWriteWorld
	other *paneltest.Daemon
	// srvs is in ID order; creates are their pending create commands.
	srvs, creates []string
}

func newOrderWorld(t *testing.T) *orderWorld {
	t.Helper()
	return newServersWorld(t, 2)
}

// newServersWorld is an orderWorld with n servers.
func newServersWorld(t *testing.T, n int) *orderWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("admin", true)
	w := &orderWorld{nodeWriteWorld: &nodeWriteWorld{p: p, d: p.EnrollNode("order"), subj: authz.Subject{UserID: root.ID, RootAdmin: true}}, other: p.EnrollNode("other")}
	w.d.MustHello(t)
	w.other.MustHello(t)
	admin := p.Login(root)
	for range n {
		srv, create := p.CreateServer(admin, w.d.NodeID, root.ID)
		w.srvs, w.creates = append(w.srvs, srv), append(w.creates, create)
	}
	if !slices.IsSorted(w.srvs) {
		t.Fatalf("server IDs are not in the order of their creation: %v", w.srvs)
	}
	return w
}

// updateEgg renames the egg of the servers: the transaction locks the egg and
// then its servers in ID order.
func (w *orderWorld) updateEgg() error {
	ctx := context.Background()
	var egg string
	var version int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT DISTINCT e.id, e.version FROM eggs.eggs e JOIN servers.servers s ON s.egg_id = e.id`).Scan(&egg, &version); err != nil {
		return err
	}
	def := paneltest.EggDefinition()
	def.Name = "Renamed egg"
	_, err := w.p.App.Eggs.Update(ctx, w.subj, egg, version, def)
	return err
}

// pauseNth is pauseBefore for the nth query that contains part.
func pauseNth(part string, nth int64, ready chan<- struct{}, release <-chan struct{}) func(string) {
	var seen atomic.Int64
	return func(sql string) {
		if strings.Contains(sql, part) && seen.Add(1) == nth {
			close(ready)
			<-release
		}
	}
}

// Task: TASK-0641 AC-01
func TestHelloVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pause string // the query before the lock of the lower server
		nth   int64
		// prepare returns the Hello; it names the higher server first.
		prepare func(t *testing.T, w *orderWorld) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus)
		check   func(t *testing.T, w *orderWorld)
	}{
		{"command entries", "AND last_command_id=$2 FOR UPDATE", 2, func(_ *testing.T, w *orderWorld) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus) {
			return nil, []*daemonv1.CommandStatus{{CommandId: w.creates[1], Open: true}, {CommandId: w.creates[0], Open: true}}
		}, func(t *testing.T, w *orderWorld) {
			for _, id := range w.creates {
				if st, _ := w.p.Command(id); st != "accepted" {
					t.Errorf("command %s: %s, want accepted", id, st)
				}
			}
		}},
		// The daemon still lists the command of a server that has moved to the
		// other node.
		{"entry of a moved server", "AND last_command_id=$2 FOR UPDATE", 2, func(t *testing.T, w *orderWorld) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus) {
			if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET node_id = $2 WHERE id = $1`, w.srvs[0], w.other.NodeID); err != nil {
				t.Fatal(err)
			}
			return nil, []*daemonv1.CommandStatus{{CommandId: w.creates[1], Open: true}, {CommandId: w.creates[0], Open: true}}
		}, func(*testing.T, *orderWorld) {}},
		{"observations", "-- name: SetRuntimeState ", 2, func(_ *testing.T, w *orderWorld) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus) {
			var obs []*daemonv1.ServerObservation
			for _, id := range []string{w.srvs[1], w.srvs[0]} {
				obs = append(obs, &daemonv1.ServerObservation{ServerId: id, State: daemonv1.ServerState_SERVER_STATE_RUNNING, ObservedGeneration: 1})
			}
			return obs, nil
		}, func(t *testing.T, w *orderWorld) {
			if n := w.count(t, `SELECT count(*) FROM servers.servers WHERE id = ANY($1) AND runtime_state = 'running'`, w.srvs); n != 2 {
				t.Errorf("%d servers running, want 2", n)
			}
		}},
		// The command of a transfer cleanup reaches its server, which has moved
		// to the other node, through a foreign key.
		{"transfer cleanup", "-- name: InsertCommand ", 1, func(t *testing.T, w *orderWorld) ([]*daemonv1.ServerObservation, []*daemonv1.CommandStatus) {
			moved := w.srvs[0]
			transfer := ids.New(ids.Transfer)
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`UPDATE servers.servers SET node_id = $2 WHERE id = $1`, []any{moved, w.other.NodeID}},
				{`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,'committed',false,false,now())`, []any{transfer, moved, w.d.NodeID, w.other.NodeID}},
				{`INSERT INTO servers.transfer_cleanups(transfer_id,node_id,server_id,kind,created_at) VALUES($1,$2,$3,'pending_transfer_cleanup',now())`, []any{transfer, w.d.NodeID, moved}},
			} {
				if _, err := w.p.Pool.Exec(t.Context(), q.sql, q.args...); err != nil {
					t.Fatal(err)
				}
			}
			return nil, []*daemonv1.CommandStatus{{CommandId: w.creates[1], Open: true}}
		}, func(t *testing.T, w *orderWorld) {
			if n := w.count(t, `SELECT count(*) FROM servers.commands WHERE server_id = $1 AND node_id = $2 AND action = 'transfer_cleanup'`, w.srvs[0], w.d.NodeID); n != 1 {
				t.Errorf("%d cleanup commands, want 1", n)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newOrderWorld(t)
			obs, entries := tc.prepare(t, w)
			ready, release := make(chan struct{}), make(chan struct{})
			d := *w.d
			d.P = tracedLink(t, w.p, pauseNth(tc.pause, tc.nth, ready, release))
			w.race(t, ready, release, func() error { _, err := d.Hello(obs, entries); return err }, w.updateEgg)
			tc.check(t, w)
		})
	}
}

// The results of two transfers of a batch, in the opposite order of the batch.
// Task: TASK-0641 AC-01
func TestHelloVersusTransferBatchCancelLockOrder(t *testing.T) {
	t.Parallel()
	w := newOrderWorld(t)
	batch := ids.New(ids.TransferBatch)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO servers.transfer_batches(id,target_node_id,created_at) VALUES($1,$2,now())`, batch, w.other.NodeID)
	var entries []*daemonv1.CommandStatus
	for i, srv := range w.srvs {
		id := ids.New(ids.Transfer)
		exec(`UPDATE servers.commands SET action = 'transfer_out', transfer_id = $2 WHERE id = $1`, w.creates[i], id)
		exec(`INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,batch_id,out_command_id,state,take_node_local_repository,start_on_completion,created_at)
 VALUES($1,$2,$3,$4,$5,$6,'streaming',false,false,now())`, id, srv, w.d.NodeID, w.other.NodeID, batch, w.creates[i])
		res := paneltest.ResultMsg(w.creates[i], "")
		res.TransferOut = &daemonv1.TransferOutOutcome{Attempt: 1, DataBytes: 100}
		entries = append([]*daemonv1.CommandStatus{{CommandId: w.creates[i], Result: res}}, entries...)
	}
	ready, release := make(chan struct{}), make(chan struct{})
	d := *w.d
	d.P = tracedLink(t, w.p, pauseNth("UPDATE servers.transfers SET bytes_total=$2", 2, ready, release))
	w.race(t, ready, release, func() error { _, err := d.Hello(nil, entries); return err }, func() error {
		_, err := w.p.App.Servers.CancelBatch(context.Background(), w.subj, batch)
		return err
	})
	if n := w.count(t, `SELECT count(*) FROM servers.transfers WHERE batch_id = $1 AND state = 'canceling' AND bytes_total = 100`, batch); n != 2 {
		t.Errorf("%d canceled transfers with the reported size, want 2", n)
	}
}

// A report stores its samples and flags in one statement each; the migrations
// it lists follow one by one, in the daemon's order.
// Task: TASK-0641 AC-01
func TestResourceReportVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	w := newOrderWorld(t)
	ready, release := make(chan struct{}), make(chan struct{})
	h := w.link(t, pauseNth("-- name: SetStorageMigration ", 2, ready, release))
	report := &daemonv1.ResourceReport{SampledAt: timestamppb.New(w.p.Clock.Now()), Epoch: w.d.Epoch,
		Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30}}
	for _, id := range []string{w.srvs[1], w.srvs[0]} {
		report.Migrations = append(report.Migrations, &daemonv1.MigrationStatus{ServerId: id, Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_COPYING})
	}
	w.race(t, ready, release, func() error {
		return w.process(h, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: report}})
	}, w.updateEgg)
	if n := w.count(t, `SELECT count(*) FROM servers.servers WHERE id = ANY($1) AND storage_migration IS NOT NULL`, w.srvs); n != 2 {
		t.Errorf("%d servers with the reported migration, want 2", n)
	}
}

// fullLink is the panel with its complete NodeLink handler behind hook.
func (w *orderWorld) fullLink(t *testing.T, hook func(string)) *paneltest.Panel {
	t.Helper()
	mux := http.NewServeMux()
	w.link(t, hook).Mount(mux)
	ts := httptest.NewUnstartedServer(mux)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	cp := *w.p
	cp.URL, cp.H2C = ts.URL, ts.Client()
	return &cp
}

func (w *orderWorld) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.p.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// operation adds a backup operation that node ran for srv.
func (w *orderWorld) operation(t *testing.T, srv, node, state string) (command, attempt string) {
	t.Helper()
	target, err := w.p.App.Backups.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "target of " + node, Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	repo, now := ids.New(ids.BackupRepository), w.p.Clock.Now()
	command, attempt = ids.New(ids.Command), ids.New(ids.BackupAttempt)
	w.exec(t, `INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
 VALUES($1,$2,$2,'x',$3,$4,$1,'fixture',$1,'fixture','ready',1024,$5)`, repo, srv, target.Id, node, now)
	w.exec(t, `INSERT INTO backups.operation_commands(id,repository_id,server_id,node_id,epoch,operation,operation_id,attempt_id,state,expires_at,created_at)
 VALUES($1,$2,$3,$4,1,'compare',$5,$6,$7,$8,$8)`, command, repo, srv, node, ids.New(ids.Backup), attempt, state, now)
	return command, attempt
}

// The lower server has left the node, but a backup operation or a resource
// update of it is still open there. A Hello settles it, whatever the daemon
// lists.
// Task: TASK-0641 AC-01
func TestHelloWithOpenWorkOfAMovedServerLockOrder(t *testing.T) {
	t.Parallel()
	const lockSubject = "SELECT id FROM servers.servers WHERE id=$1 FOR UPDATE"
	state := func(t *testing.T, w *orderWorld, id, want string) {
		t.Helper()
		if n := w.count(t, `SELECT count(*) FROM backups.operation_commands WHERE id = $1 AND state = $2`, id, want); n != 1 {
			t.Errorf("operation %s is not %s", id, want)
		}
	}
	for _, tc := range []struct {
		name, pause string
		prepare     func(t *testing.T, w *orderWorld) (entries []*daemonv1.CommandStatus, second func() error, check func())
	}{
		{"backup operation versus an egg update", lockSubject, func(t *testing.T, w *orderWorld) ([]*daemonv1.CommandStatus, func() error, func()) {
			id, _ := w.operation(t, w.srvs[0], w.d.NodeID, "uncertain")
			return []*daemonv1.CommandStatus{{CommandId: id, Result: paneltest.ResultMsg(id, "backup_failed")}}, w.updateEgg,
				func() { state(t, w, id, "failed") }
		}},
		{"backup operations versus the other node", lockSubject, func(t *testing.T, w *orderWorld) ([]*daemonv1.CommandStatus, func() error, func()) {
			here, _ := w.operation(t, w.srvs[0], w.d.NodeID, "uncertain")
			there, _ := w.operation(t, w.srvs[1], w.other.NodeID, "uncertain")
			return []*daemonv1.CommandStatus{{CommandId: here, Result: paneltest.ResultMsg(here, "backup_failed")}}, func() error {
				_, err := w.other.Hello(nil, []*daemonv1.CommandStatus{{CommandId: there, Result: paneltest.ResultMsg(there, "backup_failed")}})
				return err
			}, func() { state(t, w, here, "failed"); state(t, w, there, "failed") }
		}},
		// The entry names another command than the one of its attempt.
		{"fenced attempt versus an egg update", lockSubject, func(t *testing.T, w *orderWorld) ([]*daemonv1.CommandStatus, func() error, func()) {
			id, attempt := w.operation(t, w.srvs[0], w.d.NodeID, "uncertain")
			return []*daemonv1.CommandStatus{{CommandId: ids.New(ids.Command), AttemptId: attempt, Fenced: true}}, w.updateEgg,
				func() { state(t, w, id, "failed") }
		}},
		{"uncertain resource update versus an egg update", "-- name: LockServer ", func(t *testing.T, w *orderWorld) ([]*daemonv1.CommandStatus, func() error, func()) {
			w.exec(t, `UPDATE servers.commands SET action = 'update_resources', status = 'accepted' WHERE id = $1`, w.creates[0])
			w.exec(t, `INSERT INTO servers.resource_updates(command_id,server_id,node_id,state,base_generation,new_generation,memory_mib,cpu_percent,disk_mib,unlimited_disk,unlimited_cpu,cpu_mode,jvm_mode,jvm_extra_flags,requested_at)
 VALUES($1,$2,$3,'uncertain',1,2,1024,100,2048,false,false,'shared','off','[]',now())`, w.creates[0], w.srvs[0], w.d.NodeID)
			return nil, w.updateEgg, func() {
				if n := w.count(t, `SELECT count(*) FROM servers.resource_updates WHERE command_id = $1 AND state = 'failed'`, w.creates[0]); n != 1 {
					t.Error("the update the node does not know any more has not failed")
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newOrderWorld(t)
			w.exec(t, `UPDATE servers.servers SET node_id = $2 WHERE id = $1`, w.srvs[0], w.other.NodeID)
			entries, second, check := tc.prepare(t, w)
			ready, release := make(chan struct{}), make(chan struct{})
			d := *w.d
			d.P = w.fullLink(t, pauseNth(tc.pause, 1, ready, release))
			w.race(t, ready, release, func() error { _, err := d.Hello(nil, entries); return err }, second)
			check()
		})
	}
}

// A daemon lists what it has finished for days. A server that has left the node
// and has nothing open there is not locked for such an entry, and neither is its
// transfer: a node must not hold up a server of another node (S-04).
// Task: TASK-0641 AC-01
func TestHelloLeavesAServerThatLeftAlone(t *testing.T) {
	t.Parallel()
	w := newOrderWorld(t)
	moved, transfer, out := w.srvs[0], ids.New(ids.Transfer), ids.New(ids.Command)
	w.exec(t, `UPDATE servers.servers SET node_id = $2 WHERE id = $1`, moved, w.other.NodeID)
	w.exec(t, `UPDATE servers.commands SET status = 'succeeded' WHERE id = $1`, w.creates[0])
	w.exec(t, `INSERT INTO servers.transfers(id,server_id,source_node_id,target_node_id,out_command_id,state,take_node_local_repository,start_on_completion,created_at,finished_at)
 VALUES($1,$2,$3,$4,$5,'done',false,false,now(),now())`, transfer, moved, w.d.NodeID, w.other.NodeID, out)
	w.exec(t, `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,transfer_id,expires_at,created_at)
 VALUES($1,$2,$3,'transfer_out',1,'succeeded',$4,now(),now())`, out, moved, w.d.NodeID, transfer)
	backup, attempt := w.operation(t, moved, w.d.NodeID, "succeeded")
	sent := paneltest.ResultMsg(out, "")
	sent.TransferOut = &daemonv1.TransferOutOutcome{Attempt: 1, DataBytes: 100}
	for _, tc := range []struct {
		name  string
		entry *daemonv1.CommandStatus
	}{
		{"create", &daemonv1.CommandStatus{CommandId: w.creates[0], Result: paneltest.ResultMsg(w.creates[0], "")}},
		{"transfer", &daemonv1.CommandStatus{CommandId: out, Result: sent}},
		{"backup result", &daemonv1.CommandStatus{CommandId: backup, Result: paneltest.ResultMsg(backup, "")}},
		{"backup still open", &daemonv1.CommandStatus{CommandId: backup, Open: true}},
		{"backup fenced", &daemonv1.CommandStatus{CommandId: backup, AttemptId: attempt, Fenced: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := w.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			for _, q := range []string{`SELECT id FROM servers.transfers WHERE server_id = $1 FOR UPDATE`, `SELECT id FROM servers.servers WHERE id = $1 FOR UPDATE`} {
				if _, err := tx.Exec(t.Context(), q, moved); err != nil {
					t.Fatal(err)
				}
			}
			out, done := make(chan error, 1), make(chan struct{})
			go func() { _, err := w.d.Hello(nil, []*daemonv1.CommandStatus{tc.entry}); out <- err; close(done) }()
			w.p.WaitReadyOrBlocked(t, done)
			select {
			case <-done:
			default:
				t.Error("the Hello waits for a server of another node")
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, out); err != nil {
				t.Errorf("Hello: %v", err)
			}
		})
	}
}
