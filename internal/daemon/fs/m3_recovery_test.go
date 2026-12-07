//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SPEC-0003 AC-09, D50: the recovery area is a directory next to the root,
// never inside it; nothing a tenant path names reaches it; tenant paths
// starting with .halvo-tmp stay refused (D44); a successful write leaves no
// record and no temporary file.
// AC: SPEC-0003 AC-09
func TestRecoveryAreaOutsideTheRoot(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, _ := recoveryFixture(t, dir, m, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "file", strings.NewReader("data"), 4, 0))
	must(t, r.WriteFile(ctx, "file", strings.NewReader("more"), SizeUnknown, 0))
	if m.count() != 0 || len(names(t, recoveryPath(dir))) != 0 || m.reserves != 2 {
		t.Fatalf("records %d, entries %v, reserves %d", m.count(), names(t, recoveryPath(dir)), m.reserves)
	}
	if got := strings.Join(names(t, dir), " "); got != "file" {
		t.Fatalf("root holds %q; the area or a temporary file leaked into it", got)
	}
	if !r.RecoveryActive() {
		t.Fatal("RecoveryActive false with a configured area")
	}
	for _, p := range []string{".halvo-tmp", ".halvo-tmp/x", ".halvo-tmp/w-x"} {
		wantError(t, r.Create(ctx, p, strings.NewReader("x"), 1, 0), ErrInvalidPath)
		wantError(t, r.WriteFile(ctx, p, strings.NewReader("x"), 1, 0), ErrInvalidPath)
		wantError(t, r.Mkdir(ctx, p, 0), ErrInvalidPath)
		wantError(t, r.MkdirAll(ctx, p, 0), ErrInvalidPath)
		wantError(t, r.Remove(ctx, p), ErrInvalidPath)
		wantError(t, r.RemoveAll(ctx, p), ErrInvalidPath)
		wantError(t, r.Chmod(ctx, p, 0777), ErrInvalidPath)
		wantError(t, r.Rename(ctx, p, "y"), ErrInvalidPath)
		wantError(t, r.Rename(ctx, "file", p), ErrInvalidPath)
		wantError(t, r.Symlink(ctx, "file", p), ErrInvalidPath)
		_, err := r.Open(ctx, p, 0)
		wantError(t, err, ErrInvalidPath)
		_, err = r.Stat(ctx, p)
		wantError(t, err, ErrInvalidPath)
		_, err = r.Lstat(ctx, p)
		wantError(t, err, ErrInvalidPath)
		_, err = r.OpenDir(ctx, p)
		wantError(t, err, ErrInvalidPath)
		_, err = r.ReadDir(ctx, p, 0, 1)
		wantError(t, err, ErrInvalidPath)
	}
	must(t, r.MkdirAll(ctx, "a/.halvo-tmp", 0)) // only the first component is reserved
	// Usage, including the area, stays consistent with a rescan.
	_, used, _ := r.UsageState()
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage != used {
		t.Fatalf("incremental usage %d, rescan %d", used, usage)
	}
	// The review's S2 scenario: the container renames whatever it finds in
	// its root and makes a new .halvo-tmp. The area is not there to move:
	// a staging tree in flight stays out of every tenant path.
	rec, err := r.CreateStaging(ctx, "extract-s2")
	must(t, err)
	must(t, r.StagingCreate(ctx, rec, "secret", strings.NewReader("staged"), 6, 0))
	must(t, os.Mkdir(filepath.Join(dir, ".halvo-tmp"), 0755)) //nolint:gosec // the tenant's own directory
	must(t, os.Rename(filepath.Join(dir, ".halvo-tmp"), filepath.Join(dir, "x")))
	if got := strings.Join(names(t, filepath.Join(dir, "x")), " "); got != "" {
		t.Fatalf("tenant directory holds %q", got)
	}
	for _, p := range []string{"x/" + rec.Name, "x/" + rec.Name + "/secret", rec.Name} {
		if _, err := r.Lstat(ctx, p); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s reachable through a tenant path: %v", p, err)
		}
	}
	done, err := r.RemoveRecovery(ctx, rec)
	if !done || err != nil {
		t.Fatal(done, err)
	}
}

// The area's content counts against the root's quota (D50) in a rescan.
func TestRecoveryAreaChargedByRescan(t *testing.T) {
	dir := t.TempDir()
	r, _ := recoveryFixture(t, dir, newManifest(), Config{QuotaBytes: 1 << 20})
	must(t, os.WriteFile(recoveryPath(dir, "leftover"), make([]byte, 600<<10), 0600))
	usage, err := r.DiskUsage(context.Background())
	must(t, err)
	if usage < 600<<10 {
		t.Fatalf("usage %d ignores the recovery area", usage)
	}
	wantError(t, r.Create(context.Background(), "big", strings.NewReader(strings.Repeat("x", 500<<10)), 500<<10, 0), ErrQuotaExceeded)
}

// An unacceptable recovery area fails New (fail closed, D50): missing, a
// file, a symlink, a wide or setgid mode, a foreign owner, the root itself,
// inside the root (the old layout a container could rename), around the
// root, or an incomplete configuration.
func TestRecoveryAreaRefused(t *testing.T) {
	open := func(t *testing.T, dir, area string, cfg Config) error {
		t.Helper()
		cfg.QuotaBytes, cfg.Options = 1<<20, Options{MinFreeBytes: 1, Owner: testOwner()}
		if cfg.TempManifest == nil && area != "" {
			cfg.TempManifest, cfg.RootID = newManifest(), testRootID
		}
		cfg.RecoveryDir = area
		cfg.Logger = slog.New(slog.DiscardHandler)
		r, err := New(context.Background(), dir, cfg)
		if err == nil {
			_ = r.Close(context.Background())
		}
		return err
	}
	mkdir := func(p string, mode os.FileMode) {
		must(t, os.Mkdir(p, mode))
		must(t, os.Chmod(p, mode))
	}
	cases := map[string]func(dir string) string{
		"missing": func(dir string) string { return dir + ".missing" },
		"file": func(dir string) string {
			must(t, os.WriteFile(dir+".f", nil, 0600))
			return dir + ".f"
		},
		"symlink": func(dir string) string {
			mkdir(dir+".real", 0700)
			must(t, os.Symlink(dir+".real", dir+".link"))
			return dir + ".link"
		},
		"wide mode": func(dir string) string { mkdir(dir+".w", 0750); return dir + ".w" },
		"setgid": func(dir string) string {
			mkdir(dir+".g", 0700)
			must(t, os.Chmod(dir+".g", 0700|os.ModeSetgid))
			return dir + ".g"
		},
		"the root itself": func(dir string) string { return dir }, // t.TempDir is 0700
		"inside the root": func(dir string) string {
			mkdir(filepath.Join(dir, ".halvo-tmp"), 0700)
			return filepath.Join(dir, ".halvo-tmp")
		},
		"deep inside the root": func(dir string) string {
			must(t, os.MkdirAll(filepath.Join(dir, "a", "b"), 0700))
			mkdir(filepath.Join(dir, "a", "b", "area"), 0700)
			return filepath.Join(dir, "a", "b", "area")
		},
	}
	if unix.Geteuid() == 0 {
		cases["foreign owner"] = func(dir string) string {
			mkdir(dir+".o", 0700)
			must(t, os.Chown(dir+".o", 1000, 1000))
			return dir + ".o"
		}
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			wantError(t, open(t, dir, prepare(dir), Config{}), ErrInvalidConfig)
		})
	}
	t.Run("around the root", func(t *testing.T) {
		outer := t.TempDir()
		// t.TempDir is 0700 already.
		dir := filepath.Join(outer, "data")
		must(t, os.Mkdir(dir, 0700))
		wantError(t, open(t, dir, outer, Config{}), ErrInvalidConfig)
	})
	t.Run("incomplete configuration", func(t *testing.T) {
		dir := t.TempDir()
		mkdir(dir+".r", 0700)
		wantError(t, open(t, dir, dir+".r", Config{TempManifest: newManifest()}), ErrInvalidConfig) // no RootID
		wantError(t, open(t, dir, "", Config{TempManifest: newManifest(), RootID: testRootID}), ErrInvalidConfig)
		wantError(t, open(t, dir, "", Config{RootID: testRootID}), ErrInvalidConfig)
		must(t, open(t, dir, dir+".r", Config{}))
	})
	// Another filesystem (Linux: /dev/shm is a separate tmpfs).
	if st, err := os.Stat("/dev/shm"); err == nil && st.IsDir() {
		dir := t.TempDir()
		area, err := os.MkdirTemp("/dev/shm", "halvo-area-")
		must(t, err)
		defer func() { _ = os.RemoveAll(area) }()
		// os.MkdirTemp creates it 0700.
		var a, b unix.Stat_t
		must(t, unix.Stat(area, &a))
		must(t, unix.Stat(dir, &b))
		if a.Dev != b.Dev {
			wantError(t, open(t, dir, area, Config{}), ErrInvalidConfig)
		}
	}
}

// AC-09: a failed Reserve creates nothing; a failed Confirm removes the entry
// it created; a failed List aborts New.
// AC: SPEC-0003 AC-09
func TestRecoveryManifestFailures(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, _ := recoveryFixture(t, dir, m, Config{})
	ctx := context.Background()
	m.failReserve = errors.New("store down")
	wantError(t, r.Create(ctx, "a", strings.NewReader("x"), 1, 0), ErrIO)
	_, err := r.CreateStaging(ctx, "extract-a")
	wantError(t, err, ErrIO)
	if len(names(t, recoveryPath(dir))) != 0 || m.count() != 0 {
		t.Fatal("a failed Reserve created something")
	}
	m.failReserve, m.failConfirm = nil, errors.New("store down")
	wantError(t, r.Create(ctx, "a", strings.NewReader("x"), 1, 0), ErrIO)
	_, err = r.CreateStaging(ctx, "extract-a")
	wantError(t, err, ErrIO)
	if len(names(t, recoveryPath(dir))) != 0 || m.count() != 0 {
		t.Fatalf("a failed Confirm left %v / %d records", names(t, recoveryPath(dir)), m.count())
	}
	m.failConfirm = nil
	m.failList = errors.New("store down")
	if _, err := New(ctx, t.TempDir(), Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}, TempManifest: m, RootID: testRootID}); err == nil {
		t.Fatal("New ignored a failed manifest List")
	}
	if _, err := New(ctx, t.TempDir(), Config{QuotaBytes: 1 << 20, Options: Options{MinFreeBytes: 1, Owner: testOwner()}, TempManifest: m}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("TempManifest without RootID: %v", err)
	}
}

// writeRecorded creates a file in the recovery area and a matching
// confirmed record, as a crash after creation would leave them.
func writeRecorded(t *testing.T, dir string, m *memManifest, name string) TempRecord {
	t.Helper()
	p := recoveryPath(dir, name)
	must(t, os.WriteFile(p, []byte("partial upload"), 0600))
	rec := TempRecord{RootID: testRootID, Name: name, Kind: TempFile, ID: statIdentity(t, p), ParentID: statIdentity(t, recoveryPath(dir)), Created: time.Now()}
	m.put(rec)
	return rec
}

// reopen closes r and opens the same directory again (a daemon restart).
func reopen(t *testing.T, r *Root, dir string, m *memManifest) (*Root, *syncBuffer) {
	t.Helper()
	must(t, r.Close(context.Background()))
	return recoveryFixture(t, dir, m, Config{})
}

// AC-09: a crash leaves a record whose entry the next New removes only when
// the identities match; a swapped single-link file, a swapped parent and an
// unconfirmed record delete nothing and are logged.
// AC: SPEC-0003 AC-09
func TestRecoveryAtNewProvesIdentities(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	first, _ := recoveryFixture(t, dir, m, Config{})

	writeRecorded(t, dir, m, "w-crashed")
	swapped := writeRecorded(t, dir, m, "w-swapped")
	// Allocate the replacement while the original inode still exists. Removing
	// first allows Linux to reuse that inode and would not test a changed identity.
	must(t, os.WriteFile(recoveryPath(dir, "w-other"), []byte("foreign"), 0600))
	must(t, os.Rename(recoveryPath(dir, "w-other"), recoveryPath(dir, swapped.Name))) // single link, other inode
	m.put(TempRecord{RootID: testRootID, Name: "w-unconfirmed", Kind: TempFile})
	must(t, os.WriteFile(recoveryPath(dir, "w-unconfirmed"), []byte("foreign"), 0600))
	m.put(TempRecord{RootID: testRootID, Name: "w-never-created", Kind: TempFile})
	linked := writeRecorded(t, dir, m, "w-linked")
	must(t, os.Link(recoveryPath(dir, linked.Name), filepath.Join(dir, "tenant-link")))
	m.put(TempRecord{RootID: "srv_other", Name: "w-crashed", Kind: TempFile, ID: "x", ParentID: "y"})

	r, logs := reopen(t, first, dir, m)
	got := strings.Join(names(t, recoveryPath(dir)), " ")
	if got != "w-linked w-swapped w-unconfirmed" {
		t.Fatalf("recovery left %q", got)
	}
	for _, n := range []string{"w-swapped", "w-unconfirmed", "w-linked"} {
		if _, ok := m.get(testRootID, n); !ok {
			t.Errorf("record %s was forgotten", n)
		}
	}
	for _, n := range []string{"w-crashed", "w-never-created"} {
		if _, ok := m.get(testRootID, n); ok {
			t.Errorf("record %s was kept", n)
		}
	}
	if _, ok := m.get("srv_other", "w-crashed"); !ok {
		t.Error("another root's record was touched")
	}
	if b, _ := os.ReadFile(recoveryPath(dir, "w-swapped")); string(b) != "foreign" {
		t.Fatal("swapped file changed")
	}
	if !strings.Contains(logs.String(), "not the recorded file") || !strings.Contains(logs.String(), "unconfirmed recovery record") {
		t.Fatalf("mismatches not logged: %s", logs)
	}
	_ = r

	// A swapped parent: the recovery area itself was replaced. The recorded
	// name exists in the new area, but nothing is deleted.
	dir2 := t.TempDir()
	m2 := newManifest()
	r2, _ := recoveryFixture(t, dir2, m2, Config{})
	rec := writeRecorded(t, dir2, m2, "w-parent")
	must(t, r2.Close(context.Background()))
	must(t, os.Rename(recoveryPath(dir2), dir2+".moved"))
	must(t, os.Mkdir(recoveryPath(dir2), 0700))
	must(t, os.WriteFile(recoveryPath(dir2, rec.Name), []byte("foreign"), 0600))
	_, logs2 := recoveryFixture(t, dir2, m2, Config{})
	if b, err := os.ReadFile(recoveryPath(dir2, rec.Name)); err != nil || string(b) != "foreign" {
		t.Fatal("entry in a swapped parent deleted")
	}
	moved, err := os.ReadFile(filepath.Join(dir2+".moved", rec.Name)) //nolint:gosec // test temp dir
	if err != nil || string(moved) != "partial upload" {
		t.Fatal("moved original touched")
	}
	if _, ok := m2.get(testRootID, rec.Name); !ok || !strings.Contains(logs2.String(), "recovery parent changed") {
		t.Fatalf("parent swap: record kept %v, logs %s", ok, logs2)
	}
}

// A second handle on the same root never recovers the first handle's
// in-flight temporary file.
func TestRecoverySkipsInFlightTemps(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, _ := recoveryFixture(t, dir, m, Config{})
	source := held(t, "data")
	result := make(chan error, 1)
	go func() { result <- r.Create(context.Background(), "pending", source, 4, 0) }()
	awaitSource(t, source)
	second, _ := recoveryFixture(t, dir, m, Config{})
	_ = second
	source.release()
	must(t, <-result)
	if got := read(t, r, "pending"); got != "data" {
		t.Fatal(got)
	}
}

// AC-09: a name already taken before creation is never reused: the daemon
// picks another name and the foreign entry is never deleted (files and
// staging directories).
// AC: SPEC-0003 AC-09
func TestRecoveryNameTakenBeforeCreation(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, logs := recoveryFixture(t, dir, m, Config{})
	ctx := context.Background()
	taken := 0
	m.onReserve = func(name string) {
		if taken == 0 {
			taken++
			_ = os.WriteFile(recoveryPath(dir, name), []byte("foreign"), 0600) // squatted between Reserve and create
		}
	}
	must(t, r.Create(ctx, "file", strings.NewReader("mine"), 4, 0))
	m.onReserve = nil
	if got := read(t, r, "file"); got != "mine" {
		t.Fatal(got)
	}
	left := names(t, recoveryPath(dir))
	if len(left) != 1 {
		t.Fatalf("entries %v", left)
	}
	if b, _ := os.ReadFile(recoveryPath(dir, left[0])); string(b) != "foreign" {
		t.Fatal("foreign entry changed")
	}
	if m.count() != 0 || !strings.Contains(logs.String(), "already taken") {
		t.Fatalf("records %d, logs %s", m.count(), logs)
	}

	must(t, os.Mkdir(recoveryPath(dir, "extract-op"), 0700))
	must(t, os.WriteFile(recoveryPath(dir, "extract-op", "foreign"), []byte("x"), 0600))
	rec, err := r.CreateStaging(ctx, "extract-op")
	must(t, err)
	if rec.Name == "extract-op" || !strings.HasPrefix(rec.Name, "extract-op-") || !rec.Confirmed() {
		t.Fatalf("staging record %+v", rec)
	}
	if _, err := os.Stat(recoveryPath(dir, "extract-op", "foreign")); err != nil {
		t.Fatal("foreign staging entry touched")
	}
	// A name already recorded (not on disk) is skipped too.
	m.put(TempRecord{RootID: testRootID, Name: "extract-rec", Kind: TempStaging})
	rec2, err := r.CreateStaging(ctx, "extract-rec")
	must(t, err)
	if rec2.Name == "extract-rec" {
		t.Fatal("recorded name reused")
	}
}

// AC-09, D48: a temporary file is removed only by its own identity. A file
// swapped in at its name while the stream runs survives the failed write.
// AC: SPEC-0003 AC-09
func TestTempRemovedOnlyByOwnIdentity(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, logs := recoveryFixture(t, dir, m, Config{})
	source := &failingSource{started: make(chan struct{}), fail: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- r.Create(context.Background(), "archive.zip", source, 1<<20, 0) }()
	<-source.started
	left := names(t, recoveryPath(dir))
	if len(left) != 1 {
		t.Fatalf("temp entries %v", left)
	}
	temp := left[0]
	must(t, os.WriteFile(recoveryPath(dir, "swap"), []byte("tenant"), 0600))
	must(t, os.Rename(recoveryPath(dir, "swap"), recoveryPath(dir, temp)))
	close(source.fail)
	wantError(t, <-result, ErrIO)
	if b, err := os.ReadFile(recoveryPath(dir, temp)); err != nil || string(b) != "tenant" {
		t.Fatal("swapped entry deleted by cleanup")
	}
	if _, ok := m.get(testRootID, temp); !ok || !strings.Contains(logs.String(), "replaced, not removed") {
		t.Fatalf("record kept %v, logs %s", ok, logs)
	}
	if _, err := os.Lstat(filepath.Join(dir, "archive.zip")); !os.IsNotExist(err) {
		t.Fatal("destination published")
	}
	// The destination path is never touched by cleanup: a tenant file there stays.
	must(t, os.WriteFile(filepath.Join(dir, "dest.zip"), []byte("tenant"), 0600))
	wantError(t, r.Create(context.Background(), "dest.zip", strings.NewReader("x"), 1, 0), ErrExists)
	if b, _ := os.ReadFile(filepath.Join(dir, "dest.zip")); /* test temp dir */ string(b) != "tenant" { //nolint:gosec // test temp dir
		t.Fatal("destination changed")
	}
}

type failingSource struct {
	started chan struct{}
	fail    chan struct{}
	once    bool
}

func (s *failingSource) Read(p []byte) (int, error) {
	if !s.once {
		s.once = true
		close(s.started)
		p[0] = 'x'
		return 1, nil
	}
	<-s.fail
	return 0, errors.New("client went away")
}

// Staging: create, fill, publish without replace; records are forgotten.
func TestStagingCreateFillPublish(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, _ := recoveryFixture(t, dir, m, Config{})
	ctx := context.Background()
	rec, err := r.CreateStaging(ctx, "extract-1")
	must(t, err)
	must(t, r.StagingMkdirAll(ctx, rec, "world/region", 0))
	must(t, r.StagingCreate(ctx, rec, "world/region/r.0.0.mca", strings.NewReader("chunk"), 5, 0))
	wantError(t, r.StagingCreate(ctx, rec, "world/region/r.0.0.mca", strings.NewReader("x"), 1, 0), ErrExists)
	wantError(t, r.StagingCreate(ctx, rec, "../escape", strings.NewReader("x"), 1, 0), ErrOutsideRoot)
	must(t, r.Create(ctx, "taken", strings.NewReader(""), 0, 0))
	wantError(t, r.PublishStaging(ctx, rec, "taken"), ErrExists)
	wantError(t, r.PublishStaging(ctx, rec, ".halvo-tmp/x"), ErrInvalidPath)
	must(t, r.PublishStaging(ctx, rec, "out"))
	if got := read(t, r, "out/world/region/r.0.0.mca"); got != "chunk" {
		t.Fatal(got)
	}
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "out"), &st))
	if st.Mode&0777 != 0755 {
		t.Fatalf("published directory mode %o", st.Mode&0777)
	}
	if m.count() != 0 || len(names(t, recoveryPath(dir))) != 0 {
		t.Fatalf("records %d, entries %v", m.count(), names(t, recoveryPath(dir)))
	}
	// A published record no longer opens.
	wantError(t, r.StagingCreate(ctx, rec, "x", strings.NewReader("x"), 1, 0), ErrNotFound)
	_, used, _ := r.UsageState()
	usage, err := r.DiskUsage(ctx)
	must(t, err)
	if usage != used {
		t.Fatalf("incremental usage %d, rescan %d", used, usage)
	}
}

// RemoveRecovery: bounded steps finish a staging tree; done only when gone;
// a swapped staging directory and a forged record delete nothing.
func TestRemoveRecoverySteps(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, logs := recoveryFixture(t, dir, m, Config{Limits: Limits{RemoveEntries: 50}})
	ctx := context.Background()
	rec, err := r.CreateStaging(ctx, "extract-2")
	must(t, err)
	for i := 0; i < 200; i++ {
		must(t, r.StagingCreate(ctx, rec, fmt.Sprintf("f%03d", i), strings.NewReader("x"), 1, 0))
	}
	steps := 0
	for {
		steps++
		done, err := r.RemoveRecovery(ctx, rec)
		must(t, err)
		if done {
			break
		}
		if steps > 20 {
			t.Fatal("cleanup does not progress")
		}
	}
	if steps < 4 {
		t.Fatalf("%d steps for 201 entries with a 50-visit bound", steps)
	}
	if _, err := os.Lstat(recoveryPath(dir, rec.Name)); !os.IsNotExist(err) || m.count() != 0 {
		t.Fatal("staging not gone or record kept")
	}
	// Verified gone: another step is done again.
	done, err := r.RemoveRecovery(ctx, rec)
	if !done || err != nil {
		t.Fatal(done, err)
	}

	// A swapped staging directory: nothing deleted, record kept.
	rec2, err := r.CreateStaging(ctx, "extract-3")
	must(t, err)
	must(t, os.Rename(recoveryPath(dir, rec2.Name), recoveryPath(dir, "aside")))
	must(t, os.Mkdir(recoveryPath(dir, rec2.Name), 0700))
	must(t, os.WriteFile(recoveryPath(dir, rec2.Name, "foreign"), nil, 0600))
	done, err = r.RemoveRecovery(ctx, rec2)
	wantError(t, err, ErrIdentityUnproven)
	if done {
		t.Fatal("unproven removal reported done")
	}
	if _, err := os.Stat(recoveryPath(dir, rec2.Name, "foreign")); err != nil {
		t.Fatal("swapped staging touched")
	}
	if _, ok := m.get(testRootID, rec2.Name); !ok || !strings.Contains(logs.String(), "not the recorded directory") {
		t.Fatal("record not kept or not logged")
	}
	wantError(t, r.StagingCreate(ctx, rec2, "x", strings.NewReader("x"), 1, 0), ErrIdentityUnproven)
	wantError(t, r.PublishStaging(ctx, rec2, "pub"), ErrIdentityUnproven)
	// A forged record (another root, a path name) is refused.
	forged := rec2
	forged.RootID = "srv_other"
	_, err = r.RemoveRecovery(ctx, forged)
	wantError(t, err, ErrIdentityUnproven)
	forged = rec2
	forged.Name = "../keep"
	_, err = r.RemoveRecovery(ctx, forged)
	wantError(t, err, ErrIdentityUnproven)

	// A canceled context still makes progress.
	rec3, err := r.CreateStaging(ctx, "extract-4")
	must(t, err)
	for i := 0; i < 30; i++ {
		must(t, r.StagingCreate(ctx, rec3, fmt.Sprintf("g%02d", i), strings.NewReader("x"), 1, 0))
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for steps = 0; ; steps++ {
		done, err := r.RemoveRecovery(canceled, rec3)
		must(t, err)
		if done {
			break
		}
		if steps > 10 {
			t.Fatal("no progress under a canceled context")
		}
	}
}

// Unknown-size write through the recovery area with an idle source: the temp
// and its record are gone after the failure.
func TestRecoveryCleanupAfterStreamError(t *testing.T) {
	dir := t.TempDir()
	m := newManifest()
	r, _ := recoveryFixture(t, dir, m, Config{QuotaBytes: 64 << 10})
	wantError(t, r.Create(context.Background(), "big", io.LimitReader(zeroReader{}, 1<<20), SizeUnknown, 0), ErrQuotaExceeded)
	if m.count() != 0 || len(names(t, recoveryPath(dir))) != 0 {
		t.Fatalf("records %d, entries %v", m.count(), names(t, recoveryPath(dir)))
	}
}
