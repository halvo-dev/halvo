package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type restoreGroups struct{ dir string }

type restoreVolumes struct{ limit int64 }

func (*restoreVolumes) Create(_ context.Context, _ string, _ int64, ready func() error) error {
	return ready()
}
func (v *restoreVolumes) Remount(_ context.Context, _ string, n int64) error { v.limit = n; return nil }
func (*restoreVolumes) Mountpoint(string) string                             { return "/unused" }

func (g restoreGroups) Open(context.Context, string) (*os.File, error) { return os.Open(g.dir) }
func (restoreGroups) Fence(context.Context, string) error              { return nil }
func (restoreGroups) Leftovers(context.Context) ([]string, error)      { return nil, nil }

func restoreStartupFixture(t *testing.T, badRoot bool) (*harness, *backup.Service, <-chan struct{}, func()) {
	t.Helper()
	h := newHarness(t, false)
	h.m.Close()
	id := h.spec.GetServerId()
	fence := ids.New(ids.Restore)
	data, recovery := t.TempDir(), t.TempDir()
	if err := unix.Chmod(recovery, 0700); err != nil {
		t.Fatal(err)
	}
	gate, policy, ledger := fs.NewRepairGate(), fs.NewQuotaPolicy(256<<20, true), fs.NewLedger()
	owner := fs.Owner{UID: os.Getuid(), GID: os.Getgid()}
	if owner.UID == 0 {
		owner = fs.Owner{UID: 988, GID: 988}
		if err := os.Chown(data, 988, 988); err != nil {
			t.Fatal(err)
		}
	}
	open := func(ctx context.Context, _ string, _ int64) (*fs.Root, error) {
		return fs.New(ctx, data, fs.Config{RootID: id, RecoveryDir: recovery, TempManifest: h.s.Manifest(), Ledger: ledger, Gate: gate, Policy: policy, Options: fs.Options{Owner: owner}})
	}
	r, err := open(t.Context(), id, 256<<20)
	if err != nil {
		t.Fatal(err)
	}
	st, err := r.Stat(t.Context(), ".")
	if err != nil {
		t.Fatal(err)
	}
	raw := st.Sys().(unix.Stat_t)
	o, err := gate.AcquireFence(t.Context(), fence, r)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithTempOwner(t.Context(), fence)
	stage, err := r.OpenRestoreStaging(ctx, o, fs.RestoreLimits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two", "three"} {
		if err = stage.CreateFile(ctx, name, strings.NewReader("value"), 5, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = r.VerifyTree(ctx, stage.Record(), fs.VerifyLimits{}); err != nil {
		t.Fatal(err)
	}
	o.Release()
	if err = r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := &store.Command{ID: ids.New(ids.Command), ServerID: id, Action: "restore", ExecutionDeadline: time.Now().Add(time.Hour), Backup: &store.BackupAttempt{ID: fence, Deadline: time.Now().Add(time.Hour), RepositoryID: ids.New(ids.BackupRepository), LeaseID: ids.New(ids.RepositoryLease)}}
	c, _, err = h.s.Accept(t.Context(), c, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	c.Phase = "running"
	j := &store.RestoreJournal{ServerID: id, CommandID: c.ID, FenceID: fence, RootIdentity: fmt.Sprintf("%v:%v", raw.Dev, raw.Ino), Phase: int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING), Mode: int32(daemonv1.RestoreMode_RESTORE_MODE_REPLACE), PurgeDone: true, Stage: stage.Record(), OriginalLimit: 256 << 20, OriginalPolicy: 256 << 20}
	if err = h.s.SaveRestore(t.Context(), j, c); err != nil {
		t.Fatal(err)
	}
	b, err := proto.Marshal(h.spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.s.Commit(t.Context(), &store.Server{ID: id, Spec: b, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, VolumeReady: true, DataDir: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	s, err := backup.New(t.Context(), backup.Options{Store: h.s, BackupsDir: t.TempDir(), Ledger: ledger, Groups: restoreGroups{t.TempDir()}, Factory: func(backup.Mounts, *os.File) (backup.Runner, func(), error) { return nil, func() {}, nil }, Hook: func(point string) error {
		if point == "restore:publish-step" {
			once.Do(func() { close(entered) })
			<-release
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if badRoot {
		open = func(context.Context, string, int64) (*fs.Root, error) { return nil, fs.ErrIdentityUnproven }
	}
	s.ConfigureRestore(backup.RestoreOptions{Lock: new(sync.Mutex), OpenRoot: open, AccountPath: func(string) string { return data }, Identity: func(string, int64) datadir.Identity { return datadir.Identity{Gate: gate, Policy: policy} }, SetLimit: func(context.Context, string, int64) error { return nil }, PublishBudget: fs.Budget{Entries: 1}})
	h.o.Backups = s
	t.Cleanup(s.Close)
	return h, s, entered, func() { releaseOnce.Do(func() { close(release) }) }
}

func TestRestoreRecoveryDoesNotBlockServerNewOrOtherActors(t *testing.T) {
	h, _, entered, release := restoreStartupFixture(t, false)
	defer release()
	type opened struct {
		m   *Manager
		err error
	}
	ready := make(chan opened, 1)
	go func() { m, err := New(t.Context(), h.o); ready <- opened{m, err} }()
	select {
	case out := <-ready:
		if out.err != nil {
			t.Fatal(out.err)
		}
		h.m = out.m
	case <-time.After(5 * time.Second):
		t.Fatal("server.New waited for publication")
	}
	defer func() { release(); h.close() }()
	select {
	case <-entered:
		t.Fatal("publication started before explicit serving readiness")
	default:
	}
	h.m.ResumeRestores(t.Context())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("resume did not start")
	}
	if _, _, err := h.m.Hello(t.Context()); err != nil {
		t.Fatal(err)
	}
	if j, err := h.s.RestoreFence(t.Context(), h.spec.GetServerId()); err != nil || j == nil {
		t.Fatal("resume released its fence prematurely", j, err)
	}
	// The actor keeps serving its mailbox while publication is paused.
	h.m.mu.Lock()
	a := h.m.actors[h.spec.ServerId]
	h.m.mu.Unlock()
	if err := a.call(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	release()
}

func TestRestoreRecoveryErrorIsLocalAndReported(t *testing.T) {
	h, _, _, release := restoreStartupFixture(t, true)
	defer release()
	healthy := proto.Clone(h.spec).(*daemonv1.ServerSpec)
	healthy.ServerId = ids.New(ids.Server)
	b, err := proto.Marshal(healthy)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.s.Commit(t.Context(), &store.Server{ID: healthy.ServerId, Spec: b, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.m, err = New(t.Context(), h.o)
	if err != nil {
		t.Fatal("one restore stopped startup", err)
	}
	defer h.close()
	records, err := h.s.Servers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.ID == healthy.ServerId && r.ObservationFailed {
			t.Fatal("healthy server quarantined")
		}
		if r.ID == h.spec.ServerId && !r.ObservationFailed {
			t.Fatal("bad restore was not quarantined")
		}
	}
	_, statuses, err := h.m.Hello(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].GetResult().GetErrorCode() != "backup_failed" {
		t.Fatal("missing restore failure receipt", statuses)
	}
	select {
	case err := <-h.m.Errors:
		t.Fatal("restore error reached node fatal channel", err)
	default:
	}
}

func TestRestoreUnsettledWorkerNeverFailsNode(t *testing.T) {
	h := newHarness(t, false)
	defer h.close()
	a := h.m.newActor(&store.Server{ID: h.spec.ServerId})
	err := a.backupFinished(&store.Command{Action: "restore"}, workResult{err: errors.New("undo failed")})
	if err != nil || !a.restoreBlocked {
		t.Fatal(err, a.restoreBlocked)
	}
	select {
	case err := <-h.m.Errors:
		t.Fatal(err)
	default:
	}
}

func TestRestoreCompletedQuotaWinsOverStaleAppliedDisk(t *testing.T) {
	h, _, _, release := restoreStartupFixture(t, false)
	defer release()
	id := h.spec.ServerId
	j, err := h.s.RestoreFence(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	j.Published, j.Cleaned, j.Released, j.KernelRestored, j.PolicyRestored = true, true, true, true, true
	j.Phase = int32(daemonv1.RestorePhase_RESTORE_PHASE_QUOTA_RESTORED)
	j.Budget, j.Window = 64<<20, 67<<20
	if err = h.s.SaveRestore(t.Context(), j, nil); err != nil {
		t.Fatal(err)
	}
	records, err := h.s.Servers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	records[0].AppliedDisk = j.Window
	if err = h.s.Commit(t.Context(), records[0], nil, nil); err != nil {
		t.Fatal(err)
	}
	volumes := &restoreVolumes{}
	h.o.Egg.Volumes = volumes
	h.m, err = New(t.Context(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	if volumes.limit != j.OriginalLimit {
		t.Fatal("completed restore remounted its stale window", volumes.limit)
	}
}

func TestRestoreRetryReloadsCurrentSuspension(t *testing.T) {
	h, _, _, release := restoreStartupFixture(t, false)
	defer release()
	h.o.GetSpec = func(context.Context, string) (*daemonv1.ServerSpec, error) {
		s := proto.Clone(h.spec).(*daemonv1.ServerSpec)
		s.Suspended = true
		return s, nil
	}
	var err error
	h.m, err = New(t.Context(), h.o)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	wire := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_RestoreBackup{RestoreBackup: &daemonv1.RestoreBackup{ServerId: h.spec.ServerId, RestoreId: ids.New(ids.Restore), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Mode: daemonv1.RestoreMode_RESTORE_MODE_REPLACE, RestoreSize: 8, Repository: &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test-password"}, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}}}
	if _, err = h.m.Submit(t.Context(), wire); runtime.Code(err) != "server_suspended" {
		t.Fatal("restore evaluated its stale cached spec", err)
	}
}

// AC: SPEC-0006 AC-15
func TestRestoreDurableFenceRefusesPowerAndConsole(t *testing.T) {
	h := newHarness(t, false)
	defer h.close()
	id := h.spec.GetServerId()
	j := &store.RestoreJournal{ServerID: id, FenceID: ids.New(ids.Restore), Failed: true, Phase: int32(daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING)}
	if err := h.s.SaveRestore(t.Context(), j, nil); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "restart", "install", "create", "stop", "kill"} {
		c := command(id, action)
		if action == "restart" {
			c.Action = &daemonv1.Command_RestartServer{RestartServer: &daemonv1.RestartServer{ServerId: id, Generation: 1}}
		}
		if action == "install" {
			c.Action = &daemonv1.Command_InstallServer{InstallServer: &daemonv1.InstallServer{ServerId: id, Generation: 1}}
		}
		if action == "kill" {
			c.Action = &daemonv1.Command_KillServer{KillServer: &daemonv1.KillServer{ServerId: id}}
		}
		_, err := h.m.Submit(t.Context(), c)
		want := "server_restoring"
		if action == "start" || action == "restart" {
			want = "restore_incomplete"
		}
		if runtime.Code(err) != want {
			t.Fatalf("%s: %v", action, err)
		}
	}
	a := &actor{id: id, manager: h.m}
	if err := a.consoleInput(t.Context(), "stop"); runtime.Code(err) != "server_restoring" {
		t.Fatal(err)
	}
}

func TestWholeHelloKeepsRestoreReceiptBeforeManagementPages(t *testing.T) {
	proof := &daemonv1.CommandStatus{CommandId: "restore", Result: &daemonv1.CommandResult{Restore: &daemonv1.RestoreOutcome{PhaseReached: daemonv1.RestorePhase_RESTORE_PHASE_PUBLISHING}}}
	page := &daemonv1.CommandStatus{CommandId: "page", Result: &daemonv1.CommandResult{Snapshots: &daemonv1.SnapshotList{NextCursor: strings.Repeat("p", HelloMaxBytes)}}}
	h := &daemonv1.HelloRequest{Commands: []*daemonv1.CommandStatus{page, proof}}
	BoundHello(h)
	if len(h.Commands) != 1 || h.Commands[0] != proof {
		t.Fatal("restore receipt was crowded out", h.Commands)
	}
}
