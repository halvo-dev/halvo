//go:build linux || darwin

package fs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func timesOf(t testing.TB, p string) (atime, mtime time.Time) {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(p, &st))
	return time.Unix(st.Atim.Sec, st.Atim.Nsec), time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
}

// TestChtimes: the times of a file and of a directory change, their content
// and mode do not (SPEC-0003 D57, AC-52).
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-04
func TestChtimes(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Mkdir(ctx, "world", 0o750))
	must(t, r.Create(ctx, "world/level.dat", strings.NewReader("level"), 5, 0o640))
	atime, mtime := time.Unix(1_000_000_000, 0), time.Unix(4_000_000_000, 0) // past the 32-bit signed range
	for _, name := range []string{"world/level.dat", "world"} {
		must(t, r.Chtimes(ctx, name, atime, mtime))
		if a, m := timesOf(t, filepath.Join(dir, name)); !a.Equal(atime) || !m.Equal(mtime) {
			t.Fatalf("%s: atime %v, mtime %v", name, a, m)
		}
	}
	if got := read(t, r, "world/level.dat"); got != "level" {
		t.Fatal(got)
	}
	info, err := os.Lstat(filepath.Join(dir, "world/level.dat"))
	must(t, err)
	if info.Mode().Perm() != 0o640 {
		t.Fatal(info.Mode())
	}
	wantError(t, r.Chtimes(ctx, "missing", atime, mtime), ErrNotFound)
}

// TestAttackChtimesFollowsNoLink: a refused link keeps its own times and the
// times of its target, inside and outside the root.
// AC: SPEC-0003 AC-52
// Task: TASK-0574 AC-04
func TestAttackChtimesFollowsNoLink(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(outside, []byte("outside"), 0o600))
	must(t, r.Create(ctx, "file", strings.NewReader("in"), 2, 0o600))
	must(t, os.Symlink(outside, filepath.Join(dir, "out")))
	must(t, os.Symlink("file", filepath.Join(dir, "in")))
	paths := []string{outside, filepath.Join(dir, "file"), filepath.Join(dir, "out"), filepath.Join(dir, "in")}
	before := map[string]time.Time{}
	for _, p := range paths {
		_, before[p] = timesOf(t, p)
	}
	for _, name := range []string{"out", "in"} {
		wantError(t, r.Chtimes(ctx, name, time.Unix(1, 0), time.Unix(1, 0)), ErrSymlinkRefused)
	}
	for _, p := range paths {
		if _, m := timesOf(t, p); !m.Equal(before[p]) {
			t.Fatalf("%s: mtime %v, was %v", p, m, before[p])
		}
	}
}

type timedReader struct {
	io.Reader
	atime, mtime time.Time
}

func (r timedReader) PublishTimes() (atime, mtime time.Time, ok bool) {
	return r.atime, r.mtime, !r.mtime.IsZero()
}

// TestPublishTimer: the times of the source are on the published file; a
// source without times keeps the time of the write.
// Task: TASK-0574 AC-04
func TestPublishTimer(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	atime, mtime := time.Unix(1_000_000_000, 0), time.Unix(1_100_000_000, 0)
	start := time.Now().Add(-time.Minute)
	must(t, r.Create(ctx, "a", timedReader{strings.NewReader("x"), atime, mtime}, 1, 0))
	must(t, r.WriteFile(ctx, "a", timedReader{strings.NewReader("xy"), atime, mtime}, SizeUnknown, 0))
	must(t, r.Create(ctx, "b", timedReader{Reader: strings.NewReader("x")}, 1, 0))
	if a, m := timesOf(t, filepath.Join(dir, "a")); !a.Equal(atime) || !m.Equal(mtime) {
		t.Fatalf("atime %v, mtime %v", a, m)
	}
	if _, m := timesOf(t, filepath.Join(dir, "b")); m.Before(start) {
		t.Fatalf("mtime %v without requested times", m)
	}
}
