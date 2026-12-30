package fileops

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// testHelper answers every archive with one file. With wait it stops before
// the end of the file until the operation ends it; end is what it says last.
type testHelper struct {
	calls, open atomic.Int32
	wait        chan struct{} // closed at the first answer
	end         error
}

type testAnswer struct {
	h   *testHelper
	ctx context.Context
	r   *bytes.Reader
}

func (h *testHelper) Decode(ctx context.Context, _ *fs.Reader) (io.ReadCloser, error) {
	h.calls.Add(1)
	if errors.Is(h.end, archive.ErrUnavailable) {
		return nil, h.end
	}
	h.open.Add(1)
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5})
	_, _ = io.WriteString(w, "hello")
	if h.wait == nil {
		_ = w.Close()
	}
	return &testAnswer{h, ctx, bytes.NewReader(b.Bytes())}, nil
}

func (a *testAnswer) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		return n, nil
	}
	if a.h.wait != nil {
		close(a.h.wait)
		<-a.ctx.Done()
		return 0, context.Cause(a.ctx)
	}
	if a.h.end != nil {
		return 0, a.h.end
	}
	return 0, err
}

func (a *testAnswer) Close() error { a.h.open.Add(-1); return nil }

// sevenZip returns an operation as the API submits it for a 7z archive.
func (h *harness) sevenZip(dest string) *store.FileOperation {
	h.t.Helper()
	if !h.exists("in.7z") {
		h.write("in.7z", string(archive.Magic7z)+"\x00\x04")
	}
	op := h.op("extract", []string{"in.7z"}, dest)
	op.Slow = true
	return op
}

// Each end of the helper has its code, and none leaves anything behind.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackHelperEnds(t *testing.T) {
	h := newHarness(t, 64<<20)
	helper := &testHelper{}
	h.m.Limits.Helper = helper
	h.m.Start(context.Background())
	for i, c := range []struct {
		end        error
		state, err string
	}{
		{nil, store.OpSucceeded, ""},
		{archive.HelperError(archive.HelperEncrypted), store.OpFailed, "archive_invalid"},
		{archive.HelperError(archive.HelperMultiVolume), store.OpFailed, "archive_invalid"},
		{archive.HelperError(archive.HelperEntries), store.OpFailed, "archive_limit_exceeded"},
		{archive.HelperError(137), store.OpFailed, "archive_invalid"},
		{archive.ErrLimit, store.OpFailed, "archive_limit_exceeded"},
		{archive.ErrUnavailable, store.OpFailed, "host_requirement_failed"},
	} {
		helper.end = c.end
		dest := fmt.Sprintf("out-%d", i)
		op := h.sevenZip(dest)
		h.submit(op)
		done := h.wait(op.ID)
		if done.State != c.state || done.ErrorType != c.err {
			t.Errorf("%v: %s %s", c.end, done.State, done.ErrorType)
		}
		if h.exists(dest) != (c.end == nil) || c.end == nil && h.read(dest+"/a.txt") != "hello" {
			t.Errorf("%v: wrong destination", c.end)
		}
		h.recoveryEmpty()
	}
	if helper.open.Load() != 0 {
		t.Error(helper.open.Load(), "answers were not closed")
	}
}

// A file that became a 7z after its submission has no place, so it is refused
// without a helper.
// Task: TASK-0577
func TestAttackArchiveChangedAfterSubmission(t *testing.T) {
	h := newHarness(t, 64<<20)
	helper := &testHelper{}
	h.m.Limits.Helper = helper
	h.m.Start(context.Background())
	op := h.sevenZip("out")
	op.Slow = false
	h.submit(op)
	if done := h.wait(op.ID); done.State != store.OpFailed || done.ErrorType != "archive_invalid" || helper.calls.Load() != 0 {
		t.Fatalf("%s %s, %d helpers", done.State, done.ErrorType, helper.calls.Load())
	}
}

// A cancel ends the helper, and the staged file with it.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackHelperCanceled(t *testing.T) {
	h := newHarness(t, 64<<20)
	helper := &testHelper{wait: make(chan struct{})}
	h.m.Limits.Helper = helper
	h.m.Start(context.Background())
	op := h.sevenZip("out")
	h.submit(op)
	<-helper.wait
	if _, err := h.m.Cancel(context.Background(), h.serverID, op.ID); err != nil {
		t.Fatal(err)
	}
	if done := h.wait(op.ID); done.State != store.OpCanceled || done.ErrorType != CodeCanceled {
		t.Fatalf("%s %s", done.State, done.ErrorType)
	}
	if helper.open.Load() != 0 || h.exists("out") {
		t.Fatal("the helper lives on or the destination exists")
	}
	h.recoveryEmpty()
}

// The daemon stops while a helper works: the helper ends, and the next start
// ends the operation as interrupted and removes what it had staged.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackHelperAtRestart(t *testing.T) {
	h := newHarness(t, 64<<20)
	helper := &testHelper{wait: make(chan struct{})}
	h.m.Limits.Helper = helper
	h.m.Start(context.Background())
	op := h.sevenZip("out")
	h.submit(op)
	<-helper.wait
	h.restart(64 << 20)
	if helper.open.Load() != 0 {
		t.Fatal("the helper outlived its daemon")
	}
	if len(h.owned(op.ID)) == 0 {
		t.Fatal("nothing was staged")
	}
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	done, err := h.db.FileOperation(context.Background(), op.ID)
	if err != nil || done.State != store.OpFailed || done.ErrorType != CodeInterrupted || h.exists("out") {
		t.Fatalf("%+v %v", done, err)
	}
	h.recoveryEmpty()
}

// S-09: one server has one helper at most, and another server gets the other
// place. Helpers and slow compressions together never take the last worker.
// AC: SPEC-0003 AC-55
// Task: TASK-0577 AC-01
func TestAttackHelperPlaces(t *testing.T) {
	h := newSlowOps(t)
	h.m.Limits.Helper = &testHelper{}
	h.m.Start(context.Background())
	started := func(want *store.FileOperation) {
		t.Helper()
		if id := h.started(); id != want.ID {
			t.Fatal("another operation started")
		}
	}
	extract := func(server, user string) (*store.FileOperation, error) {
		op := h.sevenZip("out-" + ids.New(ids.Command))
		op.ServerID, op.UserID = server, user
		return op, h.m.Submit(context.Background(), op)
	}
	next := func() *store.FileOperation {
		t.Helper()
		op, err := extract(ids.New(ids.Server), ids.New(ids.User))
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	quick := func() {
		t.Helper()
		op := h.op("extract", []string{"in.zip"}, "out-"+ids.New(ids.Command))
		op.ServerID = ids.New(ids.Server)
		h.submit(op)
		if done := h.wait(op.ID); done.State != store.OpSucceeded {
			t.Fatalf("a quick one: %s %s", done.State, done.ErrorType)
		}
	}
	server, user := ids.New(ids.Server), ids.New(ids.User)
	first, err := extract(server, user)
	if err != nil {
		t.Fatal(err)
	}
	started(first)
	for range 2 {
		if _, err = extract(server, user); !errors.Is(err, ErrBusy) {
			t.Fatal("a second one of the same server:", err)
		}
	}
	second := next()
	started(second)
	third := next() // waits: two helpers run
	compression, err := h.compress(ids.New(ids.User))
	if err != nil {
		t.Fatal(err)
	}
	started(compression) // it needs no helper, so it passes the third one
	waiting, err := h.compress(second.UserID)
	if err != nil {
		t.Fatal(err)
	}
	fourth := next()
	quick() // three of four workers are taken
	h.finish(compression.ID)
	// Not the third one, and not the fourth one, although its user has nothing
	// running: both helpers still run.
	started(waiting)
	h.finish(first.ID)
	started(third)
	quick()
	for _, op := range []*store.FileOperation{second, third, waiting, fourth} {
		h.finish(op.ID)
	}
	h.m.Close()
	if len(h.m.slow) != 0 || h.m.places != (places{}) {
		t.Fatalf("places left taken: %v %v", h.m.slow, h.m.places)
	}
}

// S-09: a user with two servers has one helper at most, so the other place of
// the node is left for the next tenant, whose archive waits behind.
// Task: TASK-0577
func TestAttackOneHelperPerUser(t *testing.T) {
	h := newSlowOps(t)
	h.m.Limits.Helper = &testHelper{}
	extract := func(user string) *store.FileOperation {
		op := h.sevenZip("out-" + ids.New(ids.Command))
		op.ServerID, op.UserID = ids.New(ids.Server), user
		h.submit(op)
		return op
	}
	user := ids.New(ids.User)
	first, second, other := extract(user), extract(user), extract(ids.New(ids.User))
	h.m.Start(context.Background())
	running := map[string]bool{h.started(): true, h.started(): true}
	if !running[first.ID] || !running[other.ID] {
		t.Fatal("one user has both helpers of the node")
	}
	h.finish(other.ID)
	if done := h.wait(other.ID); done.State != store.OpSucceeded {
		t.Fatalf("%s %s", done.State, done.ErrorType)
	}
	// A place is free, and nobody else waits: it stays free for the next one.
	next := extract(ids.New(ids.User))
	if h.started() != next.ID {
		t.Fatal("the second helper of a user started beside the first")
	}
	// The user may compress meanwhile: that needs no helper.
	compression, err := h.compress(user)
	if err != nil {
		t.Fatal(err)
	}
	if h.started() != compression.ID {
		t.Fatal("the compression waits")
	}
	h.finish(first.ID)
	if h.started() != second.ID {
		t.Fatal("the second archive does not start after the first")
	}
	for _, op := range []*store.FileOperation{next, compression, second} {
		h.finish(op.ID)
	}
}

// The other way round: two slow compressions leave one place for a helper, and
// a second one waits although no other helper runs.
// Task: TASK-0577
func TestAttackHelperBesideCompressions(t *testing.T) {
	h := newSlowOps(t)
	h.m.Limits.Helper = &testHelper{}
	ops := make([]*store.FileOperation, 0, 4)
	for range SlowCompressions {
		op, err := h.compress(ids.New(ids.User))
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	for range archive.MaxHelpers {
		op := h.sevenZip("out-" + ids.New(ids.Command))
		op.ServerID, op.UserID = ids.New(ids.Server), ids.New(ids.User)
		h.submit(op)
		ops = append(ops, op)
	}
	h.m.Start(context.Background())
	running := map[string]bool{h.started(): true, h.started(): true, h.started(): true}
	if !running[ops[0].ID] || !running[ops[1].ID] || !running[ops[2].ID] {
		t.Fatal("wrong ones started")
	}
	h.finish(ops[2].ID)
	if id := h.started(); id != ops[3].ID {
		t.Fatal("the last one did not start")
	}
	for _, op := range []*store.FileOperation{ops[0], ops[1], ops[3]} {
		h.finish(op.ID)
	}
}
