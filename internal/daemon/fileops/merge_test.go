package fileops

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// zipOf packs files, given as "name=content".
func (h *harness) zipOf(name string, files ...string) {
	h.t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		n, content, _ := strings.Cut(f, "=")
		e, err := w.Create(n)
		if err != nil {
			h.t.Fatal(err)
		}
		_, _ = io.WriteString(e, content)
	}
	if err := w.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.write(name, b.String())
}

func (h *harness) mergeOp(src, dest string) *store.FileOperation {
	op := h.op("extract", []string{src}, dest)
	op.Mode = store.ExtractMerge
	return op
}

func (h *harness) read(name string) string {
	b, err := iofs.ReadFile(os.DirFS(h.data), name)
	if err != nil {
		return "missing"
	}
	return string(b)
}

// SPEC-0003 AC-53: a merge that succeeds says what it left out and is final
// only after its staging directory, which still holds the conflicts, is gone.
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestMergeOperationSucceeds(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.deny("*.jar")
	h.m.Roots = oneRoot{id: h.serverID, root: h.root}
	h.write("plugins/a.yml", "old")
	h.write("plugins/keep.yml", "keep")
	h.write("plugins/dir/x", "x")
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range []tar.Header{
		{Name: "a.yml", Typeflag: tar.TypeReg, Size: 3}, {Name: "dir", Typeflag: tar.TypeReg, Size: 3}, {Name: "evil.jar", Typeflag: tar.TypeReg, Size: 3},
		{Name: "new/b.yml", Typeflag: tar.TypeReg, Size: 3}, {Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/"}, {Name: "p", Typeflag: tar.TypeFifo},
	} {
		e.Mode = 0o644
		if err := w.WriteHeader(&e); err != nil {
			t.Fatal(err)
		}
		if e.Size > 0 {
			_, _ = w.Write([]byte("new"))
		}
	}
	_ = w.Close()
	h.write("in.tar", b.String())
	var phases []string
	h.hook = func(point string, op *store.FileOperation) error {
		switch point {
		case "started", "publishing", "cleanup-step":
			journaled, err := h.db.FileOperation(context.Background(), op.ID)
			if err != nil {
				t.Error(err)
				return nil
			}
			phases = append(phases, point+" "+journaled.State+" "+journaled.Phase+" "+journaled.PendingState)
		}
		return nil
	}
	h.m.Start(context.Background())
	op := h.mergeOp("in.tar", "plugins")
	h.submit(op)
	done := h.wait(op.ID)
	if done.State != store.OpSucceeded || done.ErrorType != "" || done.Partial || done.Mode != store.ExtractMerge || done.FinishedAt.IsZero() || done.PendingState != "" {
		t.Fatalf("%+v", done)
	}
	if done.Entries != 6 || done.Published != 2 || done.Skipped != 4 || done.SkippedBy == nil || *done.SkippedBy != (store.SkippedEntries{Links: 1, Specials: 1, Conflicts: 1, Denied: 1}) {
		t.Fatalf("counts %+v %+v", done, done.SkippedBy)
	}
	if h.read("plugins/a.yml") != "new" || h.read("plugins/new/b.yml") != "new" || h.read("plugins/keep.yml") != "keep" || h.read("plugins/dir/x") != "x" || h.read("plugins/evil.jar") != "missing" {
		t.Fatal("published content")
	}
	if len(phases) < 3 || phases[0] != "started running extracting " || phases[1] != "publishing running publishing " || phases[2] != "cleanup-step cleaning publishing succeeded" {
		t.Fatalf("journaled phases %q", phases)
	}
	if len(h.owned(op.ID)) != 0 {
		t.Fatal("manifest records left")
	}
	h.recoveryEmpty()
}

// The counts of a new extraction are split too; nothing else changes for it.
func TestNewExtractionReportsSkipReasons(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.write("d/f", "x")
	if err := os.Symlink("/", filepath.Join(h.data, "d/l")); err != nil {
		t.Fatal(err)
	}
	h.zipOf("a.zip", "x=1")
	h.m.Start(context.Background())
	for _, mode := range []string{"", store.ExtractNew} {
		op := h.op("extract", []string{"a.zip"}, "out"+mode)
		op.Mode = mode
		h.submit(op)
		done := h.wait(op.ID)
		if done.State != store.OpSucceeded || done.CleanupSteps != 0 || done.Partial || done.Phase != store.PhaseExtracting || done.SkippedBy == nil || *done.SkippedBy != (store.SkippedEntries{}) {
			t.Fatalf("mode %q: %+v", mode, done)
		}
	}
	op := h.op("compress", []string{"d"}, "d.zip")
	h.submit(op)
	if done := h.wait(op.ID); done.State != store.OpSucceeded || done.Skipped != 1 || done.SkippedBy != nil || done.Phase != "" {
		t.Fatalf("compress: %+v", done)
	}
}

// SPEC-0003 AC-53: cancel, revocation and staleness stop a publishing merge
// at the next entry. What is published stays, the operation says so, and its
// staging directory is gone.
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestAttackMergeStopsWhilePublishing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		end         func(h *harness, op *store.FileOperation)
		state, code string
	}{
		{"cancel", func(h *harness, op *store.FileOperation) { _, _ = h.m.Cancel(context.Background(), h.serverID, op.ID) }, store.OpCanceled, CodeCanceled},
		{"revocation", func(h *harness, _ *store.FileOperation) {
			_ = h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, ServerID: h.serverID, GrantGeneration: 2}}, 0, nil)
		}, store.OpCanceled, CodeRevoked},
		{"stale", func(h *harness, op *store.FileOperation) { h.m.closeOp(op.ID, revocation.ErrStale) }, store.OpFailed, CodeStale},
	} {
		for point, published := range map[string]int64{"publishing": 0, "published": 1} {
			t.Run(tc.name+" at "+point, func(t *testing.T) {
				h := newHarness(t, 64<<20)
				h.write("dest/a", "old")
				h.zipOf("in.zip", "a=new", "b=new", "c/d=new")
				h.hook = func(at string, op *store.FileOperation) error {
					if at == point {
						tc.end(h, op)
					}
					return nil
				}
				h.m.Start(context.Background())
				op := h.mergeOp("in.zip", "dest")
				h.submit(op)
				done := h.wait(op.ID)
				if done.State != tc.state || done.ErrorType != tc.code || done.Partial != (published > 0) || done.Published != published {
					t.Fatalf("%+v", done)
				}
				want := "old"
				if published > 0 {
					want = "new"
				}
				if h.read("dest/a") != want || h.read("dest/b") != "missing" || h.read("dest/c/d") != "missing" {
					t.Fatalf("a=%s b=%s c/d=%s", h.read("dest/a"), h.read("dest/b"), h.read("dest/c/d"))
				}
				h.recoveryEmpty()
			})
		}
	}
}

// SPEC-0003 AC-53: a daemon that dies while a merge publishes never resumes
// it: at the start the operation fails with partial, the published entries
// stay and the staging directory is removed. Before the phase is journaled
// nothing was published, and the operation does not claim it.
// AC: SPEC-0003 AC-53
// Task: TASK-0576 AC-02
func TestAttackMergeAtRestart(t *testing.T) {
	for _, tc := range []struct {
		point   string
		partial bool
		first   string
	}{{"started", false, "missing"}, {"publishing", true, "missing"}, {"published", true, "new"}} {
		t.Run(tc.point, func(t *testing.T) {
			h := newHarness(t, 64<<20)
			ctx := context.Background()
			h.write("dest/keep", "keep")
			h.zipOf("in.zip", "a=new", "b=new")
			crashed := make(chan struct{})
			h.hook = func(at string, op *store.FileOperation) error {
				if at != tc.point {
					return nil
				}
				close(crashed)
				return errors.New("crash")
			}
			h.m.Start(ctx)
			op := h.mergeOp("in.zip", "dest")
			h.submit(op)
			<-crashed
			h.m.Close() // waits for the operation's goroutine
			mid, err := h.db.FileOperation(ctx, op.ID)
			if err != nil || mid.State != store.OpRunning {
				t.Fatalf("at the crash: %+v, %v", mid, err)
			}
			h.hook = nil
			h.restart(64 << 20)
			if err = h.m.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			done, _ := h.db.FileOperation(ctx, op.ID)
			if done.State != store.OpFailed || done.ErrorType != CodeInterrupted || done.Partial != tc.partial {
				t.Fatalf("after the restart: %+v", done)
			}
			if h.read("dest/a") != tc.first || h.read("dest/b") != "missing" || h.read("dest/keep") != "keep" {
				t.Fatalf("a=%s b=%s keep=%s", h.read("dest/a"), h.read("dest/b"), h.read("dest/keep"))
			}
			h.recoveryEmpty()
		})
	}
}

// A merge whose cleanup is interrupted has succeeded: the next start only
// finishes the cleanup.
func TestMergeCleanupResumes(t *testing.T) {
	h := newHarness(t, 64<<20)
	ctx := context.Background()
	h.write("dest/dir/x", "x")
	h.zipOf("in.zip", "a=new", "dir=conflict")
	crashed := make(chan struct{})
	h.hook = func(at string, op *store.FileOperation) error {
		if at != "cleanup-step" {
			return nil
		}
		close(crashed)
		return errors.New("crash")
	}
	h.m.Start(ctx)
	op := h.mergeOp("in.zip", "dest")
	h.submit(op)
	<-crashed
	h.m.Close()
	h.hook = nil
	h.restart(64 << 20)
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	done, _ := h.db.FileOperation(ctx, op.ID)
	if done.State != store.OpSucceeded || done.Partial || done.ErrorType != "" || done.SkippedBy.Conflicts != 1 {
		t.Fatalf("%+v", done)
	}
	h.recoveryEmpty()
}

// SPEC-0003 AC-53, AC-54: an archive that is refused or a destination that
// vanished fails the merge with its code, without partial.
// AC: SPEC-0003 AC-53
func TestAttackMergeRefusals(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.write("dest/a", "old")
	h.write("file", "x")
	h.zipOf("slip.zip", "a=new", "../evil=x")
	h.zipOf("ok.zip", "a=new")
	h.write("bad.xz", "\xfd7zXZ\x00 garbage garbage garbage")
	h.m.Start(context.Background())
	for _, tc := range []struct{ src, dest, code string }{
		{"slip.zip", "dest", "archive_entry_unsafe"},
		{"bad.xz", "dest", "archive_invalid"},
		{"ok.zip", "gone", "not_found"},
		{"ok.zip", "file", "file_type_unsupported"},
	} {
		op := h.mergeOp(tc.src, tc.dest)
		h.submit(op)
		if done := h.wait(op.ID); done.State != store.OpFailed || done.ErrorType != tc.code || done.Partial || done.Published != 0 {
			t.Errorf("%s into %s: %+v", tc.src, tc.dest, done)
		}
	}
	if h.read("dest/a") != "old" {
		t.Fatal("a refused merge changed the destination")
	}
	h.recoveryEmpty()
}

// SPEC-0004 D61: a merge whose write waits more than 10 s for a quota repair
// fails with the code of the other file operations, not with internal.
// Task: TASK-0576 AC-02
func TestMergeBehindARepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 64<<20)
		gate := fs.NewRepairGate()
		h.reopenRoot(fs.Config{Gate: gate})
		h.write("dest/a", "old")
		h.zipOf("in.zip", "a=new")
		h.hook = func(point string, _ *store.FileOperation) error {
			if point != "publishing" {
				return nil
			}
			release, err := gate.Acquire(context.Background())
			if err == nil {
				time.AfterFunc(time.Minute, release)
			}
			return err
		}
		h.m.Start(context.Background())
		op := h.mergeOp("in.zip", "dest")
		h.submit(op)
		if done := h.wait(op.ID); done.State != store.OpFailed || done.ErrorType != "server_busy" || done.Partial || h.read("dest/a") != "old" {
			t.Errorf("%+v, a=%s", done, h.read("dest/a"))
		}
		h.recoveryEmpty()
		h.close()
	})
	// Degraded accounting is busy too, but has its own code.
	if got := Code(errors.Join(fs.ErrUsageUnknown, fs.ErrBusy)); got != "disk_usage_unknown" {
		t.Error(got)
	}
}

// SPEC-0014 D36 for merges: the bypass of a verified dlb claim reaches the
// denylist check of every published entry; without it the entry stays out.
func TestMergeDenylistBypass(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.deny("*.jar")
	h.m.Roots = oneRoot{id: h.serverID, root: h.root}
	h.write("dest/a.jar", "old")
	h.zipOf("in.zip", "a.jar=new")
	h.m.Start(context.Background())
	for _, tc := range []struct {
		bypass bool
		want   string
		denied int64
	}{{false, "old", 1}, {true, "new", 0}} {
		op := h.mergeOp("in.zip", "dest")
		op.DenylistBypass = tc.bypass
		h.submit(op)
		if done := h.wait(op.ID); done.State != store.OpSucceeded || done.SkippedBy.Denied != tc.denied || h.read("dest/a.jar") != tc.want {
			t.Fatalf("bypass %v: %+v, a.jar=%s", tc.bypass, done, h.read("dest/a.jar"))
		}
	}
}

// anyRoot hands out one root to every server.
type anyRoot struct{ root *fs.Root }

func (a anyRoot) Acquire(context.Context, string) (*fs.Root, func(), error) {
	return a.root, func() {}, nil
}

// SPEC-0003 D59: at most two tar.bz2 or tar.xz compressions run on a node. A
// third waits, does not hold up what is queued behind it, and runs when one
// of them ends.
// Task: TASK-0576 AC-01
func TestSlowCompressionsPerNode(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.m.Roots = anyRoot{h.root}
	h.write("data", "x")
	started, release := make(chan string, 8), make(chan struct{})
	h.hook = func(point string, op *store.FileOperation) error {
		if point == "started" && op.Format != "zip" {
			started <- op.ID
			<-release
		}
		return nil
	}
	h.m.Start(context.Background())
	submit := func(format string) string {
		op := h.op("compress", []string{"data"}, "out-"+ids.New(ids.Command)+"."+format)
		op.ServerID, op.Format = ids.New(ids.Server), format
		h.submit(op)
		return op.ID
	}
	state := func(id string) string {
		op, err := h.db.FileOperation(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return op.State
	}
	first, second := submit("tar.xz"), submit("tar.bz2")
	if a, b := <-started, <-started; a == b || a != first && a != second || b != first && b != second {
		t.Fatal("the first two did not start")
	}
	third, fourth := submit("tar.xz"), submit("tar.bz2")
	quick := submit("zip")
	if done := h.wait(quick); done.State != store.OpSucceeded {
		t.Fatalf("zip behind the waiting ones: %+v", done)
	}
	if state(third) != store.OpQueued || state(fourth) != store.OpQueued {
		t.Fatalf("a third slow compression runs: %s, %s", state(third), state(fourth))
	}
	release <- struct{}{}
	if id := <-started; id != third {
		t.Fatal("the queue is not first in, first out")
	}
	close(release)
	pending := map[string]bool{first: true, second: true, third: true, fourth: true}
	for id := range h.finals {
		if delete(pending, id); len(pending) == 0 {
			break
		}
	}
	for _, id := range []string{first, second, third, fourth} {
		if state(id) != store.OpSucceeded {
			t.Fatalf("%s: %s", id, state(id))
		}
	}
	h.m.Close() // a worker gives its slot back after the final state
	if len(h.m.slow) != 0 || len(h.m.queue) != 0 {
		t.Fatalf("%v slots left taken, %d operations left waiting", h.m.slow, len(h.m.queue))
	}
}

// A canceled slow compression that never ran takes no slot.
func TestSlowCompressionCanceledInTheQueue(t *testing.T) {
	h := newHarness(t, 64<<20)
	h.m.Roots = anyRoot{h.root}
	h.write("data", "x")
	ctx := context.Background()
	submit := func() *store.FileOperation {
		op := h.op("compress", []string{"data"}, "out-"+ids.New(ids.Command)+".tar.xz")
		op.ServerID, op.Format = ids.New(ids.Server), "tar.xz"
		h.submit(op)
		return op
	}
	for range SlowCompressions + 1 {
		op := submit()
		if got, err := h.m.Cancel(ctx, op.ServerID, op.ID); err != nil || got.State != store.OpCanceled {
			t.Fatalf("%+v, %v", got, err)
		}
	}
	h.m.Start(ctx)
	last := submit()
	if done := h.wait(last.ID); done.State != store.OpSucceeded {
		t.Fatalf("%+v", done)
	}
}

// slowOps has every server on one root and stops each slow operation where
// it starts, until finish.
type slowOps struct {
	*harness
	starts chan string
	mu     sync.Mutex
	ends   map[string]chan struct{}
}

func newSlowOps(t *testing.T) *slowOps {
	s := &slowOps{harness: newHarness(t, 64<<20), starts: make(chan string, 64), ends: map[string]chan struct{}{}}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) }) // before the manager waits for them
	s.m.Roots = anyRoot{s.root}
	s.write("data", "x")
	s.zipOf("in.zip", "a=1")
	s.hook = func(point string, op *store.FileOperation) error {
		if point == "started" && placeFor(op) != noPlace {
			s.starts <- op.ID
			select {
			case <-s.end(op.ID):
			case <-stop:
			}
		}
		return nil
	}
	return s
}

func (s *slowOps) end(id string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ends[id] == nil {
		s.ends[id] = make(chan struct{})
	}
	return s.ends[id]
}

// started waits for the next slow operation to start and returns its ID.
func (s *slowOps) started() string {
	s.t.Helper()
	select {
	case id := <-s.starts:
		return id
	case <-time.After(patience):
		s.t.Fatal("no slow operation started, although one has a place")
		return ""
	}
}

func (s *slowOps) finish(id string) { close(s.end(id)) }

func (s *slowOps) compress(user string) (*store.FileOperation, error) {
	op := s.op("compress", []string{"data"}, "out-"+ids.New(ids.Command)+".tar.xz")
	op.ServerID, op.UserID, op.Format = ids.New(ids.Server), user, "tar.xz"
	return op, s.m.Submit(context.Background(), op)
}

// S-09: slow compressions wait long, so they get only a part of the queue, and
// one user only a small part of that. A user with many servers can neither
// keep the zip extraction of another tenant out, nor its slow compression.
// Task: TASK-0576 AC-01
func TestAttackSlowCompressionsLeaveRoomInTheQueue(t *testing.T) {
	h := newSlowOps(t)
	h.m.Start(context.Background())
	var slow []string
	users := 0
	for ; ; users++ {
		user, n := ids.New(ids.User), 0
		for {
			op, err := h.compress(user)
			if errors.Is(err, ErrBusy) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			n++
			if slow = append(slow, op.ID); len(slow) <= SlowCompressions {
				h.started()
			}
		}
		if n == 0 {
			break
		}
		if n != store.MaxSlowPerUser {
			t.Fatalf("user %d has %d slow compressions", users, n)
		}
	}
	if len(slow) != store.MaxSlowOperations || users < 2 {
		t.Fatalf("%d slow compressions of %d users", len(slow), users)
	}
	// Half of the queue is free, also for the user who has the most, and the
	// two other workers take what is in it.
	quick := make([]string, 0, MaxQueued-store.MaxSlowOperations)
	for range cap(quick) {
		op := h.op("extract", []string{"in.zip"}, "out-"+ids.New(ids.Command))
		op.ServerID = ids.New(ids.Server)
		h.submit(op)
		quick = append(quick, op.ID)
	}
	for len(quick) > 0 {
		id := <-h.finals
		for i := range quick {
			if quick[i] == id {
				quick = append(quick[:i], quick[i+1:]...)
				break
			}
		}
	}
	for _, id := range slow {
		h.finish(id)
	}
}

// The count is in the journal, so a restart does not lose it, and an
// operation that ended gives its place back.
// Task: TASK-0576 AC-01
func TestSlowCompressionsAreCountedInTheJournal(t *testing.T) {
	h := newSlowOps(t) // no workers: all stay queued
	ctx, user := context.Background(), ids.New(ids.User)
	var last *store.FileOperation
	for range store.MaxSlowPerUser {
		var err error
		if last, err = h.compress(user); err != nil {
			t.Fatal(err)
		}
	}
	full := func() {
		t.Helper()
		if _, err := h.compress(user); !errors.Is(err, ErrBusy) {
			t.Fatal("one too many", err)
		}
	}
	full()
	if _, err := h.m.Cancel(ctx, last.ServerID, last.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.compress(user); err != nil {
		t.Fatal("the canceled one still counts", err)
	}
	full()
	h.restart(64 << 20)
	full()
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.compress(user); err != nil {
		t.Fatal("the interrupted ones still count", err)
	}
}

// S-09: a free place goes to a user who has none, before the second one of a
// user who came first.
// Task: TASK-0576 AC-01
func TestSlowCompressionsTakeTurns(t *testing.T) {
	h := newSlowOps(t)
	h.m.Start(context.Background())
	first, second, third := ids.New(ids.User), ids.New(ids.User), ids.New(ids.User)
	id, name := map[string]string{}, map[string]string{}
	submit := func(as, user string) {
		op, err := h.compress(user)
		if err != nil {
			t.Fatal(err)
		}
		id[as], name[op.ID] = op.ID, as
	}
	started := func(want string) {
		t.Helper()
		if got := name[h.started()]; got != want {
			t.Fatalf("%s started, want %s", got, want)
		}
	}
	submit("a1", first)
	started("a1")
	submit("a2", first)
	started("a2") // nobody else waits
	submit("a3", first)
	submit("a4", first)
	submit("b1", second)
	submit("b2", second)
	submit("c1", third)
	for _, step := range []struct{ ends, starts string }{
		{"a1", "b1"}, // a2 still runs
		{"b1", "b2"}, // still a2; the second user has none any more
		{"a2", "a3"}, // the first user has none and came before the third
		{"b2", "c1"},
		{"a3", "a4"},
	} {
		h.finish(id[step.ends])
		started(step.starts)
	}
	h.finish(id["c1"])
	h.finish(id["a4"])
}
