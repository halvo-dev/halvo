package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
)

const testMiB = 1 << 20

// diskRunner writes to the repository in the order of restic: a lock, packs,
// the index, the snapshot. When it is killed, everything stays as it is.
type diskRunner struct {
	*fakeRunner
	repo    string
	packs   int  // packs of 1 MiB, one every 100 ms
	hang    bool // before the exit, when everything is written
	deaf    bool // it ends as if it had not been killed
	names   atomic.Int64
	written atomic.Int64
	dumping chan struct{} // a download ends when it is closed
}

func (r *diskRunner) name() string {
	sum := sha256.Sum256(fmt.Append(nil, r.repo, r.names.Add(1)))
	return hex.EncodeToString(sum[:])
}

func (r *diskRunner) write(dir, suffix string, bytes int) (string, error) {
	name := r.name()
	if dir == "data" {
		dir = path.Join(dir, name[:2])
	}
	if err := os.MkdirAll(filepath.Join(r.repo, dir), 0700); err != nil {
		return "", err
	}
	p := filepath.Join(r.repo, dir, name+suffix)
	if err := os.WriteFile(p, make([]byte, bytes), 0600); err != nil {
		return "", err
	}
	r.written.Add(int64(bytes))
	return p, nil
}

func (r *diskRunner) Backup(ctx context.Context, _ restic.Repo, _ restic.BackupOptions, _ func(restic.Progress)) (restic.Summary, error) {
	lock, err := r.write("locks", "", 100)
	if err != nil {
		return restic.Summary{}, err
	}
	pause := func(d time.Duration) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Never at the same time as a look at the free space.
	for d := 30 * time.Millisecond; r.packs > 0; d = 100 * time.Millisecond {
		if err = pause(d); err != nil {
			// A pack that is not complete, and an index of those before it.
			_, e := r.write("data", "-tmp-123", 5000)
			_, x := r.write("index", "", 200)
			return restic.Summary{}, errors.Join(err, e, x)
		}
		if _, err = r.write("data", "", testMiB); err != nil {
			return restic.Summary{}, err
		}
		r.packs--
	}
	for _, dir := range []string{"index", "snapshots"} {
		if _, err = r.write(dir, "", 200); err != nil {
			return restic.Summary{}, err
		}
	}
	if r.hang {
		if err = pause(time.Hour); err != nil && !r.deaf {
			return restic.Summary{}, err
		}
	}
	return r.summary, os.Remove(lock)
}

// Dump holds a lock like restic, which removes it at the end.
func (r *diskRunner) Dump(_ context.Context, _ restic.Repo, _, _ string, w io.Writer) error {
	lock, err := r.write("locks", "", 100)
	if err != nil {
		return err
	}
	<-r.dumping
	_, err = w.Write([]byte("snapshot"))
	return errors.Join(err, os.Remove(lock))
}

// diskFixture is a repository with one backup, on a disk that has room bytes
// more than the reserve before the next one.
func diskFixture(t *testing.T, room int64) (*fixture, *diskRunner) {
	t.Helper()
	f := newFixture(t)
	r := &diskRunner{fakeRunner: f.r, repo: filepath.Dir(f.r.configPath), packs: 3, dumping: make(chan struct{})}
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
	f.s.o.Reserve = 10 * testMiB
	f.s.reserve.free = func() (uint64, error) { return 1 << 40, nil }
	if code := f.backup(t); code != "" {
		t.Fatal(code)
	}
	for _, name := range []string{"config", "data/unknown", "index/unknown", "snapshots/unknown"} {
		if err := os.WriteFile(filepath.Join(r.repo, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r.written.Store(0)
	r.packs = 1000
	f.s.reserve.free = func() (uint64, error) { return uint64(max(f.s.o.Reserve+room-r.written.Load(), 0)), nil }
	return f, r
}

// backup runs a backup of an empty server and returns its error code.
func (f *fixture) backup(t *testing.T) string {
	t.Helper()
	return f.backupOf(t, backupRoot(t), 0)
}

func (f *fixture) backupOf(t *testing.T, root *fs.Root, uploadKiB uint32) string {
	t.Helper()
	c, b := f.attempt(t)
	b.UploadLimitKib = uploadKiB
	out, err := f.s.Execute(t.Context(), c, b, root)
	if err != nil {
		t.Fatal(err)
	}
	if ok := out.GetOutcome() == daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED; ok != (out.GetErrorCode() == "") {
		t.Fatal(out)
	}
	return out.GetErrorCode()
}

// files are the sizes of the files in the repository.
func (r *diskRunner) files(t *testing.T) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	if err := filepath.WalkDir(r.repo, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		name, err := filepath.Rel(r.repo, p)
		out[filepath.ToSlash(name)] = info.Size()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// The server grows after it was measured, so the backup writes more than was
// reserved for it. It ends at the first look that finds the free space below the
// reserve, and the repository is as it was before.
// Task: TASK-0770 AC-01, AC-02
// Rule: S-06
func TestBackupEndsInFrontOfTheReserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const room = 5*testMiB + 1000 // five packs and the lock
		f, r := diskFixture(t, room)
		before := r.files(t)
		fences := len(f.g.fenced)
		f.s.o.Hook = func(point string) error {
			if point == "before:remove-written" && len(f.g.fenced) == fences {
				t.Error("a file is removed although restic may still write")
			}
			return nil
		}
		start := time.Now()
		if code := f.backup(t); code != "disk_reserve_exceeded" {
			t.Fatalf("code %q", code)
		}
		// The sixth pack is the first one in the reserve, after 530 ms.
		if took := time.Since(start); took != 3*reserveInterval {
			t.Fatalf("ended after %s", took)
		}
		// What restic writes between two looks, and the pack it was at.
		if over := r.written.Load() - room; over <= 0 || over > 4*testMiB {
			t.Fatalf("%d bytes in the reserve", over)
		}
		if after := r.files(t); !maps.Equal(before, after) {
			t.Fatalf("before %v\nafter %v", before, after)
		}
		if f.reservedBytes() != 0 {
			t.Fatal("the reservation stays")
		}

		// There is room again.
		r.packs = 4
		r.written.Store(0)
		if code := f.backup(t); code != "" {
			t.Fatalf("the next backup: %s", code)
		}
		after := r.files(t)
		for name, size := range before {
			if after[name] != size {
				t.Errorf("%s: %d bytes, before %d", name, after[name], size)
			}
		}
		if n := len(after) - len(before); n != 4+1+1 {
			t.Fatalf("%d new files", n)
		}
	})
}

// Without the proof that restic is dead, nothing is removed, and the command
// gets no result.
// Task: TASK-0770 AC-02
func TestNothingIsRemovedWhileResticMayWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := diskFixture(t, testMiB)
		before, named := len(r.files(t)), r.names.Load()
		f.g.fail = true
		c, b := f.attempt(t)
		if out, err := f.s.Execute(t.Context(), c, b, backupRoot(t)); err == nil {
			t.Fatal(out)
		}
		if n, want := len(r.files(t))-before, int(r.names.Load()-named); n != want {
			t.Fatalf("%d files more, restic wrote %d", n, want)
		}
	})
}

// A backup counts as ended until restic has exited, also when its snapshot is
// there already. One that restic has finished stays.
// Task: TASK-0770 AC-02, AC-03
func TestBackupEndsWithItsSnapshotWritten(t *testing.T) {
	for _, c := range []struct {
		name string
		deaf bool
		code string
		more int
	}{
		{"killed before the exit", false, "disk_reserve_exceeded", 0},
		{"finished", true, "", 2 + 1 + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, r := diskFixture(t, testMiB)
				r.packs, r.hang, r.deaf = 2, true, c.deaf
				before := len(r.files(t))
				if code := f.backup(t); code != c.code {
					t.Fatalf("code %q, want %q", code, c.code)
				}
				if n := len(r.files(t)) - before; n != c.more {
					t.Fatalf("%d files more, want %d", n, c.more)
				}
			})
		})
	}
}

// Whichever file cannot be removed, no snapshot stays without its index, and no index
// without its packs: the next backup would count on them.
// Task: TASK-0770 AC-02
func TestRemovalLeavesNothingThatMissesAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const packs = 3
		for removed := 0; ; removed++ {
			f, r := diskFixture(t, packs*testMiB-1)
			before := r.files(t)
			r.packs, r.hang = packs, true
			left := removed
			f.s.o.Hook = func(point string) error {
				if point != "before:remove-written" {
					return nil
				}
				if left--; left == -1 { // only this one fails
					return errors.New("not this one")
				}
				return nil
			}
			if code := f.backup(t); code != "disk_reserve_exceeded" {
				t.Fatalf("code %q", code)
			}
			count := map[string]int{}
			for name := range r.files(t) {
				if _, old := before[name]; !old {
					count[strings.Split(name, "/")[0]]++
				}
			}
			if count["snapshots"] > 0 && count["index"] == 0 || count["index"] > 0 && count["data"] != packs || count["locks"] != 0 {
				t.Fatalf("%d files removed, left are %v", removed, count)
			}
			if left > 0 {
				if len(count) != 0 {
					t.Fatalf("left are %v", count)
				}
				return
			}
			if want := packs + 2 - removed; count["data"]+count["index"]+count["snapshots"] != want {
				t.Fatalf("%d files removed, left are %v", removed, count)
			}
		}
	})
}

// A download holds a lock of its own in the repository. It keeps it, and the
// one of the ended backup goes when the download ends.
// Task: TASK-0770 AC-02
func TestEndedBackupLeavesTheLockOfADownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := diskFixture(t, testMiB)
		locks := func() []string {
			var out []string
			for name := range r.files(t) {
				if strings.HasPrefix(name, "locks/") {
					out = append(out, name)
				}
			}
			return out
		}
		b := prepareDownload(t, f, ids.New(ids.Server), 3600).GetPrepareBackupDownload()
		done := make(chan error, 1)
		go func() {
			done <- f.s.Download(t.Context(), b.ServerId, b.BackupId, b.TokenJti, io.Discard, func(string) {}, func() {})
		}()
		synctest.Wait()
		own := locks()
		if len(own) != 1 {
			t.Fatalf("locks of a download: %v", own)
		}
		if code := f.backup(t); code != "disk_reserve_exceeded" {
			t.Fatalf("code %q", code)
		}
		if now := locks(); !slices.Contains(now, own[0]) || len(now) != 2 {
			t.Fatalf("locks while the download runs: %v, its own is %s", now, own[0])
		}
		close(r.dumping)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if now := locks(); len(now) != 0 {
			t.Fatalf("locks after the download: %v", now)
		}
	})
}

// A backup that leaves the reserve alone is not touched, up to the last byte,
// and neither is one into another storage, whatever the disk of the node says.
// Task: TASK-0770 AC-03
func TestReserveEndsNoOtherBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := diskFixture(t, 0)
		before := len(r.files(t))
		r.packs = 20
		f.s.reserve.free = func() (uint64, error) { return uint64(f.s.o.Reserve), nil } //nolint:gosec // a small number
		if code := f.backup(t); code != "" {
			t.Fatalf("a backup that fits: %s", code)
		}
		if n := len(r.files(t)) - before; n != 20+1+1 {
			t.Fatalf("%d new files", n)
		}

		f.s.reserve.free = func() (uint64, error) {
			t.Error("the disk of the node does not matter for a remote repository")
			return 0, nil
		}
		c, _ := f.attempt(t)
		want := restic.Summary{SnapshotID: "remote"}
		got, err := f.s.withinReserve(t.Context(), c, gatewayAccess(f.repo), func(ctx context.Context) (restic.Summary, error) {
			synctest.Sleep(10 * reserveInterval)
			return want, ctx.Err()
		})
		if err != nil || got.SnapshotID != want.SnapshotID {
			t.Fatal(got, err)
		}
	})
}

// An end for another reason is none of the reserve's business: the files stay
// for the prune, as before. A disk that does not answer ends the backup.
// Task: TASK-0770 AC-03
func TestBackupEndsForAnotherReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := diskFixture(t, 1<<40)
		before := len(r.files(t))
		c, b := f.attempt(t)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		out, err := f.s.Execute(ctx, c, b, backupRoot(t))
		if err != nil || out.GetErrorCode() != "backup_timeout" {
			t.Fatal(out, err)
		}
		if n := len(r.files(t)); n <= before {
			t.Fatalf("%d files, before %d", n, before)
		}
		f.s.reserve.free = func() (uint64, error) { return 0, errors.New("no answer") }
		if code := f.backup(t); code != "backup_failed" {
			t.Fatalf("code %q", code)
		}
	})
}

// Task: TASK-0770 AC-01
func TestFreeBytesIsThatOfTheDisk(t *testing.T) {
	f := newFixture(t)
	u, err := f.s.Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	free, err := f.s.reserve.free()
	if err != nil {
		t.Fatal(err)
	}
	// Other processes use the disk meanwhile.
	if diff := max(free, u.FreeBytes) - min(free, u.FreeBytes); free == 0 || diff > 10<<30 {
		t.Fatalf("%d bytes, the measurement has %d", free, u.FreeBytes)
	}
}
