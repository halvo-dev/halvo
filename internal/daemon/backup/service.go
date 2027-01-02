package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Runner is satisfied by shared/restic.Runner; tests replace it without ever
// starting an unsandboxed restic subprocess.
type Runner interface {
	Init(context.Context, restic.Repo) error
	KeyList(context.Context, restic.Repo) ([]restic.Key, error)
	KeyAdd(context.Context, restic.Repo, secret.Secret, string) (string, error)
	KeyRemove(context.Context, restic.Repo, string) error
	Backup(context.Context, restic.Repo, restic.BackupOptions, func(restic.Progress)) (restic.Summary, error)
	Stats(context.Context, restic.Repo, string, restic.StatsMode) (restic.Stats, error)
	Forget(context.Context, restic.Repo, []string) error
	Prune(context.Context, restic.Repo) error
	Unlock(context.Context, restic.Repo) error
	EnumerateUnknown(context.Context, restic.Repo, map[string]bool, string, int) (restic.SnapshotPage, error)
	Undescribed(context.Context, restic.Repo, string) (bool, error)
	VerifySample(context.Context, restic.Repo, string, restic.SampleSelection) (restic.SampleReport, error)
}
type Options struct {
	Restore                RestoreOptions
	Store                  *store.Store
	BackupsDir, ResticPath string
	Reserve                int64
	Ledger                 *fs.Ledger
	Groups                 Groups
	Quota                  *quota.Manager
	Owner                  fs.Owner // host-mapped container identity; never root
	// Factory is a test seam; production always supplies Sandbox.Command.
	Factory func(Mounts, *os.File) (Runner, func(), error)
	// Hook injects crashes after durable transitions and external effects.
	Hook func(string) error
	// LockedLimits returns the node's backup upload and download limits
	// (KiB/s, 0 = unlimited) when --no-remote-settings locks them
	// (SPEC-0014 D59); they then replace the limits a command carries. Nil
	// or ok=false uses the command's limits.
	LockedLimits func(context.Context) (upload, download uint32, ok bool)
}

// uploadLimit is the upload limit in force for a backup: the locked node
// value, else the command's.
func (s *Service) uploadLimit(ctx context.Context, requested uint32) uint64 {
	if s.o.LockedLimits != nil {
		if upload, _, ok := s.o.LockedLimits(ctx); ok {
			return uint64(upload)
		}
	}
	return uint64(requested)
}

// downloadLimit is the download limit in force for a restore or download.
func (s *Service) downloadLimit(ctx context.Context, requested uint32) uint64 {
	if s.o.LockedLimits != nil {
		if _, download, ok := s.o.LockedLimits(ctx); ok {
			return uint64(download)
		}
	}
	return uint64(requested)
}

type Service struct {
	restoreMu    sync.Mutex
	restoreLocks map[string]*sync.Mutex
	restores     map[string]*restoreHandle
	o            Options
	root         *os.Root
	ctx          context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	active       map[string]string
	readers      map[string]int
	exclusive    map[string]bool
	// transferHolds are the repositories a transfer streams or waits for
	// (HoldTransferRepository). Under mu.
	transferHolds  map[string]bool
	slotFreed      chan struct{} // under mu; closed when a command leaves its repository
	reserve        reserveWatch  // S-06 while a backup writes (reserve.go)
	downloads      map[string]*downloadGrant
	downloadFenced map[string]bool
	paces          map[string]*Pace // per server with a running or prepared download
	wg             sync.WaitGroup
	progress       map[string]*daemonv1.BackupProgress
	usage          *daemonv1.BackupsDirUsage
	lastUsage      time.Time
	admission      sync.Mutex
	localWriter    chan struct{}
	workersMu      sync.Mutex
	closed         bool
	reserved       uint64
	// SPEC-0006 D122: profile commands run one at a time.
	profileMu sync.Mutex
	// profileCommitted counts every profile byte written (monotonic, under
	// mu); profileMeasured is its value when the cached usage was measured.
	// Their difference is charged against the cached usage until the next
	// measurement sees those bytes on disk (S-06).
	profileCommitted uint64
	profileMeasured  uint64
	// SPEC-0011: the repair gates of transferred repositories.
	transferMu    sync.Mutex
	transferGates map[string]*fs.RepairGate
	exports       exportArea // SPEC-0006 D124
}

var ErrCrash = errors.New("backup: injected crash")

func New(ctx context.Context, o Options) (*Service, error) {
	if o.Store == nil || o.BackupsDir == "" || o.Reserve < 0 {
		return nil, invalid()
	}
	if o.Ledger == nil {
		o.Ledger = fs.NewLedger()
	}
	if o.Groups == nil {
		o.Groups = Cgroups{}
	}
	if o.Owner.UID == 0 && o.Owner.GID == 0 {
		o.Owner = fs.Owner{UID: os.Getuid(), GID: os.Getgid()}
		if o.Owner.UID == 0 {
			o.Owner = fs.Owner{UID: 988, GID: 988}
		}
	}
	if o.Owner.UID < 1 || o.Owner.GID < 1 {
		return nil, invalid()
	}
	if err := os.MkdirAll(o.BackupsDir, 0700); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(o.BackupsDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &Service{o: o, root: r, ctx: ctx, cancel: cancel, active: map[string]string{}, progress: map[string]*daemonv1.BackupProgress{}, localWriter: make(chan struct{}, 1)}
	s.restores = map[string]*restoreHandle{}
	s.restoreLocks = map[string]*sync.Mutex{}
	s.readers, s.exclusive = map[string]int{}, map[string]bool{}
	s.transferHolds, s.slotFreed = map[string]bool{}, make(chan struct{})
	s.reserve = reserveWatch{free: s.freeBytes, staleLocks: map[string][]string{}}
	s.downloads, s.downloadFenced, s.paces = map[string]*downloadGrant{}, map[string]bool{}, map[string]*Pace{}
	if o.Factory == nil {
		if err := binaries.Verify("restic", o.ResticPath); err != nil {
			cancel()
			_ = r.Close()
			return nil, err
		}
		s.o.Factory = func(m Mounts, g *os.File) (Runner, func(), error) {
			b := NewSandbox(m, g)
			r, e := restic.New(restic.Config{BinaryPath: o.ResticPath, Command: b.Command, DownloadLimitKiB: m.DownloadLimitKiB})
			return &sandboxedRunner{r, b}, b.Close, e
		}
	}
	if err = s.recover(ctx); err != nil {
		cancel()
		_ = r.Close()
		return nil, err
	}
	s.startExports(ctx)
	return s, nil
}
func (s *Service) Close() {
	s.workersMu.Lock()
	s.closed = true
	s.cancel()
	s.workersMu.Unlock()
	s.wg.Wait()
	s.closeExports()
	for _, h := range s.restores {
		if h.hold != nil {
			h.hold.Release()
		}
		_ = h.root.Close(context.Background())
	}
	_ = s.root.Close()
}
func (s *Service) hook(point string) error {
	if s.o.Hook != nil {
		return s.o.Hook(point)
	}
	return nil
}

// recover fences every leftover before touching attempt records. A committed
// receipt is replayed unchanged; a snapshot-only attempt remains fenced.
func (s *Service) recover(ctx context.Context) error {
	commands, err := s.o.Store.Commands(ctx, time.Time{}, 100000)
	if err != nil {
		return err
	}
	restores := map[string]bool{}
	for _, c := range commands {
		if c.Action == "restore" && c.Backup != nil {
			restores[c.Backup.ID] = true
		}
	}
	ids, err := s.o.Groups.Leftovers(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err = s.fence(id); err != nil {
			if restores[id] {
				continue
			} // Per-server restore recovery retries and reports this fence.
			return err
		}
	}
	for _, c := range commands {
		if c.Action == "download" && c.Backup != nil {
			if !c.Backup.Fenced {
				if err = s.fence(c.Backup.ID); err != nil {
					return err
				}
				if err = s.recoverDownload(c); err != nil {
					return err
				}
			}
			continue
		}
		if c.Backup == nil || c.Phase == "done" {
			continue
		}
		if c.Action == "restore" {
			continue
		} // D34 recovery owns its fence and undo log.
		if err = s.fence(c.Backup.ID); err != nil {
			return err
		}
		if len(c.Backup.Result) > 0 {
			var r daemonv1.CommandResult
			if proto.Unmarshal(c.Backup.Result, &r) != nil {
				return errors.New("backup: corrupt receipt")
			}
			c.Phase = "done"
			c.CompletedAt = r.GetCompletedAt().AsTime()
			c.Outcome = r.GetOutcome()
			c.ErrorCode = r.GetErrorCode()
		} else {
			c.Backup.Fenced = true
			c.Phase = "done"
			c.CompletedAt = time.Now()
			c.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
			c.ErrorCode = "backup_interrupted"
			if c.Action == "compare-backup" {
				r := s.finish(c, nil, runtime.Failure("backup_interrupted"))
				c.Backup.Result, err = proto.Marshal(r)
				if err != nil {
					return err
				}
			}
		}
		// Re-enrollment fencing belongs to the new epoch; the old attempt
		// identity is retained for the panel's same-or-later-epoch proof.
		if err = s.o.Store.CommitOperation(ctx, c, s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, true)); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) fence(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.o.Groups.Fence(ctx, id)
}
func (s *Service) leaseEvent(c *store.Command, k daemonv1.LeaseEventKind, ended bool) *daemonv1.OperationEvent {
	a := c.Backup
	return &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{LeaseId: a.LeaseID, RepositoryId: a.RepositoryID, AttemptId: a.ID, Epoch: s.o.Store.Epoch(), Kind: k, Deadline: timestamppb.New(a.Deadline), At: timestamppb.Now(), ProcessEnded: ended}}}
}
func (s *Service) event(ctx context.Context, c *store.Command, k daemonv1.LeaseEventKind, ended bool) error {
	return s.o.Store.CommitOperation(ctx, nil, s.leaseEvent(c, k, ended))
}

// Execute runs within an already-accepted server actor command. It persists
// the receipt and terminal lease proof before returning to the actor.
func (s *Service) Execute(ctx context.Context, c *store.Command, b *daemonv1.BackupServer, root *fs.Root) (*daemonv1.CommandResult, error) {
	if b == nil || root == nil {
		return nil, invalid()
	}
	s.workersMu.Lock()
	if s.closed {
		s.workersMu.Unlock()
		return s.terminal(c, context.Canceled)
	}
	s.wg.Add(1)
	s.workersMu.Unlock()
	defer s.wg.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	data, err := root.DupDataDir(ctx)
	if err != nil {
		return s.terminal(c, err)
	}
	defer func() { _ = data.Close() }()
	var growth uint64
	if b.GetRepository().GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL {
		if err = s.hook("before:disk-usage"); err != nil {
			return s.terminal(c, err)
		}
		usage, e := root.DiskUsage(ctx)
		if e != nil {
			return s.terminal(c, e)
		}
		growth = uint64(max(usage, 0))
	}
	ignore, err := readIgnore(ctx, root, b.GetIgnored())
	if err != nil {
		return s.terminal(c, err)
	}
	meta, cleanup, err := makeMeta(b.GetDescription(), ignore)
	if err != nil {
		return s.terminal(c, err)
	}
	defer cleanup()
	return s.execute(ctx, c, b.GetRepository(), Mounts{Data: data, Meta: meta, GrowthBytes: growth}, func(ctx context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
		if i := b.GetInit(); i != nil {
			if _, err := s.initialize(ctx, r, repo, b.GetRepository().GetRepositoryId(), i.GetRecoveryPassword(), i.GetRecoveryFile()); err != nil {
				return nil, err
			}
		}
		if err := s.hook("before:backup"); err != nil {
			return nil, err
		}
		var last time.Time
		summary, err := s.withinReserve(ctx, c, b.GetRepository(), func(ctx context.Context) (restic.Summary, error) {
			return r.Backup(ctx, repo, restic.BackupOptions{Paths: []string{"/data", "/meta/.halvo/server.json"}, Tags: []string{"halvo:server=" + b.GetServerId(), "halvo:backup=" + b.GetBackupId(), "halvo:repository=" + b.GetRepository().GetRepositoryId()}, AttemptTag: "halvo:attempt=" + b.GetAttemptId(), ExcludeFile: "/meta/excludes", UploadLimitKiB: s.uploadLimit(ctx, b.GetUploadLimitKib())}, func(p restic.Progress) {
				now := time.Now()
				if now.Sub(last) < time.Second {
					return
				}
				last = now
				s.mu.Lock()
				s.progress[c.ID] = &daemonv1.BackupProgress{ServerId: b.GetServerId(), OperationId: b.GetBackupId(), Kind: daemonv1.ProgressKind_PROGRESS_KIND_BACKUP, BytesDone: min(p.BytesDone, math.MaxInt64), Epoch: s.o.Store.Epoch(), AttemptId: c.Backup.ID}
				s.mu.Unlock()
			})
		})
		recordBackupExit(c, r, summary, err)
		if err != nil {
			return nil, err
		}
		if err = s.hook("after:backup"); err != nil {
			return nil, err
		}
		if (summary.ExitCode != 0 && summary.ExitCode != 3) || !hexID.MatchString(summary.SnapshotID) || summary.MessageType != "summary" || math.IsNaN(summary.DurationSeconds) || math.IsInf(summary.DurationSeconds, 0) || summary.DurationSeconds < 0 || summary.DurationSeconds > 48*3600 {
			return nil, runtime.Failure("backup_failed")
		}
		raw, err := json.Marshal(summary)
		if err != nil || len(raw) > 16<<10 {
			return nil, runtime.Failure("backup_failed")
		}
		var wireExit int32
		if summary.ExitCode == 3 {
			wireExit = 3
		}
		out := &daemonv1.BackupOutcome{SnapshotId: summary.SnapshotID, BytesAdded: summary.BytesAdded, TotalBytes: summary.TotalBytes, Files: summary.Files, DurationMs: uint64(summary.DurationSeconds * 1000), Incomplete: summary.ExitCode == 3, Receipt: &daemonv1.BackupReceipt{AttemptId: c.Backup.ID, SnapshotId: summary.SnapshotID, ExitCode: wireExit, UnreadableFiles: summary.UnreadableFiles, Summary: raw},
			// D111: the panel warns at backup time when a restore of this
			// snapshot must exceed the restore index budget.
			Entries: summary.Entries(), RestorableEntryCeiling: uint64(fs.MaxRestorableEntries),
			TreeId: treeID(summary.Tree)}
		if b.GetRepository().GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL {
			stats, e := r.Stats(ctx, repo, "", restic.StatsRawData)
			if e != nil {
				return nil, e
			}
			out.RepositoryRawBytes = stats.TotalBytes
		}
		return &daemonv1.CommandResult{Backup: out}, nil
	})
}

func (s *Service) execute(parent context.Context, c *store.Command, access *daemonv1.RepositoryAccess, m Mounts, fn func(context.Context, Runner, restic.Repo) (*daemonv1.CommandResult, error)) (result *daemonv1.CommandResult, err error) {
	if c.Action == "download" {
		c.Backup.LeaseEndKind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
	}
	ctx, cancel := context.WithDeadline(parent, c.Backup.Deadline)
	defer cancel()
	if c.Action == "download" && errors.Is(ctx.Err(), context.DeadlineExceeded) && !time.Now().Before(c.Backup.Deadline) {
		c.Backup.LeaseEndKind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE
	}
	// A management command that only reads is a reader of its repository. It still
	// takes the place of the node's one writer, so that the node never runs more
	// restic processes beside the downloads than before.
	reader := repositoryReader(c) || m.ReadsRepository
	if access.GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL && !repositoryReader(c) {
		select {
		case s.localWriter <- struct{}{}:
		case <-ctx.Done():
			return s.terminal(c, ctx.Err())
		}
		defer func() { <-s.localWriter }()
		if m.AdmitGrowth || m.Data != nil {
			growth := m.GrowthBytes
			if m.AdmitGrowth {
				growth = 64 << 20
			}
			release, e := s.admit(ctx, c.Backup.RepositoryID, growth)
			if e != nil {
				return s.terminal(c, e)
			}
			defer release()
		}
	}
	s.mu.Lock()
	if s.transferHolds[c.Backup.RepositoryID] || (reader && s.exclusive[c.Backup.RepositoryID]) || (!reader && (s.active[c.Backup.RepositoryID] != "" || (c.Action == "backup-management" && s.readers[c.Backup.RepositoryID] > 0))) {
		s.mu.Unlock()
		return s.terminal(c, runtime.Failure("backup_repository_busy"))
	}
	if reader {
		s.readers[c.Backup.RepositoryID]++
	} else {
		s.active[c.Backup.RepositoryID] = c.ID
		s.exclusive[c.Backup.RepositoryID] = c.Action == "backup-management"
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if reader {
			s.readers[c.Backup.RepositoryID]--
		} else {
			delete(s.active, c.Backup.RepositoryID)
			delete(s.exclusive, c.Backup.RepositoryID)
		}
		delete(s.progress, c.ID)
		s.dropStaleLocks(c.Backup.RepositoryID)
		close(s.slotFreed)
		s.slotFreed = make(chan struct{})
		s.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return s.terminal(c, err)
	}
	group, err := s.o.Groups.Open(ctx, c.Backup.ID)
	if err != nil {
		return s.terminal(c, errors.Join(binaries.ErrRequirement, err))
	}
	defer func() { _ = group.Close() }()
	started := false
	defer func() {
		if started {
			return
		}
		if fenceErr := s.fence(c.Backup.ID); fenceErr != nil {
			result = nil
			err = fenceErr
			return
		}
		if c.Action == "restore" {
			c.Backup.Fenced = true
		}
		if err != nil {
			result, err = s.terminal(c, err)
		}
	}()
	var repoDir *os.File
	if access.GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL && !m.SkipRepository {
		if c.Action != "compare-backup" {
			if err = s.root.Mkdir(access.GetRepositoryId(), 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
		}
		repoDir, err = s.root.Open(access.GetRepositoryId())
		if err != nil {
			return nil, err
		}
		defer func() { _ = repoDir.Close() }()
		m.Repository = repoDir
		if c.Action != "compare-backup" {
			if err = repoDir.Chown(s.o.Owner.UID, s.o.Owner.GID); err != nil {
				return nil, err
			}
			if err = s.o.Store.RegisterBackupRepository(ctx, access.GetRepositoryId()); err != nil {
				return nil, err
			}
		}
	}
	m.UID, m.GID = s.o.Owner.UID, s.o.Owner.GID
	unlockThread := lockExecutionThread()
	defer unlockThread()
	r, cleanup, err := s.o.Factory(m, group)
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}
	defer cleanup()
	repo := restic.Repo{Location: "/repo", Password: secret.New(access.GetPassword())}
	if access.GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY {
		repo.Location = "rest:" + access.GetUrl()
		repo.User = secret.New(access.GetUser())
		repo.Pass = secret.New(access.GetCredential())
		repo.CACert = slices.Clone(access.GetCaPem())
		// The authenticated panel selects the gateway authority. Pin its
		// current address set for this process; redirects and DNS rebinding
		// cannot widen that authority to another host or metadata service.
		addresses, e := safehttp.ResolveEndpoint(ctx, access.GetUrl(), nil)
		if e != nil {
			return nil, e
		}
		proxy, e := safehttp.StartProxy(ctx, safehttp.ProxyConfig{Endpoint: access.GetUrl(), AllowPrivateNetwork: true, SavedAddresses: addresses, MaxDuration: time.Until(c.Backup.Deadline)})
		if e != nil {
			return nil, e
		}
		defer func() { _ = proxy.Close() }()
		repo.Proxy = proxy.URL()
	}
	if c.Action != "download" {
		c.Phase = "running"
		if err = s.o.Store.CommitOperation(ctx, c, s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, false)); err != nil {
			return nil, err
		}
	}
	// Run lease renewals and the local storage watcher independently of
	// restic progress; slow or partitioned uploads still hit their deadline.
	watchDone := make(chan struct{})
	watchErr := make(chan error, 1)
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				if e := s.fence(c.Backup.ID); e != nil {
					watchErr <- e
				}
				return
			case <-tick.C:
				e := s.hook("operation:before-renew")
				if e == nil {
					e = s.event(ctx, c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED, false)
				}
				full := false
				if e == nil && repoDir != nil && !repositoryReader(c) {
					var u *daemonv1.BackupsDirUsage
					if u, e = s.Measure(ctx); e == nil && u.UsedBytes > u.MaxBytes {
						full, e = true, runtime.Failure("backup_storage_limit")
					}
				}
				if e != nil && !full && ctx.Err() != nil {
					continue // the operation ended meanwhile, which is no failure of it
				}
				if e != nil {
					watchErr <- e
					cancel()
					return
				}
			}
		}
	}()
	started = true
	result, runErr := fn(ctx, r, repo)
	if c.Backup.ExitCode == nil {
		if tracked, ok := r.(interface{ Status() (int, uint32, bool) }); ok {
			if code, raw, ok := tracked.Status(); ok {
				c.Backup.ExitCode = &code
				c.Backup.ExitStatus = &raw
			}
		}
	}
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	parentErr := parent.Err()
	deadline := timedOut && !time.Now().Before(c.Backup.Deadline)
	if c.Action == "download" && deadline {
		c.Backup.LeaseEndKind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE
	}
	cancel()
	<-watchDone
	select {
	case e := <-watchErr:
		runErr = e
	default:
	}
	// Kill and wait for the entire cgroup even after an ordinary exit. A
	// subprocess cannot outlive a receipt or an ended lease proof.
	if err = s.fence(c.Backup.ID); err != nil {
		return nil, err
	}
	if c.Action == "restore" {
		c.Backup.Fenced = true
	}
	if errors.Is(runErr, ErrCrash) {
		return nil, runErr
	}
	if timedOut {
		runErr = runtime.Failure("backup_timeout")
		if c.Action == "compare-backup" && result.GetCompareBackup() != nil && !result.GetCompareBackup().GetComplete() {
			// D38: a locally expired metadata scan returns its bounded prefix.
			runErr = nil
		}
	}
	if c.Action != "download" {
		parentErr = parent.Err()
	}
	if parentErr != nil && !timedOut {
		runErr = runtime.Failure("operation_canceled")
	}
	result = s.finish(c, result, runErr)
	if c.Action == "restore" || c.Action == "download" {
		return result, nil
	} // restore cleanup precedes the receipt
	data, err := proto.Marshal(result)
	if err != nil {
		return nil, err
	}
	c.Backup.Result = data
	c.Phase = "reporting"
	kind := daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
	if deadline {
		kind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE
	}
	if err = s.o.Store.CommitOperation(context.Background(), c, s.leaseEvent(c, kind, true)); err != nil {
		return nil, err
	}
	if err = s.hook("after:receipt"); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) finish(c *store.Command, result *daemonv1.CommandResult, err error) *daemonv1.CommandResult {
	if result == nil {
		result = &daemonv1.CommandResult{}
	}
	result.CommandId = c.ID
	result.CompletedAt = timestamppb.Now()
	result.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED
	if c.Action == "compare-backup" && result.CompareBackup == nil {
		// Distinguish all supported-command failures from an older daemon's
		// unknown-command validation_failed result (no compare field).
		result.CompareBackup = &daemonv1.CompareBackupOutcome{}
	}
	if err != nil {
		if c.Action == "compare-backup" {
			result.CompareBackup = &daemonv1.CompareBackupOutcome{}
		}
		result.Backup = nil
		if c.Action == "backup" && c.Backup.ExitCode != nil {
			code := *c.Backup.ExitCode
			if code >= -1 && code <= 255 {
				result.Backup = &daemonv1.BackupOutcome{Receipt: &daemonv1.BackupReceipt{AttemptId: c.Backup.ID, ExitCode: int32(code)}}
			}
		}
		result.Outcome = daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED
		result.ErrorCode = errorCode(err)
		if c.Action == "restore" && result.ErrorCode == "backup_timeout" {
			result.ErrorCode = "restore_timeout"
		}
	}
	return result
}
func errorCode(err error) string {
	if errors.Is(err, context.Canceled) {
		return "operation_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "backup_timeout"
	}
	if errors.Is(err, binaries.ErrRequirement) {
		return "host_requirement_failed"
	}
	var e *restic.Error
	if errors.As(err, &e) {
		return string(e.Code)
	}
	code := runtime.Code(err)
	if code == "runtime_failed" {
		return "backup_failed"
	}
	return code
}

// ignoreFiles are the ignore files in a server's root, in the order readIgnore
// looks for them. The last two are those of Pelican and Pterodactyl, so a
// server from there keeps its exclusions.
var ignoreFiles = []string{".halvoignore", ".pelicanignore", ".pteroignore"}

// readIgnore translates the patterns of the request and of the first ignore
// file that exists. A later one never counts then, not even when the first is
// empty or cannot be read.
func readIgnore(ctx context.Context, r *fs.Root, patterns []string) ([]byte, error) {
	var f *fs.Reader
	err := fs.ErrNotFound
	for _, name := range ignoreFiles {
		if f, err = r.Open(ctx, name, 64<<10); !errors.Is(err, fs.ErrNotFound) {
			break
		}
	}
	if errors.Is(err, fs.ErrNotFound) {
		return TranslateIgnore(patterns, nil)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	return TranslateIgnore(patterns, b)
}
func makeMeta(description, ignore []byte) (*os.File, func(), error) {
	dir, err := os.MkdirTemp("", "halvo-backup-meta-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err = os.Mkdir(filepath.Join(dir, ".halvo"), 0700); err == nil {
		err = os.WriteFile(filepath.Join(dir, ".halvo", "server.json"), description, 0600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "excludes"), ignore, 0600)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	anchor, err := os.OpenRoot(dir)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	f, err := anchor.Open(".")
	_ = anchor.Close()
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return f, func() { _ = f.Close(); cleanup() }, nil
}

// terminal journals a lease end for a refusal before any process was started.
func (s *Service) terminal(c *store.Command, cause error) (*daemonv1.CommandResult, error) {
	result := s.finish(c, nil, cause)
	if c.Action == "restore" || c.Action == "download" {
		return result, nil
	}
	b, e := proto.Marshal(result)
	if e != nil {
		return nil, e
	}
	c.Backup.Result = b
	c.Phase = "reporting"
	if e = s.o.Store.CommitOperation(context.Background(), c, s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED, true)); e != nil {
		return nil, e
	}
	return result, nil
}

// treeID is a snapshot's root tree, the backup's content digest (SPEC-0006
// D125), as the contract allows it, or empty. It is metadata: a backup without
// it still succeeds, and the panel takes it from a snapshot listing.
func treeID(tree string) string {
	if !hexID.MatchString(tree) {
		return ""
	}
	return tree
}

type sandboxedRunner struct {
	*restic.Runner
	*Sandbox
}

func recordBackupExit(c *store.Command, r Runner, summary restic.Summary, err error) {
	if tracked, ok := r.(interface{ BackupStatus() (int, uint32, bool) }); ok {
		if code, raw, ok := tracked.BackupStatus(); ok {
			c.Backup.ExitCode = &code
			c.Backup.ExitStatus = &raw
			return
		}
	}
	var exit *restic.Error
	if errors.As(err, &exit) {
		code := exit.ExitCode
		c.Backup.ExitCode = &code
	} else if err == nil {
		code := summary.ExitCode
		c.Backup.ExitCode = &code
	}
}
