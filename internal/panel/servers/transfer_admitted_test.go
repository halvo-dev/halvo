package servers_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// admissions admit one operation of every kind. None has a lease before its
// command is built, except the one a safety restore gets with its admission.
var admissions = map[string]func(w *repoWorld, s *backups.Service) error{
	"backup": func(w *repoWorld, s *backups.Service) error {
		_, err := s.Create(context.Background(), w.subject(), w.srv, backups.CreateInput{}, backups.CreateOptions{})
		return err
	},
	"scheduled backup": func(w *repoWorld, s *backups.Service) error {
		_, err := s.CreateScheduled(context.Background(), w.subject(), w.srv, ids.New(ids.Backup), backups.CreateInput{}, func(pgx.Tx) error { return nil })
		return err
	},
	"download": func(w *repoWorld, s *backups.Service) error {
		sess, _, err := w.p.App.Auth.Authenticate(context.Background(), secret.New(w.admin))
		if err != nil {
			return err
		}
		_, err = s.CreateDownload(auth.WithSession(context.Background(), sess), w.subject(), w.srv, w.backup)
		return err
	},
	"comparison": func(w *repoWorld, s *backups.Service) error {
		_, err := s.CreateComparison(context.Background(), w.subject(), w.srv, w.backup)
		return err
	},
	"restore": func(w *repoWorld, s *backups.Service) error {
		_, err := s.Restore(context.Background(), w.subject(), w.srv, w.backup, "replace", true)
		return err
	},
	"restore of another server": func(w *repoWorld, s *backups.Service) error {
		_, err := s.Restore(context.Background(), w.subject(), w.other, w.backup, "replace", true)
		return err
	},
}

// admittedWorld is a repoWorld with a second server on the source.
func admittedWorld(t *testing.T) *repoWorld {
	t.Helper()
	w := newRepoWorld(t)
	w.other = w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
	w.exec(`UPDATE servers.servers SET backup_limit=10`)
	w.exec(`UPDATE backups.backups SET created_at=$1`, w.p.Clock.Now().Add(-24*time.Hour)) // outside the creation throttle
	return w
}

func (w *repoWorld) transfer(s *servers.Service) error {
	_, err := s.StartTransfer(context.Background(), w.subject(), w.srv, w.input(), nil, func(servers.Transfer) ([]byte, error) { return []byte("{}"), nil })
	return err
}

// expire moves the clock past the expiry of the only operation, which is its
// own bound and not the hours a lease may run.
func (w *repoWorld) expire() {
	w.t.Helper()
	var at time.Time
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT expires_at FROM backups.operation_commands`).Scan(&at); err != nil {
		w.t.Fatal(err)
	}
	wait := at.Sub(w.p.Clock.Now())
	if wait <= 0 || wait > 20*time.Minute {
		w.t.Fatalf("the operation expires in %s", wait)
	}
	w.p.Clock.Advance(wait)
	w.src.MustHello(w.t)
	w.dst.MustHello(w.t)
}

// An operation gets its lease when its command is built, seconds after its
// admission. A transfer that starts in between would let the command go to the
// source during the stream. An operation that never runs, because its node is
// gone, holds the transfer up until it expires.
//
// Task: TASK-0652 AC-01
// Task: TASK-0652 AC-02
func TestTransferWaitsForAdmittedOperations(t *testing.T) {
	t.Parallel()
	for kind, admit := range admissions {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := admittedWorld(t)
			if err := admit(w, w.p.App.Backups); err != nil {
				t.Fatal(err)
			}
			if err := w.transfer(w.p.App.Servers); problem.CodeOf(err) != apierrors.ServerBusy {
				t.Fatalf("start with an admitted %s: %v, want server_busy", kind, err)
			}
			w.expire()
			if kind == "restore" {
				// The restore state of the server ends with the sweep.
				w.p.Clock.Advance(time.Second)
				if err := w.p.App.Backups.SweepOperations(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.transfer(w.p.App.Servers); err != nil {
				t.Fatalf("start after the %s expired: %v", kind, err)
			}
			if err := w.p.App.Backups.DeliverOperation(t.Context(), w.str(`SELECT id FROM backups.operation_commands`)); err != nil {
				t.Fatal(err)
			}
			w.wantNothingSent()
		})
	}
}

// wantNothingSent checks that no operation has a command or a lease.
func (w *repoWorld) wantNothingSent() {
	w.t.Helper()
	if n := w.n(`SELECT (SELECT count(*) FROM backups.operation_commands WHERE payload IS NOT NULL) + (SELECT count(*) FROM backups.repository_leases)`); n != 0 {
		w.t.Fatalf("%d commands or leases during the transfer", n)
	}
}

// The admission and the start of a transfer lock the server or, for a restore
// of another server, the repository, so the later one sees the earlier one.
//
// Task: TASK-0652 AC-01
func TestTransferStartVersusAdmission(t *testing.T) {
	t.Parallel()
	for kind, admit := range admissions {
		t.Run("the "+kind+" is first", func(t *testing.T) {
			t.Parallel()
			w := admittedWorld(t)
			s, ready, release := pausedBackups(t, w, "INSERT INTO backups.operation_commands")
			errAdmit, errStart := raceNodeLock(t, w.p, ready, release,
				func() error { return admit(w, s) },
				func() error { return w.transfer(w.p.App.Servers) })
			if errAdmit != nil || problem.CodeOf(errStart) != apierrors.ServerBusy {
				t.Fatalf("%s: %v, start: %v, want server_busy", kind, errAdmit, errStart)
			}
		})
		t.Run("the transfer is before the "+kind, func(t *testing.T) {
			t.Parallel()
			w := admittedWorld(t)
			s, ready, release := pausedService(t, w.p, "INSERT INTO servers.transfers ")
			errStart, errAdmit := raceNodeLock(t, w.p, ready, release,
				func() error { return w.transfer(s) },
				func() error { return admit(w, w.p.App.Backups) })
			if errStart != nil {
				t.Fatalf("start: %v", errStart)
			}
			if kind != "restore of another server" {
				if problem.CodeOf(errAdmit) != apierrors.ServerTransferring {
					t.Fatalf("%s: %v, want server_transferring", kind, errAdmit)
				}
				return
			}
			// The other server is not in transfer. Its restore is admitted
			// and settles before anything is sent.
			if errAdmit != nil {
				t.Fatal(errAdmit)
			}
			if err := w.p.App.Backups.DeliverOperation(t.Context(), w.str(`SELECT id FROM backups.operation_commands`)); err != nil {
				t.Fatal(err)
			}
			w.wantNothingSent()
			if got := w.str(`SELECT state||' '||coalesce(error_code,'') FROM backups.restores`); got != "failed backup_repository_busy" {
				t.Fatalf("restore %s", got)
			}
		})
	}
}

// The second attempt of an interrupted backup passes no admission. The first
// one can lose its lease before its result, and a transfer may start then.
//
// Task: TASK-0652 AC-01
func TestNoSecondBackupAttemptDuringATransfer(t *testing.T) {
	t.Parallel()
	w := admittedWorld(t)
	s := w.p.App.Backups
	b, err := s.Create(t.Context(), w.subject(), w.srv, backups.CreateInput{}, backups.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	attempt := w.str(`SELECT attempt_id FROM backups.operation_commands`)
	w.exec(`INSERT INTO backups.repository_leases (id, repository_id, kind, node_id, epoch, attempt_id, max_duration_seconds, command_expires_at, state, created_at, ended_at)
 VALUES ('lease', $1, 'backup', $2, 1, $3, 60, now(), 'ended', now(), now())`, w.repo, w.src.NodeID, attempt)
	w.exec(`UPDATE backups.operation_commands SET state='accepted', lease_id='lease'`)
	w.exec(`UPDATE backups.backups SET state='running' WHERE id=$1`, b.Id)
	w.begin()
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		return s.ReconcileFencedTx(t.Context(), tx, w.src.NodeID, 1, attempt)
	}); err != nil {
		t.Fatal(err)
	}
	if n := w.n(`SELECT count(*) FROM backups.operation_commands WHERE state='pending'`); n != 0 {
		t.Fatal("a second attempt waits for the source during the transfer")
	}
	if got := w.str(`SELECT state||' '||coalesce(error_code,'') FROM backups.backups WHERE id=$1`, b.Id); got != "failed backup_interrupted" {
		t.Fatalf("backup %s", got)
	}
}

// A batch refuses such a server like any other busy one: 409 server_busy, and
// no transfer of the batch starts.
//
// Task: TASK-0652 AC-03
func TestTransferBatchWithAnAdmittedOperation(t *testing.T) {
	t.Parallel()
	w := admittedWorld(t)
	if err := admissions["backup"](w, w.p.App.Backups); err != nil {
		t.Fatal(err)
	}
	batch := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin,
			Body: map[string]any{"server_ids": []string{w.other, w.srv}, "target_node_id": w.dst.NodeID,
				"allocation_strategy": map[string]any{"auto": autoAny()}}})
	}
	wantStatus(t, "batch", batch(), http.StatusConflict, "server_busy")
	if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
		t.Fatalf("%d transfers of a refused batch", n)
	}
	w.expire()
	wantStatus(t, "batch after the expiry", batch(), http.StatusAccepted, "")
}
