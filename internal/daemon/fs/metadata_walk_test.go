//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// Task: TASK-0453 AC-03
func TestMetadataWalkSkipsVanishedEntries(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	for _, name := range []string{"a", "b", "c"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0600))
	}
	var names []string
	must(t, r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error {
		names = append(names, e.Name)
		if e.Name == "a" {
			must(t, os.Remove(filepath.Join(dir, "b")))
		}
		return nil
	}))
	if !slices.Equal(names, []string{"a", "c"}) {
		t.Fatal(names)
	}
}

// Task: TASK-0453 AC-03
func TestMetadataWalkSkipsDirectoryReplacedBeforeOpen(t *testing.T) {
	for _, kind := range []string{"file", "symlink", "fifo", "vanished"} {
		t.Run(kind, func(t *testing.T) {
			r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
			must(t, os.Mkdir(filepath.Join(dir, "child"), 0700))
			parent, err := r.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
			must(t, err)
			defer func() { _ = parent.Close() }()
			visited := 0
			w := metadataWalk{r: r, ctx: t.Context(), max: 100, visit: func(MetadataEntry) error { visited++; return nil }, openDir: func(p *os.File, name string, st unix.Stat_t) (*os.File, error) {
				path := filepath.Join(dir, name)
				must(t, os.Remove(path))
				switch kind {
				case "file":
					must(t, os.WriteFile(path, nil, 0600))
				case "symlink":
					must(t, os.Symlink(t.TempDir(), path))
				case "fifo":
					must(t, unix.Mkfifo(path, 0600))
				}
				return openMetadataDir(p, name, st)
			}}
			must(t, w.entry(parent, "", "child", 0))
			if visited != 0 || w.count != 0 || w.skipped != (kind != "vanished") {
				t.Fatal(visited, w.count, w.skipped)
			}
		})
	}
}

// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-03
func TestMetadataWalkSkipsPathBoundsAndContinues(t *testing.T) {
	for _, tc := range []struct {
		name          string
		levels, width int
	}{{"depth", 66, 1}, {"length", 17, 255}} {
		t.Run(tc.name, func(t *testing.T) {
			r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
			// Relative os.Root operations create even paths beyond PATH_MAX;
			// the fixture never passes a long absolute path to the kernel.
			tree, err := os.OpenRoot(dir)
			must(t, err)
			defer func() { _ = tree.Close() }()
			for i := range tc.levels {
				width := tc.width
				if tc.name == "length" && i == tc.levels-1 {
					width = 1 // A legal component takes the path to 4097 bytes.
				}
				name := strings.Repeat("d", width)
				must(t, tree.Mkdir(name, 0755))
				next, err := tree.OpenRoot(name)
				must(t, err)
				must(t, tree.Close())
				tree = next
			}
			must(t, tree.WriteFile("not-emitted", []byte("x"), 0644))
			must(t, os.WriteFile(filepath.Join(dir, "z-tail"), []byte("tail"), 0600))
			var names []string
			err = r.WalkMetadata(t.Context(), 1000, func(e MetadataEntry) error {
				if len(e.Name) > 4096 || strings.Count(e.Name, "/") >= 64 {
					t.Fatalf("out-of-bounds name emitted: %q", e.Name)
				}
				names = append(names, e.Name)
				return nil
			})
			if !errors.Is(err, ErrMetadataSkipped) || !slices.Contains(names, "z-tail") || strings.Contains(strings.Join(names, "\n"), "not-emitted") {
				t.Fatalf("lost continuation: names=%q error=%v", names, err)
			}
		})
	}
}

// Task: TASK-0453 AC-01
// Task: TASK-0453 AC-03
func TestAttackMetadataWalkNoContentOrLinkTraversal(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "never-visit"), []byte("outside"), 0600))
	must(t, os.Mkdir(filepath.Join(dir, "a"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "a", "x"), []byte("payload"), 0000))
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0600))
	must(t, os.Link(filepath.Join(dir, "a", "x"), filepath.Join(dir, "hard")))
	must(t, os.Symlink(outside, filepath.Join(dir, "link")))
	must(t, unix.Mkfifo(filepath.Join(dir, "pipe"), 0600))
	var names, types []string
	err := r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error {
		names = append(names, e.Name)
		types = append(types, e.Type)
		if (e.Name == "a/x" || e.Name == "hard") && e.Size != 7 {
			t.Errorf("hardlink metadata lost: %+v", e)
		}
		return nil
	})
	must(t, err)
	if !slices.Equal(names, []string{"a", "a/x", "a.txt", "hard", "link", "pipe"}) || !slices.Equal(types, []string{"dir", "file", "file", "file", "symlink", "other"}) {
		t.Fatal(names, types)
	}
}

// Task: TASK-0453 AC-02
func TestMetadataWalkSortedPagesAndBounds(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	for i := 600; i >= 0; i-- {
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%04d", i)), nil, 0600))
	}
	for _, limit := range []int{1, 256, 601, 602} {
		count := 0
		err := r.WalkMetadata(t.Context(), limit, func(e MetadataEntry) error {
			if e.Name != fmt.Sprintf("%04d", count) {
				t.Fatalf("out of order at %d: %+v", count, e)
			}
			count++
			return nil
		})
		if count != min(limit, 601) || (limit <= 601 && !errors.Is(err, ErrLimitExceeded)) || (limit > 601 && err != nil) {
			t.Fatalf("limit=%d count=%d error=%v", limit, count, err)
		}
	}
}

// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-03
func TestMetadataWalkLocalDeadlineAndVisitorError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
		must(t, os.WriteFile(filepath.Join(dir, "a"), nil, 0600))
		must(t, os.WriteFile(filepath.Join(dir, "b"), nil, 0600))
		count := 0
		err := r.WalkMetadata(t.Context(), 10, func(MetadataEntry) error {
			count++
			synctest.Sleep(61 * time.Second)
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || count != 1 {
			t.Fatalf("count=%d error=%v", count, err)
		}
		stop := errors.New("stop")
		if err = r.WalkMetadata(t.Context(), 10, func(MetadataEntry) error { return stop }); !errors.Is(err, stop) {
			t.Fatal(err)
		}
	})
}

// Task: TASK-0453 AC-03
func TestAttackMetadataWalkPinsDirectoryAcrossReplacement(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 20})
	must(t, os.Mkdir(filepath.Join(dir, "a"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "a", "inside"), nil, 0600))
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "outside"), nil, 0600))
	var names []string
	err := r.WalkMetadata(t.Context(), 100, func(e MetadataEntry) error {
		names = append(names, e.Name)
		if e.Name == "a" {
			must(t, os.Rename(filepath.Join(dir, "a"), filepath.Join(dir, "z")))
			must(t, os.Symlink(outside, filepath.Join(dir, "a")))
		}
		return nil
	})
	must(t, err)
	if !slices.Contains(names, "a/inside") || slices.Contains(names, "a/outside") {
		t.Fatal(names)
	}
}
