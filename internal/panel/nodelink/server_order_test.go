package nodelink_test

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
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
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("admin", true)
	w := &orderWorld{nodeWriteWorld: &nodeWriteWorld{p: p, d: p.EnrollNode("order"), subj: authz.Subject{UserID: root.ID, RootAdmin: true}}, other: p.EnrollNode("other")}
	w.d.MustHello(t)
	w.other.MustHello(t)
	admin := p.Login(root)
	for range 2 {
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

// Task: TASK-0641 AC-01
func TestResourceReportVersusEggUpdateLockOrder(t *testing.T) {
	t.Parallel()
	w := newOrderWorld(t)
	ready, release := make(chan struct{}), make(chan struct{})
	h := w.link(t, pauseNth("-- name: UpsertSample ", 2, ready, release))
	report := &daemonv1.ResourceReport{SampledAt: timestamppb.New(w.p.Clock.Now()), Epoch: w.d.Epoch,
		Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30}}
	for _, id := range []string{w.srvs[1], w.srvs[0]} {
		report.Servers = append(report.Servers, &daemonv1.ServerResources{ServerId: id, WindowSeconds: 30, QuotaRepairPending: true,
			DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_SCAN, CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED})
	}
	w.race(t, ready, release, func() error {
		return w.process(h, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: report}})
	}, w.updateEgg)
	if n := w.count(t, `SELECT count(*) FROM servers.servers WHERE id = ANY($1) AND quota_repair_pending`, w.srvs); n != 2 {
		t.Errorf("%d servers with the reported flag, want 2", n)
	}
}
