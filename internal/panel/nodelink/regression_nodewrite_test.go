package nodelink_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Task: TASK-0631. A resource report took its node row FOR SHARE, wrote the
// server rows and then updated the node row. A backup create (node FOR
// SHARE, then the server row FOR UPDATE) that got the node row in between
// waited for the report's server row while the report waited for the
// create's node lock: one of them failed with 40P01. Messages that write the
// node row now take it FOR NO KEY UPDATE first (internal/panel/doc.go).

// nodeWriteWorld is a node with one ready server and a node-local backup
// target.
type nodeWriteWorld struct {
	p      *paneltest.Panel
	d      *paneltest.Daemon
	subj   authz.Subject
	server string
}

func newNodeWriteWorld(t *testing.T) *nodeWriteWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("admin", true)
	d := p.EnrollNode("nodewrite")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), d.NodeID, root.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='running',backup_limit=2 WHERE id=$1`, server); err != nil {
		t.Fatal(err)
	}
	w := &nodeWriteWorld{p: p, d: d, subj: authz.Subject{UserID: root.ID, RootAdmin: true}, server: server}
	target, err := p.App.Backups.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "local", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.App.Backups.BindTarget(t.Context(), w.subj, d.NodeID, &target.Id); err != nil {
		t.Fatal(err)
	}
	return w
}

// link is the panel's NodeLink handler, with hook called before every query
// of its transactions.
func (w *nodeWriteWorld) link(t *testing.T, hook func(sql string)) *nodelink.Handler {
	t.Helper()
	deps := w.p.App.NodeLink.Deps
	deps.Pool = w.p.TracedPool(hook)
	h, err := nodelink.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (w *nodeWriteWorld) report(h *nodelink.Handler) error {
	used := uint64(1 << 20)
	return w.process(h, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
		SampledAt: timestamppb.New(w.p.Clock.Now()), Epoch: w.d.Epoch,
		Node: &daemonv1.NodeResources{MemoryAvailableBytes: 1 << 30, DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30},
		Servers: []*daemonv1.ServerResources{{ServerId: w.server, WindowSeconds: 30, DiskUsedBytes: &used, DiskQuotaBytes: 1 << 30,
			DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_SCAN, CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED}},
	}}})
}

func (w *nodeWriteWorld) runtime(h *nodelink.Handler) error {
	return w.process(h, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: &daemonv1.NodeRuntimeReport{}}})
}

func (w *nodeWriteWorld) backupsDir(h *nodelink.Handler) error {
	return h.BackupsDir(context.Background(), w.d.NodeID, int64(w.d.Epoch), &daemonv1.BackupsDirUsage{MeasuredAt: timestamppb.New(w.p.Clock.Now())}) //nolint:gosec // epoch ≥ 1
}

func (w *nodeWriteWorld) process(h *nodelink.Handler, msg *daemonv1.ConnectRequest) error {
	_, err := h.Process(context.Background(), w.d.NodeID, int64(w.d.Epoch), msg) //nolint:gosec // epoch ≥ 1
	return err
}

func (w *nodeWriteWorld) create(s *backups.Service) error {
	_, err := s.Create(context.Background(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{})
	return err
}

// count reads one number (rows an operation must have left).
func (w *nodeWriteWorld) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pauseBefore blocks the first query containing part until release closes,
// and closes ready when it got there.
func pauseBefore(part string, ready chan<- struct{}, release <-chan struct{}) func(string) {
	var once sync.Once
	return func(sql string) {
		if strings.Contains(sql, part) {
			once.Do(func() { close(ready); <-release })
		}
	}
}

// race runs first until its pause (ready), then second until it waits for a
// lock, then releases first. Both must succeed.
func (w *nodeWriteWorld) race(t *testing.T, ready <-chan struct{}, release chan<- struct{}, first, second func() error) {
	t.Helper()
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first() }()
	paneltest.Wait(t, ready)
	go func() { secondDone <- second() }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	close(release)
	for what, done := range map[string]chan error{"first": firstDone, "second": secondDone} {
		err := paneltest.Outcome(t, done)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "40P01" {
			t.Errorf("%s transaction: deadlock detected %s: %s", what, pe.Where, pe.Detail)
		} else if err != nil {
			t.Errorf("%s transaction: %v (deadlock logged: %t)", what, err, strings.Contains(w.p.Logs.String(), "deadlock detected"))
		}
	}
}

// Task: TASK-0631 AC-01
func TestBackupCreateVersusResourceReportLockOrder(t *testing.T) {
	check := func(t *testing.T, w *nodeWriteWorld) {
		t.Helper()
		if n := w.count(t, `SELECT count(*) FROM backups.backups WHERE server_id=$1 AND state='pending'`, w.server); n != 1 {
			t.Errorf("%d pending backups, want 1", n)
		}
		if n := w.count(t, `SELECT count(*) FROM servers.resource_samples WHERE server_id=$1`, w.server); n != 1 {
			t.Errorf("%d resource samples, want 1", n)
		}
	}
	t.Run("report first", func(t *testing.T) {
		w := newNodeWriteWorld(t)
		ready, release := make(chan struct{}), make(chan struct{})
		// The report has written the server row and is about to write the
		// node row.
		h := w.link(t, pauseBefore("-- name: SetNodeMigrations ", ready, release))
		w.race(t, ready, release, func() error { return w.report(h) }, func() error { return w.create(w.p.App.Backups) })
		check(t, w)
	})
	t.Run("create first", func(t *testing.T) {
		w := newNodeWriteWorld(t)
		ready, release := make(chan struct{}), make(chan struct{})
		// The create holds the node row and is about to lock the server row.
		deps := w.p.App.Backups.Deps
		deps.Pool = w.p.TracedPool(pauseBefore("FOR UPDATE OF s", ready, release))
		s, err := backups.NewService(deps)
		if err != nil {
			t.Fatal(err)
		}
		w.race(t, ready, release, func() error { return w.create(s) }, func() error { return w.report(w.p.App.NodeLink) })
		check(t, w)
	})
}

// Two transactions of one node that both write its row serialize on the
// node row instead of both upgrading a share lock.
// Task: TASK-0631 AC-02
func TestNodeRowWritersOfOneNodeSerialize(t *testing.T) {
	for _, tc := range []struct {
		name, pause string
		run         func(*nodeWriteWorld, *nodelink.Handler) error
	}{
		{"resource report", "-- name: SetNodeMigrations ", (*nodeWriteWorld).report},
		{"node runtime", "UPDATE infra.nodes SET runtime_reported_at", (*nodeWriteWorld).runtime},
		{"backup directory usage", "UPDATE infra.nodes SET backups_dir", (*nodeWriteWorld).backupsDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newNodeWriteWorld(t)
			ready, release := make(chan struct{}), make(chan struct{})
			h := w.link(t, pauseBefore(tc.pause, ready, release))
			w.race(t, ready, release, func() error { return tc.run(w, h) }, func() error { return w.runtime(w.p.App.NodeLink) })
		})
	}
}

// A stop holds its server row and only then takes the node row FOR KEY SHARE
// (the foreign key of its command row). The report's node lock must let it
// through: FOR UPDATE there would close a node, server, node cycle.
// Task: TASK-0631 AC-02
func TestResourceReportLetsAStopQueueItsCommand(t *testing.T) {
	w := newNodeWriteWorld(t)
	ready, release := make(chan struct{}), make(chan struct{})
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(pauseBefore("-- name: InsertCommand ", ready, release))
	s, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	w.race(t, ready, release, func() error {
		_, err := s.Power(context.Background(), w.subj, w.server, servers.ActionStop)
		return err
	}, func() error { return w.report(w.p.App.NodeLink) })
	if n := w.count(t, `SELECT count(*) FROM servers.commands WHERE server_id=$1 AND action='stop'`, w.server); n != 1 {
		t.Errorf("%d stop commands, want 1", n)
	}
}
