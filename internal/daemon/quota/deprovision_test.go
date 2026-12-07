//go:build linux || darwin

package quota

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
	"golang.org/x/sys/unix"
)

// AC-60 (D69), § Package APIs: Deprovision unmounts the self bind mount,
// removes the hard limit, removes the empty root and frees the project row
// only without kernel usage; every step is idempotent and a non-empty root
// is refused.
// AC: SPEC-0005 AC-60
func TestDeprovision(t *testing.T) {
	m, k, s, id := testManager(t)
	ctx := context.Background()
	provisioned(t, m, k, s, id)
	project := s.rows[id]
	if k.mounts[m.Dir(id)] != mountOK || k.quotas[project].Limit == 0 {
		t.Fatal("provisioned state", k.mounts, k.quotas)
	}
	if err := os.WriteFile(filepath.Join(m.Dir(id), "left"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Deprovision(ctx, id); !errors.Is(err, ErrNotEmpty) {
		t.Fatal("non-empty root", err)
	}
	if k.mounts[m.Dir(id)] != mountOK || k.quotas[project].Limit == 0 {
		t.Fatal("a refused Deprovision changed something")
	}
	// fs.Purge with KeepRoot empties it and keeps the root (D69).
	var cursor fs.PurgeCursor
	for done := false; !done; {
		var err error
		cursor, done, err = m.Purge(ctx, id, cursor, fs.PurgeBudget{})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(m.Dir(id)); err != nil {
		t.Fatal("KeepRoot removed the root", err)
	}
	if err := m.Deprovision(ctx, id); err != nil {
		t.Fatal(err)
	}
	if k.mounts[m.Dir(id)] != mountNone || k.quotas[project].Limit != 0 {
		t.Fatal("mount or limit left", k.mounts, k.quotas)
	}
	if _, err := os.Stat(m.Dir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("root left", err)
	}
	if _, ok := s.rows[id]; ok {
		t.Fatal("project row kept without kernel usage")
	}
	if exists, err := m.Exists(id); err != nil || exists {
		t.Fatal("Exists", exists, err)
	}
	writes := k.writes
	if err := m.Deprovision(ctx, id); err != nil || k.writes != writes {
		t.Fatal("second Deprovision", err, k.writes-writes)
	}
}

// The ID stays reserved while the kernel still charges it (XFS inodegc).
func TestDeprovisionKeepsChargedProject(t *testing.T) {
	m, k, s, id := testManager(t)
	ctx := context.Background()
	provisioned(t, m, k, s, id)
	project := s.rows[id]
	q := k.quotas[project]
	q.Used = 4096
	k.quotas[project] = q
	if err := m.Deprovision(ctx, id); !errors.Is(err, ErrReleasePending) {
		t.Fatal("a charged project must not report a completed release", err)
	}
	if _, ok := s.rows[id]; !ok {
		t.Fatal("project row freed while the kernel reports usage")
	}
	q = k.quotas[project]
	q.Used = 0
	k.quotas[project] = q
	if err := m.Deprovision(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.rows[id]; ok {
		t.Fatal("project row not freed once the usage is gone")
	}
}

// A crash before or after the unmount and before or after the final rmdir
// resumes to the same end state.
func TestDeprovisionCrashResume(t *testing.T) {
	for _, step := range []string{"before-unmount", "unmount", "unlimit", "before-rmdir", "rmdir"} {
		t.Run(step, func(t *testing.T) {
			m, k, s, id := testManager(t)
			ctx := context.Background()
			provisioned(t, m, k, s, id)
			crash := errors.New("crash")
			m.cfg.Hook = func(got string) error {
				if got == step {
					return crash
				}
				return nil
			}
			if err := m.Deprovision(ctx, id); !errors.Is(err, crash) {
				t.Fatal(err)
			}
			m.cfg.Hook = nil
			if err := m.Deprovision(ctx, id); err != nil {
				t.Fatal(err)
			}
			var st unix.Stat_t
			if err := unix.Stat(m.Dir(id), &st); !errors.Is(err, unix.ENOENT) || k.mounts[m.Dir(id)] != mountNone {
				t.Fatal("end state", err, k.mounts)
			}
			if _, ok := s.rows[id]; ok {
				t.Fatal("row left")
			}
		})
	}
}

// provisioned is the state Provision leaves (the fake kernel keys mounts by
// the trusted data directory path): directory, project row and attribute,
// hard limit, self bind mount.
func provisioned(t *testing.T, m *Manager, k *fakeKernel, s *memoryStore, id string) {
	t.Helper()
	if err := os.Mkdir(m.Dir(id), 0o750); err != nil {
		t.Fatal(err)
	}
	project := uint32(101)
	s.rows[id] = project
	k.attrs[m.Dir(id)] = attributes{ID: project, Inherit: true}
	k.quotas[project] = kernelQuota{Limit: 64 << 20, Occupied: true}
	k.mounts[m.Dir(id)] = mountOK
}

func TestPurgeRefusesInvalidID(t *testing.T) {
	m, _, _, _ := testManager(t)
	if _, _, err := m.Purge(context.Background(), "../x", fs.PurgeCursor{}, fs.PurgeBudget{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal(err)
	}
	if err := m.Deprovision(context.Background(), "../x"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal(err)
	}
}
