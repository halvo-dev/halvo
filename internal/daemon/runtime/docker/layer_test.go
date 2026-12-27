package docker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func writeLayerFile(t *testing.T, path string, size int) {
	t.Helper()
	f, err := os.Create(path) //nolint:gosec // in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(make([]byte, size))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil { // the blocks are known after the sync
		t.Fatal(err)
	}
}

// layerTree is a layer of 1 MiB: a file with two names, next to a sparse file
// and links out of the layer that take nothing.
func layerTree(t *testing.T) string {
	t.Helper()
	dir, outside := filepath.Join(t.TempDir(), "diff"), t.TempDir()
	writeLayerFile(t, filepath.Join(outside, "big"), 8<<20)
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700), os.Symlink(outside, filepath.Join(dir, "outside")), os.Symlink(filepath.Join(outside, "big"), filepath.Join(dir, "big"))); err != nil {
		t.Fatal(err)
	}
	writeLayerFile(t, filepath.Join(dir, "a", "file"), 1<<20)
	writeLayerFile(t, filepath.Join(dir, "sparse"), 0)
	if err := errors.Join(os.Link(filepath.Join(dir, "a", "file"), filepath.Join(dir, "a", "b", "again")), os.Truncate(filepath.Join(dir, "sparse"), 1<<30)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// within allows for the blocks of directories and the rounding of files.
func within(got, want uint64) bool { return got >= want && got < want+256<<10 }

// D69: the layer of overlay2 is measured without Docker, which has no size for
// a layer that is full or busy on some kernels. The files that Docker mounts
// over /etc count, wherever the layer is. Without any size there is an error,
// never an empty layer.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackLayerBytes(t *testing.T) {
	etc, layer := t.TempDir(), layerTree(t)
	writeLayerFile(t, filepath.Join(etc, "hosts"), 2<<20)
	writeLayerFile(t, filepath.Join(etc, "hostname"), 1<<20)
	writeLayerFile(t, filepath.Join(etc, "resolv.conf"), 3<<20)
	files := fmt.Sprintf(`"HostsPath":%q,"HostnamePath":%q,"ResolvConfPath":%q`, filepath.Join(etc, "hosts"), filepath.Join(etc, "hostname"), filepath.Join(etc, "resolv.conf"))
	driver := func(name, upper string) string {
		return fmt.Sprintf(`"GraphDriver":{"Name":%q,"Data":{"UpperDir":%q}}`, name, upper)
	}
	missing := filepath.Join(etc, "missing")
	for name, c := range map[string]struct {
		inspect string
		size    uint64
		ok      bool
		calls   int
	}{
		"overlay2, Docker has no size":     {`{"Id":"x","SizeRw":-1,` + driver("overlay2", layer) + `}`, 1 << 20, true, 1},
		"overlay2 and the files":           {`{"Id":"x","SizeRw":5,` + files + `,` + driver("overlay2", layer) + `}`, 7 << 20, true, 1},
		"image store":                      {`{"Id":"x","SizeRw":12345}`, 12345, true, 2},
		"image store and the files":        {`{"Id":"x","SizeRw":12345,` + files + `}`, 6<<20 + 12345, true, 2},
		"an empty layer":                   {`{"Id":"x","SizeRw":0}`, 0, true, 2},
		"files that are gone":              {`{"Id":"x","SizeRw":1,"HostsPath":"` + missing + `"}`, 1, true, 2},
		"overlay2 of another machine":      {`{"Id":"x","SizeRw":7,` + driver("overlay2", missing) + `}`, 7, true, 2},
		"another driver":                   {`{"Id":"x","SizeRw":7,` + driver("btrfs", layer) + `}`, 7, true, 2},
		"no size":                          {`{"Id":"x"}`, 0, false, 2},
		"no size from Docker":              {`{"Id":"x","SizeRw":-1}`, 0, false, 2},
		"no size, but the files":           {`{"Id":"x","SizeRw":-1,` + files + `}`, 0, false, 2},
		"files that cannot be read":        {`{"Id":"x","SizeRw":1,"HostsPath":"` + filepath.Join(etc, "hosts", "x") + `"}`, 0, false, 2},
		"a link in the place of the layer": {`{"Id":"x","SizeRw":1,` + driver("overlay2", filepath.Join(layer, "outside")) + `}`, 0, false, 1},
	} {
		d := &scratchDocker{inspect: c.inspect}
		got, err := scratchRuntime(t, d).LayerBytes(t.Context(), "x")
		if (err == nil) != c.ok || c.ok && !within(got, c.size) || !c.ok && got != 0 || len(d.calls) != c.calls {
			t.Errorf("%s: %d, %v, calls %q", name, got, err, d.calls)
		}
	}
}

// D69, S-06: a layer within its limit takes no larger share of a filesystem's
// inodes than of its space, unless it has very few of them.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackEntryBytes(t *testing.T) {
	const blocks, blockSize = 100 << 30 / 4096, 4096
	for name, c := range map[string]struct{ inodes, want uint64 }{
		"ext4 by default":  {100 << 30 / (16 << 10), 16 << 10},
		"xfs by default":   {100 << 30 / (2 << 10), 2 << 10},
		"no fixed number":  {0, 512},
		"more than needed": {1 << 40, 512},
		"very few":         {1000, 64 << 10},
	} {
		if got := entryBytes(blocks, blockSize, c.inodes); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if got := entryBytes(0, 0, 0); got == 0 {
		t.Error("an entry costs nothing")
	}
}

// S-07: the measurement of a hostile layer is bounded in depth, memory and
// time, and an entry that disappears during it is none of its errors.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestAttackDiskUsage(t *testing.T) {
	dir := layerTree(t) // two levels below dir
	if got, err := diskUsage(t.Context(), dir, 3, 1); err != nil || !within(got, 1<<20) {
		t.Errorf("%d, %v", got, err)
	}
	if got, err := diskUsage(t.Context(), dir, 2, 1); err == nil {
		t.Errorf("deeper than allowed: %d", got)
	}
	if got, err := diskUsage(t.Context(), dir, 3, 0); err != nil || !within(got, 2<<20) {
		t.Errorf("without room to remember a file, each of its names counts: %d, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := diskUsage(ctx, dir, 3, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if _, err := diskUsage(t.Context(), filepath.Join(dir, "missing"), 3, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	// More entries than one read of a directory returns.
	many := t.TempDir()
	writeLayerFile(t, filepath.Join(many, "file"), 64<<10)
	for i := range 639 {
		if err := os.Link(filepath.Join(many, "file"), filepath.Join(many, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := diskUsage(t.Context(), many, 1, 0); err != nil || got != 640*64<<10 {
		t.Errorf("many entries: %d, %v", got, err)
	}

	// Entries without content count as well, whatever they are.
	empty := t.TempDir()
	for i := range 300 {
		name := filepath.Join(empty, fmt.Sprint(i))
		if err := errors.Join(os.WriteFile(name, nil, 0o600), os.Symlink("x", name+"-link"), os.Mkdir(name+"-dir", 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := diskUsage(t.Context(), empty, 2, 0); err != nil || got < 900*minEntryBytes {
		t.Errorf("empty entries: %d, %v", got, err)
	}
	e, err := os.Open(empty) //nolint:gosec // in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	costly := usage{least: 1 << 20}
	if err := costly.add(t.Context(), e, 2); err != nil || costly.bytes != 900<<20 {
		t.Errorf("900 empty entries of 1 MiB: %d, %v", costly.bytes, err)
	}

	d, err := os.Open(filepath.Join(dir, "a", "b")) //nolint:gosec // in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	u := usage{}
	if err := u.entry(t.Context(), int(d.Fd()), "again", 1); err != nil {
		t.Errorf("a file that is gone: %v", err)
	}
	if err := u.add(t.Context(), d, 1); err != nil || u.bytes != 0 {
		t.Errorf("a directory that is gone: %d, %v", u.bytes, err)
	}
	for _, err := range []error{unix.ENOENT, unix.ENOTDIR, unix.ELOOP, unix.EACCES, unix.EMFILE, unix.EIO} {
		if want := !slices.Contains([]error{unix.EACCES, unix.EMFILE, unix.EIO}, err); (gone(err) == nil) != want {
			t.Errorf("%v: passed over is %v", err, !want)
		}
	}
}
