package servers_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// repoWorld is a transfer world whose server has a node-local repository with a
// backup, and one job of every kind of management run.
type repoWorld struct {
	*tw
	repo, backup string
	other        string // a second server on the source (admittedWorld)
	jobs         map[string]backups.JobArgs
}

func newRepoWorld(t *testing.T) *repoWorld {
	t.Helper()
	w := &repoWorld{tw: newTW(t)}
	s, ctx := w.p.App.Backups, t.Context()
	target, err := s.SaveTarget(ctx, w.subject(), "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal, IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		r, err := s.EnsureRepositoryTx(ctx, tx, w.srv)
		w.repo = r.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE backups.repositories SET state='ready' WHERE id=$1 AND target_id=$2`, w.repo, target.Id)
	insert := func(snapshot string, deletion *string) string {
		id := ids.New(ids.Backup)
		w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, deletion_state, attempt_id, created_at)
 VALUES ($1, $2, $3, 'b', 'succeeded', $4, $5, $1, now())`, id, w.repo, w.srv, strings.Repeat(snapshot, 64), deletion)
		return id
	}
	pending := "pending"
	forgotten := insert("a", &pending)
	w.backup = insert("b", nil)
	w.exec(`INSERT INTO backups.suspicious_snapshots (id, repository_id, snapshot_id, time, first_seen_at, decision) VALUES (7, $1, $2, now(), now(), 'delete')`,
		w.repo, strings.Repeat("c", 64))
	w.exec(`INSERT INTO backups.recovery_rotations (repository_id, rotation_id, state, new_key_id, old_fingerprint, new_fingerprint, new_file)
 VALUES ($1, 'rot', 'key_added', $2, '', 'f', '\x00')`, w.repo, strings.Repeat("d", 64))
	w.jobs = map[string]backups.JobArgs{
		"suspicious": {Operation: "suspicious_delete", RepositoryID: w.repo, SuspiciousID: 7, RunID: "run"},
		"forget":     {Operation: "forget_backup", CommandID: forgotten},
		"recovery":   {Operation: "recovery", RepositoryID: w.repo},
	}
	for _, op := range []string{"init", "measure", "prune", "sample", "scan", "unlock"} {
		w.jobs[op] = backups.JobArgs{Operation: op, RepositoryID: w.repo, RunID: "run"}
	}
	return w
}

func (w *repoWorld) subject() authz.Subject { return authz.Subject{UserID: w.root.ID, RootAdmin: true} }

// begin starts the transfer that takes the repository along.
func (w *repoWorld) begin() string {
	w.t.Helper()
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "take_node_local_repository": true})
	wantStatus(w.t, "start", res, http.StatusAccepted, "")
	return w.str(`SELECT id FROM servers.transfers WHERE server_id=$1`, w.srv)
}

func (w *repoWorld) post(action string) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/" + action, Cookie: w.admin})
}

// input is begin's transfer for a call of the service.
func (w *repoWorld) input() servers.TransferInput {
	return servers.TransferInput{TargetNodeID: w.dst.NodeID, Allocations: servers.AllocationSelection{Auto: &servers.AutoSelection{}}, TakeRepository: true}
}

// run works a job once. Every job of a node-local repository ends in a snooze,
// which is no failed attempt: it waits for its command, or was put off.
func (w *repoWorld) run(s *backups.Service, job string) {
	w.t.Helper()
	var snooze *river.JobSnoozeError
	if err := s.Work(context.Background(), w.jobs[job]); !errors.As(err, &snooze) {
		w.t.Fatalf("%s: %v, want a snooze", job, err)
	}
}

// wantPutOff runs the jobs: none sends a command, takes a lease or records a
// failure.
func (w *repoWorld) wantPutOff(when string, jobs ...string) {
	w.t.Helper()
	for _, job := range jobs {
		w.run(w.p.App.Backups, job)
		if n := w.n(`SELECT (SELECT count(*) FROM backups.management_commands) + (SELECT count(*) FROM backups.repository_leases)
 + (SELECT count(*) FROM backups.maintenance_results) + (SELECT count(*) FROM backups.recovery_rotations WHERE error_code IS NOT NULL)`); n != 0 {
			w.t.Fatalf("%s: %s sent a command to %s or recorded a failure", when, job, w.str(`SELECT max(node_id) FROM backups.management_commands`))
		}
	}
}

// wantRunsOn runs every job again: each sends its one command to node.
func (w *repoWorld) wantRunsOn(node string) {
	w.t.Helper()
	for _, job := range w.all() {
		w.run(w.p.App.Backups, job)
		if n := w.n(`SELECT count(*) FROM backups.management_commands`); n != 1 {
			w.t.Fatalf("%s: %d commands", job, n)
		}
		if got := w.str(`SELECT node_id FROM backups.management_commands`); got != node {
			w.t.Fatalf("%s runs on %s, want %s", job, got, node)
		}
		w.exec(`DELETE FROM backups.management_commands`)
		w.exec(`DELETE FROM backups.repository_leases`)
	}
}

func (w *repoWorld) all() []string { return slices.Sorted(maps.Keys(w.jobs)) }

// From its start to its commit a transfer moves the repository, and a change of
// the source's copy would be missing on the target. Every management run is put
// off until then and goes to the node that has the repository.
//
// Task: TASK-0647 AC-01
func TestTransferPutsOffMaintenance(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	id := w.begin()
	w.wantPutOff("pending", w.all()...)
	w.toVerified(id)
	w.wantPutOff("after the stream", w.all()...)
	w.advance(id)
	w.wantState("commit sent", id, servers.TransferCommitting)
	w.wantPutOff("until the target confirmed the commit", w.all()...)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
	w.advance(id)
	if state := w.state(id); state != servers.TransferCommitted && state != servers.TransferSourceCleaned {
		t.Fatalf("state %s", state)
	}
	w.wantRunsOn(w.dst.NodeID)
}

// released is a source's answer to CancelTransfer that ends its fence.
func released(r *daemonv1.CommandResult) {
	r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
}

// unfinished drives a new transfer to each end without a move and returns the
// state it ends in.
var unfinished = map[string]func(w *repoWorld, id string) string{
	"canceled": func(w *repoWorld, id string) string {
		res := w.post("cancel")
		wantStatus(w.t, "cancel", res, http.StatusAccepted, "")
		w.advance(id)
		w.wantState("cancel", id, servers.TransferCanceling)
		w.wantPutOff("canceling", "measure")
		w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", released)
		return servers.TransferCanceled
	},
	"failed": func(w *repoWorld, id string) string {
		w.accept(w.dst, w.cmd(id, "prepare_command_id"))
		w.advance(id)
		w.result(w.src, w.cmd(id, "out_command_id"), "not_found", nil)
		w.advance(id)
		w.wantState("failure", id, servers.TransferCanceling)
		w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", released)
		return servers.TransferFailed
	},
	"reverted": func(w *repoWorld, id string) string {
		w.toVerified(id)
		w.advance(id)
		w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
		w.advance(id)
		w.wantState("commit", id, servers.TransferCommitFailed)
		w.wantPutOff("commit failed", "measure")
		res := w.post("revert")
		wantStatus(w.t, "revert", res, http.StatusAccepted, "")
		w.advance(id)
		w.wantPutOff("reverting", "measure")
		w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
		w.advance(id)
		w.sourceReleased(id)
		return servers.TransferReverted
	},
}

// A transfer that did not take place leaves the repository and its maintenance
// on the source.
//
// Task: TASK-0647 AC-03
func TestMaintenanceAfterAnEndedTransfer(t *testing.T) {
	t.Parallel()
	for name, end := range unfinished {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRepoWorld(t)
			w.t = t
			id := w.begin()
			want := end(w, id)
			w.advance(id)
			w.wantState("the end", id, want)
			w.wantRunsOn(w.src.NodeID)
		})
	}
}

// The start of a transfer and the lease of a management run both lock the
// repository, so the later one sees the earlier one. The transfer row is read
// without a lock, so there is no new order.
//
// Task: TASK-0647 AC-02
func TestTransferStartVersusMaintenance(t *testing.T) {
	t.Parallel()
	start := func(w *repoWorld, s *servers.Service) error {
		_, err := s.StartTransfer(context.Background(), w.subject(), w.srv, w.input(), nil, func(servers.Transfer) ([]byte, error) { return []byte("{}"), nil })
		return err
	}
	t.Run("the transfer is first", func(t *testing.T) {
		t.Parallel()
		w := newRepoWorld(t)
		s, ready, release := pausedService(t, w.p, "INSERT INTO servers.transfers ")
		errStart, errJob := raceNodeLock(t, w.p, ready, release,
			func() error { return start(w, s) },
			func() error { return w.p.App.Backups.Work(context.Background(), w.jobs["prune"]) })
		var snooze *river.JobSnoozeError
		if errStart != nil || !errors.As(errJob, &snooze) {
			t.Fatalf("start: %v, prune: %v", errStart, errJob)
		}
		if n := w.n(`SELECT count(*) FROM backups.management_commands`); n != 0 {
			t.Fatal("a prune was sent during the transfer")
		}
	})
	t.Run("the management run is first", func(t *testing.T) {
		t.Parallel()
		w := newRepoWorld(t)
		s, ready, release := pausedBackups(t, w, "INSERT INTO backups.management_commands")
		errJob, errStart := raceNodeLock(t, w.p, ready, release,
			func() error { return s.Work(context.Background(), w.jobs["prune"]) },
			func() error { return start(w, w.p.App.Servers) })
		var snooze *river.JobSnoozeError
		if !errors.As(errJob, &snooze) || problem.CodeOf(errStart) != apierrors.ServerBusy {
			t.Fatalf("prune: %v, start: %v, want server_busy", errJob, errStart)
		}
		if n := w.n(`SELECT count(*) FROM servers.transfers`); n != 0 {
			t.Fatal("the transfer started during a prune")
		}
	})
}

// A job that read the repository before a commit and takes its lease after it
// does not send the command to the source.
//
// Task: TASK-0647 AC-01
func TestMaintenanceOfAMovedRepository(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	id := w.begin()
	w.toVerified(id)
	s, ready, release := pausedBackups(t, w, "FROM backups.management_commands WHERE repository_id=$1 AND effect=$2 ORDER BY")
	errJob, _ := raceNodeLock(t, w.p, ready, release,
		func() error { return s.Work(context.Background(), w.jobs["prune"]) },
		func() error {
			w.advance(id)
			w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
			w.advance(id)
			return nil
		})
	var snooze *river.JobSnoozeError
	if !errors.As(errJob, &snooze) {
		t.Fatalf("prune: %v", errJob)
	}
	if got := w.str(`SELECT max(node_id) FROM backups.management_commands`); got != "" {
		t.Fatalf("a prune was sent to %s after the repository moved to %s", got, w.dst.NodeID)
	}
	w.wantRunsOn(w.dst.NodeID)
}

// The measurement before a restore is no maintenance: a user waits for it. A
// restore of another server from the repository fails at once as busy, as it
// does during any other run in the repository.
//
// Task: TASK-0647 AC-01
func TestRestoreFromARepositoryInTransfer(t *testing.T) {
	t.Parallel()
	w := newRepoWorld(t)
	other := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25566))
	w.begin()
	r, err := w.p.App.Backups.Restore(t.Context(), w.subject(), other, w.backup, "replace", true)
	if err != nil {
		t.Fatal(err)
	}
	// Put off, not refused as busy because of the admitted restore.
	w.wantPutOff("with an admitted restore", "measure")
	if err := w.p.App.Backups.DeliverOperation(t.Context(), w.str(`SELECT id FROM backups.operation_commands WHERE operation_id=$1`, r.Id)); err != nil {
		t.Fatal(err)
	}
	if got := w.str(`SELECT state||' '||coalesce(error_code,'') FROM backups.restores WHERE id=$1`, r.Id); got != "failed backup_repository_busy" {
		t.Fatalf("restore %s", got)
	}
}

// pausedBackups is pausedService for the panel's backup service.
func pausedBackups(t *testing.T, w *repoWorld, part string) (s *backups.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Bool
	deps := w.p.App.Backups.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) && seen.CompareAndSwap(false, true) {
			close(at)
			<-open
		}
	})
	s, err := backups.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	return s, at, open
}
