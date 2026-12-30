package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Groups fences only Halvo restic attempts; it never signals host PIDs by
// name. Empty confirmation is required before a fenced status can be emitted.
type Groups interface {
	Open(context.Context, string) (*os.File, error)
	Fence(context.Context, string) error
	Leftovers(context.Context) ([]string, error)
}
type Cgroups struct{ Root string }

func (g Cgroups) root() string {
	if g.Root != "" {
		return g.Root
	}
	return "/sys/fs/cgroup/halvod.slice"
}
func validAttempt(id string) bool {
	return ids.Valid(ids.BackupAttempt, id) || ids.Valid(ids.Command, id) || ids.Valid(ids.Restore, id) || ids.Valid(ids.BackupDownload, id)
}
func (g Cgroups) Open(ctx context.Context, id string) (*os.File, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !validAttempt(id) {
		return nil, errors.New("backup: invalid attempt")
	}
	if err := os.MkdirAll(g.root(), 0700); err != nil {
		return nil, err
	}
	return openGroup(g.root(), "restic-"+id)
}

// openGroup makes the group name below root, if there is none, and opens it.
func openGroup(root, name string) (*os.File, error) {
	p := filepath.Join(root, name)
	if err := os.Mkdir(p, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return r.Open(name)
}
func (g Cgroups) Leftovers(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(g.root())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		id, ok := strings.CutPrefix(e.Name(), "restic-")
		if ok && e.IsDir() && validAttempt(id) {
			out = append(out, id)
		}
	}
	return out, nil
}
func (g Cgroups) Fence(ctx context.Context, id string) error {
	if !validAttempt(id) {
		return errors.New("backup: invalid attempt")
	}
	return fenceGroup(ctx, filepath.Join(g.root(), "restic-"+id))
}

// fenceGroup kills every process of the group p, waits until it is empty and
// removes it.
func fenceGroup(ctx context.Context, p string) error {
	if err := os.WriteFile(filepath.Join(p, "cgroup.kill"), []byte("1"), 0600); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, e := os.Stat(p); errors.Is(e, os.ErrNotExist) {
				return nil
			}
		}
		return err
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		r, e := os.OpenRoot(p)
		if e != nil {
			return e
		}
		b, err := r.ReadFile("cgroup.events")
		_ = r.Close()
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "populated 0\n") {
			return os.Remove(p)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
