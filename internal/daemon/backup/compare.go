package backup

import (
	"context"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
)

// CompareBackup executes a metadata-only read under the journaled repository
// lease. The owning actor checks node/lifecycle state and retains the root.
// Neither the live data tree nor its contents are mounted into restic.
func (s *Service) CompareBackup(ctx context.Context, c *store.Command, b *daemonv1.CompareBackup, root *fs.Root) (*daemonv1.CommandResult, error) {
	s.workersMu.Lock()
	if s.closed {
		s.workersMu.Unlock()
		return s.terminal(c, context.Canceled)
	}
	s.wg.Add(1)
	s.workersMu.Unlock()
	defer s.wg.Done()
	deadline := minTime(c.ExecutionDeadline, time.Now().Add(time.Minute))
	c.Backup.Deadline = minTime(c.Backup.Deadline, deadline)
	ctx, cancel := context.WithDeadline(ctx, c.Backup.Deadline)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	if b == nil || root == nil {
		return s.terminal(c, invalid())
	}
	return s.execute(ctx, c, b.GetRepository(), Mounts{DownloadLimitKiB: s.downloadLimit(ctx, b.GetDownloadLimitKib()), ReadOnlyRepository: true}, func(ctx context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
		lister, ok := r.(interface {
			Ls(context.Context, restic.Repo, string, int, func(restic.ListEntry) error) error
		})
		if !ok {
			return nil, runtime.Failure("not_implemented")
		}
		maxEntries := int(b.GetMaxEntries())
		// Leave the full lease/process deadline intact for fencing, durable
		// settlement and delivery of a bounded prefix before command expiry.
		scanCtx, stopScan := context.WithDeadline(ctx, c.Backup.Deadline.Add(-5*time.Second))
		defer stopScan()
		out, err := mergeComparison(scanCtx, maxEntries, func(ctx context.Context, visit func(fs.MetadataEntry) error) error {
			return lister.Ls(ctx, repo, b.GetSnapshotId(), maxEntries, func(e restic.ListEntry) error {
				if !strings.HasPrefix(e.Path, "/data/") {
					return restic.ErrJSON
				}
				kind := e.Type
				switch kind {
				case "file", "dir", "symlink":
				case "dev", "chardev", "fifo", "socket", "irregular":
					kind = "other"
				default:
					return restic.ErrJSON
				}
				return visit(fs.MetadataEntry{Name: strings.TrimPrefix(e.Path, "/data/"), Type: kind, Size: e.Size, ModTime: e.ModTime})
			})
		}, func(ctx context.Context, visit func(fs.MetadataEntry) error) error {
			return root.WalkMetadata(ctx, maxEntries, visit)
		})
		if err != nil {
			return nil, err
		}
		if proto.Size(out) > 64<<10 {
			return nil, runtime.Failure("backup_failed")
		}
		return &daemonv1.CommandResult{CompareBackup: out}, nil
	})
}

func repositoryReader(c *store.Command) bool {
	return c.Action == "download" || c.Action == "compare-backup"
}
