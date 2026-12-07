//go:build linux && halvo_root

package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC-30 (D47 (1), (4)): a loop-volume migration is stopped at its phase
// boundary by the server's deletion and journaled canceled_for_delete; no
// migration of the server runs afterwards; its staging directory (through
// fs.Purge), the legacy image and the read-only loop mount are removed.
// AC: SPEC-0005 AC-30
func TestCancelForDeleteAndLeftovers(t *testing.T) {
	n := newNode(t)
	id := ids.New(ids.Server)
	img := n.legacy(id, 0)
	m := n.detect(id)
	reached, resume := make(chan struct{}), make(chan struct{})
	n.job.Hook = func(phase string) error {
		if phase == Copying {
			close(reached)
			<-resume
		}
		return nil
	}
	migrated := make(chan error, 1)
	go func() { migrated <- n.job.Migrate(context.Background(), id, m) }()
	<-reached
	canceled := make(chan error, 1)
	go func() { canceled <- n.job.CancelForDelete(context.Background(), id) }()
	select {
	case err := <-canceled:
		t.Fatal("CancelForDelete returned while the migration runs", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(resume)
	if err := <-migrated; err == nil {
		t.Fatal("the migration went on")
	}
	must(t, <-canceled)
	row, err := n.db.Migration(context.Background(), id)
	must(t, err)
	if row.Phase != CanceledForDelete || row.Staging == "" {
		t.Fatal("journal", row)
	}
	if err = n.job.Migrate(context.Background(), id, row); !errors.Is(err, ErrCanceledForDelete) {
		t.Fatal("a migration ran after the fence", err)
	}
	if err = n.job.Pass(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	staging := row.Staging
	must(t, os.WriteFile(filepath.Join(staging, "partial"), []byte("x"), 0o600))
	must(t, os.Symlink("/etc/shadow", filepath.Join(staging, "shadow")))
	purge := func(ctx context.Context) error {
		var cursor fs.PurgeCursor
		for {
			next, done, err := n.quota.PurgeStaging(ctx, id, cursor, fs.PurgeBudget{})
			if err != nil || done {
				return err
			}
			cursor = next
		}
	}
	must(t, n.job.Leftovers(context.Background(), id, purge))
	must(t, n.job.Leftovers(context.Background(), id, purge)) // idempotent
	for _, p := range []string{staging, img} {
		if _, err = os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("leftover", p, err)
		}
	}
	if _, err = os.Stat("/etc/shadow"); err != nil {
		t.Fatal("the symlink target was touched", err)
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	must(t, err)
	for _, target := range []string{n.job.source(id), filepath.Join(n.servers, id)} {
		for _, line := range strings.Split(string(mountinfo), "\n") {
			if f := strings.Fields(line); len(f) > 4 && f[4] == target && strings.Contains(line, "/dev/loop") {
				t.Fatal("loop mount left at", target)
			}
		}
	}
}
