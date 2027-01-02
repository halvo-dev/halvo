package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ProjectStore separates the backup allocator's probe identity from the data
// allocator while retaining the shared durable project table.
type ProjectStore struct{ DB *store.Store }

func (p ProjectStore) Project(ctx context.Context, id string) (uint32, bool, error) {
	return p.DB.Project(ctx, "backup:"+id)
}
func (p ProjectStore) Insert(ctx context.Context, id string, n uint32) error {
	return p.DB.Insert(ctx, "backup:"+id, n)
}
func (p ProjectStore) DeleteProject(ctx context.Context, id string) error {
	return p.DB.DeleteProject(ctx, "backup:"+id)
}
func (p ProjectStore) Projects(ctx context.Context) (map[string]uint32, error) {
	rows, e := p.DB.Projects(ctx)
	out := map[string]uint32{}
	for k, v := range rows {
		if id, ok := strings.CutPrefix(k, "backup:"); ok {
			out[id] = v
		}
	}
	return out, e
}

func (s *Service) Measure(ctx context.Context) (*daemonv1.BackupsDirUsage, error) {
	// Profile bytes written from here on may or may not be seen by the walk;
	// they stay charged until the next measurement (conservative).
	s.mu.Lock()
	profileMark := s.profileCommitted
	s.mu.Unlock()
	// Exports have their own budget (D124).
	used, err := treeBytes(ctx, s.root, ".", exportsDir)
	if err != nil {
		return nil, err
	}
	f, err := s.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Statfs_t
	if err = unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Bsize < 1 || uint64(st.Bsize) > math.MaxUint64/max(st.Blocks, 1) {
		return nil, invalid()
	}
	maxBytes := st.Blocks * uint64(st.Bsize) / 2
	settings, err := s.o.Store.NodeSettings(ctx)
	if err != nil {
		return nil, err
	}
	if settings.GetBackupLocalMaxBytes() > 0 {
		maxBytes = settings.GetBackupLocalMaxBytes()
	}
	if maxBytes > math.MaxInt64 {
		return nil, invalid()
	}
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var count uint32
	for _, e := range entries {
		if ids.Valid(ids.BackupRepository, e.Name()) && e.IsDir() {
			count++
		}
	}
	u := &daemonv1.BackupsDirUsage{UsedBytes: used, MaxBytes: maxBytes, FreeBytes: st.Bavail * uint64(st.Bsize), RepositoryCount: count, QuotaEnforced: s.o.Quota != nil && s.o.Quota.Mode() != quota.ModeMeasured, MeasuredAt: timestamppb.Now()}
	s.mu.Lock()
	s.usage = proto.Clone(u).(*daemonv1.BackupsDirUsage)
	s.profileMeasured = profileMark
	s.mu.Unlock()
	return u, nil
}

// treeBytes counts every entry, including unknown layout content. It never
// follows symlinks, and time/entry/depth budgets make measurement fail closed.
// An entry below name that vanishes meanwhile, like the lock file of a download
// that ends, counts nothing.
// Entries named skip directly below name are left out.
func treeBytes(ctx context.Context, r *os.Root, name string, skip ...string) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var total uint64
	count := 0
	var walk func(string, int) error
	walk = func(name string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > 10000000 || depth > 256 {
			return runtime.Failure("backup_storage_limit")
		}
		st, err := r.Lstat(name)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return runtime.Failure("backup_storage_limit")
		}
		n := st.Size()
		if n < 0 {
			return invalid()
		}
		if uint64(n) > math.MaxUint64-total {
			return invalid()
		}
		total += uint64(n)
		if !st.IsDir() {
			if !st.Mode().IsRegular() {
				return invalid()
			}
			return nil
		}
		f, err := r.Open(name)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		for {
			entries, e := f.ReadDir(256)
			if e != nil && !errors.Is(e, io.EOF) {
				return e
			}
			for _, v := range entries {
				if depth == 0 && slices.Contains(skip, v.Name()) {
					continue
				}
				if err := walk(path.Join(name, v.Name()), depth+1); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			if errors.Is(e, io.EOF) {
				return nil
			}
		}
	}
	err := walk(name, 0)
	return total, err
}

func (s *Service) admit(ctx context.Context, id string, growth uint64) (func(), error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	u, err := s.Measure(ctx)
	if err != nil {
		return nil, err
	}
	if u.UsedBytes >= u.MaxBytes || s.reserved > u.MaxBytes-u.UsedBytes {
		return nil, runtime.Failure("backup_storage_limit")
	}
	remaining := u.MaxBytes - u.UsedBytes - s.reserved
	growth = min(growth, remaining)
	if growth > math.MaxInt64 {
		return nil, invalid()
	}
	r, err := s.o.Ledger.Reserve(ctx, s.o.BackupsDir, s.o.Reserve, int64(growth))
	if err != nil {
		return nil, runtime.Failure("disk_reserve_exceeded")
	}
	if s.o.Quota != nil {
		// All already-existing repositories count against the node budget;
		// the new writer's hard ceiling is its current bytes plus remaining.
		repoBytes, e := treeBytes(ctx, s.root, id)
		if errors.Is(e, fs.ErrNotExist) {
			repoBytes = 0
			e = nil
		}
		if e == nil {
			e = s.o.Quota.Provision(ctx, id, int64(min(repoBytes+remaining, uint64(math.MaxInt64-1024))))
		}
		if e != nil {
			r.Release()
			return nil, e
		}
	}
	s.reserved += growth
	return func() { s.admission.Lock(); s.reserved -= growth; r.Release(); s.admission.Unlock() }, nil
}

func (s *Service) Reports(ctx context.Context) []*daemonv1.ConnectRequest {
	s.mu.Lock()
	due := time.Since(s.lastUsage) >= time.Minute
	if due {
		s.lastUsage = time.Now()
	}
	s.mu.Unlock()
	var out []*daemonv1.ConnectRequest
	if due {
		if u, e := s.Measure(ctx); e == nil {
			out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_BackupsDirUsage{BackupsDirUsage: u}})
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.progress {
		out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_BackupProgress{BackupProgress: proto.Clone(p).(*daemonv1.BackupProgress)}})
	}
	return out
}
