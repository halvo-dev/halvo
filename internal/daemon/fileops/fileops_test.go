package fileops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type oneRoot struct {
	id   string
	root *fs.Root
}

func (o oneRoot) Acquire(context.Context, string) (*fs.Root, func(), error) {
	return o.root, func() {}, nil
}

type harness struct {
	t         *testing.T
	stateDir  string
	dir, data string
	recovery  string
	db        *store.Store
	root      *fs.Root
	authority *revocation.Authority
	m         *Manager
	serverID  string
	userID    string
	logs      *syncBuffer
	// hook is the test's own hook; finals and steps are fed by the manager.
	hook   func(point string, op *store.FileOperation) error
	finals chan string
	steps  chan int
}

func testOwner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

func newHarness(t *testing.T, quota int64) *harness {
	t.Helper()
	h := &harness{t: t, stateDir: t.TempDir(), dir: t.TempDir(), serverID: ids.New(ids.Server), userID: ids.New(ids.User), logs: &syncBuffer{}, finals: make(chan string, 1024), steps: make(chan int, 1<<16)}
	h.data, h.recovery = filepath.Join(h.dir, "data"), filepath.Join(h.dir, "recovery")
	for _, d := range []string{h.data, h.recovery} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.open(quota)
	return h
}

// open (re)opens store, root, authority and manager as a daemon start does.
func (h *harness) open(quota int64) {
	t := h.t
	db, err := store.Open(context.Background(), h.stateDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.db = db
	logger := slog.New(slog.NewTextHandler(h.logs, nil))
	h.root, err = fs.New(context.Background(), h.data, fs.Config{QuotaBytes: quota, Options: fs.Options{Owner: testOwner(), MinFreeBytes: 1}, RecoveryDir: h.recovery, TempManifest: db.Manifest(), RootID: h.serverID, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	h.authority, err = revocation.New(context.Background(), db, logger)
	if err != nil {
		t.Fatal(err)
	}
	h.authority.HelloApplied()
	h.m = &Manager{Store: db, Manifest: db.Manifest(), Roots: oneRoot{id: h.serverID, root: h.root}, Authority: h.authority, Limits: archive.DefaultLimits(), Logger: logger}
	h.m.Hook = func(point string, op *store.FileOperation) error {
		switch point {
		case "final":
			h.finals <- op.ID
		case "cleanup-step":
			h.steps <- op.CleanupSteps
		}
		if h.hook != nil {
			return h.hook(point, op)
		}
		return nil
	}
	t.Cleanup(h.close)
}

func (h *harness) close() {
	if h.m == nil {
		return
	}
	h.m.Close()
	h.authority.Close()
	_ = h.root.Close(context.Background())
	_ = h.db.Close()
	h.m = nil
}

func (h *harness) restart(quota int64) {
	h.close()
	h.open(quota)
}

func (h *harness) write(name, content string) {
	h.t.Helper()
	p := filepath.Join(h.data, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) op(kind string, inputs []string, dest string) *store.FileOperation {
	format := ""
	if kind == "compress" {
		format = "zip"
	}
	return &store.FileOperation{ServerID: h.serverID, Kind: kind, Inputs: inputs, Destination: dest, Format: format, UserID: h.userID, AuthVersion: 1, GrantGeneration: 1, JTI: "jti-" + ids.New(ids.Command)}
}

func (h *harness) submit(op *store.FileOperation) {
	h.t.Helper()
	if err := h.m.Submit(context.Background(), op); err != nil {
		h.t.Fatal(err)
	}
}

// patience is how long a test waits for something that must happen. It ends a
// test that would hang otherwise, and says what did not happen.
const patience = 2 * time.Minute

// wait returns the operation once the manager reports it final.
func (h *harness) wait(id string) *store.FileOperation {
	h.t.Helper()
	late := time.NewTimer(patience)
	defer late.Stop()
	for got := ""; got != id; {
		select {
		case got = <-h.finals:
		case <-late.C:
			h.t.Fatal("an operation did not end; if it was a quick one, the slow ones have every worker")
		}
	}
	op, err := h.db.FileOperation(context.Background(), id)
	if err != nil || op == nil || !op.Final() {
		h.t.Fatal("operation not final", op, err)
	}
	return op
}

func (h *harness) owned(id string) []fs.TempRecord {
	recs, err := h.db.Manifest().Owned(context.Background(), h.serverID, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return recs
}

func (h *harness) recoveryEmpty() {
	h.t.Helper()
	entries, err := os.ReadDir(h.recovery)
	if err != nil {
		h.t.Fatal(err)
	}
	if len(entries) != 0 {
		h.t.Fatal("recovery area not empty", entries)
	}
}

// bigStaging creates a staging directory of the operation with n entries
// (the state an extraction leaves when it stops midway).
func (h *harness) bigStaging(op *store.FileOperation, n int) fs.TempRecord {
	h.t.Helper()
	ctx := store.WithTempOwner(context.Background(), op.ID)
	rec, err := h.root.CreateStaging(ctx, "extract-"+op.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	staging := filepath.Join(h.recovery, rec.Name)
	for i := range n {
		dir := filepath.Join(staging, fmt.Sprintf("d%02d", i%25))
		if i < 25 {
			if err = os.Mkdir(dir, 0o750); err != nil {
				h.t.Fatal(err)
			}
		}
		if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d", i)), nil, 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	return rec
}

// AC: SPEC-0003 AC-29
func TestCompressAndExtractSucceedWithCredentialStored(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.m.Start(context.Background())
	h.write("world/level.dat", "level")
	h.write("world/region/r.0.0.mca", strings.Repeat("r", 4096))
	op := h.op("compress", []string{"world"}, "world.zip")
	h.submit(op)
	done := h.wait(op.ID)
	if done.State != store.OpSucceeded || done.FinishedAt.IsZero() || done.StartedAt.IsZero() {
		t.Fatal("compress", done)
	}
	if done.UserID != h.userID || done.AuthVersion != 1 || done.GrantGeneration != 1 || done.JTI != op.JTI {
		t.Fatal("credential fields not stored", done)
	}
	ex := h.op("extract", []string{"world.zip"}, "restored")
	h.submit(ex)
	done = h.wait(ex.ID)
	if done.State != store.OpSucceeded {
		t.Fatal("extract", done)
	}
	if b, err := os.ReadFile(filepath.Join(h.data, "restored", "world", "level.dat")); err != nil || string(b) != "level" {
		t.Fatal("extracted content", err, string(b))
	}
	h.recoveryEmpty()
	ops, err := h.m.List(context.Background(), h.serverID)
	if err != nil || len(ops) != 2 || ops[0].ID != ex.ID {
		t.Fatal("list newest first", ops, err)
	}
	if _, err = h.m.Get(context.Background(), ids.New(ids.Server), ex.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign server reads the operation", err)
	}
}

// queued column: cancel, revocation, staleness, restart.
// AC: SPEC-0003 AC-29
func TestQueuedTransitions(t *testing.T) {
	h := newHarness(t, 64<<20)
	ctx := context.Background()
	// No workers run: operations stay queued.
	h.write("a.zip", "x")
	canceled := h.op("extract", []string{"a.zip"}, "out")
	h.submit(canceled)
	if _, err := h.m.Cancel(ctx, h.serverID, canceled.ID); err != nil {
		t.Fatal(err)
	}
	if op, _ := h.m.Get(ctx, h.serverID, canceled.ID); op.State != store.OpCanceled || op.ErrorType != CodeCanceled {
		t.Fatal("queued + cancel", op)
	}
	// The slot is free again; one open operation per server.
	revoked := h.op("extract", []string{"a.zip"}, "out")
	h.submit(revoked)
	if err := h.m.Submit(ctx, h.op("extract", []string{"a.zip"}, "out2")); !errors.Is(err, ErrBusy) {
		t.Fatal("second open operation per server", err)
	}
	if err := h.authority.Apply(ctx, []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if op, _ := h.m.Get(ctx, h.serverID, revoked.ID); op.State != store.OpCanceled || op.ErrorType != CodeRevoked {
		t.Fatal("queued + revocation", op)
	}
	stale := h.op("extract", []string{"a.zip"}, "out")
	stale.AuthVersion = 2
	h.submit(stale)
	h.m.closeOp(stale.ID, revocation.ErrStale) // the authority's staleness scan
	if op, _ := h.m.Get(ctx, h.serverID, stale.ID); op.State != store.OpFailed || op.ErrorType != CodeStale {
		t.Fatal("queued + not fresh", op)
	}
	interrupted := h.op("extract", []string{"a.zip"}, "out")
	interrupted.AuthVersion = 2
	h.submit(interrupted)
	h.restart(64 << 20)
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if op, _ := h.m.Get(ctx, h.serverID, interrupted.ID); op.State != store.OpFailed || op.ErrorType != CodeInterrupted || op.FinishedAt.IsZero() {
		t.Fatal("queued + restart", op)
	}
	// Node queue bound: 32 queued node-wide.
	for i := range MaxQueued {
		op := h.op("extract", []string{"a.zip"}, "out")
		op.ServerID = ids.New(ids.Server)
		if err := h.m.Submit(ctx, op); err != nil {
			t.Fatal(i, err)
		}
	}
	extra := h.op("extract", []string{"a.zip"}, "out")
	extra.ServerID = ids.New(ids.Server)
	if err := h.m.Submit(ctx, extra); !errors.Is(err, ErrBusy) {
		t.Fatal("33rd queued operation", err)
	}
}

// running column with a 25 000-entry staging tree: cancel, revocation,
// staleness and timeout each go through cleaning (≥ 3 bounded, journaled
// steps) to their final state; the slot stays held while cleaning.
// AC: SPEC-0003 AC-29
func TestRunningEndsThroughJournaledCleanup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		end          func(h *harness, op *store.FileOperation)
		limits       archive.Limits
		state, code  string
		checkSlotted bool
	}{
		{name: "cancel", end: func(h *harness, op *store.FileOperation) { _, _ = h.m.Cancel(context.Background(), h.serverID, op.ID) }, state: store.OpCanceled, code: CodeCanceled, checkSlotted: true},
		{name: "revocation", end: func(h *harness, op *store.FileOperation) {
			_ = h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, ServerID: h.serverID, GrantGeneration: 2}}, 0, nil)
		}, state: store.OpCanceled, code: CodeRevoked},
		{name: "stale", end: func(h *harness, op *store.FileOperation) { h.m.closeOp(op.ID, revocation.ErrStale) }, state: store.OpFailed, code: CodeStale},
		{name: "timeout", end: func(*harness, *store.FileOperation) {}, limits: archive.Limits{MaxDuration: time.Nanosecond}, state: store.OpFailed, code: CodeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 512<<20)
			if tc.limits.MaxDuration != 0 {
				h.m.Limits = tc.limits
			}
			h.write("a.zip", "not really a zip")
			ctx := context.Background()
			var steps int
			var slotErr error
			h.hook = func(point string, op *store.FileOperation) error {
				switch point {
				case "started":
					h.bigStaging(op, 25000)
					tc.end(h, op)
				case "cleanup-step":
					steps++
					if steps == 1 && tc.checkSlotted {
						other := h.op("extract", []string{"a.zip"}, "x")
						slotErr = h.m.Submit(ctx, other)
					}
				}
				return nil
			}
			h.m.Start(ctx)
			op := h.op("extract", []string{"a.zip"}, "out")
			h.submit(op)
			done := h.wait(op.ID)
			if done.State != tc.state || done.ErrorType != tc.code {
				t.Fatalf("final %s/%s, want %s/%s", done.State, done.ErrorType, tc.state, tc.code)
			}
			if done.CleanupSteps < 3 || done.LastCleanupAt.IsZero() {
				t.Fatal("cleanup not in ≥ 3 journaled steps", done.CleanupSteps)
			}
			if tc.checkSlotted && !errors.Is(slotErr, ErrBusy) {
				t.Fatal("the slot was free while cleaning", slotErr)
			}
			if len(h.owned(op.ID)) != 0 {
				t.Fatal("manifest records left")
			}
			h.recoveryEmpty()
			if _, err := os.Lstat(filepath.Join(h.data, "out")); !os.IsNotExist(err) {
				t.Fatal("published after failure")
			}
		})
	}
}

// A crash between two cleanup steps resumes at start and finalizes only
// once the staging tree is verified gone.
// AC: SPEC-0003 AC-29
func TestCleanupResumesAfterCrashBetweenSteps(t *testing.T) {
	h := newHarness(t, 512<<20)
	ctx := context.Background()
	h.write("a.zip", "x")
	errCrash := errors.New("crash")
	h.hook = func(point string, op *store.FileOperation) error {
		switch point {
		case "started":
			h.bigStaging(op, 25000)
			_, _ = h.m.Cancel(ctx, h.serverID, op.ID)
		case "cleanup-step":
			if op.CleanupSteps == 1 {
				return errCrash // the process dies after the first journaled step
			}
		}
		return nil
	}
	h.m.Start(ctx)
	op := h.op("extract", []string{"a.zip"}, "out")
	h.submit(op)
	for step := range h.steps {
		if step == 1 {
			break
		}
	}
	mid, _ := h.db.FileOperation(ctx, op.ID)
	if mid.State != store.OpCleaning {
		t.Fatal("not cleaning at the crash", mid.State)
	}
	if len(h.owned(op.ID)) == 0 {
		t.Fatal("record forgotten before the tree was gone")
	}
	h.restart(512 << 20)
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	done, _ := h.db.FileOperation(ctx, op.ID)
	if done.State != store.OpCanceled || done.ErrorType != CodeCanceled || done.CleanupSteps < 3 {
		t.Fatal("resumed cleanup", done)
	}
	h.recoveryEmpty()
}

// running + restart: → cleaning (operation_interrupted) → failed.
// AC: SPEC-0003 AC-29
func TestRunningAtRestartIsInterrupted(t *testing.T) {
	h := newHarness(t, 64<<20)
	ctx := context.Background()
	op := h.op("extract", []string{"a.zip"}, "out")
	op.ID, op.State, op.CreatedAt, op.TotalBytes = ids.New(ids.FileOperation), store.OpRunning, time.Now(), -1
	if err := h.db.InsertFileOperation(ctx, op, MaxQueued); err != nil {
		t.Fatal(err)
	}
	h.bigStaging(op, 10)
	h.restart(64 << 20)
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	done, _ := h.db.FileOperation(ctx, op.ID)
	if done.State != store.OpFailed || done.ErrorType != CodeInterrupted {
		t.Fatal(done)
	}
	h.recoveryEmpty()
}

// D48: compress cleanup touches only its own temp identity, also when the
// tenant created a file at the destination meanwhile.
// AC: SPEC-0003 AC-29
func TestCompressCleanupTouchesOnlyItsOwnTemp(t *testing.T) {
	h := newHarness(t, 64<<20)
	ctx := context.Background()
	h.write("world/a", strings.Repeat("a", 1000))
	h.hook = func(point string, op *store.FileOperation) error {
		if point == "started" {
			h.write("world.zip", "tenant file")
		}
		return nil
	}
	h.m.Start(ctx)
	op := h.op("compress", []string{"world"}, "world.zip")
	h.submit(op)
	done := h.wait(op.ID)
	if done.State != store.OpFailed || done.ErrorType != "file_exists" {
		t.Fatal(done)
	}
	if b, _ := os.ReadFile(filepath.Join(h.data, "world.zip")); string(b) != "tenant file" {
		t.Fatal("the tenant's file was touched", string(b))
	}
	if len(h.owned(op.ID)) != 0 {
		t.Fatal("temp record left")
	}
	h.recoveryEmpty()

	// Quota exhaustion publishes nothing and leaves no temp.
	small := newHarness(t, 1<<20)
	small.write("big", strings.Repeat("x", 600<<10))
	if _, err := small.root.DiskUsage(ctx); err != nil {
		t.Fatal(err)
	}
	small.m.Start(ctx)
	op = small.op("compress", []string{"big"}, "big.zip")
	small.submit(op)
	if done = small.wait(op.ID); done.State != store.OpFailed || done.ErrorType != "quota_exceeded" {
		t.Fatal(done)
	}
	small.recoveryEmpty()
}

// An unproven staging identity is left in place and logged; the operation
// finalizes with its pending state.
// AC: SPEC-0003 AC-29
func TestUnprovenStagingIsLeftInPlace(t *testing.T) {
	h := newHarness(t, 64<<20)
	ctx := context.Background()
	h.write("a.zip", "x")
	var swapped string
	h.hook = func(point string, op *store.FileOperation) error {
		if point == "started" {
			rec := h.bigStaging(op, 5)
			p := filepath.Join(h.recovery, rec.Name)
			if err := os.Rename(p, p+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			swapped = p
			_, _ = h.m.Cancel(ctx, h.serverID, op.ID)
		}
		return nil
	}
	h.m.Start(ctx)
	op := h.op("extract", []string{"a.zip"}, "out")
	h.submit(op)
	done := h.wait(op.ID)
	if done.State != store.OpCanceled {
		t.Fatal(done)
	}
	if _, err := os.Lstat(swapped); err != nil {
		t.Fatal("the swapped-in directory was deleted")
	}
	if !strings.Contains(h.logs.String(), "cleanup_unproven=true") {
		t.Fatal("unproven cleanup not logged")
	}
}
