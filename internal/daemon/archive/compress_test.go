//go:build linux || darwin

package archive

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// size returns the size of a root file.
func (e *env) size(t testing.TB, name string) int64 {
	t.Helper()
	info, err := e.root.Lstat(context.Background(), name)
	must(t, err)
	return info.Size
}

// roundTrip compresses inputs to dest, extracts the result and returns the
// extracted tree.
func (e *env) roundTrip(t testing.TB, inputs []string, dest string, f Format) (map[string]node, Result) {
	t.Helper()
	res, err := Compress(context.Background(), e.root, inputs, dest, f, Limits{}, nil)
	must(t, err)
	staging, err := e.root.CreateStaging(context.Background(), "extract-rt")
	must(t, err)
	out := dest + ".out"
	_, err = Extract(context.Background(), e.root, dest, out, staging, Limits{}, nil)
	must(t, err)
	return e.tree(t, out), res
}

// SPEC-0003 AC-12: zip and tar.gz round trip; top-level names are the
// inputs' base names; symlinks are skipped and counted.
// AC: SPEC-0003 AC-12
func TestCompressRoundTrip(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	must(t, e.root.MkdirAll(ctx, "srv/world/region", 0))
	must(t, e.root.MkdirAll(ctx, "srv/world/empty", 0))
	must(t, e.root.Create(ctx, "srv/world/region/r.0.0.mca", strings.NewReader("chunks"), 6, 0))
	must(t, e.root.Create(ctx, "srv/start.sh", strings.NewReader("#!/bin/sh\n"), 10, 0755))
	must(t, e.root.Create(ctx, "server.properties", strings.NewReader("motd=hi\n"), 8, 0))
	must(t, os.Symlink("/etc/passwd", filepath.Join(e.dir, "srv/world/link")))
	for _, f := range []Format{FormatZip, FormatTarGzip} {
		tree, res := e.roundTrip(t, []string{"srv/world", "srv/start.sh", "server.properties"}, "backup."+string(f), f)
		want := "server.properties\nstart.sh\nworld\nworld/empty\nworld/region\nworld/region/r.0.0.mca"
		if keys(tree) != want {
			t.Fatalf("%s tree:\n%s", f, keys(tree))
		}
		if !tree["start.sh"].exec || tree["server.properties"].exec {
			t.Fatalf("%s: execute bits", f)
		}
		if res.Skipped != 1 || res.Entries != 6 || res.Bytes != 6+10+8 {
			t.Fatalf("%s result %+v", f, res)
		}
	}
	if e.m.len() != 0 {
		t.Fatal("records left")
	}
}

// SPEC-0003 AC-12: overlapping or same-base-name inputs, a destination inside
// an input or an existing destination are refused before any write.
// AC: SPEC-0003 AC-12
func TestCompressInputRules(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	must(t, e.root.MkdirAll(ctx, "a/b", 0))
	must(t, e.root.MkdirAll(ctx, "c/b", 0))
	must(t, e.root.Create(ctx, "exists.zip", strings.NewReader(""), 0, 0))
	for _, c := range []struct {
		inputs []string
		dest   string
		want   error
	}{
		{nil, "x.zip", ErrInvalid},
		{[]string{"a", "a/b"}, "x.zip", ErrInvalid},
		{[]string{"a/b", "a"}, "x.zip", ErrInvalid},
		{[]string{"a", "a"}, "x.zip", ErrInvalid},
		{[]string{"a/b", "c/b"}, "x.zip", ErrInvalid},
		{[]string{"a"}, "a/x.zip", ErrInvalid},
		{[]string{"a"}, "exists.zip", ErrDestination},
		{[]string{"../a"}, "x.zip", ErrInvalid},
		{[]string{"."}, "x.zip", ErrInvalid},
		{[]string{"a"}, ".halvo-tmp/x.zip", ErrDestination},
		{make([]string, 101), "x.zip", ErrLimit},
	} {
		_, err := Compress(ctx, e.root, c.inputs, c.dest, FormatZip, Limits{}, nil)
		if !errors.Is(err, c.want) {
			t.Errorf("%v → %s: %v, want %v", c.inputs, c.dest, err, c.want)
		}
	}
	if _, err := Compress(ctx, e.root, []string{"a"}, "x.rar", "rar", Limits{}, nil); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if _, err := e.root.Lstat(ctx, "x.zip"); !errors.Is(err, fs.ErrNotFound) {
		t.Fatal("refused compression wrote a destination")
	}
}

// SPEC-0003 AC-12 (S2): the reservation bound holds for incompressible data,
// 100 000 empty directories and maximum-length names, in both formats.
// AC: SPEC-0003 AC-12
func TestCompressBoundHolds(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	check := func(name string, inputs []string, f Format) {
		t.Helper()
		c := &compressor{root: e.root, lim: DefaultLimits()}
		g, stop := newGuard(ctx, c.lim)
		defer stop()
		c.g = g
		for _, in := range inputs {
			must(t, c.collect(in))
		}
		bound, ok := zipBound(c.members)
		if f == FormatTarGzip {
			bound, ok = tarGzipBound(c.members)
		}
		if !ok {
			t.Fatal("bound overflow")
		}
		dest := fmt.Sprintf("%s.%s", name, f)
		if _, err := Compress(ctx, e.root, inputs, dest, f, Limits{}, nil); err != nil {
			t.Fatalf("%s %s: %v", name, f, err)
		}
		if got := uint64(e.size(t, dest)); got > bound { //nolint:gosec // sizes are non-negative
			t.Fatalf("%s %s: %d bytes > bound %d", name, f, got, bound)
		}
		t.Logf("%s %s: %d of %d bound bytes", name, f, e.size(t, dest), bound)
	}
	random := make([]byte, 3<<20+7)
	_, _ = rand.Read(random)
	must(t, e.root.MkdirAll(ctx, "noise", 0))
	must(t, e.root.Create(ctx, "noise/random.bin", bytes.NewReader(random), int64(len(random)), 0))
	for i := 0; i < 40; i++ {
		small := make([]byte, 1000+i*37)
		_, _ = rand.Read(small)
		must(t, e.root.Create(ctx, fmt.Sprintf("noise/s%02d", i), bytes.NewReader(small), int64(len(small)), 0))
	}
	check("noise", []string{"noise"}, FormatZip)
	check("noise", []string{"noise"}, FormatTarGzip)

	// Maximum-length names: 255-byte components up to the longest path.
	long := "names"
	must(t, e.root.Mkdir(ctx, long, 0))
	comp := strings.Repeat("c", 255)
	for len(long)+1+len(comp) <= 4000 {
		long += "/" + comp
		must(t, e.root.Mkdir(ctx, long, 0))
	}
	must(t, e.root.Create(ctx, long+"/"+strings.Repeat("f", min(255, 4095-len(long)-1)), strings.NewReader("x"), 1, 0))
	check("names", []string{"names"}, FormatZip)
	check("names", []string{"names"}, FormatTarGzip)

	// 100 000 empty directories (the member limit), made directly as a
	// fixture; Compress walks them through fs.
	must(t, e.root.Mkdir(ctx, "many", 0))
	for i := 0; i < 99_999; i++ {
		must(t, os.Mkdir(filepath.Join(e.dir, "many", fmt.Sprintf("%05d", i)), 0700))
	}
	check("many", []string{"many"}, FormatZip)
	check("many", []string{"many"}, FormatTarGzip)
}

// SPEC-0003 AC-12: bound overflow is ErrLimit; quota exhaustion publishes
// nothing and leaves no temporary file.
// AC: SPEC-0003 AC-12
func TestCompressBoundOverflowAndQuota(t *testing.T) {
	huge := []member{{name: "a", size: math.MaxInt64}, {name: "b", size: math.MaxInt64}, {name: "c", size: math.MaxInt64}}
	if _, ok := zipBound(huge); ok {
		t.Fatal("zip bound did not overflow")
	}
	if _, ok := tarGzipBound(huge); ok {
		t.Fatal("tar.gz bound did not overflow")
	}
	if b, ok := deflateBound(math.MaxUint64 - 2); ok {
		t.Fatalf("deflate bound %d did not overflow", b)
	}
	if b, ok := deflateBound(16384); !ok || b != 16384+5+5 {
		t.Fatalf("D(16384) = %d", b)
	}
	if b, ok := deflateBound(0); !ok || b != 5 {
		t.Fatalf("D(0) = %d", b)
	}

	// Compress refuses a bound beyond MaxInt64 (in both formats) before
	// fs.Create sees a reservation.
	for _, f := range []Format{FormatZip, FormatTarGzip} {
		c := &compressor{members: []member{{name: "a", size: math.MaxInt64 / 2}, {name: "b", size: math.MaxInt64 / 2}}}
		if _, err := c.bound(f); !errors.Is(err, ErrLimit) {
			t.Fatalf("%s: bound beyond MaxInt64: %v", f, err)
		}
		c.members = huge
		if _, err := c.bound(f); !errors.Is(err, ErrLimit) {
			t.Fatalf("%s: overflowing bound: %v", f, err)
		}
	}

	q := newEnv(t, 512<<10)
	data := make([]byte, 300<<10)
	_, _ = rand.Read(data)
	q.put(t, "data", data)
	_, err := Compress(context.Background(), q.root, []string{"data"}, "data.zip", FormatZip, Limits{}, nil)
	if !errors.Is(err, fs.ErrQuotaExceeded) {
		t.Fatalf("quota: %v", err)
	}
	if _, err := q.root.Lstat(context.Background(), "data.zip"); !errors.Is(err, fs.ErrNotFound) {
		t.Fatal("quota failure published")
	}
	if entries, _ := os.ReadDir(q.area); len(entries) != 0 || q.m.len() != 0 {
		t.Fatalf("temp left: %v, %d records", entries, q.m.len())
	}
}

// A file that grows after the walk stops Compress with ErrInvalid.
func TestCompressFileGrew(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	must(t, e.root.Create(ctx, "log.txt", strings.NewReader("line\n"), 5, 0))
	c := &compressor{root: e.root, lim: DefaultLimits()}
	g, stop := newGuard(ctx, c.lim)
	defer stop()
	c.g = g
	must(t, c.collect("log.txt"))
	f, err := os.OpenFile(filepath.Join(e.dir, "log.txt"), os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, _ = f.WriteString("more\n")
	must(t, f.Close())
	var buf bytes.Buffer
	if err := c.writeZip(&buf); !errors.Is(err, ErrInvalid) {
		t.Fatalf("grown file: %v", err)
	}
	c.members[0].size = 20 // the file is now shorter than accounted
	if err := c.writeTar(&buf, FormatTarGzip); !errors.Is(err, ErrInvalid) {
		t.Fatalf("shrunk file: %v", err)
	}
}

// TASK-0022 review nit 3: a hard-linked input (common in containers) is
// skipped and counted like a special file instead of aborting Compress.
func TestCompressSkipsHardLinks(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	must(t, e.root.MkdirAll(ctx, "srv", 0))
	must(t, e.root.Create(ctx, "srv/plain", strings.NewReader("p"), 1, 0))
	must(t, e.root.Create(ctx, "srv/linked", strings.NewReader("l"), 1, 0))
	must(t, os.Link(filepath.Join(e.dir, "srv/linked"), filepath.Join(e.dir, "srv/alias")))
	for _, f := range []Format{FormatZip, FormatTarGzip} {
		tree, res := e.roundTrip(t, []string{"srv"}, "hl."+string(f), f)
		if keys(tree) != "srv\nsrv/plain" || res.Skipped != 2 {
			t.Fatalf("%s: %s, %+v", f, keys(tree), res)
		}
	}
}
