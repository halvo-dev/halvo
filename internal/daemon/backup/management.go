package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *Service) Submit(ctx context.Context, command *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if command.GetDropBackupExport() != nil {
		return s.submitExportDrop(ctx, command)
	}
	s.workersMu.Lock()
	defer s.workersMu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return nil, runtime.Failure("operation_canceled")
	}
	id, action, _, err := Validate(command)
	if err != nil {
		return nil, err
	}
	if action != "backup-management" {
		return nil, invalid()
	}
	if isProfileCommand(command) {
		return s.submitProfile(ctx, command)
	}
	access, maxDuration, err := Management(command)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	deadline := command.GetExpiresAt().AsTime()
	if deadline.After(now.Add(maxDuration)) {
		return nil, invalid()
	}
	old, err := s.o.Store.Command(ctx, command.GetCommandId())
	if err != nil {
		return nil, err
	}
	if old != nil {
		return commandReport(old), nil
	}
	known, err := s.o.Store.BackupRepositories(ctx)
	if err != nil {
		return nil, err
	}
	if command.GetInitRepository() == nil && !slices.Contains(known, id) {
		return nil, runtime.Failure("backup_wrong_node")
	}
	// Management has an implicit lease: the panel links its private bls_
	// row 1:1 to cmd_. LeaseID is deliberately empty on the wire; D96's
	// attempt_id correlates this event without inventing a contract field.
	c := &store.Command{ID: command.GetCommandId(), Action: action, ReceivedAt: now, ExecutionDeadline: deadline, Backup: &store.BackupAttempt{ID: command.GetCommandId(), RepositoryID: id, Epoch: s.o.Store.Epoch(), Deadline: deadline}}
	c, fresh, err := s.o.Store.Accept(ctx, c, deadline)
	if err != nil {
		return nil, err
	}
	accepted := commandReport(c)
	if fresh {
		command = proto.Clone(command).(*daemonv1.Command)
		s.wg.Go(func() {
			result, runErr := s.execute(s.ctx, c, access, Mounts{SkipRepository: command.GetDeleteRepository() != nil, ReadsRepository: readsRepository(command), AdmitGrowth: command.GetInitRepository() != nil || command.GetAddRecoveryKey() != nil || command.GetWriteRecoveryFile() != nil}, func(ctx context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
				return s.management(ctx, r, repo, command)
			})
			if errors.Is(runErr, ErrCrash) {
				return
			}
			if runErr != nil {
				return
			} // no terminal claim without a durable fence
			c.Phase = "done"
			c.CompletedAt = result.GetCompletedAt().AsTime()
			c.Outcome = result.GetOutcome()
			c.ErrorCode = result.GetErrorCode()
			if len(c.Backup.Result) == 0 {
				c.Backup.Result, _ = proto.Marshal(result)
			}
			_ = s.o.Store.CommitOperation(context.Background(), c, nil)
		})
	}
	return accepted, nil
}

// readsRepository reports the management commands that share a repository with
// downloads (TASK-0774): restic takes a shared lock for the statistics and none
// for the listing. A sample reads only, too, but it may take hours.
func readsRepository(c *daemonv1.Command) bool {
	return c.GetRepositoryStats() != nil || c.GetListSnapshots() != nil
}

// submitExportDrop holds workersMu only to register with Close: the drop may
// wait for a canceled build, and the downloads of other servers go on.
func (s *Service) submitExportDrop(ctx context.Context, command *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	s.workersMu.Lock()
	if s.closed || s.ctx.Err() != nil {
		s.workersMu.Unlock()
		return nil, runtime.Failure("operation_canceled")
	}
	s.wg.Add(1)
	s.workersMu.Unlock()
	defer s.wg.Done()
	if _, action, _, err := Validate(command); err != nil {
		return nil, err
	} else if action != "backup-management" {
		return nil, invalid()
	}
	return s.dropExport(ctx, command)
}

func commandReport(c *store.Command) *daemonv1.ConnectRequest {
	if c.Phase == "done" {
		return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: c.Result()}}
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandAccepted{CommandAccepted: &daemonv1.CommandAccepted{CommandId: c.ID, ExecutionDeadline: timestamppb.New(c.ExecutionDeadline)}}}
}

func (s *Service) management(ctx context.Context, r Runner, repo restic.Repo, c *daemonv1.Command) (*daemonv1.CommandResult, error) {
	out := &daemonv1.ManagementOutcome{}
	var err error
	switch v := c.GetAction().(type) {
	case *daemonv1.Command_InitRepository:
		x := v.InitRepository
		out, err = s.initialize(ctx, r, repo, x.GetRepository().GetRepositoryId(), x.GetRecoveryPassword(), x.GetRecoveryFile())
	case *daemonv1.Command_AddRecoveryKey:
		x := v.AddRecoveryKey
		out.KeyId, err = s.addKey(ctx, r, repo, x.GetRotationId(), x.GetNewPassword())
		if err == nil {
			err = s.writeRecovery(x.GetRepository().GetRepositoryId(), x.GetNewFile())
		}
	case *daemonv1.Command_RemoveKey:
		x := v.RemoveKey
		var keys []restic.Key
		keys, err = r.KeyList(ctx, repo)
		if err == nil {
			for _, key := range keys {
				if key.ID == x.GetKeyId() {
					if key.Current {
						return nil, runtime.Failure("backup_failed")
					}
					err = r.KeyRemove(ctx, repo, x.GetKeyId())
					break
				}
			}
		}
		out.KeyId = x.GetKeyId()
	case *daemonv1.Command_WriteRecoveryFile:
		x := v.WriteRecoveryFile
		err = s.writeRecovery(x.GetRepository().GetRepositoryId(), x.GetFile())
	case *daemonv1.Command_RemoveRecoveryFile:
		x := v.RemoveRecoveryFile
		err = s.root.Remove(path.Join(".halvo-recovery", x.GetRepository().GetRepositoryId()+"."+x.GetFingerprint()+".json"))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	case *daemonv1.Command_PruneRepository:
		// A backup that crashed or was killed leaves its lock (D28).
		if err = r.Unlock(ctx, repo); err == nil {
			err = r.Prune(ctx, repo)
		}
	case *daemonv1.Command_UnlockRepository:
		err = r.Unlock(ctx, repo)
	case *daemonv1.Command_ForgetSnapshots:
		// An export goes with its backup (D124).
		x := v.ForgetSnapshots
		err = s.removeExports(func(e store.BackupExport) bool {
			return e.RepositoryID == x.GetRepository().GetRepositoryId() && slices.Contains(x.GetSnapshotIds(), e.SnapshotID)
		})
		if err == nil {
			err = r.Unlock(ctx, repo)
		}
		if err == nil {
			err = r.Forget(ctx, repo, x.GetSnapshotIds())
		}
		if err == nil {
			err = s.removeForgotten(ctx, r, repo, x.GetRepository().GetRepositoryId(), x.GetSnapshotIds())
		}
	case *daemonv1.Command_RepositoryStats:
		x := v.RepositoryStats
		mode := restic.StatsRawData
		if x.GetMode() == daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE {
			mode = restic.StatsRestoreSize
		}
		var stats restic.Stats
		stats, err = r.Stats(ctx, repo, x.GetSnapshotId(), mode)
		if mode == restic.StatsRawData {
			out.RawBytes = stats.TotalBytes
			out.SnapshotCount = stats.SnapshotCount
		} else {
			out.RestoreSizeBytes = stats.TotalBytes
			out.RestoreFileCount = stats.FileCount
		}
		if err == nil {
			out.BackendBytes, err = treeBytes(ctx, s.root, x.GetRepository().GetRepositoryId())
		}
	case *daemonv1.Command_SampleRestore:
		x := v.SampleRestore
		files := x.GetMaxFiles()
		if files == 0 {
			files = 64
		}
		size := x.GetMaxBytes()
		if size == 0 {
			size = 256 << 20
		}
		var report restic.SampleReport
		report, err = r.VerifySample(ctx, repo, x.GetSnapshotId(), restic.SampleSelection{MaxFiles: int(files), MaxBytes: size})
		out.SampleOk = err == nil
		if report.Files < 0 || report.Files > 64 {
			return nil, invalid()
		}
		out.SampleFiles = uint32(report.Files)
	case *daemonv1.Command_ListSnapshots:
		return listSnapshots(ctx, r, repo, v.ListSnapshots)
	case *daemonv1.Command_DeleteRepository:
		id := v.DeleteRepository.GetRepository().GetRepositoryId()
		if err = s.removeExports(func(e store.BackupExport) bool { return e.RepositoryID == id }); err == nil {
			err = s.deleteRepository(ctx, id)
		}
	default:
		return nil, invalid()
	}
	if err == nil {
		err = s.hook("after:management-effect")
	}
	return &daemonv1.CommandResult{Management: out}, err
}

func (s *Service) initialize(ctx context.Context, r Runner, repo restic.Repo, id, password string, file []byte) (*daemonv1.ManagementOutcome, error) {
	// The config file is the durable external init marker. Failed auth to an
	// existing repository must never trigger init over that repository.
	_, err := s.root.Stat(path.Join(id, "config"))
	if errors.Is(err, os.ErrNotExist) {
		if err = r.Init(ctx, repo); err != nil {
			return nil, err
		}
		if err = s.hook("after:init"); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	keys, err := r.KeyList(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := &daemonv1.ManagementOutcome{}
	for _, key := range keys {
		if key.Current {
			out.ServerKeyId = key.ID
		}
	}
	if out.ServerKeyId == "" {
		return nil, runtime.Failure("backup_failed")
	}
	if password != "" {
		// Initialization has no rotation_id field. The repository UUID is a
		// stable unique marker across retries of this bootstrap effect.
		rotation := "rot_" + strings.TrimPrefix(id, "brp_")
		out.RecoveryKeyId, err = s.addKey(ctx, r, repo, rotation, password)
		if err != nil {
			return nil, err
		}
		if err = s.writeRecovery(id, file); err != nil {
			return nil, err
		}
	}
	return out, nil
}
func (s *Service) addKey(ctx context.Context, r Runner, repo restic.Repo, rotation, password string) (string, error) {
	marker := "halvo-rot-" + rotation
	keys, err := r.KeyList(ctx, repo)
	if err != nil {
		return "", err
	}
	id := ""
	for _, key := range keys {
		if key.Host == marker && key.User == "halvo-recovery" {
			if id != "" {
				return "", runtime.Failure("backup_failed")
			}
			id = key.ID
		}
	}
	if id != "" {
		return id, nil
	}
	// rotation and marker are in the panel's durable command before this
	// effect; a crash cannot change them or cause a second key addition.
	id, err = r.KeyAdd(ctx, repo, secret.New(password), marker)
	if err != nil {
		return "", err
	}
	if err = s.hook("after:key-add"); err != nil {
		return "", err
	}
	return id, nil
}
func (s *Service) writeRecovery(id string, b []byte) error {
	var f recovery.File
	if json.Unmarshal(b, &f) != nil || f.RepositoryId != id {
		return invalid()
	}
	if err := s.root.Mkdir(".halvo-recovery", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	name := path.Join(".halvo-recovery", id+"."+f.RecipientFingerprint+".json")
	if old, err := s.root.ReadFile(name); err == nil {
		if slices.Equal(old, b) {
			return nil
		}
		return runtime.Failure("backup_failed")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicfile.Write(s.root, name, b, 0o600)
}

func (s *Service) deleteRepository(ctx context.Context, id string) error {
	// Only frozen restic layout objects are removed; unknown content is
	// evidence and makes deletion fail for an explicit administrative review.
	r, err := s.root.OpenRoot(id)
	if errors.Is(err, os.ErrNotExist) {
		if s.o.Quota != nil {
			if err = s.o.Quota.Deprovision(ctx, id); err != nil {
				return err
			}
		}
		return s.removeSidecars(ctx, id)
	}
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	var remove func(string, int) error
	remove = func(name string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 3 {
			return runtime.Failure("backup_failed")
		}
		f, e := r.Open(name)
		if e != nil {
			return e
		}
		entries, e := f.ReadDir(-1)
		_ = f.Close()
		if e != nil {
			return e
		}
		if len(entries) > 1000000 {
			return invalid()
		}
		for _, entry := range entries {
			p := path.Join(name, entry.Name())
			parts := strings.Split(p, "/")
			allowed := false
			if name == "." {
				allowed = entry.Name() == "config" && !entry.IsDir() || slices.Contains([]string{"data", "index", "keys", "locks", "snapshots"}, entry.Name()) && entry.IsDir()
			} else if parts[0] == "data" && len(parts) == 2 {
				allowed = len(entry.Name()) == 2 && strings.Trim(entry.Name(), "0123456789abcdef") == "" && entry.IsDir()
			} else {
				allowed = hexID.MatchString(entry.Name()) && !entry.IsDir()
			}
			st, e := r.Lstat(p)
			if e != nil {
				return e
			}
			if !allowed || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() && !st.Mode().IsRegular() {
				return runtime.Failure("backup_failed")
			}
			if entry.IsDir() {
				if e = remove(p, depth+1); e != nil {
					return e
				}
			}
			if e = r.Remove(p); e != nil {
				return e
			}
		}
		return nil
	}
	if err = remove(".", 0); err != nil {
		return err
	}
	// r is pinned until all known content has gone. The outer removal is
	// idempotent on retry and cannot delete another repository's directory.
	if err = r.Close(); err != nil {
		return err
	}
	if s.o.Quota != nil {
		err = s.o.Quota.Deprovision(ctx, id)
	} else {
		err = s.root.Remove(id)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.removeSidecars(ctx, id)
}

func (s *Service) removeSidecars(ctx context.Context, id string) error {
	dir, err := s.root.Open(".halvo-recovery")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, e := dir.ReadDir(256)
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return err
			}
			fp, ok := strings.CutPrefix(entry.Name(), id+".")
			if !ok || !strings.HasSuffix(fp, ".json") {
				continue
			}
			fp = strings.TrimSuffix(fp, ".json")
			if !fingerprint.MatchString(fp) {
				continue
			}
			name := path.Join(".halvo-recovery", entry.Name())
			b, e := s.root.ReadFile(name)
			if e != nil {
				return e
			}
			if e = recoveryFile(b, id, fp); e != nil {
				return e
			}
			if e = s.root.Remove(name); e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
		}
		if errors.Is(e, io.EOF) {
			return dir.Sync()
		}
	}
}

// removeForgotten completes a forget: restic skips a snapshot that it cannot
// read and succeeds (TASK-0663). The panel asked to delete exactly these
// snapshots, whose IDs are validated hashes, and execute holds the repository.
func (s *Service) removeForgotten(ctx context.Context, r Runner, repo restic.Repo, repository string, snapshots []string) error {
	for _, id := range snapshots {
		name := path.Join(repository, "snapshots", id)
		if _, err := s.root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := restic.RemoveDamaged(id, func() (string, error) {
			f, err := s.root.Open(name)
			if err != nil {
				return "", err
			}
			defer func() { _ = f.Close() }()
			return restic.SnapshotDigest(f)
		}, func() (bool, error) { return r.Undescribed(ctx, repo, id) },
			func() error { return s.root.Remove(name) }); err != nil {
			return err
		}
		slog.Warn("Removed a damaged backup snapshot", "repository_id", repository, "snapshot_id", id)
	}
	return nil
}

// Bound the terminal result as well as each parsed object. Wide suspicious
// tags can require a smaller page; repeat from the original opaque cursor so
// no snapshot is silently skipped and the runner owns cursor construction.
func listSnapshots(ctx context.Context, r Runner, repo restic.Repo, x *daemonv1.ListSnapshots) (*daemonv1.CommandResult, error) {
	cursor := x.GetCursor()
	if x.GetReset_() {
		cursor = ""
	}
	limit := int(x.GetLimit())
	for {
		page, err := r.EnumerateUnknown(ctx, repo, nil, cursor, limit)
		if err != nil {
			return nil, err
		}
		if len(page.Snapshots) > limit || len(page.NextCursor) > 256 {
			return nil, invalid()
		}
		list := &daemonv1.SnapshotList{NextCursor: page.NextCursor, Truncated: page.Truncated, CursorReset: page.CursorReset}
		for _, snap := range page.Snapshots {
			if !hexID.MatchString(snap.ID) {
				return nil, invalid()
			}
			if x.GetTag() != "" && !slices.Contains(snap.Tags, x.GetTag()) {
				continue
			}
			if snap.Tree == "" {
				// Damaged: the ID alone, without a time.
				list.Snapshots = append(list.Snapshots, &daemonv1.SnapshotInfo{Id: snap.ID})
				continue
			}
			tags := snap.Tags
			if len(tags) > 32 || slices.ContainsFunc(tags, func(tag string) bool { return len(tag) > 512 || strings.ContainsAny(tag, "\x00\r\n") }) {
				tags = nil // The panel refuses them, but the snapshot is readable.
			}
			list.Snapshots = append(list.Snapshots, &daemonv1.SnapshotInfo{Id: snap.ID, Time: timestamppb.New(snap.Time), Tags: tags, TreeId: treeID(snap.Tree)})
		}
		result := &daemonv1.CommandResult{Snapshots: list}
		if proto.Size(result) <= 384<<10 {
			return result, nil
		}
		if limit == 1 {
			return nil, invalid()
		}
		limit = max(1, limit/2)
	}
}
