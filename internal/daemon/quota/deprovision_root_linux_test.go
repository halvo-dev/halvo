//go:build linux && halvo_root

package quota

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

// AC-60 (D69): on a real self bind mount of an XFS filesystem with project
// quotas, fs.Purge with KeepRoot empties the root and leaves the mount and
// the root; quota.Deprovision unmounts, releases the project and removes
// the root; a crash right before and right after the unmount and right
// before and right after the final rmdir resumes to the same end state;
// Deprovision on a non-empty root refuses.
// AC: SPEC-0005 AC-60
func TestRootPurgeThenDeprovision(t *testing.T) {
	// Hook points: right before and right after the unmount, right before
	// and right after the final rmdir.
	for _, crash := range []string{"", "before-unmount", "unmount", "before-rmdir", "rmdir"} {
		t.Run("crash="+crash, func(t *testing.T) {
			c := rootConfig(t, filesystem(t, "xfs"))
			m := detectRoot(t, c)
			id := ids.New(ids.Server)
			if err := m.Provision(t.Context(), id, 8<<20); err != nil {
				t.Fatal(err)
			}
			root := m.Dir(id)
			outside := filepath.Join(filepath.Dir(c.ServersDir), "host-file")
			if err := os.WriteFile(outside, []byte("host"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"data/world/region", "recovery/.halvo-tmp"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o750); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "data/world/region/r.0.0.mca"), make([]byte, 1<<20), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(root, "data/link")); err != nil {
				t.Fatal(err)
			}
			project, ok, err := c.Store.Project(t.Context(), id)
			if err != nil || !ok {
				t.Fatal(project, ok, err)
			}
			if err = m.Deprovision(t.Context(), id); !errors.Is(err, ErrNotEmpty) {
				t.Fatal("Deprovision of a non-empty root", err)
			}
			var cursor fs.PurgeCursor
			for done := false; !done; {
				cursor, done, err = m.Purge(t.Context(), id, cursor, fs.PurgeBudget{Entries: 2})
				if err != nil {
					t.Fatal(err)
				}
			}
			if state, err := m.k.mounted(root); err != nil || state != mountOK {
				t.Fatal("KeepRoot touched the self bind mount", state, err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatal("root not empty or gone", entries, err)
			}
			if b, err := os.ReadFile(outside); err != nil || string(b) != "host" { //nolint:gosec // root test fixture path
				t.Fatal("the symlink target outside was touched", err)
			}
			if crash != "" {
				injected := errors.New("crash")
				m.cfg.Hook = func(got string) error {
					if got == crash {
						return injected
					}
					return nil
				}
				if err = m.Deprovision(t.Context(), id); !errors.Is(err, injected) {
					t.Fatal(err)
				}
				m.cfg.Hook = nil
			}
			// XFS may charge the unlinked inodes until inodegc: the release
			// is pending (retried by the deletion step) until it is free.
			for retry := 0; ; retry++ {
				if err = m.Deprovision(t.Context(), id); !errors.Is(err, ErrReleasePending) || retry == 100 {
					break
				}
				time.Sleep(100 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = m.Deprovision(t.Context(), id); err != nil {
				t.Fatal("second Deprovision", err)
			}
			var st unix.Stat_t
			if err = unix.Lstat(root, &st); !errors.Is(err, unix.ENOENT) {
				t.Fatal("root left", err)
			}
			if mounted, err := mountedAnywhere(root); err != nil || mounted {
				t.Fatal("self bind mount left", mounted, err)
			}
			q, err := m.k.get(project)
			if err != nil || q.Limit != 0 {
				t.Fatal("hard limit left", q, err)
			}
			if _, ok, _ = c.Store.Project(t.Context(), id); ok {
				t.Fatal("project row kept after a completed release")
			}
		})
	}
}

// mountedAnywhere reports whether target is a mount point (mountinfo).
func mountedAnywhere(target string) (bool, error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == target {
			return true, nil
		}
	}
	return false, nil
}
