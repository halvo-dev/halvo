package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/halvo/halvo/internal/daemon/legacyvolume"
)

// CanceledForDelete is the terminal phase of a migration stopped by the
// server's deletion (SPEC-0005 D47 (1)).
const CanceledForDelete = "canceled_for_delete"

// ErrCanceledForDelete ends a Migrate of a server being deleted.
var ErrCanceledForDelete = errors.New("migrate: canceled for the server's deletion")

type activeMigration struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// begin registers a running Migrate of id; a server being deleted is
// refused, so no migration starts once its deletion is fenced.
func (j *Job) begin(ctx context.Context, id string) (context.Context, func(), error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.deleting[id] {
		return nil, nil, ErrCanceledForDelete
	}
	if j.active == nil {
		j.active = map[string]*activeMigration{}
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &activeMigration{cancel: cancel, done: make(chan struct{})}
	j.active[id] = a
	return ctx, func() {
		cancel()
		j.mu.Lock()
		if j.active[id] == a {
			delete(j.active, id)
		}
		j.mu.Unlock()
		close(a.done)
	}, nil
}

func (j *Job) deletingServer(id string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.deleting[id]
}

// CancelForDelete is the fenced phase's part of SPEC-0005 D47 (1): a
// running migration of id is stopped at its phase boundary (its context is
// canceled; every phase is idempotent and journaled before its effect, so
// the journal stays at a boundary) and the row is journaled
// canceled_for_delete. No migration of id runs afterwards. Idempotent.
func (j *Job) CancelForDelete(ctx context.Context, id string) error {
	j.mu.Lock()
	if j.deleting == nil {
		j.deleting = map[string]bool{}
	}
	j.deleting[id] = true
	a := j.active[id]
	j.mu.Unlock()
	if a != nil {
		a.cancel()
		select {
		case <-a.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m, err := j.DB.Migration(ctx, id)
	if err != nil || m == nil || m.Phase == Done || m.Phase == CanceledForDelete {
		return err
	}
	if m.ErrorCode == "" {
		m.ErrorCode = CanceledForDelete
	}
	m.Phase, m.PhaseDeadline = CanceledForDelete, time.Time{}
	return j.DB.SetMigration(ctx, id, m)
}

// Leftovers removes what a migration of id left on the node (SPEC-0005
// D47 (4)), after CancelForDelete: the read-only source mount and its loop
// device, a legacy loop volume still mounted on the data directory, the copy
// reservation, the legacy image file and the source mount point. The
// staging directory below --servers-dir is server data and is removed by
// the caller through fs.Purge (stagingPurge, D64); it is called only when
// the row names a staging directory. Every step is idempotent.
func (j *Job) Leftovers(ctx context.Context, id string, stagingPurge func(ctx context.Context) error) error {
	m, err := j.DB.Migration(ctx, id)
	if err != nil {
		return err
	}
	j.unmount(ctx, id)
	if mp := j.Dirs.Mountpoint(id); mp != "" {
		if err = legacyvolume.DetachFromDataDir(ctx, j.Host, mp, j.imageOf(id, m)); err != nil {
			return err
		}
	}
	if m == nil {
		return nil
	}
	if err = legacyvolume.DetachFromDataDir(ctx, j.Host, j.source(id), j.imageOf(id, m)); err != nil {
		return err
	}
	j.release(id, m)
	if stagingPurge != nil {
		if err = stagingPurge(ctx); err != nil {
			return err
		}
	}
	if m.Image != "" {
		// The image is one regular file named by the daemon; a link at its
		// name is removed itself, never followed.
		if err = os.Remove(m.Image); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = syncDir(filepath.Dir(m.Image))
	}
	// The (unmounted, empty) source mount point and its directory; a
	// non-empty one is left in place and logged.
	for _, dir := range []string{j.source(id), filepath.Join(j.StateDir, "migration", id)} {
		if err = os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			j.logger().Warn("migration state directory not removed", "server_id", id, "error", err.Error())
		}
	}
	return nil
}
