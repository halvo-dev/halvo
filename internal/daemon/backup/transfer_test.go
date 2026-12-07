package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0011 M3 (review): a received repository must hold only the restic
// layout; and a transferred repository is removed whatever it contains,
// links and foreign names included, without following a link.
func TestTransferRepositoryLayoutAndRemoval(t *testing.T) {
	f := newFixture(t)
	id := ids.New(ids.BackupRepository)
	if err := f.s.ProvisionTransferRepository(t.Context(), id, 1<<20); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.dir, "backups", id)
	hex := strings.Repeat("ab", 32)
	for _, p := range []string{"data/ab", "keys", "index", "snapshots", "locks"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"config", "data/ab/" + hex, "keys/" + hex, "index/" + hex, "snapshots/" + hex} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.CheckTransferLayout(t.Context(), id); err != nil {
		t.Fatal("restic layout refused:", err)
	}
	outside := filepath.Join(f.dir, "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []func() error{
		func() error { return os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0600) },
		func() error { return os.Symlink(outside, filepath.Join(dir, "keys", strings.Repeat("cd", 32))) },
		func() error { return os.WriteFile(filepath.Join(dir, "data/ab/not-hex"), []byte("x"), 0600) },
	} {
		if err := bad(); err != nil {
			t.Fatal(err)
		}
		if err := f.s.CheckTransferLayout(t.Context(), id); runtime.Code(err) != "transfer_verification_failed" {
			t.Fatal("foreign entry accepted:", err)
		}
	}
	if err := f.s.RemoveTransferRepository(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if exists, _ := f.s.TransferRepositoryExists(id); exists {
		t.Fatal("repository left")
	}
	b, err := os.ReadFile(outside) //nolint:gosec // test temp dir
	if err != nil || string(b) != "keep" {
		t.Fatal("a link target was touched", err)
	}
}

// SPEC-0011 D47(3): a repository section is reserved against the node's
// repository budget and the backups filesystem; the reservation counts until
// it is released (once), and a section above the remaining budget is
// refused with backup_storage_limit. Without a quota manager the bind of a
// published repository does nothing.
func TestTransferRepositoryReservation(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if err := f.db.SetNodeSettings(ctx, &daemonv1.NodeSettings{BackupLocalMaxBytes: 8 << 20}); err != nil {
		t.Fatal(err)
	}
	before, err := f.s.TransferRepositoryBudget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hold, release, err := f.s.ReserveTransferRepository(ctx, 3<<20)
	if err != nil || hold.Bytes() != 3<<20 {
		t.Fatal(hold, err)
	}
	if during, _ := f.s.TransferRepositoryBudget(ctx); during != before-3<<20 {
		t.Fatalf("budget %d during the reservation, %d before", during, before)
	}
	if _, _, err = f.s.ReserveTransferRepository(ctx, before-3<<20+1); runtime.Code(err) != "backup_storage_limit" {
		t.Fatal("reservation above the remaining budget:", err)
	}
	release()
	release()
	if after, _ := f.s.TransferRepositoryBudget(ctx); after != before || hold.Bytes() != 0 {
		t.Fatalf("budget %d after the release, %d before; %d held", after, before, hold.Bytes())
	}
	id := ids.New(ids.BackupRepository)
	if err = f.s.ProvisionTransferRepository(ctx, id, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err = f.s.BindTransferRepository(ctx, id, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err = f.s.BindTransferRepository(ctx, "../"+id, 1<<20); runtime.Code(err) != "validation_failed" {
		t.Fatal("invalid repository ID bound:", err)
	}
}
