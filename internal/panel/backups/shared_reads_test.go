package backups_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// readWorld has a succeeded backup in a repository on the node itself. The jobs
// that follow every backup, scan and measure, run as commands of the node there.
type readWorld struct {
	*digestWorld
	repo string
}

func newReadWorld(t *testing.T) *readWorld {
	t.Helper()
	w := &readWorld{digestWorld: &digestWorld{newExportWorld(t)}}
	w.local(t)
	w.repo = w.str(t, `SELECT repository_id FROM backups.backups WHERE id=$1`, w.backup.Id)
	return w
}

// read starts a scan or a measurement and returns its command, which the node
// has started.
func (w *readWorld) read(t *testing.T, op, run string) string {
	t.Helper()
	if err := w.job(op, run)(); err == nil {
		t.Fatalf("%s finished without the node", op)
	}
	command := w.pendingCommand(t)
	if command == "" {
		t.Fatalf("the node is not asked for the %s", op)
	}
	w.commandEvent(t, command, leaseStarted)
	return command
}

func (w *readWorld) job(op, run string) func() error {
	return func() error {
		return w.s.Work(context.Background(), backups.JobArgs{Operation: op, RepositoryID: w.repo, RunID: run})
	}
}

func (w *readWorld) pendingCommand(t *testing.T) string {
	t.Helper()
	return w.str(t, `SELECT coalesce(max(command_id),'') FROM backups.management_commands WHERE repository_id=$1 AND state='pending'`, w.repo)
}

func (w *readWorld) commandEvent(t *testing.T, command string, kind daemonv1.LeaseEventKind) {
	t.Helper()
	e := &daemonv1.LeaseEvent{RepositoryId: w.repo, AttemptId: command, Epoch: 1, Kind: kind, At: timestamppb.New(w.p.Clock.Now()), ProcessEnded: kind != leaseStarted}
	if kind == leaseStarted {
		var expires time.Time
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT expires_at FROM backups.management_commands WHERE command_id=$1`, command).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		e.Deadline = timestamppb.New(expires)
	}
	w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: e}})
}

// answer is the successful result of a read.
func (w *readWorld) answer(t *testing.T, command string, list ...*daemonv1.SnapshotInfo) {
	t.Helper()
	res := &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED,
		Management: &daemonv1.ManagementOutcome{RawBytes: 1, BackendBytes: 2, RestoreSizeBytes: 3}, Snapshots: &daemonv1.SnapshotList{Snapshots: list}}
	if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
		t.Fatal(found, err)
	}
}

func (w *readWorld) leaseOpen(t *testing.T, attempt string) bool {
	t.Helper()
	return w.openLeases(t, attempt) == "1"
}

// reads are the jobs that only read the repository of a node.
var reads = []string{"scan", "measure"}

// Right after a backup is succeeded the panel scans and measures its
// repository. The download of the backup does not wait for that, and neither
// does its restore.
//
// Task: TASK-0774 AC-01
func TestDownloadAndRestoreBesideAReadOfTheNode(t *testing.T) {
	for _, op := range reads {
		t.Run(op, func(t *testing.T) {
			w := newReadWorld(t)
			command := w.read(t, op, "run")

			download := w.create(t)
			prepare := w.deliver(t, download)
			if prepare.GetPrepareBackupDownload() == nil {
				t.Fatalf("sent %v", prepare)
			}
			w.lease(t, prepare, leaseStarted)
			if !w.leaseOpen(t, command) || !w.leaseOpen(t, download) {
				t.Fatal("the download and the read do not run beside each other")
			}

			restore := w.restore(t, w.backup.Id)
			w.wantRestored(t, restore)
			if !w.leaseOpen(t, command) || !w.leaseOpen(t, download) || !w.leaseOpen(t, restore) {
				t.Fatal("the restore does not run beside the download and the read")
			}

			w.answer(t, command)
			if err := w.job(op, "run")(); err != nil {
				t.Fatalf("the %s did not finish beside them: %v", op, err)
			}
		})
	}
}

// A new backup is admitted beside a read, too. Its node runs the two one after
// the other.
//
// Task: TASK-0774 AC-01
func TestBackupBesideAReadOfTheNode(t *testing.T) {
	for _, op := range reads {
		t.Run(op, func(t *testing.T) {
			w := newReadWorld(t)
			command := w.read(t, op, "run")
			b := w.createBackup(t, false)
			if w.deliverBackup(t, b).GetBackupServer() == nil || !w.leaseOpen(t, command) {
				t.Fatal("the backup waits for the read")
			}
		})
	}
}

// A read gives way: it does not start before a user's operation that has been
// admitted, and not beside a backup, a restore or another read, which the node
// would finish first while its few minutes run out.
//
// Task: TASK-0774 AC-01
func TestReadOfTheNodeGivesWay(t *testing.T) {
	refused := func(t *testing.T, w *readWorld, when string) {
		t.Helper()
		for _, op := range reads {
			if err := w.job(op, "late")(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
				t.Errorf("%s %s: %v", op, when, err)
			}
		}
		if command := w.pendingCommand(t); command != "" {
			t.Fatalf("%s: the node is asked", when)
		}
	}
	t.Run("backup", func(t *testing.T) {
		w := newReadWorld(t)
		b := w.createBackup(t, false)
		refused(t, w, "before an admitted backup")
		cmd := w.deliverBackup(t, b)
		refused(t, w, "beside a backup")
		w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id) WHERE id=$1`, w.backup.Id)
		w.succeedBackup(t, b, cmd, false)
		w.read(t, "scan", "after")
	})
	t.Run("restore", func(t *testing.T) {
		w := newReadWorld(t)
		restore := w.restore(t, w.backup.Id)
		refused(t, w, "before an admitted restore")
		w.wantRestored(t, restore)
		refused(t, w, "beside a restore")
	})
	t.Run("another read", func(t *testing.T) {
		w := newReadWorld(t)
		command := w.read(t, "measure", "first")
		if err := w.job("scan", "late")(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("a scan beside a measurement: %v", err)
		}
		w.answer(t, command)
		w.read(t, "scan", "late")
	})
	t.Run("download", func(t *testing.T) {
		w := newReadWorld(t)
		download := w.create(t)
		refused(t, w, "before an admitted download")
		w.lease(t, w.deliver(t, download), leaseStarted)
		w.read(t, "measure", "beside")
	})
}

// A restore that first made a backup has its lease from the start. It does not
// wait for itself when the node measures its size.
//
// Task: TASK-0774 AC-01
func TestSafetyRestoreInTheRepositoryOfTheNode(t *testing.T) {
	w := newReadWorld(t)
	w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id) WHERE id=$1`, w.backup.Id)
	both, err := w.s.RestoreWithSafetyBackup(t.Context(), w.subj, w.server, w.backup.Id, "replace", false)
	if err != nil {
		t.Fatal(err)
	}
	w.succeedBackup(t, both.PreBackup, w.deliverBackup(t, both.PreBackup), false)
	w.wantRestored(t, both.Restore.Id)
}

// The build of a digest and a read of the node, which nobody waits for, run one
// after the other, so that a restore can stop the build. A build that runs beside
// the download of a user is not stopped, and the restore goes beside both.
//
// Task: TASK-0774 AC-01
func TestDigestBuildAndReadsOfTheNode(t *testing.T) {
	w := &readWorld{digestWorld: newDigestWorld(t)}
	w.local(t)
	backup := w.succeed(t)
	w.repo = w.str(t, `SELECT repository_id FROM backups.backups WHERE id=$1`, backup)

	command := w.read(t, "measure", "first")
	w.sweep(t)
	w.wantBuild(t, "beside a measurement", backup, "waiting 0")
	w.answer(t, command)

	w.p.Clock.Advance(5 * time.Minute) // the build was put off
	w.started(t, backup)
	for _, op := range reads {
		if err := w.job(op, "beside")(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("%s beside a build: %v", op, err)
		}
	}
	if drops := w.drops(t); len(drops) != 0 {
		t.Fatal("routine work stopped the build")
	}

	w.lease(t, w.deliver(t, w.create(t)), leaseStarted)
	w.wantRestored(t, w.restore(t, backup))
	w.wantBuild(t, "beside a download and a restore", backup, "running 1")
}

// Work that changes the repository waits for a read, also for one whose node or
// panel is gone: only its end, or its deadline with the allowance for the
// clocks, lets it start.
//
// Task: TASK-0774 AC-02
func TestChangesWaitForAReadOfTheNode(t *testing.T) {
	for _, op := range reads {
		t.Run(op, func(t *testing.T) {
			w := newReadWorld(t)
			w.exec(t, `INSERT INTO backups.suspicious_snapshots(id,repository_id,snapshot_id,time,first_seen_at,decision) VALUES(7,$1,$2,now(),now(),'delete')`, w.repo, strings.Repeat("c", 64))
			command := w.read(t, op, "run")
			commands := w.str(t, `SELECT count(*)::text FROM backups.management_commands`)
			// A panel that starts again knows the read from the database.
			fresh, err := backups.NewService(w.s.Deps)
			if err != nil {
				t.Fatal(err)
			}
			work := func(args backups.JobArgs) func() error {
				return func() error { return fresh.Work(t.Context(), args) }
			}
			waits := func(when string) {
				t.Helper()
				w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1`, w.backup.Id)
				for name, run := range map[string]func() error{
					"prune":              work(backups.JobArgs{Operation: "prune", RepositoryID: w.repo, RunID: "x"}),
					"unlock":             work(backups.JobArgs{Operation: "unlock", RepositoryID: w.repo, RunID: "x"}),
					"sample":             work(backups.JobArgs{Operation: "sample", RepositoryID: w.repo, RunID: "x"}),
					"forget":             work(backups.JobArgs{Operation: "forget_backup", CommandID: w.backup.Id}),
					"suspicious":         work(backups.JobArgs{Operation: "suspicious_delete", RepositoryID: w.repo, SuspiciousID: 7, RunID: "x"}),
					"credential":         func() error { return fresh.RotateCredential(t.Context(), w.subj, w.repo) },
					"the next exclusive": func() error { return w.holdRepositoryLease(t.Context(), w.repo) },
					"delete all": func() error {
						w.exec(t, `UPDATE backups.backups SET deletion_state=NULL WHERE id=$1`, w.backup.Id)
						return fresh.DeleteAll(t.Context(), w.subj, w.server)
					},
				} {
					w.exec(t, `UPDATE backups.backups SET deletion_state='pending' WHERE id=$1 AND $2='forget'`, w.backup.Id, name)
					if err := run(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
						t.Errorf("%s %s: %v", name, when, err)
					}
				}
				w.exec(t, `UPDATE backups.backups SET deletion_state=NULL WHERE id=$1`, w.backup.Id)
				if err := w.admitTransfer(t); problem.CodeOf(err) != apierrors.ServerBusy {
					t.Errorf("transfer %s: %v", when, err)
				}
				if n := w.str(t, `SELECT count(*)::text FROM backups.management_commands`); n != commands {
					t.Fatalf("%s: %s commands, want %s", when, n, commands)
				}
			}
			waits("beside the read")
			w.p.Clock.Advance(backups.ExclusiveDuration("measure") + backups.ClockAllowance - time.Second)
			waits("before the deadline is proven")
			w.p.Clock.Advance(2 * time.Second)
			if err := w.holdRepositoryLease(t.Context(), w.repo); err != nil {
				t.Fatalf("after the deadline: %v", err)
			}
			if !w.leaseOpen(t, command) {
				t.Error("nobody reported the end of the read")
			}
		})
	}
	t.Run("the end", func(t *testing.T) {
		for name, end := range map[string]func(*testing.T, *readWorld, string){
			"reported": func(t *testing.T, w *readWorld, command string) { w.commandEvent(t, command, leaseEnded) },
			"result":   func(t *testing.T, w *readWorld, command string) { w.answer(t, command) },
			"fenced": func(t *testing.T, w *readWorld, command string) {
				if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
					return w.s.FenceAttemptTx(t.Context(), tx, w.node, 1, command, command)
				}); err != nil {
					t.Fatal(err)
				}
			},
		} {
			w := newReadWorld(t)
			command := w.read(t, "measure", "run")
			end(t, w, command)
			if err := w.holdRepositoryLease(t.Context(), w.repo); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

func (w *readWorld) admitTransfer(t *testing.T) error {
	t.Helper()
	return db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.s.TransferAdmissionTx(t.Context(), tx, w.server, w.node, true)
		return err
	})
}

// No read starts while something changes the repository.
//
// Task: TASK-0774 AC-02
func TestNoReadOfTheNodeBesideAChange(t *testing.T) {
	w := newReadWorld(t)
	if err := w.job("prune", "run")(); err == nil {
		t.Fatal("the prune finished without the node")
	}
	w.commandEvent(t, w.pendingCommand(t), leaseStarted)
	for _, op := range reads {
		if err := w.job(op, "run")(); problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Errorf("%s: %v", op, err)
		}
	}
	if _, err := w.s.CreateDownload(t.Context(), w.subj, w.server, w.backup.Id); err == nil {
		t.Error("a download started beside a prune")
	}
}

// Reads, downloads and changes ask for the repository at the same time, again
// and again. A change never has it together with anything else.
//
// Task: TASK-0774 AC-02
func TestReadsAndChangesRace(t *testing.T) {
	w := newReadWorld(t)
	type start struct {
		name string
		run  func() error
	}
	download := func() error {
		return db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
			_, err := w.s.AcquireLeaseTx(context.Background(), tx, backups.Lease{RepositoryID: w.repo, NodeID: w.node, Epoch: 1, Kind: "download",
				AttemptID: ids.New(ids.BackupDownload), Duration: time.Hour, CommandExpiresAt: w.p.Clock.Now()})
			return err
		})
	}
	shared, changed := 0, 0
	for round := range 30 {
		run := "r" + strings.Repeat("x", round)
		starts := []start{{"scan", w.job("scan", run)}, {"prune", w.job("prune", run)}, {"measure", w.job("measure", run)}, {"unlock", w.job("unlock", run)}}
		// A download asks with fewer queries and would win every round.
		if round%3 == 0 {
			starts = append(starts, start{"download", download})
		}
		begin := make(chan struct{})
		var all sync.WaitGroup
		for i := range starts {
			s := starts[(i+round)%len(starts)]
			all.Go(func() {
				<-begin
				_ = s.run()
			})
		}
		close(begin)
		all.Wait()
		got := w.str(t, `SELECT count(*) FILTER(WHERE kind IN ('management','exclusive'))||' '||count(*) FILTER(WHERE kind NOT IN ('management','exclusive')) FROM backups.repository_leases WHERE repository_id=$1 AND ended_at IS NULL`, w.repo)
		switch {
		case got == "1 0":
			changed++
		case strings.HasPrefix(got, "0 ") && got != "0 0":
			shared++
		default:
			t.Fatalf("round %d: %s changes and reads hold the repository", round, got)
		}
		w.exec(t, `UPDATE backups.repository_leases SET state='ended',ended_at=now() WHERE ended_at IS NULL`)
		w.exec(t, `UPDATE backups.management_commands SET state='succeeded' WHERE state='pending'`)
	}
	t.Logf("%d rounds for the reads, %d for a change", shared, changed)
}

// A scan can see the snapshot of a backup before the panel has the receipt of
// that backup. The snapshot names the attempt that is still open, so it is not
// suspicious. It is once the attempt failed, and so is the snapshot of any
// other attempt.
//
// Task: TASK-0774 AC-03
func TestScanBesideANewBackup(t *testing.T) {
	const other = "bat_00000000000000000000000000"
	at := func(w *readWorld) string { return w.p.Clock.Now().UTC().Format(time.RFC3339) }
	// scan lists the two snapshots, in both kinds of repository.
	for name, kind := range map[string]struct {
		prepare func(*testing.T, *readWorld) func(*testing.T, *readWorld, map[string]string)
	}{
		"node": {func(t *testing.T, w *readWorld) func(*testing.T, *readWorld, map[string]string) {
			command := w.read(t, "scan", "run")
			return func(t *testing.T, w *readWorld, tags map[string]string) {
				var list []*daemonv1.SnapshotInfo
				for id, tag := range tags {
					list = append(list, &daemonv1.SnapshotInfo{Id: id, Time: timestamppb.New(w.p.Clock.Now()), Tags: []string{tag}})
				}
				if command == "" {
					command = w.read(t, "scan", "run")
				}
				w.answer(t, command, list...)
				command = ""
				if err := w.scan(t, w.repo, "run"); err != nil {
					t.Fatal(err)
				}
				w.exec(t, `DELETE FROM backups.management_commands WHERE effect LIKE 'scan/%'`)
			}
		}},
		"gateway": {func(t *testing.T, w *readWorld) func(*testing.T, *readWorld, map[string]string) {
			w.exec(t, `UPDATE backups.targets SET kind='gateway_disk',root=$2,gateway_url='https://gateway.example' WHERE id=$1`, w.target, t.TempDir())
			return func(t *testing.T, w *readWorld, tags map[string]string) {
				for id, tag := range tags {
					w.runner.snapshots[id] = backups.Snapshot{ID: id, Tree: digestTree, Time: w.p.Clock.Now(), Tags: []string{tag}}
				}
				if err := w.s.ScanSnapshots(t.Context(), w.repo); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newReadWorld(t)
			scan := kind.prepare(t, w)
			b := w.createBackup(t, false)
			cmd := w.deliverBackup(t, b)
			attempt := cmd.GetBackupServer().GetAttemptId()
			tags := map[string]string{taggedSnapshot: "halvo:attempt=" + attempt, attemptSnapshot: "halvo:attempt=" + other}
			late := "halvo:attempt=" + other + "|" + other + "|" + at(w)
			scan(t, w, tags)
			w.wantEvidence(t, w.repo, map[string]string{attemptSnapshot: late})

			w.result(t, cmd.GetCommandId(), "backup_failed")
			scan(t, w, tags)
			w.wantEvidence(t, w.repo, map[string]string{attemptSnapshot: late, taggedSnapshot: "halvo:attempt=" + attempt + "|" + attempt + "|" + at(w)})
		})
	}
}

// A scan that still runs has met the snapshot of an open attempt when the
// attempt ends. The scan after the attempt is a duplicate of the running one, so
// River drops it. The snapshot of a failed attempt is listed all the same, also
// from a page that no later scan reads again, and that of a good one never is.
//
// Task: TASK-0774 AC-03
func TestAttemptEndsDuringAScan(t *testing.T) {
	for _, kind := range []string{"node", "node, more pages", "gateway"} {
		for name, outcome := range map[string]string{"failed": "backup_failed", "succeeded": ""} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				w := newReadWorld(t)
				w.exec(t, `UPDATE backups.backups SET snapshot_id=md5(id)||md5(id) WHERE id=$1`, w.backup.Id)
				if kind == "gateway" {
					w.exec(t, `UPDATE backups.targets SET kind='gateway_disk',root=$2,gateway_url='https://gateway.example' WHERE id=$1`, w.target, t.TempDir())
				}
				w.exec(t, `UPDATE river_job SET state='completed',finalized_at=now()`)
				b := w.createBackup(t, false)
				cmd := w.deliverBackup(t, b)
				attempt := cmd.GetBackupServer().GetAttemptId()
				tags := []string{"halvo:attempt=" + attempt}
				snapshot := strings.Repeat("a", 64) // what succeedBackup reports
				at := w.p.Clock.Now()

				// River has the job as running until Work returned.
				if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error { return w.s.AfterBackupTx(t.Context(), tx, w.repo) }); err != nil {
					t.Fatal(err)
				}
				w.exec(t, `UPDATE river_job SET state='running',attempted_at=now(),attempt=1 WHERE args->>'operation'='scan' AND state='available'`)
				if kind == "gateway" {
					w.runner.snapshots[snapshot] = backups.Snapshot{ID: snapshot, Tree: digestTree, Time: at, Tags: tags}
					if err := w.s.ScanSnapshots(t.Context(), w.repo); err != nil {
						t.Fatal(err)
					}
				} else {
					// The node reported the end of the process; its result follows.
					w.event(t, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{LeaseId: cmd.GetBackupServer().GetLease().GetLeaseId(), RepositoryId: w.repo, AttemptId: attempt, Epoch: 1, Kind: leaseEnded, At: timestamppb.New(at), ProcessEnded: true}}})
					command := w.read(t, "scan", "run")
					list := &daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: snapshot, Time: timestamppb.New(at), Tags: tags}}}
					if kind != "node" {
						list.Truncated, list.NextCursor = true, snapshot
					}
					if _, err := w.applyListing(t, w.node, 1, &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Snapshots: list}); err != nil {
						t.Fatal(err)
					}
					if err := w.scan(t, w.repo, "run"); (err != nil) != list.Truncated {
						t.Fatal(err)
					}
				}
				w.wantEvidence(t, w.repo, map[string]string{})

				// An uncertain attempt may still end well, so nothing is decided.
				w.exec(t, `UPDATE backups.backups SET state='uncertain' WHERE id=$1`, b.Id)
				left := w.leftScans(t)
				w.wantEvidence(t, w.repo, map[string]string{})

				want := map[string]string{}
				if outcome == "" {
					w.succeedBackup(t, b, cmd, false)
				} else {
					w.result(t, cmd.GetCommandId(), outcome)
					want[snapshot] = tags[0] + "|" + attempt + "|" + at.UTC().Format(time.RFC3339)
				}
				if again := w.leftScans(t); left != 1 || again != 0 {
					t.Errorf("%d jobs wait for the attempt and %d after it, want 1 and 0", left, again)
				}
				w.wantEvidence(t, w.repo, want)
			})
		}
	}
}

// leftScans runs what is left to do for the snapshots of the repository, beside
// the scan that runs already, and returns how many jobs wait for a later time.
func (w *readWorld) leftScans(t *testing.T) (waiting int) {
	t.Helper()
	rows, err := w.p.Pool.Query(t.Context(), `SELECT args FROM river_job WHERE args->>'operation' LIKE 'scan%' AND args->>'repository_id'=$1 AND state='available'`, w.repo)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowTo[backups.JobArgs])
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range jobs {
		err := w.s.Work(t.Context(), args)
		var snooze *river.JobSnoozeError
		switch {
		case errors.As(err, &snooze):
			if snooze.Duration < time.Minute {
				t.Errorf("the job asks again after %s", snooze.Duration)
			}
			waiting++
		case err != nil:
			t.Fatal(err)
		default:
			w.exec(t, `UPDATE river_job SET state='completed',finalized_at=now() WHERE state='available' AND args->>'operation'=$1 AND coalesce(args->>'command_id','')=$2`, args.Operation, args.CommandID)
		}
	}
	return waiting
}
