package backup

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/recovery"
)

// budgetService opens a Service over dir (reused across a "restart") whose
// backups directory is limited to limit bytes.
func budgetService(t *testing.T, dir string, limit uint64) *Service {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "state"), 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), Options{Store: db, BackupsDir: filepath.Join(dir, "backups"), Ledger: fs.NewLedger(), Groups: &fakeGroups{dir: dir},
		Factory: func(Mounts, *os.File) (Runner, func(), error) { return &fakeRunner{}, func() {}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{BackupLocalMaxBytes: limit}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); _ = db.Close() })
	return s
}

// sealedProfile returns a D116 file of a random plaintext of size n.
func sealedProfile(t *testing.T, n int, created time.Time) (string, []byte) {
	t.Helper()
	_, pub, err := mustSecret(t).KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, n)
	_, _ = rand.Read(plain)
	f, err := recovery.SealProfile(pub, "ins_01m834d12we2e8b2v8d8353hcz", created, "v1.0.0", plain)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	name, _ := f.Name()
	return name, b
}

func budgetUsed(t *testing.T, s *Service) (used, limit uint64) {
	t.Helper()
	u, err := s.Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return u.UsedBytes, u.MaxBytes
}

// S-06 (TASK-0415 review): chunks written between two usage measurements
// are charged, so contiguous chunks cannot exceed the configured maximum.
// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileChunksChargeTheCachedBudget(t *testing.T) {
	s := budgetService(t, t.TempDir(), 1<<20)
	f := &profileFixture{s: s}
	f.name, f.file = sealedProfile(t, 2<<20, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	budgetUsed(t, s) // the cached usage the chunks are admitted against
	if err := f.submit(t, f.chunk(0, ProfileChunkMax)); err != nil {
		t.Fatal(err)
	}
	refused(t, f.submit(t, f.chunk(ProfileChunkMax, 2*ProfileChunkMax)), "backup_storage_limit")
	if used, limit := budgetUsed(t, s); used > limit {
		t.Fatalf("used %d of %d", used, limit)
	}
}

// Several small files before the next measurement: each publish charges the
// partial and the published copy; the file that would cross the limit is
// refused and nothing above the limit is ever on disk.
// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileFilesChargeTheCachedBudget(t *testing.T) {
	s := budgetService(t, t.TempDir(), 1<<20)
	budgetUsed(t, s)
	accepted := 0
	for i := range 4 {
		name, file := sealedProfile(t, 200<<10, time.Date(2026, 12, 2, 10, i, 0, 0, time.UTC))
		f := &profileFixture{s: s, name: name, file: file}
		err := f.submit(t, f.chunk(0, len(file)))
		if err != nil {
			refused(t, err, "backup_storage_limit")
			break
		}
		accepted++
		if used, limit := budgetUsed(t, s); used > limit {
			t.Fatalf("file %d: used %d of %d", i, used, limit)
		}
	}
	if accepted == 0 || accepted == 4 {
		t.Fatalf("accepted %d files of ~270 KiB under a 1 MiB limit", accepted)
	}
	// Without a fresh measurement in between, the charged bytes alone refuse.
	s2 := budgetService(t, t.TempDir(), 1<<20)
	budgetUsed(t, s2)
	for i := range 4 {
		name, file := sealedProfile(t, 200<<10, time.Date(2026, 12, 3, 10, i, 0, 0, time.UTC))
		f := &profileFixture{s: s2, name: name, file: file}
		if err := f.submit(t, f.chunk(0, len(file))); err != nil {
			refused(t, err, "backup_storage_limit")
			if i == 0 {
				t.Fatal("first file refused")
			}
			if used, limit := budgetUsed(t, s2); used > limit {
				t.Fatalf("used %d of %d", used, limit)
			}
			return
		}
	}
	t.Fatal("four files of ~270 KiB (two copies each while publishing) admitted under 1 MiB without a measurement")
}

// After a restart nothing is cached: the first admission measures the
// partial already on disk.
// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileBudgetAfterRestartCountsPartials(t *testing.T) {
	dir := t.TempDir()
	s := budgetService(t, dir, 1<<20)
	f := &profileFixture{s: s}
	f.name, f.file = sealedProfile(t, 2<<20, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	if err := f.submit(t, f.chunk(0, ProfileChunkMax)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	f.s = budgetService(t, dir, 1<<20)
	refused(t, f.submit(t, f.chunk(ProfileChunkMax, 2*ProfileChunkMax)), "backup_storage_limit")
	if used, limit := budgetUsed(t, f.s); used > limit {
		t.Fatalf("used %d of %d", used, limit)
	}
}
