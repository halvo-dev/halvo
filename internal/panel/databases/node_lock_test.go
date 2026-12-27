package databases_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	lockHostNodes = "FROM infra.nodes WHERE id=ANY($1::text[]) ORDER BY id FOR UPDATE"
	lockHostRow   = "FROM databases.hosts h WHERE h.id=$1 FOR UPDATE OF h"
)

// hooked is the world's service with hook called before each of its queries.
func (w *databaseWorld) hooked(hook func(sql string)) *databases.Service {
	w.t.Helper()
	s := *w.s
	s.Pool = w.p.TracedPool(hook)
	return &s
}

// pausedBetweenLocks is the world's service with its first transaction that
// takes both the nodes of a host and the host row held back before the second
// of the two, whichever that is, until release closes.
func (w *databaseWorld) pausedBetweenLocks() (s *databases.Service, ready <-chan struct{}, release chan<- struct{}) {
	w.t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	return w.hooked(func(sql string) {
		if (strings.Contains(sql, lockHostNodes) || strings.Contains(sql, lockHostRow)) && seen.Add(1) == 2 {
			close(at)
			<-open
		}
	}), at, open
}

// spawn runs f and returns its outcome and a channel that closes with it.
func spawn(f func() error) (<-chan error, <-chan struct{}) {
	out, done := make(chan error, 1), make(chan struct{})
	go func() { out <- f(); close(done) }()
	return out, done
}

func noDeadlock(t *testing.T, what string, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "40P01" {
		t.Errorf("%s: deadlock detected (%s): %s", what, pe.Where, pe.Detail)
	}
}

func hostOn(name string, nodes ...string) databases.HostInput {
	return databases.HostInput{Name: name, Host: "127.0.0.1", Port: 3306, AdminUser: "root", Password: secret.New("FixturePassword"), AllowPrivate: true, NodeIDs: nodes}
}

// A decommission holds the node and reaches the database hosts of its servers
// through a foreign key, FOR KEY SHARE, when it detaches their databases. A
// save of the host takes the nodes before the host row for that reason.
// Task: TASK-0632 AC-02
func TestSaveHostVersusDecommissionLockOrder(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil, w.node)
	d := w.reserve(h, "one")
	w.p.Clock.Advance(infra.OnlineWindow + time.Second)
	s, ready, release := w.pausedBetweenLocks()
	saved, _ := spawn(func() error {
		_, err := s.SaveHost(context.Background(), w.admin, h.ID, hostOn("Renamed", w.node))
		return err
	})
	paneltest.Wait(t, ready)
	decommissioned, done := spawn(func() error {
		_, err := w.p.App.Servers.DecommissionNode(context.Background(), w.admin, w.node, "database-node", true)
		return err
	})
	w.p.WaitReadyOrBlocked(t, done)
	close(release)
	errSave, errDecommission := paneltest.Outcome(t, saved), paneltest.Outcome(t, decommissioned)
	noDeadlock(t, "save", errSave)
	noDeadlock(t, "decommission", errDecommission)
	if errSave != nil || errDecommission != nil {
		t.Fatalf("save: %v, decommission: %v", errSave, errDecommission)
	}
	if n := w.count(`SELECT count(*) FROM databases.hosts WHERE id=$1 AND name='Renamed'`, h.ID); n != 1 {
		t.Error("the save is lost")
	}
	if n := w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND server_id IS NULL AND orphaned_at IS NOT NULL`, d.ID); n != 1 {
		t.Error("the database of the purged server is not detached")
	}
}

// Three transactions: a deletion of a host, a new database, which holds its
// server and then reaches the host through its foreign key, and a forced
// deletion of that server, which holds the node and waits for the server.
// Task: TASK-0632 AC-02
func TestDeleteHostVersusDatabaseCreateLockOrder(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil, w.node)
	waiting := func() int {
		return w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`)
	}
	s, ready, release := w.pausedBetweenLocks()
	hostDeleted, _ := spawn(func() error { return s.DeleteHost(context.Background(), w.admin, h.ID) })
	paneltest.Wait(t, ready)
	created, createDone := spawn(func() error {
		_, err := w.s.CreateDatabase(context.Background(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: "one", MaxConnections: 7}, true)
		return err
	})
	w.p.WaitReadyOrBlocked(t, createDone)
	before := waiting()
	serverDeleted, _ := spawn(func() error {
		_, err := w.p.App.Servers.DeleteServer(context.Background(), w.admin, w.server, true, nil, func(string) ([]byte, error) { return []byte("{}"), nil })
		return err
	})
	paneltest.Eventually(t, 10*time.Second, "the forced deletion to wait", func() bool { return waiting() > before })
	close(release)
	errHost, errCreate, errServer := paneltest.Outcome(t, hostDeleted), paneltest.Outcome(t, created), paneltest.Outcome(t, serverDeleted)
	noDeadlock(t, "host deletion", errHost)
	noDeadlock(t, "database create", errCreate)
	noDeadlock(t, "forced server deletion", errServer)
	if errCreate != nil || errServer != nil {
		t.Errorf("database create: %v, forced server deletion: %v", errCreate, errServer)
	}
	// The host deletion decides under the host row, after the create.
	if problem.CodeOf(errHost) != apierrors.DatabaseHostInUse {
		t.Errorf("host deletion: %v, want %s", errHost, apierrors.DatabaseHostInUse)
	}
}

// A host deletion finds the nodes to lock before it holds the host. A save
// that commits in between makes it start again with the new nodes, and after
// three of them it gives up with the answer of an update.
// Task: TASK-0632 AC-02
func TestDeleteHostStartsAgainAfterASave(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saves int64
		want  apierrors.Code
	}{{"one save", 1, ""}, {"a save every time", 3, apierrors.DatabaseHostInUse}} {
		t.Run(tc.name, func(t *testing.T) {
			w := databaseSetup(t)
			second := w.p.EnrollNode("second-node").NodeID
			h := w.fakeHost(nil, w.node)
			w.s.SettingsChanged = nil
			var seen atomic.Int64
			var failed error
			s := w.hooked(func(sql string) {
				if !strings.Contains(sql, lockHostNodes) || seen.Add(1) > tc.saves {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if _, err := w.s.SaveHost(ctx, w.admin, h.ID, hostOn("Moved", second)); err != nil {
					failed = err
				}
			})
			var notified []string
			s.SettingsChanged = func(_ context.Context, nodes []string) { notified = nodes }
			err := s.DeleteHost(t.Context(), w.admin, h.ID)
			if failed != nil {
				t.Fatalf("save: %v", failed)
			}
			if tc.want != "" {
				if problem.CodeOf(err) != tc.want {
					t.Errorf("host deletion: %v, want %s", err, tc.want)
				}
				if n := w.count(`SELECT count(*) FROM databases.hosts WHERE id=$1`, h.ID); n != 1 {
					t.Error("the host is gone")
				}
				if seen.Load() != tc.saves || notified != nil {
					t.Errorf("%d attempts, notified %v; want %d attempts and no notification", seen.Load(), notified, tc.saves)
				}
				return
			}
			if err != nil {
				t.Fatalf("host deletion: %v", err)
			}
			if !slices.Equal(notified, []string{second}) {
				t.Errorf("notified nodes %v, want the node of the save, %s", notified, second)
			}
			if n := w.count(`SELECT count(*) FROM databases.hosts WHERE id=$1`, h.ID); n != 0 {
				t.Error("the host is still there")
			}
		})
	}
}
