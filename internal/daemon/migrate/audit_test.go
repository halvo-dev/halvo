package migrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// stageDirs is the datadir side of the staging tests: Stage creates the
// staging directory like quota.Stage and can crash right after the mkdir.
type stageDirs struct {
	servers    string
	crashAfter bool
	stages     int
}

func (d *stageDirs) Mountpoint(id string) string { return filepath.Join(d.servers, id) }
func (d *stageDirs) Stage(_ context.Context, id string, _ int64) (string, error) {
	d.stages++
	p := filepath.Join(d.servers, ".migrating-"+id)
	if err := os.Mkdir(p, 0o700); err != nil {
		return "", err
	}
	if d.crashAfter {
		d.crashAfter = false
		return "", errCrash // the process dies after the mkdir
	}
	return p, nil
}
func (d *stageDirs) Admit(context.Context, string, int64) error   { return nil }
func (d *stageDirs) Prepare(context.Context, string, int64) error { return nil }
func (d *stageDirs) Applied(string) int64                         { return 1 << 30 }
func (d *stageDirs) Block(string, datadir.Failure)                {}
func (d *stageDirs) Unblock(string)                               {}

// Audit follow-up of TASK-0032, F05: a crash after Stage's mkdir and
// before the identity is journaled resumes (the own empty directory is
// staged again); a foreign entry at the name, or one without the journaled
// intent, is still refused.
func TestStageCrashAfterMkdirResumes(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	servers := t.TempDir()
	dirs := &stageDirs{servers: servers, crashAfter: true}
	j := &Job{DB: db, Dirs: dirs, ServersDir: servers}
	id := ids.New(ids.Server)
	m := &store.Migration{Phase: Staged}
	if err = db.SetMigration(context.Background(), id, m); err != nil {
		t.Fatal(err)
	}
	if err = j.stage(context.Background(), id, m, 1<<30); !errors.Is(err, errCrash) {
		t.Fatal("crash not injected", err)
	}
	journaled, err := db.Migration(context.Background(), id)
	if err != nil || !journaled.StagingIntent || journaled.StagingIdentity != "" {
		t.Fatal("journal after the crash", journaled, err)
	}
	if err = j.stage(context.Background(), id, journaled, 1<<30); err != nil {
		t.Fatal("the crash window stranded the migration:", err)
	}
	if journaled.StagingIdentity == "" || dirs.stages != 2 {
		t.Fatal("not staged again", journaled.StagingIdentity, dirs.stages)
	}

	// A foreign entry: a non-empty directory under the name, with intent.
	other := ids.New(ids.Server)
	foreign := filepath.Join(servers, ".migrating-"+other)
	if err = os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(foreign, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fm := &store.Migration{Phase: Staged, StagingIntent: true}
	if err = j.stage(context.Background(), other, fm, 1<<30); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatal("a foreign non-empty entry was adopted", err)
	}
	// An empty entry without the journaled intent stays foreign too.
	third := ids.New(ids.Server)
	if err = os.Mkdir(filepath.Join(servers, ".migrating-"+third), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = j.stage(context.Background(), third, &store.Migration{Phase: Staged}, 1<<30); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatal("an entry without the intent was adopted", err)
	}
}

// Audit follow-up of TASK-0032, F08: above the full-hash limit every small
// file is hashed and at least max(⌈N/100⌉, 100) of the N large files.
func TestSelectHashedSamplesOnePercentOfLargeFiles(t *testing.T) {
	count := func(sel []bool, sizes []int64, large bool) int {
		n := 0
		for i, s := range sel {
			if s && (sizes[i] > smallFile) == large {
				n++
			}
		}
		return n
	}
	for _, tc := range []struct{ small, large, want int }{{0, 100, 100}, {0, 150, 100}, {0, 10000, 100}, {0, 100000, 1000}, {0, 123456, 1235}, {50000, 200, 100}, {5, 20, 20}} {
		sizes := make([]int64, 0, tc.small+tc.large)
		for range tc.small {
			sizes = append(sizes, 100)
		}
		for range tc.large {
			sizes = append(sizes, smallFile+1)
		}
		sel := selectHashed(ids.New(ids.Server), sizes, false)
		if got := count(sel, sizes, false); got != tc.small {
			t.Fatal(tc, "small files hashed", got)
		}
		if got := count(sel, sizes, true); got < tc.want || got > tc.large {
			t.Fatal(tc, "large files hashed", got)
		}
	}
	sizes := []int64{smallFile + 1, 1, smallFile * 10}
	for _, s := range selectHashed("x", sizes, true) {
		if !s {
			t.Fatal("full hashing skipped a file")
		}
	}
}

// Audit follow-up of TASK-0032, F06: a copy checkpoint journals the copied
// bytes and the remaining reservation before the held reservation shrinks,
// so a crash at 80 % restores only the remaining 20 %.
func TestCopyCheckpointJournalsRemainder(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	servers := t.TempDir()
	ledger := fs.NewLedger()
	j := &Job{DB: db, Ledger: ledger, ServersDir: servers, Reserve: 1}
	id := ids.New(ids.Server)
	total := int64(5 * CopyCheckpoint)
	m := &store.Migration{Phase: Copying, BytesTotal: total}
	if err = j.reserve(ctx, id, m, total); err != nil {
		t.Fatal(err)
	}
	if err = db.SetMigration(ctx, id, m); err != nil {
		t.Fatal(err)
	}
	copied := 4 * int64(CopyCheckpoint) // 80 %
	if err = j.checkpoint(ctx, id, m, copied); err != nil {
		t.Fatal(err)
	}
	journaled, err := db.Migration(ctx, id)
	if err != nil || journaled.BytesDone != copied || journaled.Reservation != total-copied {
		t.Fatal("checkpoint journal", journaled, err)
	}
	if got := j.reserved[id].Bytes(); got != total-copied {
		t.Fatal("held reservation", got)
	}
	// A crash right after the journal write: the restart restores the
	// journaled remainder, not the whole copy.
	j.reserved[id].Release()
	j2 := &Job{DB: db, Ledger: ledger, ServersDir: servers}
	if err = j2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if got := j2.reserved[id].Bytes(); got != total-copied {
		t.Fatal("restored reservation", got)
	}
	// The hook runs between the journal write and the shrink.
	crash := errors.New("crash")
	j3 := &Job{DB: db, Ledger: ledger, ServersDir: servers, Hook: func(p string) error {
		if p == "copy:checkpoint" {
			return crash
		}
		return nil
	}}
	m3 := &store.Migration{Phase: Copying, BytesTotal: total}
	if err = j3.checkpoint(ctx, id, m3, total-1); !errors.Is(err, crash) {
		t.Fatal(err)
	}
	if journaled, _ = db.Migration(ctx, id); journaled.Reservation != 1 {
		t.Fatal("journal not written before the effect", journaled.Reservation)
	}
}

// Final review X4: when the funded content windows already drew the copy
// reservation below the remainder, a checkpoint journals and keeps the
// lower live value instead of growing it back (no admission near the
// reserve), while the journal records the durable remainder.
func TestCopyCheckpointNeverGrowsAFundedReservation(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	j := &Job{DB: db, Ledger: fs.NewLedger(), ServersDir: t.TempDir(), Reserve: 1}
	id := ids.New(ids.Server)
	total := int64(4 * CopyCheckpoint)
	m := &store.Migration{Phase: Copying, BytesTotal: total}
	if err = j.reserve(ctx, id, m, total); err != nil {
		t.Fatal(err)
	}
	// The streaming file's windows drew it to 1 MiB.
	if err = j.reserved[id].Resize(ctx, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err = j.checkpoint(ctx, id, m, CopyCheckpoint); err != nil {
		t.Fatal(err)
	}
	// The live funding stays at its lower value; the journal keeps the
	// durable remainder (re-review Z1: what a restart must reserve).
	journaled, _ := db.Migration(ctx, id)
	if j.reserved[id].Bytes() != 1<<20 || journaled.Reservation != total-CopyCheckpoint {
		t.Fatal("checkpoint", j.reserved[id].Bytes(), journaled.Reservation)
	}
}

// Re-review Y2: a crash in the middle of a file larger than CopyCheckpoint
// restores the remainder after the last in-file checkpoint, not the
// remainder before the file. fs reports the materialized bytes before every
// chunk read; here a single 1 GiB file of a 1.5 GiB copy has written
// 800 MiB when the daemon dies.
func TestCrashInsideALargeFileRestoresTheCheckpoint(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	servers := t.TempDir()
	ledger := fs.NewLedger()
	j := &Job{DB: db, Ledger: ledger, ServersDir: servers, Reserve: 1}
	id := ids.New(ids.Server)
	const mib = int64(1 << 20)
	total := 1536 * mib
	m := &store.Migration{Phase: Copying, BytesTotal: total}
	if err = j.reserve(ctx, id, m, total); err != nil {
		t.Fatal(err)
	}
	if err = db.SetMigration(ctx, id, m); err != nil {
		t.Fatal(err)
	}
	progress := j.copyProgress(ctx, id, m)
	// A first small file of 100 MiB, then the large file streams in 8 MiB
	// chunks up to 800 MiB written.
	if err = progress(100 * mib); err != nil {
		t.Fatal(err)
	}
	for written := 100 * mib; written <= 900*mib; written += 8 * mib {
		if err = progress(written); err != nil {
			t.Fatal(err)
		}
	}
	journaled, err := db.Migration(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The last checkpoint inside the file: 768 MiB (3 × 256 MiB) copied.
	if journaled.BytesDone < 768*mib || journaled.Reservation > total-768*mib {
		t.Fatal("no checkpoint inside the large file", journaled.BytesDone>>20, journaled.Reservation>>20)
	}
	j.reserved[id].Release() // the crash
	j2 := &Job{DB: db, Ledger: ledger, ServersDir: servers}
	if err = j2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if got := j2.reserved[id].Bytes(); got != journaled.Reservation || got > total-768*mib {
		t.Fatal("restored reservation", got>>20)
	}
}

// Re-review Z1: with active funding the checkpoint at 256 MiB falls inside
// the second file (100 MiB first file, 8 MiB windows): the writer's current
// window is already drawn from the funding but not yet written. The journal
// must hold total − 256 MiB (everything not materialized), not the lower
// live funding, so a crash at that checkpoint restores enough.
func TestFundedCheckpointJournalsTheDurableRemainder(t *testing.T) {
	ctx := context.Background()
	const mib = int64(1 << 20)
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	srcDir, servers := t.TempDir(), t.TempDir()
	dstDir := filepath.Join(servers, "staging")
	if err = os.Mkdir(dstDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(srcDir, "a"), make([]byte, 100*mib), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(srcDir, "b"), make([]byte, 200*mib), 0o600); err != nil {
		t.Fatal(err)
	}
	crash := errors.New("crash")
	owner := idmap.IDs{UID: os.Getuid(), GID: os.Getgid()}
	if owner.UID == 0 || owner.GID == 0 { // root runs (halvo_root): fs refuses owner 0
		owner = idmap.IDs{UID: 1000, GID: 1000}
	}
	j := &Job{DB: db, Ledger: fs.NewLedger(), ServersDir: servers, Reserve: 1, Owner: owner,
		Hook: func(p string) error {
			if p == "copy:checkpoint" {
				return crash
			}
			return nil
		}}
	id := ids.New(ids.Server)
	total := 300 * mib
	m := &store.Migration{Phase: Copying, BytesTotal: total}
	if err = j.reserve(ctx, id, m, total); err != nil {
		t.Fatal(err)
	}
	if err = db.SetMigration(ctx, id, m); err != nil {
		t.Fatal(err)
	}
	src, err := j.open(ctx, srcDir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close(ctx) }()
	dst, err := j.open(ctx, dstDir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close(ctx) }()
	_, err = fs.CopyTree(ctx, src, dst, fs.CopyOptions{Progress: j.copyProgress(ctx, id, m), Funding: j.reserved[id]})
	if err == nil {
		t.Fatal("the crash at the checkpoint did not end the copy")
	}
	journaled, err := db.Migration(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if journaled.BytesDone < CopyCheckpoint || journaled.BytesDone >= 300*mib {
		t.Fatal("no in-file checkpoint", journaled.BytesDone>>20)
	}
	if want := total - journaled.BytesDone; journaled.Reservation != want {
		t.Fatalf("journaled %d MiB, the durable remainder is %d MiB", journaled.Reservation>>20, want>>20)
	}
	// A restart restores the journaled remainder.
	j.reserved[id].Release()
	j2 := &Job{DB: db, Ledger: j.Ledger, ServersDir: servers}
	if err = j2.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if got := j2.reserved[id].Bytes(); got != total-journaled.BytesDone {
		t.Fatal("restored", got>>20)
	}
}
