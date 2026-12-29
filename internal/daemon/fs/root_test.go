//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func fixture(t testing.TB, cfg Config) (*Root, string) {
	t.Helper()
	if cfg.QuotaBytes == 0 {
		cfg.QuotaBytes = 8 << 20
	}
	if cfg.Options.MinFreeBytes == 0 {
		cfg.Options.MinFreeBytes = 1
	}
	if cfg.Options.Owner == (Owner{}) {
		cfg.Options.Owner = testOwner()
	}
	if cfg.Denylist == nil {
		// A loaded source without a list; denylist tests Set one.
		cfg.Denylist = NewDenylistSource()
		cfg.Denylist.Set(nil)
	}
	dir := t.TempDir()
	r, err := New(context.Background(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return r, dir
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func wantError(t testing.TB, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}

func read(t testing.TB, r *Root, name string) string {
	t.Helper()
	f, err := r.Open(context.Background(), name, 0)
	must(t, err)
	defer func() { must(t, f.Close()) }()
	b, err := io.ReadAll(f)
	must(t, err)
	return string(b)
}

func TestOperations(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Mkdir(ctx, "one", 0755))
	must(t, r.MkdirAll(ctx, "one/two/three", 0755))
	must(t, r.MkdirAll(ctx, "one/two/three", 0755))
	must(t, r.Create(ctx, "one/file", strings.NewReader("hello"), 5, 0644))
	wantError(t, r.Create(ctx, "one/file", strings.NewReader("bad"), 3, 0644), ErrExists)
	if got := read(t, r, "one/file"); got != "hello" {
		t.Fatal(got)
	}
	info, err := r.Stat(ctx, "one/file")
	must(t, err)
	if info.Name() != "file" || info.Size() != 5 || !info.Mode().IsRegular() {
		t.Fatal(info)
	}
	rootInfo, err := r.Stat(ctx, ".")
	must(t, err)
	if !rootInfo.IsDir() {
		t.Fatal(rootInfo)
	}
	must(t, r.WriteFile(ctx, "one/file", strings.NewReader("new"), 3, 0600))
	must(t, r.Chmod(ctx, "one/file", 0640))
	info, err = r.Stat(ctx, "one/file")
	must(t, err)
	if info.Mode().Perm() != 0640 {
		t.Fatal(info.Mode())
	}
	must(t, r.Rename(ctx, "one/file", "one/renamed"))
	if got := read(t, r, "one/renamed"); got != "new" {
		t.Fatal(got)
	}
	_, err = r.Stat(ctx, "one/file")
	wantError(t, err, ErrNotFound)
	entries, err := r.ReadDir(ctx, "one", 0, 1)
	must(t, err)
	if len(entries) != 1 {
		t.Fatal(entries)
	}
	entries2, err := r.ReadDir(ctx, "one", 1, 1)
	must(t, err)
	if len(entries2) != 1 || entries[0].Name == entries2[0].Name {
		t.Fatal(entries, entries2)
	}
	entries, err = r.ReadDir(ctx, "one", 2, 1)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage < 3 {
		t.Fatal(usage)
	}
	if err := r.Remove(ctx, "one"); err == nil {
		t.Fatal("nonrecursive remove removed nonempty directory")
	}
	must(t, r.Remove(ctx, "one/renamed"))
	must(t, r.Remove(ctx, "one/two/three"))
	must(t, r.RemoveAll(ctx, "one"))
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestNegativeOperations(t *testing.T) {
	r, _ := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.WriteFile(ctx, "file", strings.NewReader("123"), 3, 0644))
	must(t, r.Mkdir(ctx, "dir", 0755))
	wantError(t, r.Mkdir(ctx, "dir", 0755), ErrExists)
	wantError(t, r.Mkdir(ctx, "missing/dir", 0755), ErrNotFound)
	wantError(t, r.MkdirAll(ctx, "file/dir", 0755), ErrNotRegular)
	wantError(t, r.Rename(ctx, "missing", "target"), ErrNotFound)
	wantError(t, r.Rename(ctx, "file", "dir"), ErrExists)
	wantError(t, r.Rename(ctx, "file", "missing/target"), ErrNotFound)
	wantError(t, r.Remove(ctx, "missing"), ErrNotFound)
	wantError(t, r.RemoveAll(ctx, "missing"), ErrNotFound)
	wantError(t, r.Chmod(ctx, "missing", 0600), ErrNotFound)
	wantError(t, r.Symlink(ctx, "file", "link"), ErrSymlinkRefused)
	wantError(t, r.WriteFile(ctx, "dir", strings.NewReader(""), 0, 0644), ErrNotRegular)
	wantError(t, r.WriteFile(ctx, "file", nil, 0, 0644), ErrInvalidArgument)
	// -1 is SizeUnknown (SPEC-0003 D5); every other negative bound is invalid.
	wantError(t, r.WriteFile(ctx, "file", strings.NewReader(""), -2, 0644), ErrInvalidArgument)
	_, err := r.Open(ctx, "dir", 0)
	wantError(t, err, ErrNotRegular)
	_, err = r.Open(ctx, "file", 2)
	wantError(t, err, ErrLimitExceeded)
	_, err = r.Open(ctx, "file", -1)
	wantError(t, err, ErrLimitExceeded)
	large, err := r.Open(ctx, "file", math.MaxInt64)
	must(t, err)
	must(t, large.Close())
	_, err = r.ReadDir(ctx, "file", 0, 1)
	wantError(t, err, ErrNotRegular)
	for _, pair := range [][2]int{{-1, 1}, {0, 0}, {0, 257}, {100001, 1}} {
		_, err = r.ReadDir(ctx, ".", pair[0], pair[1])
		wantError(t, err, ErrLimitExceeded)
	}
}

func TestReaderBoundsAndCancellation(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	must(t, r.WriteFile(ctx, "file", strings.NewReader("a"), 1, 0644))
	f, err := r.Open(ctx, "file", 2)
	must(t, err)
	defer func() { must(t, f.Close()) }()
	must(t, os.WriteFile(filepath.Join(dir, "file"), []byte("12345"), 0600))
	b, err := io.ReadAll(f)
	must(t, err)
	if string(b) != "12" {
		t.Fatal(string(b))
	}
	cancel()
	_, err = f.Read(make([]byte, 1))
	wantError(t, err, context.Canceled)
}

func TestContextAndClosedRoot(t *testing.T) {
	r, _ := fixture(t, Config{})
	calls := []func(context.Context) error{
		func(ctx context.Context) error { _, err := r.Stat(ctx, "."); return err },
		func(ctx context.Context) error { _, err := r.Open(ctx, "file", 0); return err },
		func(ctx context.Context) error { _, err := r.ReadDir(ctx, ".", 0, 1); return err },
		func(ctx context.Context) error { _, err := r.DiskUsage(ctx); return err },
		func(ctx context.Context) error { return r.WriteFile(ctx, "file", strings.NewReader(""), 0, 0600) },
		func(ctx context.Context) error { return r.Create(ctx, "file", strings.NewReader(""), 0, 0600) },
		func(ctx context.Context) error { return r.Mkdir(ctx, "dir", 0700) },
		func(ctx context.Context) error { return r.MkdirAll(ctx, "dir/sub", 0700) },
		func(ctx context.Context) error { return r.Rename(ctx, "file", "new") },
		func(ctx context.Context) error { return r.Remove(ctx, "file") },
		func(ctx context.Context) error { return r.RemoveAll(ctx, "dir") },
		func(ctx context.Context) error { return r.Chmod(ctx, "file", 0600) },
		func(ctx context.Context) error { return r.Symlink(ctx, "file", "link") },
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, call := range calls {
		wantError(t, call(ctx), context.Canceled)
	}
	wantError(t, r.Close(ctx), context.Canceled)
	must(t, r.Close(context.Background()))
	must(t, r.Close(context.Background()))
	for _, call := range calls {
		wantError(t, call(context.Background()), ErrClosed)
	}
}

type callbackReader struct{ read func([]byte) (int, error) }

func (r callbackReader) Read(p []byte) (int, error) { return r.read(p) }

func TestAtomicFailures(t *testing.T) {
	for _, kind := range []string{"overrun", "source-error", "cancel", "no-progress", "overflow"} {
		t.Run(kind, func(t *testing.T) {
			r, dir := fixture(t, Config{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			must(t, r.WriteFile(ctx, "file", strings.NewReader("original"), 8, 0644))
			var source io.Reader = strings.NewReader("much too long")
			reservation := int64(2)
			target := ErrQuotaExceeded
			switch kind {
			case "source-error":
				source = callbackReader{func(p []byte) (int, error) { copy(p, "x"); return 1, errors.New("private host path /host/secret") }}
				target = ErrIO
			case "cancel":
				source = callbackReader{func(p []byte) (int, error) { cancel(); copy(p, "x"); return 1, nil }}
				target = context.Canceled
			case "no-progress":
				source = callbackReader{func([]byte) (int, error) { return 0, nil }}
				target = ErrIO
			case "overflow":
				reservation = math.MaxInt64
			}
			wantError(t, r.WriteFile(ctx, "file", source, reservation, 0644), target)
			if got := read(t, r, "file"); got != "original" {
				t.Fatal(got)
			}
			entries, err := os.ReadDir(dir)
			must(t, err)
			if len(entries) != 1 || entries[0].Name() != "file" {
				t.Fatal(entries)
			}
			// Also ensure failed creation leaves no partial destination.
			if kind == "overrun" {
				wantError(t, r.Create(context.Background(), "new", strings.NewReader("abc"), 1, 0600), ErrQuotaExceeded)
				_, err = r.Stat(context.Background(), "new")
				wantError(t, err, ErrNotFound)
			}
		})
	}
}

func TestBoundsAndConfiguration(t *testing.T) {
	owner := Options{Owner: testOwner()}
	for _, cfg := range []Config{{QuotaBytes: -1, Options: owner}, {QuotaBytes: 1, Options: Options{MinFreeBytes: -1, Owner: testOwner()}}, {QuotaBytes: 1, Options: owner, Limits: Limits{Depth: 65}}, {QuotaBytes: 1, Options: owner, Limits: Limits{ReadBytes: -1}}, {QuotaBytes: 1, Options: owner, Limits: Limits{Duration: -1}}} {
		if _, err := New(context.Background(), t.TempDir(), cfg); err == nil {
			t.Fatal("accepted", cfg)
		}
	}
	// The inner reserve defaults to min(16 MiB, 5 % of the quota), rounded
	// down to the filesystem block size (SPEC-0002 D36), not the former 1 GiB.
	for quota, want := range map[int64]int64{1 << 20: 52428, 256 << 20: 13421772, 1 << 30: 16 << 20} {
		defaulted, e := New(context.Background(), t.TempDir(), Config{QuotaBytes: quota, Options: owner})
		must(t, e)
		_, block, e := space(int(defaulted.dir.Fd()))
		must(t, e)
		if got := defaulted.cfg.Options.MinFreeBytes; got != want/block*block || got%block != 0 {
			t.Fatalf("quota %d: inner reserve %d, want %d", quota, got, want/block*block)
		}
		must(t, defaulted.Close(context.Background()))
	}
	cfg, err := normalize(Config{QuotaBytes: 1, Options: owner})
	must(t, err)
	if cfg.Options.FileMode != 0644 || cfg.Options.DirMode != 0755 {
		t.Fatal(cfg)
	}
	r, dir := fixture(t, Config{Limits: Limits{Depth: 2, WalkEntries: 2, RemoveEntries: 2}})
	wantError(t, r.MkdirAll(context.Background(), "a/b/c", 0755), ErrLimitExceeded)
	for _, name := range []string{"a", "b", "c"} {
		must(t, os.WriteFile(filepath.Join(dir, name), nil, 0600))
	}
	_, err = r.DiskUsage(context.Background())
	wantError(t, err, ErrLimitExceeded)
	wantError(t, r.WriteFile(context.Background(), "new", strings.NewReader(""), 0, 0600), ErrLimitExceeded)
	// Bounded removal can leave part of the subtree, but never exceeds its budget.
	r2, dir2 := fixture(t, Config{Limits: Limits{RemoveEntries: 2}})
	must(t, os.Mkdir(filepath.Join(dir2, "dir"), 0700))
	for _, name := range []string{"a", "b", "c"} {
		must(t, os.WriteFile(filepath.Join(dir2, "dir", name), nil, 0600))
	}
	wantError(t, r2.RemoveAll(context.Background(), "dir"), ErrLimitExceeded)
	entries, err := os.ReadDir(filepath.Join(dir2, "dir"))
	must(t, err)
	if len(entries) < 2 {
		t.Fatalf("removed too many entries: %d", len(entries))
	}
}

func TestNoHostPathInErrors(t *testing.T) {
	r, dir := fixture(t, Config{})
	_, err := r.Stat(context.Background(), "missing")
	var typed *Error
	if !errors.As(err, &typed) || strings.Contains(err.Error(), dir) {
		t.Fatal(err)
	}
	_, err = New(context.Background(), filepath.Join(dir, "missing"), Config{QuotaBytes: 1, Options: Options{Owner: testOwner()}})
	if strings.Contains(err.Error(), dir) {
		t.Fatal(err)
	}
	for _, name := range []string{"/etc/passwd", "../../host/secret"} {
		_, err = r.Stat(context.Background(), name)
		if strings.Contains(err.Error(), name) {
			t.Fatal(err)
		}
	}
}

func TestFreeReserveAndMkdirReservation(t *testing.T) {
	r, dir := fixture(t, Config{Options: Options{MinFreeBytes: math.MaxInt64}})
	wantError(t, r.Create(context.Background(), "file", strings.NewReader(""), 0, 0600), ErrNoSpace)
	wantError(t, r.Mkdir(context.Background(), "dir", 0700), ErrNoSpace)
	wantError(t, r.MkdirAll(context.Background(), "one/two", 0700), ErrNoSpace)
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	must(t, os.WriteFile(filepath.Join(dir, "existing"), nil, 0600))
	wantError(t, r.Chmod(context.Background(), "existing", 0644), ErrNoSpace)
	wantError(t, r.Rename(context.Background(), "existing", "renamed"), ErrNoSpace)
}

func TestPinnedRoot(t *testing.T) {
	parent := t.TempDir()
	original := filepath.Join(parent, "root")
	must(t, os.Mkdir(original, 0700))
	r, err := New(context.Background(), original, Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	must(t, err)
	defer func() { must(t, r.Close(context.Background())) }()
	must(t, os.Rename(original, filepath.Join(parent, "moved")))
	must(t, os.Mkdir(original, 0700))
	must(t, r.Create(context.Background(), "file", strings.NewReader("pinned"), 6, 0600))
	if _, err := os.Stat(filepath.Join(original, "file")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if b, err := readFixtureFile(filepath.Join(parent, "moved", "file")); err != nil || string(b) != "pinned" {
		t.Fatal(string(b), err)
	}
}

func TestGateCancellation(t *testing.T) {
	r, _ := fixture(t, Config{})
	r.gate <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.Stat(ctx, ".")
	wantError(t, err, context.Canceled)
	<-r.gate
}

func TestModeMaskOnCreateAndMkdir(t *testing.T) {
	r, dir := fixture(t, Config{})
	mode := iofs.FileMode(0777) | iofs.ModeSetuid | iofs.ModeSetgid | iofs.ModeSticky
	must(t, r.Create(context.Background(), "file", strings.NewReader(""), 0, mode))
	must(t, r.Mkdir(context.Background(), "dir", mode))
	for _, name := range []string{"file", "dir"} {
		var st unix.Stat_t
		must(t, unix.Stat(filepath.Join(dir, name), &st))
		if st.Mode&07000 != 0 {
			t.Fatal(st.Mode)
		}
	}
}

func TestRemoveDepthIsMeasuredFromRoot(t *testing.T) {
	r, dir := fixture(t, Config{Limits: Limits{Depth: 2}})
	must(t, os.MkdirAll(filepath.Join(dir, "a", "b", "c"), 0700))
	wantError(t, r.RemoveAll(context.Background(), "a"), ErrLimitExceeded)
	if _, err := os.Stat(filepath.Join(dir, "a", "b", "c")); err != nil {
		t.Fatal("traversed beyond the configured root-relative depth", err)
	}
}

// TestCheckSpace: the check refuses what a write of that size would be
// refused for, quota and free-space reserve alike, and holds nothing back.
// Task: TASK-0574 AC-05 (S-06)
func TestCheckSpace(t *testing.T) {
	ctx := context.Background()
	const quota = 1 << 20
	r, err := New(ctx, t.TempDir(), Config{QuotaBytes: quota, Options: Options{MinFreeBytes: 1, Owner: testOwner()}})
	must(t, err)
	defer func() { must(t, r.Close(ctx)) }()
	must(t, r.WriteFile(ctx, "f", strings.NewReader(strings.Repeat("x", quota/2)), quota/2, 0))
	_, used, _ := r.UsageState()
	_, block, err := space(int(r.dir.Fd()))
	must(t, err)
	fits := quota - used - 2*block
	// Not even for a moment is anything reserved on the account that other
	// servers of the disk share: every reservation counts the version up.
	r.accounting.Lock()
	before := r.usageState.version
	r.accounting.Unlock()
	for range 3 {
		must(t, r.CheckSpace(ctx, 0))
		must(t, r.CheckSpace(ctx, fits))
	}
	r.accounting.Lock()
	after := r.usageState.version
	r.accounting.Unlock()
	if after != before {
		t.Fatalf("the check reserved something: version %d, then %d", before, after)
	}
	for _, size := range []int64{fits + 1, quota, math.MaxInt64} {
		wantError(t, r.CheckSpace(ctx, size), ErrQuotaExceeded)
		if err := r.WriteFile(ctx, "g", strings.NewReader("x"), size, 0); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("a write of %d bytes: %v", size, err)
		}
	}
	wantError(t, r.CheckSpace(ctx, -1), ErrInvalidArgument)
	must(t, r.WriteFile(ctx, "g", strings.NewReader("x"), fits, 0))

	free := 100 * block
	r.accounting.Lock()
	original := r.accounting.space // the account is shared with the other tests
	r.accounting.space = func(int) (int64, int64, error) { return free, block, nil }
	r.accounting.Unlock()
	defer func() { r.accounting.Lock(); r.accounting.space = original; r.accounting.Unlock() }()
	must(t, r.CheckSpace(ctx, 97*block))
	wantError(t, r.CheckSpace(ctx, 98*block), ErrNoSpace) // MinFreeBytes is 1
}
