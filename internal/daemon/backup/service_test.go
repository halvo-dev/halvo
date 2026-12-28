package backup

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	filetypes "github.com/halvo/halvo/gen/backup"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type fakeGroups struct {
	mu     sync.Mutex
	dir    string
	fenced []string
	left   []string
	fail   bool
}

func (g *fakeGroups) Open(context.Context, string) (*os.File, error) { return os.Open(g.dir) }
func (g *fakeGroups) Leftovers(context.Context) ([]string, error)    { return g.left, nil }
func (g *fakeGroups) Fence(_ context.Context, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fail {
		return errors.New("fence failed")
	}
	g.fenced = append(g.fenced, id)
	return nil
}

type fakeRunner struct {
	mu         sync.Mutex
	keys       []restic.Key
	added      int
	backups    int
	block      bool
	summary    restic.Summary
	err        error
	options    restic.BackupOptions
	configPath string
	exclusive  []string // unlock, forget and prune, in order
	page       restic.SnapshotPage
	pages      []restic.SnapshotPage
	cursors    []string
	limits     []int
	garbage    bool // restic cannot describe a snapshot although it lists it
}

func (r *fakeRunner) Undescribed(context.Context, restic.Repo, string) (bool, error) {
	return r.garbage, nil
}

func (r *fakeRunner) Init(context.Context, restic.Repo) error {
	return os.WriteFile(r.configPath, []byte("config"), 0600)
}
func (r *fakeRunner) KeyList(context.Context, restic.Repo) ([]restic.Key, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.keys), nil
}
func (r *fakeRunner) KeyAdd(_ context.Context, _ restic.Repo, _ secret.Secret, marker string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.added++
	id := strings.Repeat("b", 64)
	r.keys = append(r.keys, restic.Key{ID: id, Host: marker, User: "halvo-recovery"})
	return id, nil
}
func (r *fakeRunner) KeyRemove(_ context.Context, _ restic.Repo, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = slices.DeleteFunc(r.keys, func(k restic.Key) bool { return k.ID == id })
	return nil
}
func (r *fakeRunner) Backup(ctx context.Context, _ restic.Repo, o restic.BackupOptions, progress func(restic.Progress)) (restic.Summary, error) {
	r.mu.Lock()
	r.backups++
	r.options = o
	r.mu.Unlock()
	if r.block {
		<-ctx.Done()
		return restic.Summary{}, ctx.Err()
	}
	if progress != nil {
		progress(restic.Progress{BytesDone: 7})
	}
	return r.summary, r.err
}
func (*fakeRunner) Stats(context.Context, restic.Repo, string, restic.StatsMode) (restic.Stats, error) {
	return restic.Stats{TotalBytes: 7, FileCount: 1, SnapshotCount: 1}, nil
}
func (r *fakeRunner) Forget(context.Context, restic.Repo, []string) error {
	r.exclusive = append(r.exclusive, "forget")
	return nil
}
func (r *fakeRunner) Prune(ctx context.Context, _ restic.Repo) error {
	r.exclusive = append(r.exclusive, "prune")
	if r.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}
func (r *fakeRunner) Unlock(context.Context, restic.Repo) error {
	r.exclusive = append(r.exclusive, "unlock")
	return nil
}
func (r *fakeRunner) EnumerateUnknown(_ context.Context, _ restic.Repo, _ map[string]bool, cursor string, limit int) (restic.SnapshotPage, error) {
	r.cursors = append(r.cursors, cursor)
	r.limits = append(r.limits, limit)
	if len(r.pages) > 0 {
		page := r.pages[0]
		r.pages = r.pages[1:]
		return page, nil
	}
	return r.page, nil
}

func (*fakeRunner) VerifySample(context.Context, restic.Repo, string, restic.SampleSelection) (restic.SampleReport, error) {
	return restic.SampleReport{Files: 1, Bytes: 7}, nil
}

type fixture struct {
	s    *Service
	db   *store.Store
	r    *fakeRunner
	g    *fakeGroups
	repo *daemonv1.RepositoryAccess
	dir  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, e := store.Open(t.Context(), filepath.Join(dir, "state"), 1)
	if e != nil {
		t.Fatal(e)
	}
	g := &fakeGroups{dir: dir}
	r := &fakeRunner{keys: []restic.Key{{ID: strings.Repeat("a", 64), Current: true}}, summary: restic.Summary{MessageType: "summary", SnapshotID: strings.Repeat("c", 64), ExitCode: 0, TotalBytes: 7, Files: 1}}
	repo := &daemonv1.RepositoryAccess{RepositoryId: ids.New(ids.BackupRepository), Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "public-test-password"}
	s, e := New(t.Context(), Options{Store: db, BackupsDir: filepath.Join(dir, "backups"), Groups: g, Factory: func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }})
	if e != nil {
		t.Fatal(e)
	}
	r.configPath = filepath.Join(dir, "backups", repo.RepositoryId, "config")
	t.Cleanup(func() { s.Close(); _ = db.Close() })
	return &fixture{s, db, r, g, repo, dir}
}
func (f *fixture) command(t *testing.T, action any) *daemonv1.Command {
	t.Helper()
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(5 * time.Minute))}
	switch x := action.(type) {
	case *daemonv1.InitRepository:
		c.Action = &daemonv1.Command_InitRepository{InitRepository: x}
	case *daemonv1.AddRecoveryKey:
		c.Action = &daemonv1.Command_AddRecoveryKey{AddRecoveryKey: x}
	case *daemonv1.RepositoryStats:
		c.Action = &daemonv1.Command_RepositoryStats{RepositoryStats: x}
	case *daemonv1.RemoveKey:
		c.Action = &daemonv1.Command_RemoveKey{RemoveKey: x}
	case *daemonv1.ForgetSnapshots:
		c.Action = &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: x}
	case *daemonv1.PruneRepository:
		c.Action = &daemonv1.Command_PruneRepository{PruneRepository: x}
	case *daemonv1.ListSnapshots:
		c.Action = &daemonv1.Command_ListSnapshots{ListSnapshots: x}
	case *daemonv1.RemoveRecoveryFile:
		c.Action = &daemonv1.Command_RemoveRecoveryFile{RemoveRecoveryFile: x}
	default:
		t.Fatal("unknown fixture action")
	}
	return c
}
func (f *fixture) run(t *testing.T, c *daemonv1.Command) *store.Command {
	t.Helper()
	if _, e := f.s.Submit(t.Context(), c); e != nil {
		t.Fatal(e)
	}
	f.s.wg.Wait()
	row, e := f.db.Command(t.Context(), c.CommandId)
	if e != nil || row == nil {
		t.Fatal(e)
	}
	return row
}
func description() []byte {
	return []byte(`{"format":"halvo.server-description/v1","name":"Test","egg_id":null,"egg_version":null,"image_label":"test","startup_label":"test","variables":[],"limits":{"memory_mib":128,"cpu_percent":100,"disk_mib":256,"unlimited":{"cpu":false,"disk":false}},"container_port":25565,"allocations":[],"created_at":"2026-11-24T00:00:00Z"}`)
}
func backupRoot(t *testing.T) *fs.Root { return backupRootAt(t, t.TempDir()) }
func backupRootAt(t *testing.T, dir string) *fs.Root {
	t.Helper()
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 988, 988
		if err := os.Chown(dir, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	r, e := fs.New(t.Context(), dir, fs.Config{QuotaBytes: 1 << 30, Options: fs.Options{Owner: fs.Owner{UID: uid, GID: gid}, MinFreeBytes: 1}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	return r
}
func (f *fixture) attempt(t *testing.T) (*store.Command, *daemonv1.BackupServer) {
	t.Helper()
	b := &daemonv1.BackupServer{BackupId: ids.New(ids.Backup), ServerId: ids.New(ids.Server), Generation: 1, AttemptId: ids.New(ids.BackupAttempt), Repository: f.repo, Description: description(), Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 3600}}
	now := time.Now()
	c := &store.Command{ID: ids.New(ids.Command), ServerID: b.ServerId, Action: "backup", ReceivedAt: now, ExecutionDeadline: now.Add(time.Hour), Backup: &store.BackupAttempt{ID: b.AttemptId, RepositoryID: f.repo.RepositoryId, LeaseID: b.Lease.LeaseId, Deadline: now.Add(time.Hour), Epoch: 1}}
	if _, _, e := f.db.Accept(t.Context(), c, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	return c, b
}

// AC: SPEC-0006 AC-47
func TestBackupReceiptExitStatusTagsAndReplay(t *testing.T) {
	for _, exit := range []int32{0, 3, 1} {
		t.Run(strconv.Itoa(int(exit)), func(t *testing.T) {
			f := newFixture(t)
			root := backupRoot(t)
			c, b := f.attempt(t)
			f.r.summary.ExitCode = int(exit)
			f.r.summary.UnreadableFiles = 2
			f.s.o.Hook = func(p string) error {
				if p == "after:receipt" {
					return ErrCrash
				}
				return nil
			}
			_, err := f.s.Execute(t.Context(), c, b, root)
			if !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			row, err := f.db.Command(t.Context(), c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.Phase != "reporting" || len(row.Backup.Result) == 0 {
				t.Fatal("receipt not durable")
			}
			f.s.o.Hook = nil
			if err = f.s.recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			row, err = f.db.Command(t.Context(), c.ID)
			if err != nil || row.Backup.Fenced || row.Phase != "done" {
				t.Fatal(row, err)
			}
			out := row.Result()
			if (exit == 1) != (out.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED) {
				t.Fatal(out)
			}
			if exit != 1 && (out.GetBackup().GetReceipt().GetExitCode() != exit || out.GetBackup().GetIncomplete() != (exit == 3) || out.GetBackup().GetReceipt().GetUnreadableFiles() != 2) {
				t.Fatal(out)
			}
			if f.r.backups != 1 || !slices.Contains(f.r.options.Tags, "halvo:backup="+b.BackupId) || f.r.options.AttemptTag != "halvo:attempt="+b.AttemptId {
				t.Fatal("rerun or missing tags")
			}
		})
	}
}

// SPEC-0006 D111 (T-K06): the outcome reports the snapshot's files plus
// directories and the restorable-entry ceiling, so the panel warns at backup
// time; the boundary is the ceiling itself (equal restores, one more cannot).
func TestBackupReportsRestorableEntryCeiling(t *testing.T) {
	ceiling := uint64(fs.MaxRestorableEntries)
	for _, tc := range []struct {
		name     string
		files    uint64
		exceeded bool
	}{{"at-ceiling", ceiling - 3, false}, {"ceiling-plus-one", ceiling - 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			c, b := f.attempt(t)
			f.r.summary.Files = tc.files
			f.r.summary.DirsNew, f.r.summary.DirsChanged, f.r.summary.DirsUnmodified = 1, 1, 1
			res, err := f.s.Execute(t.Context(), c, b, backupRoot(t))
			if err != nil || res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(res, err)
			}
			out := res.GetBackup()
			if out.GetEntries() != tc.files+3 || out.GetRestorableEntryCeiling() != ceiling || (out.GetEntries() > out.GetRestorableEntryCeiling()) != tc.exceeded {
				t.Fatalf("entries %d ceiling %d", out.GetEntries(), out.GetRestorableEntryCeiling())
			}
		})
	}
	if got := (restic.Summary{Files: math.MaxUint64 - 1, DirsNew: 5}).Entries(); got != math.MaxUint64 {
		t.Fatalf("entries wrapped: %d", got)
	}
}

// AC: SPEC-0006 AC-47
func TestSnapshotOnlyCrashIsFencedNeverSettledByLookup(t *testing.T) {
	f := newFixture(t)
	c, b := f.attempt(t)
	f.s.o.Hook = func(p string) error {
		if p == "after:backup" {
			return ErrCrash
		}
		return nil
	}
	if _, e := f.s.Execute(t.Context(), c, b, backupRoot(t)); !errors.Is(e, ErrCrash) {
		t.Fatal(e)
	}
	f.s.o.Hook = nil
	if e := f.s.recover(t.Context()); e != nil {
		t.Fatal(e)
	}
	row, e := f.db.Command(t.Context(), c.ID)
	if e != nil || !row.Backup.Fenced || row.Result().GetBackup() != nil || row.ErrorCode != "backup_interrupted" {
		t.Fatal(row, e)
	}
	if len(f.g.fenced) == 0 {
		t.Fatal("fenced before cgroup confirmation")
	}
}

// AC: SPEC-0006 AC-47
func TestLeaseDeadlineKillsAndPersistsProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		c, b := f.attempt(t)
		c.Backup.Deadline = time.Now().Add(time.Second)
		f.r.block = true
		result, e := f.s.Execute(t.Context(), c, b, backupRoot(t))
		if e != nil || result.GetErrorCode() != "backup_timeout" {
			t.Fatal(result, e)
		}
		events, e := f.db.OperationEvents(t.Context(), 0, 128)
		if e != nil || len(events) != 2 || events[1].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE || !events[1].GetLease().GetProcessEnded() {
			t.Fatal(events, e)
		}
		replayed, _ := f.db.OperationEvents(t.Context(), 0, 128)
		if !proto.Equal(events[1], replayed[1]) {
			t.Fatal("deadline proof lost before ack")
		}
	})
}
func TestFenceFailureDoesNotClaimTerminal(t *testing.T) {
	f := newFixture(t)
	c, b := f.attempt(t)
	f.g.fail = true
	if _, e := f.s.Execute(t.Context(), c, b, backupRoot(t)); e == nil {
		t.Fatal("reported result without fence")
	}
	row, _ := f.db.Command(t.Context(), c.ID)
	if row.Phase == "done" || len(row.Backup.Result) > 0 {
		t.Fatal("terminal claim")
	}
}

func TestManagementRecoveryMarkersAndOrphanCommands(t *testing.T) {
	f := newFixture(t)
	init := f.command(t, &daemonv1.InitRepository{Repository: f.repo})
	row := f.run(t, init)
	if row.Result().GetManagement().GetServerKeyId() == "" {
		t.Fatal(row.Result())
	}
	rotation := ids.New(ids.RecoveryRotation)
	var public recovery.PublicKey = make([]byte, 32)
	public[0] = 9
	file, e := recovery.Wrap(public, f.repo.RepositoryId, secret.New("public-test-recovery"))
	if e != nil {
		t.Fatal(e)
	}
	file.OriginServerId = ids.New(ids.Server)
	file.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, e := json.Marshal(file)
	if e != nil {
		t.Fatal(e)
	}
	cmd := f.command(t, &daemonv1.AddRecoveryKey{Repository: f.repo, RotationId: rotation, NewPassword: "public-test-recovery", NewFile: raw})
	f.s.o.Hook = func(p string) error {
		if p == "after:key-add" {
			return ErrCrash
		}
		return nil
	}
	row = f.run(t, cmd)
	if row.Phase == "done" {
		t.Fatal("crash settled")
	}
	if e = f.s.recover(t.Context()); e != nil {
		t.Fatal(e)
	}
	f.s.o.Hook = nil
	// A fresh command keeps the durable rotation marker; snapshot-only
	// fencing never reuses an old attempt or silently adds a second key.
	cmd.CommandId = ids.New(ids.Command)
	row = f.run(t, cmd)
	if row.Result().GetManagement().GetKeyId() == "" || f.r.added != 1 {
		t.Fatal(row.Result(), f.r.added)
	}
	if _, e = os.Stat(filepath.Join(f.dir, "backups", ".halvo-recovery", f.repo.RepositoryId+"."+file.RecipientFingerprint+".json")); e != nil {
		t.Fatal(e)
	}
	for _, mode := range []daemonv1.StatsMode{daemonv1.StatsMode_STATS_MODE_RAW_DATA, daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE} {
		x := &daemonv1.RepositoryStats{Repository: f.repo, Mode: mode}
		if mode == daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE {
			x.SnapshotId = strings.Repeat("c", 64)
		}
		row = f.run(t, f.command(t, x))
		if row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(row.Result())
		}
	}
	row = f.run(t, f.command(t, &daemonv1.RemoveRecoveryFile{Repository: f.repo, Fingerprint: file.RecipientFingerprint, RotationId: rotation}))
	if row.Result().GetErrorCode() != "" {
		t.Fatal(row.Result())
	}
	row = f.run(t, f.command(t, &daemonv1.RemoveRecoveryFile{Repository: f.repo, Fingerprint: file.RecipientFingerprint, RotationId: rotation}))
	if row.Result().GetErrorCode() != "" {
		t.Fatal(row.Result())
	}
	var vectors filetypes.RepositoryPathsFile
	if json.Unmarshal([]byte(filetypes.RepositoryPathVectors), &vectors) != nil {
		t.Fatal("vectors")
	}
	if !strings.HasSuffix(vectors.Vectors[2].RecoveryFile, ".json") {
		t.Fatal("canonical sidecar")
	}
}

func TestManagementInitReturnsBothKeysWithoutDuplicateOnRetry(t *testing.T) {
	f := newFixture(t)
	public := make(recovery.PublicKey, 32)
	public[0] = 9
	file, err := recovery.Wrap(public, f.repo.RepositoryId, secret.New("public-recovery-fixture"))
	if err != nil {
		t.Fatal(err)
	}
	file.OriginServerId = ids.New(ids.Server)
	file.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		row := f.run(t, f.command(t, &daemonv1.InitRepository{Repository: f.repo, RecoveryPassword: "public-recovery-fixture", RecoveryFile: raw}))
		out := row.Result().GetManagement()
		if out.GetServerKeyId() == "" || out.GetRecoveryKeyId() == "" || out.GetServerKeyId() == out.GetRecoveryKeyId() {
			t.Fatal(row.Result())
		}
	}
	if f.r.added != 1 {
		t.Fatal("duplicate recovery key", f.r.added)
	}
	servers, err := f.db.Servers(t.Context())
	if err != nil || len(servers) != 0 {
		t.Fatal("management depended on a live server", err)
	}
}

func TestAttackBackupValidationAndIgnoreBounds(t *testing.T) {
	f := newFixture(t)
	c, b := f.attempt(t)
	wire := &daemonv1.Command{CommandId: c.ID, ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_BackupServer{BackupServer: b}}
	if _, _, _, e := Validate(wire); e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*daemonv1.BackupServer){func(b *daemonv1.BackupServer) { b.Repository.RepositoryId = "../../etc" }, func(b *daemonv1.BackupServer) { b.Lease.DurationSeconds = 0 }, func(b *daemonv1.BackupServer) { b.Ignored = []string{"../../etc"} }, func(b *daemonv1.BackupServer) { b.Description = []byte(`{"password":"leak"}`) }, func(b *daemonv1.BackupServer) { b.AttemptId = c.ID }} {
		bad := proto.Clone(wire).(*daemonv1.Command)
		mutate(bad.GetBackupServer())
		if _, _, _, e := Validate(bad); e == nil {
			t.Fatal("accepted malformed command")
		}
	}
	for _, v := range [][]byte{[]byte("[bad"), []byte(strings.Repeat("x", 65537)), []byte("secret\x00")} {
		if _, e := TranslateIgnore(nil, v); e == nil {
			t.Fatal("accepted ignore")
		}
	}
	got, e := TranslateIgnore([]string{"/world/cache/", "*.log", "!keep.log"}, []byte("# comment\n/data\n"))
	if e != nil || strings.Contains(string(got), "/meta") {
		t.Fatal(string(got), e)
	}
}
