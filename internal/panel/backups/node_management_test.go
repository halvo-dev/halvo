package backups_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

func nodeRepository(t *testing.T, w *world) backups.Repository {
	t.Helper()
	target, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target.Id); err != nil {
		t.Fatal(err)
	}
	return w.repository(t)
}

func TestImplicitManagementDeadlineAndOperationAck(t *testing.T) {
	w := setup(t)
	// Exercise the precision of a real Go clock, beyond PostgreSQL microseconds.
	w.p.Clock.Advance(123456789 * time.Nanosecond)
	r := nodeRepository(t, w)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err == nil {
		t.Fatal("init completed before node result")
	}
	var command, lease string
	var expiry time.Time
	var payload []byte
	if err := w.p.Pool.QueryRow(ctx, `SELECT command_id,lease_id,expires_at,payload FROM backups.management_commands WHERE repository_id=$1`, r.ID).Scan(&command, &lease, &expiry, &payload); err != nil {
		t.Fatal(err)
	}
	if !expiry.Equal(w.p.Clock.Now().Add(10*time.Minute).Truncate(time.Microsecond)) || len(payload) == 0 {
		t.Fatal("missing immutable management deadline/envelope")
	}
	plain, err := keys.Open(w.s.Master, "management/"+command, payload)
	if err != nil {
		t.Fatal(err)
	}
	var envelope daemonv1.Command
	if err := proto.Unmarshal(plain.RevealBytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.GetExpiresAt().AsTime().Equal(expiry) {
		t.Fatal("wire and stored management deadlines differ")
	}
	if err := w.s.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("exclusive admitted during implicit lease")
	}
	event := func(seq uint64, kind daemonv1.LeaseEventKind, ended bool) *daemonv1.OperationEvent {
		// A daemon with an older in-flight envelope can still echo nanoseconds.
		return &daemonv1.OperationEvent{Seq: seq, Epoch: 1, Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{RepositoryId: r.ID, AttemptId: command, Epoch: 1, Kind: kind, Deadline: timestamppb.New(expiry.Add(789 * time.Nanosecond)), At: timestamppb.New(w.p.Clock.Now()), ProcessEnded: ended}}}
	}
	ack, err := w.p.App.NodeLink.ProcessOperation(ctx, w.node, 1, event(1, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, false))
	if err != nil || ack.GetSeq() != 1 {
		t.Fatalf("start ack %v %v", ack, err)
	}
	var stateSeq int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT seq FROM nodelink.event_cursors WHERE node_id=$1`, w.node).Scan(&stateSeq); err != nil || stateSeq != 0 {
		t.Fatal("operation ack shared state sequence")
	}
	ack, err = w.p.App.NodeLink.ProcessOperation(ctx, w.node, 1, event(3, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED, false))
	if err != nil || ack.GetSeq() != 1 {
		t.Fatal("gap was acknowledged")
	}
	w.p.Clock.Advance(10 * time.Minute)
	if err := w.s.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("deadline alone released implicit lease before allowance")
	}
	ack, err = w.p.App.NodeLink.ProcessOperation(ctx, w.node, 1, event(2, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE, true))
	if err != nil || ack.GetSeq() != 2 {
		t.Fatalf("kill ack %v %v", ack, err)
	}
	if err := w.s.RotateCredential(ctx, w.subj, r.ID); err != nil {
		t.Fatal(err)
	}
	var ended *time.Time
	if err := w.p.Pool.QueryRow(ctx, `SELECT ended_at FROM backups.repository_leases WHERE id=$1`, lease).Scan(&ended); err != nil || ended == nil {
		t.Fatal("kill proof not persisted")
	}
	ack, err = w.p.App.NodeLink.ProcessOperation(ctx, w.node, 1, event(1, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, false))
	if err != nil || ack.GetSeq() != 2 {
		t.Fatal("duplicate event changed ack prefix")
	}
}

func TestNodeManagementResultBoundToNodeAndEpoch(t *testing.T) {
	w := setup(t)
	r := nodeRepository(t, w)
	ctx := t.Context()
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err == nil {
		t.Fatal("init completed before result")
	}
	var command string
	if err := w.p.Pool.QueryRow(ctx, `SELECT command_id FROM backups.management_commands WHERE repository_id=$1`, r.ID).Scan(&command); err != nil {
		t.Fatal(err)
	}
	res := &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Management: &daemonv1.ManagementOutcome{ServerKeyId: strings.Repeat("a", 64)}}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		found, err := w.s.ApplyManagementResultTx(ctx, tx, w.node, 2, res)
		if found {
			t.Error("old command accepted by another epoch")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	r, err := w.s.Repository(ctx, nil, r.ID)
	if err != nil || r.State != "ready" {
		t.Fatal("node init result did not initialize repository")
	}
	// A lost result keeps a new command's lease durable across a service restart.
	err = w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID, RunID: "lost-result"})
	if err == nil {
		t.Fatal("prune completed without result")
	}
	fresh, err := backups.NewService(w.s.Deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.RotateCredential(ctx, w.subj, r.ID); err == nil {
		t.Fatal("lost result released lease on restart")
	}
	w.p.Clock.Advance(6*time.Hour + backups.ClockAllowance + time.Microsecond)
	if err := fresh.RotateCredential(context.Background(), w.subj, r.ID); err != nil {
		t.Fatal(err)
	}
}

// An invalid result of a management command settles the command as failed and
// ends its lease. It costs neither the message of the node nor the entries next
// to it, and the panel may try the effect again.
//
// Task: TASK-0661
func TestInvalidManagementResultFailsItsCommand(t *testing.T) {
	hash := strings.Repeat("a", 64)
	snapshots := func(list *daemonv1.SnapshotList) func(*daemonv1.CommandResult) {
		return func(res *daemonv1.CommandResult) { res.Snapshots = list }
	}
	tagged := func(tag string) func(*daemonv1.CommandResult) {
		return snapshots(&daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: hash}, {Id: hash, Tags: []string{"halvo", tag}}}})
	}
	for _, tc := range []struct {
		name, field string
		result      func(*daemonv1.CommandResult)
	}{
		{"NUL in a key ID", "management", func(res *daemonv1.CommandResult) {
			res.Management = &daemonv1.ManagementOutcome{KeyId: "raw-value\x00"}
		}},
		{"too many files", "management", func(res *daemonv1.CommandResult) {
			res.Management = &daemonv1.ManagementOutcome{RestoreFileCount: 10_000_001}
		}},
		{"NUL in a snapshot ID", "snapshots", snapshots(&daemonv1.SnapshotList{Snapshots: []*daemonv1.SnapshotInfo{{Id: hash[1:] + "\x00"}}})},
		{"NUL in a tag", "snapshots", tagged("raw-value\x00")},
		{"line break in a tag", "snapshots", tagged("raw-value\nx")},
		{"NUL in the cursor", "snapshots", snapshots(&daemonv1.SnapshotList{Truncated: true, NextCursor: "raw-value\x00"})},
	} {
		for _, in := range []string{"Hello", "CommandResult"} {
			t.Run(tc.name+" in "+in, func(t *testing.T) {
				w := setup(t)
				d := w.p.EnrollNode("management")
				d.MustHello(t)
				w.node = d.NodeID
				var create string
				w.server, create = w.p.CreateServer(w.cookie, w.node, w.subj.UserID)
				r := nodeRepository(t, w)
				ctx := t.Context()
				work := func() {
					t.Helper()
					if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err == nil {
						t.Fatal("init completed without a valid result")
					}
				}
				work()
				var command string
				if err := w.p.Pool.QueryRow(ctx, `SELECT command_id FROM backups.management_commands WHERE repository_id=$1`, r.ID).Scan(&command); err != nil {
					t.Fatal(err)
				}
				res := paneltest.ResultMsg(command, "")
				tc.result(res)
				// The node repeats the result until it is acknowledged.
				for i := range 2 {
					var err error
					if in == "Hello" {
						_, err = d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: command, Result: res}, {CommandId: create, Open: true}})
					} else {
						_, err = w.p.App.NodeLink.Process(ctx, w.node, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}})
					}
					if err != nil {
						t.Fatalf("message %d refused: %v", i, err)
					}
				}
				var state, lease string
				var stored []byte
				if err := w.p.Pool.QueryRow(ctx, `SELECT c.state,l.state,c.result FROM backups.management_commands c JOIN backups.repository_leases l ON l.id=c.lease_id WHERE c.command_id=$1`, command).Scan(&state, &lease, &stored); err != nil {
					t.Fatal(err)
				}
				if state != "failed" || lease != "ended" {
					t.Errorf("command is %s and its lease %s, want failed and ended", state, lease)
				}
				var kept daemonv1.CommandResult
				if err := proto.Unmarshal(stored, &kept); err != nil || kept.GetErrorCode() != string(apierrors.BackupTargetUnavailable) || kept.GetManagement() != nil || kept.GetSnapshots() != nil {
					t.Errorf("stored result %v (%v), want a failure alone", &kept, err)
				}
				if st, _ := w.p.Command(create); in == "Hello" && st != "accepted" {
					t.Errorf("the entry next to it is %s, want accepted", st)
				}
				logs := w.p.Logs.String()
				if n := strings.Count(logs, "Rejected repository management result"); n != 1 || !strings.Contains(logs, `"field":"`+tc.field+`"`) {
					t.Errorf("%d lines about the rejected result, want one with the field %s", n, tc.field)
				}
				if strings.Contains(logs, "raw-value") {
					t.Error("a value of the node is in the log")
				}
				w.p.Clock.Advance(time.Minute)
				work()
				var commands int
				if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.management_commands WHERE repository_id=$1`, r.ID).Scan(&commands); err != nil || commands != 2 {
					t.Errorf("%d commands (%v), want a second attempt", commands, err)
				}
			})
		}
	}
}

func TestNodeOrphanRecoveryRotationResumesAfterKeyAdd(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := nodeRepository(t, w)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET state='ready',server_restic_key_id=$2,server_id=NULL WHERE id=$1`, r.ID, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("x", 32)), false); err != nil {
		t.Fatal(err)
	}
	adds := map[string]int{}
	drive := func() {
		t.Helper()
		for range 32 {
			err := w.s.Work(ctx, backups.JobArgs{Operation: "recovery", RepositoryID: r.ID})
			if err == nil {
				return
			}
			rows, e := w.p.Pool.Query(ctx, `SELECT command_id,payload FROM backups.management_commands WHERE repository_id=$1 AND state IN ('pending','accepted')`, r.ID)
			if e != nil {
				t.Fatal(e)
			}
			type pending struct {
				id   string
				data []byte
			}
			var commands []pending
			for rows.Next() {
				var p pending
				if rows.Scan(&p.id, &p.data) != nil {
					t.Fatal("command scan")
				}
				commands = append(commands, p)
			}
			rows.Close()
			for _, p := range commands {
				plain, e := keys.Open(w.s.Master, "management/"+p.id, p.data)
				if e != nil {
					t.Fatal(e)
				}
				var command daemonv1.Command
				if proto.Unmarshal(plain.RevealBytes(), &command) != nil {
					t.Fatal("command envelope")
				}
				result := &daemonv1.CommandResult{CommandId: p.id, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, Management: &daemonv1.ManagementOutcome{Detail: "fixture-password-should-not-persist"}}
				if key := command.GetAddRecoveryKey(); key != nil {
					adds[key.RotationId]++
					if bytes.Contains(p.data, []byte(key.NewPassword)) {
						t.Fatal("pending password plaintext")
					}
					digest := sha256.Sum256([]byte(key.RotationId))
					result.Management.KeyId = hex.EncodeToString(digest[:])
				}
				if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { _, e := w.s.ApplyManagementResultTx(ctx, tx, w.node, 1, result); return e }); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Fatal("rotation did not converge")
	}
	drive()
	if err := w.s.ConfigureRecovery(ctx, []byte(strings.Repeat("y", 32)), true); err != nil {
		t.Fatal(err)
	}
	crashed := false
	w.s.AfterEffect = func(stage string) error {
		if stage == "key_added" && !crashed {
			crashed = true
			return errors.New("crash after external key add")
		}
		return nil
	}
	drive()
	w.s.AfterEffect = nil
	if !crashed || len(adds) != 2 {
		t.Fatal("both retrofit and rotation must run on an orphan")
	}
	for _, count := range adds {
		if count != 1 {
			t.Fatal("retry duplicated node key add")
		}
	}
	status, err := w.s.RecoveryStatus(ctx, w.subj, openapi.GetRecoveryStatusParams{})
	if err != nil || status.Rotation == nil || status.Rotation.State != "done" || status.RepositoriesWithoutRecovery != 0 {
		t.Fatal("orphan rotation incomplete")
	}
	if len(status.Rotation.Repositories) != 1 || len(status.Rotation.Repositories[0].OpensWith) != 1 || status.Rotation.Repositories[0].OpensWith[0] != "new" {
		t.Fatal("incorrect opens_with after removing old key")
	}
	var count int
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.management_commands WHERE position(convert_to('fixture-password-should-not-persist','UTF8') in result)>0`).Scan(&count) != nil || count != 0 {
		t.Fatal("node detail persisted")
	}
}

// A node-local target has no gateway. Rotating an orphan's credential (or any
// other target-wide sync) must neither write a gateway plan nor signal a
// gateway process; a rest-server plan without a disk root is never valid.
func TestNodeLocalCredentialRotationSkipsGatewaySync(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := nodeRepository(t, w)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET state='ready',server_id=NULL WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	directory, state := t.TempDir(), t.TempDir()
	reloads := 0
	w.s.Gateway = &backups.GatewayFiles{Directory: directory, StateDirectory: state,
		Reload: func(context.Context, string, bool) error { reloads++; return nil },
		ProbeCredential: func(context.Context, backups.Target, string, secret.Secret) (bool, error) {
			return true, nil
		}}
	for _, args := range []backups.JobArgs{{Operation: "credential_rotate", RepositoryID: r.ID}, {Operation: "gateway_sync", TargetID: r.TargetID}} {
		if err := w.s.Work(ctx, args); err != nil {
			t.Errorf("%s: %v", args.Operation, err)
		}
	}
	if reloads != 0 {
		t.Fatalf("node-local sync reloaded a gateway %d times", reloads)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("node-local sync wrote gateway configuration: %d entries", len(entries))
	}
}

// TASK-0110 AC-08: a node that refuses a node-local repository's
// restore-size stats (a transfer target that did not own the moved
// repository answered backup_wrong_node) gets a new command only with
// backoff and at most three times; then the restore fails before anything
// was written and restore_state is released instead of staying pending.
func TestNodeRestoreSizeRefusalIsBoundedAndSettlesRestore(t *testing.T) {
	w := opsWorld(t, 5)
	nodeRepository(t, w)
	b := w.createBackup(t, false)
	w.succeedBackup(t, b, w.deliverBackup(t, b), false)
	ctx := t.Context()
	r, err := w.s.Restore(ctx, w.subj, w.server, b.Id, "merge", false)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := w.p.Pool.QueryRow(ctx, `SELECT id FROM backups.operation_commands WHERE operation_id=$1`, r.Id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	effect := "restore-size/" + r.Id
	commands := func() int {
		t.Helper()
		var n int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.management_commands WHERE effect=$1`, effect).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for attempt := 1; attempt <= 3; attempt++ {
		_ = w.s.DeliverOperation(ctx, id)
		if sender.cmd != nil {
			t.Fatal("restore dispatched without its restore size")
		}
		if n := commands(); n != attempt {
			t.Fatalf("attempt %d: %d restore-size commands", attempt, n)
		}
		var command string
		if err := w.p.Pool.QueryRow(ctx, `SELECT command_id FROM backups.management_commands WHERE effect=$1 AND state='pending'`, effect).Scan(&command); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.NodeLink.Process(ctx, w.node, 1, paneltest.Result(command, "backup_wrong_node")); err != nil {
			t.Fatal(err)
		}
		if attempt == 3 {
			break
		}
		// Backoff: an immediate retry issues no new command.
		_ = w.s.DeliverOperation(ctx, id)
		if n := commands(); n != attempt {
			t.Fatalf("attempt %d: retried without backoff (%d commands)", attempt, n)
		}
		w.p.Clock.Advance(5 * time.Second << (attempt - 1))
	}
	if err := w.s.DeliverOperation(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := commands(); n != 3 {
		t.Fatalf("refusal loop not bounded: %d commands", n)
	}
	var state, code string
	if err := w.p.Pool.QueryRow(ctx, `SELECT state,coalesce(error_code,'') FROM backups.restores WHERE id=$1`, r.Id).Scan(&state, &code); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || code != "backup_target_unavailable" {
		t.Fatalf("restore %s %s", state, code)
	}
	var restoring *string
	if err := w.p.Pool.QueryRow(ctx, `SELECT restore_state FROM servers.servers WHERE id=$1`, w.server).Scan(&restoring); err != nil || restoring != nil {
		t.Fatalf("restore_state %v %v", restoring, err)
	}
	if sender.cmd != nil {
		t.Fatal("restore dispatched after refusal")
	}
}

// TASK-0234: the per-minute sweep measures a repository as soon as it is
// ready. On a node-local target that measurement holds a management lease
// (D103); taking it before an admitted first backup was built settled that
// backup as backup_repository_busy (D113). Routine measurement, sampling,
// pruning and snapshot scans yield to admitted operations, and run once they
// hold a lease.
func TestRoutineNodeMaintenanceYieldsToAdmittedOperations(t *testing.T) {
	w := opsWorld(t, 5)
	r := nodeRepository(t, w)
	ctx := t.Context()
	b := w.createBackup(t, false)
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET state='ready',credential_ready=true WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	managementCommands := func() int {
		t.Helper()
		var n int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.management_commands WHERE repository_id=$1 AND operation IN ('measure','sample','snapshots','prune')`, r.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// sample has no succeeded snapshot yet and so no command; the others would
	// each take the repository.
	for _, op := range []string{"measure", "scan", "prune"} {
		err := w.s.Work(ctx, backups.JobArgs{Operation: op, RepositoryID: r.ID, RunID: "sweep-" + op})
		if problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			t.Fatalf("%s before the admitted backup's build: %v", op, err)
		}
	}
	if n := managementCommands(); n != 0 {
		t.Fatalf("routine maintenance took the repository first (%d commands)", n)
	}
	cmd := w.deliverBackup(t, b)
	if cmd.GetBackupServer().GetLease().GetLeaseId() == "" {
		t.Fatal("the admitted backup was not built with its lease")
	}
	var state string
	if err := w.p.Pool.QueryRow(ctx, `SELECT state FROM backups.backups WHERE id=$1`, b.Id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state == "failed" {
		t.Fatal("the admitted backup was settled busy")
	}
}
