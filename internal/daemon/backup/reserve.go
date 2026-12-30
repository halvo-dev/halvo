package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
)

// reserveInterval is the pause between two looks at the free space while a
// backup writes to the disk of the node. What restic writes in one of them, and
// until it is dead, can go into the reserve.
const reserveInterval = 250 * time.Millisecond

// reserveWatch is what the service needs to end a backup in front of the reserve.
type reserveWatch struct {
	free func() (uint64, error) // freeBytes; tests replace it
	// staleLocks are the names of the locks that ended backups left behind, by
	// repository (dropStaleLocks). Under mu of the service.
	staleLocks map[string][]string
}

// withinReserve runs write, which is restic's backup. The space for a
// repository on the node was reserved from what the server used before, and a
// running server can grow. So the free space counts as well (S-06): when it is
// below the reserve, restic is killed, everything that it wrote is removed, and
// the backup ends with disk_reserve_exceeded. A backup that is complete by then
// stays. A repository elsewhere has its bound there (D87).
func (s *Service) withinReserve(ctx context.Context, c *store.Command, access *daemonv1.RepositoryAccess, write func(context.Context) (restic.Summary, error)) (restic.Summary, error) {
	if access.GetKind() != daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL {
		return write(ctx)
	}
	repo, err := s.root.OpenRoot(c.Backup.RepositoryID)
	if err != nil {
		return restic.Summary{}, err
	}
	defer func() { _ = repo.Close() }()
	before, err := writtenFiles(repo)
	if err != nil {
		return restic.Summary{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		defer close(ended)
		tick := time.NewTicker(reserveInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			free, err := s.reserve.free()
			if err == nil && free < uint64(s.o.Reserve) { //nolint:gosec // New refuses a negative reserve
				err = runtime.Failure("disk_reserve_exceeded")
			}
			if err != nil {
				ended <- err
				cancel()
				return
			}
		}
	}()
	summary, err := write(ctx)
	cancel()
	reason := <-ended
	if err == nil || reason == nil {
		return summary, err
	}
	// Nothing is removed while restic may still write. Without this proof the
	// command gets no result either (execute).
	if e := s.fence(c.Backup.ID); e != nil {
		return restic.Summary{}, reason
	}
	if e := s.removeWritten(repo, c.Backup.RepositoryID, before); e != nil {
		slog.Warn("files of an ended backup stay until the next prune", "repository_id", c.Backup.RepositoryID, "attempt_id", c.Backup.ID, "error", e.Error())
	}
	return restic.Summary{}, reason
}

// freeBytes is the free space of the disk that has the repositories.
func (s *Service) freeBytes() (uint64, error) {
	f, err := s.root.Open(".")
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Statfs_t
	if err = unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	if st.Bsize < 1 {
		return 0, invalid()
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// writtenName reads the name of a file that restic writes: the hash of its
// content, with a suffix until it is complete. The start of the hash is enough
// to tell files apart. Any other name is unknown content, which stays (D86).
func writtenName(e fs.DirEntry) (uint64, bool) {
	id, _, _ := strings.Cut(e.Name(), "-tmp-")
	if !e.Type().IsRegular() || !hexID.MatchString(id) {
		return 0, false
	}
	n, err := strconv.ParseUint(id[:16], 16, 64)
	return n, err == nil
}

// writtenDirs are the directories that a backup adds files to besides its lock,
// in the order in which they can be removed: a snapshot refers to the index,
// and the index to the packs in data. A pack that nothing refers to does no
// harm, but an index with a missing pack would damage the next backup.
func writtenDirs() []string {
	dirs := []string{"snapshots", "index"}
	for i := range 256 {
		dirs = append(dirs, fmt.Sprintf("data/%02x", i))
	}
	return dirs
}

// writtenFiles lists the files in writtenDirs, sorted. The caller is the only
// writer of the repository (execute), so what is not in this list afterwards is
// from the backup that ran in between.
func writtenFiles(repo *os.Root) ([]uint64, error) {
	var out []uint64
	for _, dir := range writtenDirs() {
		entries, err := fs.ReadDir(repo.FS(), dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if n, ok := writtenName(e); ok {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// removeWritten removes the files that are not in before, and marks the locks.
// The first error ends it, so that nothing is lost that another file refers to.
func (s *Service) removeWritten(repo *os.Root, id string, before []uint64) error {
	locks, err := fs.ReadDir(repo.FS(), "locks")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	for _, e := range locks {
		if _, ok := writtenName(e); ok {
			s.reserve.staleLocks[id] = append(s.reserve.staleLocks[id], e.Name())
		}
	}
	s.mu.Unlock()
	for _, dir := range writtenDirs() {
		entries, err := fs.ReadDir(repo.FS(), dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		removed := false
		for _, e := range entries {
			n, ok := writtenName(e)
			if !ok {
				continue
			}
			if _, old := slices.BinarySearch(before, n); old {
				continue
			}
			err := s.hook("before:remove-written")
			if err == nil {
				err = repo.Remove(path.Join(dir, e.Name()))
			}
			if err != nil {
				return err
			}
			removed = true
		}
		if removed {
			if err := syncDir(repo, dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func syncDir(repo *os.Root, dir string) error {
	f, err := repo.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// dropStaleLocks removes the locks that a killed restic left behind once no
// download reads the repository: then nobody holds one of those that were there
// when it was killed. restic itself keeps them for half an hour, because the
// process ID in them is always in use in the namespaces of the sandbox. The
// caller holds mu.
func (s *Service) dropStaleLocks(id string) {
	if s.readers[id] > 0 || len(s.reserve.staleLocks[id]) == 0 {
		return
	}
	if repo, err := s.root.OpenRoot(id); err == nil {
		for _, name := range s.reserve.staleLocks[id] {
			_ = repo.Remove(path.Join("locks", name)) // if it fails, restic takes it for stale later
		}
		_ = repo.Close()
	}
	delete(s.reserve.staleLocks, id)
}
