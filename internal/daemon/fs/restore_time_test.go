//go:build linux || darwin

package fs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func mtimeOf(t testing.TB, p string) time.Time {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(p, &st))
	return time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC()
}

// TestRestoreStagingKeepsModTimesThroughPublish: SPEC-0011 D44. Requested
// file and directory modification times survive later children in staging
// and a publication in one-entry steps (every step resumes from the root).
func TestRestoreStagingKeepsModTimesThroughPublish(t *testing.T) {
	for _, mode := range []PublishMode{PublishReplace, PublishOverwrite} {
		t.Run(string(mode), func(t *testing.T) {
			r, dir, o, s := restoreFixture(t, RestoreLimits{})
			ctx := context.Background()
			if mode == PublishOverwrite {
				must(t, os.Mkdir(filepath.Join(dir, "world"), 0700))
				must(t, os.WriteFile(filepath.Join(dir, "world/old"), []byte("old"), 0600))
			}
			tWorld := time.Date(2019, 1, 2, 3, 4, 5, 0, time.UTC)
			tRegion := time.Date(2020, 6, 7, 8, 9, 10, 500, time.UTC)
			tFile := time.Date(2021, 11, 12, 13, 14, 15, 0, time.UTC)
			must(t, s.MkdirTime(ctx, "world", 0750, tWorld))
			must(t, s.MkdirTime(ctx, "world/region", 0700, tRegion))
			must(t, s.CreateFileTime(ctx, "world/region/r.mca", strings.NewReader("chunk"), 5, 0640, tFile))
			must(t, s.CreateFileTime(ctx, "world/level.dat", strings.NewReader("level"), 5, 0600, tFile))
			must(t, s.Link(ctx, "world/level.dat", "world/level.link"))
			must(t, s.Symlink(ctx, "region", "world/latest"))
			// Implied parents of a later entry do not disturb a timed parent.
			must(t, s.CreateFile(ctx, "world/deep/er/file", strings.NewReader("x"), 1, 0600))
			// An untimed entry keeps today's behavior.
			must(t, s.Mkdir(ctx, "plain", 0700))
			stage := recoveryPath(dir, s.Record().Name)
			for name, want := range map[string]time.Time{"world": tWorld, "world/region": tRegion, "world/region/r.mca": tFile, "world/level.dat": tFile} {
				if got := mtimeOf(t, filepath.Join(stage, name)); !got.Equal(want) {
					t.Fatalf("staged %s: %v, want %v", name, got, want)
				}
			}
			_, err := r.VerifyTree(ctx, s.Record(), VerifyLimits{})
			must(t, err)
			var cursor PublishCursor
			for done := false; !done; {
				cursor, done, err = r.PublishTree(ctx, o, s.Record(), mode, cursor, Budget{Entries: 1})
				must(t, err)
			}
			for name, want := range map[string]time.Time{"world": tWorld, "world/region": tRegion, "world/region/r.mca": tFile, "world/level.dat": tFile, "world/level.link": tFile} {
				if got := mtimeOf(t, filepath.Join(dir, name)); !got.Equal(want) {
					t.Fatalf("published %s: %v, want %v", name, got, want)
				}
			}
			var st unix.Stat_t
			must(t, unix.Lstat(filepath.Join(dir, "world"), &st))
			if st.Mode&0777 != 0750 {
				t.Fatalf("world mode %o", st.Mode)
			}
			if mtimeOf(t, filepath.Join(dir, "plain")).Before(time.Now().Add(-time.Hour)) {
				t.Fatal("an untimed directory got an old time")
			}
			if mode == PublishOverwrite {
				b, err := os.ReadFile(filepath.Join(dir, "world/old")) //nolint:gosec // test temp dir
				if err != nil || string(b) != "old" {
					t.Fatal("overwrite lost a live file", err)
				}
			}
			must(t, s.Discard(ctx))
		})
	}
}
