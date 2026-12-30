//go:build linux || darwin

package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// AC-05: the source stops (caller), fences, measures and streams; the target
// extracts into staging, verifies and reports verified; CommitTransferIn
// publishes the identical tree; the source keeps its fence.
// AC: SPEC-0011 AC-05
func TestTransferRoundTrip(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	want := snapshot(t, f.src.dataDir(f.serverID))
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	if j, _ := f.dst.db.Transfer(ctx, f.serverID); j == nil || j.Phase != store.TransferClaimed || j.Stage.Name == "" {
		t.Fatalf("claim not journaled with its staging: %+v", j)
	}
	out, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	got := <-wait
	must(t, got.err)
	if got.outcome.GetPhaseReached() != daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED || got.outcome.GetBytes() != out.GetDataBytes() || got.outcome.GetEntries() != out.GetEntries() {
		t.Fatalf("target %+v, source %+v", got.outcome, out)
	}
	if out.GetSkippedSpecialFiles() != 1 || out.GetSkippedSymlinks() != 1 || out.GetDataBytes() != 500000+11 {
		t.Fatalf("source outcome %+v", out)
	}
	// Nothing is published before the commit (D5).
	if entries, _ := os.ReadDir(f.dst.dataDir(f.serverID)); len(entries) != 0 {
		t.Fatalf("published before commit: %v", entries)
	}
	commit := &daemonv1.CommitTransferIn{TransferId: f.transferID, Attempt: 1, ServerId: f.serverID}
	res, spec, err := f.dst.svc.Commit(ctx, commit)
	must(t, err)
	if res.GetBytes() != out.GetDataBytes() || len(spec) == 0 {
		t.Fatal(res, len(spec))
	}
	gotTree := snapshot(t, f.dst.dataDir(f.serverID))
	delete(want, "fifo")
	delete(want, "absolute")
	if len(gotTree) != len(want) {
		t.Fatalf("published %v, want %v", gotTree, want)
	}
	for k, v := range want {
		if gotTree[k] != v {
			t.Fatalf("%s: got %q, want %q", k, gotTree[k], v)
		}
	}
	// D24: idempotent per (transfer_id, attempt), also after a restart.
	f.dst.restart()
	again, _, err := f.dst.svc.Commit(ctx, commit)
	must(t, err)
	if again.GetBytes() != res.GetBytes() {
		t.Fatal(again)
	}
	if _, _, err = f.dst.svc.Commit(ctx, &daemonv1.CommitTransferIn{TransferId: f.transferID, Attempt: 2, ServerId: f.serverID}); runtime.Code(err) != "conflict" {
		t.Fatalf("another attempt's commit: %v", err)
	}
	// The source stays stopped and fenced (D35(5)).
	if !f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("source fence released after the stream")
	}
}

// D28, D40: a target presenting another certificate gets no byte and the
// attempt fails with transfer_target_unavailable; after a certificate
// rotation between two attempts the retry with the fresh pin succeeds.
func TestTransferPinnedTargetAndRotation(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	stale := bytes.Repeat([]byte{1}, 32)
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, stale, false), f.limit)
	if runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatalf("stale pin: %v", err)
	}
	if f.peer.requests != 0 {
		t.Fatal("a target with another certificate received a request")
	}
	if j, _ := f.dst.db.Transfer(ctx, f.serverID); j == nil || j.StreamStarted {
		t.Fatal("the target saw a stream")
	}
	// The panel retries the whole transfer with attempt 2 and the fresh pin.
	wait2, err := f.claim(t, f.prepare(2, 600000, false))
	must(t, err)
	if got := <-wait; got.err == nil {
		t.Fatal("the abandoned attempt succeeded")
	}
	if _, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(2, f.peer.spki, false), f.limit); err != nil {
		t.Fatal(err)
	}
	if got := <-wait2; got.err != nil || got.outcome.GetAttempt() != 2 {
		t.Fatal(got)
	}
}

// D47(2): exactly one stream request per attempt; a second one is 409.
func TestTransferSecondRequestRefused(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	if err = f.dst.svc.Receive(ctx, f.transferID, bytes.NewReader(nil), nil); codeOf(err) != "token_invalid" {
		t.Fatalf("a request after verified: %v", err)
	}
	f2 := newFixture(t)
	wait, err = f2.claim(t, f2.prepare(1, 0, false))
	must(t, err)
	body := sectionBytes(t, SectionData, 0, emptyStream(t))
	block := &blockingReader{r: bytes.NewReader(body), started: make(chan struct{}), release: make(chan struct{})}
	first := make(chan error, 1)
	go func() { first <- f2.dst.svc.Receive(ctx, f2.transferID, block, nil) }()
	<-block.started
	if err = f2.dst.svc.Receive(ctx, f2.transferID, bytes.NewReader(body), nil); codeOf(err) != "conflict" {
		t.Fatalf("second request: %v", err)
	}
	close(block.release)
	must(t, <-first)
	must(t, (<-wait).err)
}

// D30 (TASK-0110 E2E): the declared size is re-admitted at request start. A
// size above the claim's admission (the panel's estimate, 0 on a first
// attempt) is reserved on the data filesystem and accepted within the disk
// limit; above the disk limit, or when the reservation fails, the stream is
// 507 transfer_target_insufficient without extracting a byte. The
// re-admission is released on every end.
func TestTransferSizeAboveAdmission(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.tree(t)
	wait, err := f.claim(t, f.prepare(1, 0, false))
	must(t, err)
	out, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	got := <-wait
	must(t, got.err)
	if got.outcome.GetBytes() != out.GetDataBytes() || got.outcome.GetAdmittedBytes() < out.GetDataBytes() {
		t.Fatalf("target %+v, source %+v", got.outcome, out)
	}
	if held := f.dst.held(); held != 0 {
		t.Fatalf("re-admission kept after the stream: %d bytes", held)
	}
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	if entries, _ := os.ReadDir(f.dst.dataDir(f.serverID)); len(entries) == 0 {
		t.Fatal("nothing published")
	}

	refused := func(t *testing.T, g *fixture, wait <-chan awaited, body []byte) {
		t.Helper()
		if err := g.dst.svc.Receive(ctx, g.transferID, bytes.NewReader(body), nil); codeOf(err) != "transfer_target_insufficient" {
			t.Fatal(err)
		}
		if got := <-wait; runtime.Code(got.err) != "transfer_target_insufficient" {
			t.Fatal(got)
		}
		j, _ := g.dst.db.Transfer(ctx, g.serverID)
		if j.Phase != store.TransferFailed || j.Stage.Name != "" {
			t.Fatalf("failed attempt kept its staging: %+v", j)
		}
		if held := g.dst.held(); held != 0 {
			t.Fatalf("re-admission kept after the refusal: %d bytes", held)
		}
		if live, _ := os.ReadDir(g.dst.dataDir(g.serverID)); len(live) != 0 {
			t.Fatalf("extracted %v", live)
		}
	}
	t.Run("above the disk limit", func(t *testing.T) {
		g := newFixture(t)
		wait, err := g.claim(t, g.prepare(1, 1000, false))
		must(t, err)
		refused(t, g, wait, sectionBytes(t, SectionData, g.limit+1, emptyStream(t)))
	})
	t.Run("reservation refused", func(t *testing.T) {
		g := newFixture(t)
		wait, err := g.claim(t, g.prepare(1, 0, false))
		must(t, err)
		g.dst.mu.Lock()
		g.dst.reserveFn = func(int64) error { return fs.ErrNoSpace }
		g.dst.mu.Unlock()
		data := tarOf(t, "file", "content")
		refused(t, g, wait, sectionBytes(t, SectionData, 7, member(t, data, 1, sha256.Sum256(data))))
	})
	// A claim above the disk limit is refused (D3).
	g := newFixture(t)
	if _, err = g.claim(t, g.prepare(1, uint64(g.limit)+1, false)); runtime.Code(err) != "transfer_target_insufficient" { //nolint:gosec // positive fixture limit
		t.Fatal(err)
	}
}

// D9, D30: a cancel during the stream (the target's cancel cleanup runs
// DeleteServer) releases the stream's re-admission.
func TestTransferCancelReleasesReadmission(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	wait, err := f.claim(t, f.prepare(1, 0, false))
	must(t, err)
	hdr, err := Section{Kind: SectionData, Size: 1 << 20}.MarshalBinary()
	must(t, err)
	stall := &abortReader{started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- f.dst.svc.Receive(ctx, f.transferID, io.MultiReader(bytes.NewReader(hdr), stall), stall.stop)
	}()
	select {
	case <-stall.started:
	case err = <-done:
		t.Fatalf("the stream ended before its body: %v", err)
	}
	if held := f.dst.held(); held < 1<<20 {
		t.Fatalf("re-admission %d bytes, want the declared 1 MiB", held)
	}
	must(t, f.dst.svc.DeleteServer(ctx, f.serverID))
	if err = <-done; err == nil {
		t.Fatal("the canceled stream succeeded")
	}
	if got := <-wait; got.err == nil {
		t.Fatal("the canceled attempt reported verified")
	}
	if held := f.dst.held(); held != 0 {
		t.Fatalf("re-admission kept after the cancel: %d bytes", held)
	}
}

// abortReader blocks its first read until stop (the stream's abort).
type abortReader struct {
	started, release chan struct{}
	once, stopped    sync.Once
}

func (s *abortReader) Read([]byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	<-s.release
	return 0, io.ErrUnexpectedEOF
}

func (s *abortReader) stop() { s.stopped.Do(func() { close(s.release) }) }

// D5: a trailer mismatch fails with transfer_verification_failed and the
// staging tree is discarded; the live directory stays empty.
func TestTransferTrailerMismatchDiscards(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 100, false))
	must(t, err)
	stream := corruptTrailer(t, tarOf(t, "file", "content"))
	err = f.dst.svc.Receive(ctx, f.transferID, bytes.NewReader(sectionBytes(t, SectionData, 7, stream)), nil)
	if codeOf(err) != "transfer_verification_failed" {
		t.Fatal(err)
	}
	<-wait
	recovery, _ := os.ReadDir(filepath.Join(f.dst.dir, f.serverID, "recovery"))
	live, _ := os.ReadDir(f.dst.dataDir(f.serverID))
	if len(recovery) != 0 || len(live) != 0 {
		t.Fatalf("staging %v, live %v", recovery, live)
	}
}

// Negative case 1 (T-X01): a claim never touches existing data: a data
// directory or repository directory refuses it, as does another transfer's
// journal or an older attempt.
func TestTransferClaimRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	must(t, storage{f.dst}.Provision(ctx, f.serverID, f.limit))
	must(t, os.WriteFile(filepath.Join(f.dst.dataDir(f.serverID), "keep"), []byte("x"), 0600))
	if _, err := f.claim(t, f.prepare(1, 10, false)); runtime.Code(err) != "transfer_target_stale_data" {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.dst.dataDir(f.serverID), "keep")); string(b) != "x" {
		t.Fatal("existing data touched")
	}
	g := newFixture(t)
	must(t, repositories{g.dst}.Provision(ctx, g.repoID, 0))
	if _, err := g.claim(t, g.prepare(1, 10, true)); runtime.Code(err) != "transfer_target_conflict" {
		t.Fatal(err)
	}
	h := newFixture(t)
	_, err := h.claim(t, h.prepare(2, 10, false))
	must(t, err)
	if _, err = h.claim(t, h.prepare(1, 10, false)); runtime.Code(err) != "conflict" {
		t.Fatalf("older attempt: %v", err)
	}
	other := h.prepare(3, 10, false)
	other.TransferId = ids.New(ids.Transfer)
	if _, err = h.claim(t, other); runtime.Code(err) != "transfer_target_conflict" {
		t.Fatalf("another transfer: %v", err)
	}
	bad := h.prepare(3, 10, false)
	bad.TakeNodeLocalRepository = true
	if _, err = h.claim(t, bad); runtime.Code(err) != "validation_failed" {
		t.Fatalf("repository flag without access: %v", err)
	}
}

// D10, D24: a crash fails a claimed or streaming attempt (its staging is
// discarded at start), while a verified attempt survives and commits.
func TestTransferRestartPerPhase(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	_, err := f.claim(t, f.prepare(1, 100, false))
	must(t, err)
	f.dst.restart()
	must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
	j, _ := f.dst.db.Transfer(ctx, f.serverID)
	if j.Phase != store.TransferFailed || j.FailureCode != "transfer_target_unavailable" || j.Stage.Name != "" {
		t.Fatalf("crashed claim: %+v", j)
	}
	if recovery, _ := os.ReadDir(filepath.Join(f.dst.dir, f.serverID, "recovery")); len(recovery) != 0 {
		t.Fatalf("staging left: %v", recovery)
	}
	if _, err = f.dst.svc.AwaitStream(ctx, f.serverID, f.transferID, 1); runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatal(err)
	}
	// The retry claims the same data directory again and verifies.
	f.tree(t)
	wait, err := f.claim(t, f.prepare(2, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(2, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	f.dst.restart()
	must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
	if j, _ = f.dst.db.Transfer(ctx, f.serverID); j.Phase != store.TransferVerified {
		t.Fatalf("verified attempt lost: %+v", j)
	}
	if _, _, err = f.dst.svc.Commit(ctx, &daemonv1.CommitTransferIn{TransferId: f.transferID, Attempt: 2, ServerId: f.serverID}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(f.dst.dataDir(f.serverID), "server.properties")); err != nil {
		t.Fatal(err)
	}
	// The source fence survives its restart.
	f.src.restart()
	must(t, f.src.svc.Recover(ctx, func(string) int64 { return f.limit }))
	if !f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("source fence lost")
	}
	root, err := storage{f.src}.OpenRoot(ctx, f.serverID, f.limit)
	must(t, err)
	defer func() { _ = root.Close(ctx) }()
	if err = root.WriteFile(ctx, "new", bytes.NewReader([]byte("x")), 1, 0); !errors.Is(err, fs.ErrFenced) {
		t.Fatalf("write through a fenced root: %v", err)
	}
}

// D9: cancel on the source releases the fence; the server stays stopped.
func TestTransferCancelSource(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	stale := bytes.Repeat([]byte{1}, 32)
	_, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, _ = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, stale, false), f.limit)
	if !f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("fence not held")
	}
	if o, err := f.src.svc.CancelSource(ctx, f.serverID, ids.New(ids.Transfer)); err != nil || o.GetFenceReleased() || o.GetState() != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN {
		t.Fatal(o, err)
	}
	o, err := f.src.svc.CancelSource(ctx, f.serverID, f.transferID)
	if err != nil || !o.GetFenceReleased() {
		t.Fatal(o, err)
	}
	if f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("fence still held")
	}
	root, err := storage{f.src}.OpenRoot(ctx, f.serverID, f.limit)
	must(t, err)
	defer func() { _ = root.Close(ctx) }()
	must(t, root.WriteFile(ctx, "new", bytes.NewReader([]byte("x")), 1, 0))
}

// D26, D47: the node-local repository travels as the second section into
// its own directory, is checked with restic check and its key before
// verified; a repository larger than the disk limit but within the backup
// budget succeeds; one above the budget is 507.
func TestTransferRepositorySection(t *testing.T) {
	f := newFixture(t)
	f.limit = 1 << 20
	f.tree(t)
	f.repository(t, 2<<20) // larger than the server's disk limit
	ctx := context.Background()
	p := f.prepare(1, 600000, true)
	p.ServerSpec.Limits.DiskBytes = uint64(f.limit) //nolint:gosec // positive fixture limit
	p.ExpectedRepositoryBytes = 3 << 20
	wait, err := f.claim(t, p)
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	if len(f.dst.checks) != 1 || f.dst.checks[0] != f.repoID+":repo-key" {
		t.Fatalf("restic check: %v", f.dst.checks)
	}
	if b, err := os.ReadFile(filepath.Join(repositories{f.dst}.path(f.repoID), "data/00/pack")); err != nil || len(b) != 2<<20 {
		t.Fatal(err, len(b))
	}
	// Over the repository budget.
	g := newFixture(t)
	g.tree(t)
	g.repository(t, 4096)
	g.dst.maxRepo = 1 << 20
	p = g.prepare(1, 600000, true)
	p.ExpectedRepositoryBytes = 2 << 20
	if _, err = g.claim(t, p); runtime.Code(err) != "transfer_target_insufficient" {
		t.Fatal(err)
	}
	// A failed restic check fails verification and purges the repository.
	h := newFixture(t)
	h.tree(t)
	h.repository(t, 4096)
	h.dst.checkFn = func(string, secret.Secret) error { return runtime.Failure("backup_failed") }
	wait, err = h.claim(t, h.prepare(1, 600000, true))
	must(t, err)
	if _, err = h.src.svc.Out(ctx, command("transfer-out", time.Hour), h.out(1, h.peer.spki, true), h.limit); runtime.Code(err) != "transfer_verification_failed" {
		t.Fatal(err)
	}
	<-wait
	if entries, _ := os.ReadDir(repositories{h.dst}.path(h.repoID)); len(entries) != 0 {
		t.Fatalf("failed repository kept: %v", entries)
	}
}

// D47(2): the claim decides whether a repository section is expected.
func TestTransferRepositorySectionFraming(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		repo bool
		body func(t testing.TB) []byte
	}{
		{"missing repository", true, func(t testing.TB) []byte { return sectionBytes(t, SectionData, 0, emptyStream(t)) }},
		{"extra repository", false, func(t testing.TB) []byte {
			return append(sectionBytes(t, SectionData, 0, emptyStream(t)), sectionBytes(t, SectionRepository, 0, emptyStream(t))...)
		}},
		{"repository first", true, func(t testing.TB) []byte { return sectionBytes(t, SectionRepository, 0, emptyStream(t)) }},
		{"repeated data", true, func(t testing.TB) []byte {
			return append(sectionBytes(t, SectionData, 0, emptyStream(t)), sectionBytes(t, SectionData, 0, emptyStream(t))...)
		}},
		{"trailing bytes", false, func(t testing.TB) []byte { return append(sectionBytes(t, SectionData, 0, emptyStream(t)), 'x') }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			wait, err := f.claim(t, f.prepare(1, 0, tc.repo))
			must(t, err)
			if err = f.dst.svc.Receive(ctx, f.transferID, bytes.NewReader(tc.body(t)), nil); codeOf(err) != "validation_failed" {
				t.Fatal(err)
			}
			if got := <-wait; runtime.Code(got.err) != "validation_failed" {
				t.Fatal(got)
			}
		})
	}
}

// D10: the attempt deadline bounds a claim that never receives its stream.
func TestTransferClaimDeadline(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	p := f.prepare(1, 0, false)
	must(t, f.dst.svc.Claim(ctx, command("transfer-in", time.Hour), p))
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := f.dst.svc.AwaitStream(short, f.serverID, f.transferID, 1); runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatal(err)
	}
	if _, _, ok := f.dst.svc.Claimed(f.transferID); ok {
		t.Fatal("expired claim still accepts a stream")
	}
}

// D37: what a cancel finds on the target.
func TestTransferCancelState(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	if st, _, _ := f.dst.svc.CancelState(ctx, f.serverID, f.transferID); st != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN {
		t.Fatal(st)
	}
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	if st, _, _ := f.dst.svc.CancelState(ctx, f.serverID, f.transferID); st != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING {
		t.Fatal(st)
	}
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	_, _, err = f.dst.svc.Commit(ctx, &daemonv1.CommitTransferIn{TransferId: f.transferID, Attempt: 1, ServerId: f.serverID})
	must(t, err)
	if st, _, _ := f.dst.svc.CancelState(ctx, f.serverID, f.transferID); st != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED {
		t.Fatal(st)
	}
	must(t, f.dst.svc.DeleteServer(ctx, f.serverID))
	if j, _ := f.dst.db.Transfer(ctx, f.serverID); j != nil {
		t.Fatal("journal kept after delete")
	}
}

// AC-05 network break: a stream that breaks mid-body fails the attempt on
// both sides and the target discards its staging; the retry succeeds.
// AC: SPEC-0011 AC-05
func TestTransferNetworkBreak(t *testing.T) {
	ctx := context.Background()
	g := newFixture(t)
	g.tree(t)
	wait, err := g.claim(t, g.prepare(1, 600000, false))
	must(t, err)
	src := g.src
	src.peer = func(ctx context.Context, url string, spki []byte) (Doer, error) {
		d, err := pinnedPeer(ctx, url, spki)
		return breakingDoer{d: d, after: 200}, err
	}
	if _, err = src.svc.Out(ctx, command("transfer-out", time.Hour), g.out(1, g.peer.spki, false), g.limit); runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatalf("source after a break: %v", err)
	}
	got := <-wait
	if got.err == nil {
		t.Fatal("target verified a broken stream")
	}
	if recovery, _ := os.ReadDir(filepath.Join(g.dst.dir, g.serverID, "recovery")); len(recovery) != 0 {
		t.Fatalf("staging left: %v", recovery)
	}
	src.peer = pinnedPeer
	wait, err = g.claim(t, g.prepare(2, 600000, false))
	must(t, err)
	_, err = src.svc.Out(ctx, command("transfer-out", time.Hour), g.out(2, g.peer.spki, false), g.limit)
	must(t, err)
	must(t, (<-wait).err)
}

// breakingDoer cuts the request body after a number of bytes, as a broken
// connection does.
type breakingDoer struct {
	d     Doer
	after int64
}

func (b breakingDoer) Do(r *http.Request) (*http.Response, error) {
	r.Body = io.NopCloser(&cutReader{r: r.Body, left: b.after})
	r.ContentLength = -1
	return b.d.Do(r)
}
func (b breakingDoer) CloseIdleConnections() { b.d.CloseIdleConnections() }

type cutReader struct {
	r    io.Reader
	left int64
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errors.New("connection reset")
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

// D24: a crash during publication resumes from the journaled phase; the
// commit then completes and is idempotent.
func TestTransferCommitResumesPublication(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	j, err := f.dst.db.Transfer(ctx, f.serverID)
	must(t, err)
	j.Phase = store.TransferPublishing // the commit's intent was journaled, then the daemon crashed
	must(t, f.dst.db.SaveTransfer(ctx, j, nil))
	f.dst.restart()
	must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	if _, err = os.Stat(filepath.Join(f.dst.dataDir(f.serverID), "world/region/r.0.0.mca")); err != nil {
		t.Fatal(err)
	}
	if j, _ = f.dst.db.Transfer(ctx, f.serverID); j.Phase != store.TransferPublished || !j.Published {
		t.Fatalf("%+v", j)
	}
}

// The commit discards the published staging with its seal and publication
// marker: a marker left in the target root refuses every later backup
// restore as a foreign publication (restore_verification_failed). A commit
// replayed after the discard but before its journal write still succeeds.
func TestTransferCommitLeavesNoRestoreState(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	verified, err := f.dst.db.Transfer(ctx, f.serverID)
	must(t, err)
	stage := verified.Stage
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	left := func() {
		t.Helper()
		records, e := f.dst.db.Manifest().List(ctx, f.serverID)
		must(t, e)
		if len(records) != 0 {
			t.Fatalf("restore state left in the published root: %+v", records)
		}
		entries, e := os.ReadDir(filepath.Join(f.dst.dir, f.serverID, "recovery"))
		must(t, e)
		if len(entries) != 0 {
			t.Fatalf("recovery area not empty: %v", entries)
		}
	}
	left()
	// A crash between the discard and the published journal write.
	j, err := f.dst.db.Transfer(ctx, f.serverID)
	must(t, err)
	j.Phase, j.Stage = store.TransferPublishing, stage
	must(t, f.dst.db.SaveTransfer(ctx, j, nil))
	f.dst.restart()
	must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	if j, _ = f.dst.db.Transfer(ctx, f.serverID); j.Phase != store.TransferPublished || j.Stage.Name != "" {
		t.Fatalf("%+v", j)
	}
	left()
}

// D47(5), SPEC-0017 D6: a transfer whose spec has a mount with a malformed path
// or a refused target is refused as a whole, before any data moves. A target
// below the data directory is accepted; the node's consent counts at a start.
//
// Task: TASK-0558 AC-02, negative case 1
func TestAttackPrepareRefusesMountPaths(t *testing.T) {
	seg := func(n int) string { return strings.Repeat("a", n) }
	f := newFixture(t)
	p := f.prepare(1, 10, false)
	check := func(source, target string, ok bool) {
		t.Helper()
		p.ServerSpec.Mounts = []*daemonv1.Mount{{MountId: ids.New(ids.Mount), SourcePath: source, TargetPath: target}}
		if err := ValidatePrepare(p); (err == nil) != ok || (!ok && runtime.Code(err) != "validation_failed") {
			t.Errorf("%.60q at %.60q: %v, want accepted %v", source, target, err, ok)
		}
	}
	for path, ok := range map[string]bool{
		"/mnt/data": true, "/mnt/.cache": true, "/mnt/café": true, "/mnt/shared data": true, "/mnt/...": true,
		"/mnt/" + seg(255): true, "/mnt/" + seg(128) + "/" + seg(128): true, "/mnt/" + strings.Repeat("é", 127): true,
		"/mnt/" + seg(256): false, "/mnt/" + strings.Repeat("é", 128): false, "/" + strings.Repeat(seg(200)+"/", 20) + seg(100): false,
		"/mnt/..": false, "/mnt/.": false, "/mnt//x": false, "/mnt/x/": false, "mnt/x": false, "/": false, "": false,
		"/mnt/a\x00": false, "/mnt/a\n": false, "/mnt/a\x7f": false, "/mnt/a\u0085": false, "/mnt/a\u009f": false, "/mnt/\xff": false,
	} {
		check(path, "/mnt/maps", ok)
		check("/srv/halvo/mounts/maps", path, ok)
	}
	for target, ok := range map[string]bool{
		"/data/maps": true, "/opt/tools": true, "/home/container/maps": true,
		"/home/container": false, "/home": false, "/etc": false, "/etc/passwd": false, "/proc/self": false, "/sys": false, "/dev/shm": false, "/tmp/x": false,
	} {
		check("/srv/halvo/mounts/maps", target, ok)
	}
}

// D10: the attempt deadline also ends a stream that is still running; the
// stream fails, its staging is discarded and the wait settles.
func TestTransferDeadlineDuringStream(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	p := f.prepare(1, 100, false)
	must(t, f.dst.svc.Claim(ctx, command("transfer-in", time.Hour), p))
	block := &blockingReader{r: bytes.NewReader(sectionBytes(t, SectionData, 0, emptyStream(t))), started: make(chan struct{}), release: make(chan struct{})}
	received := make(chan error, 1)
	var once sync.Once
	abort := func() { once.Do(func() { close(block.release) }) } // the read deadline interrupts the blocked read
	go func() { received <- f.dst.svc.Receive(ctx, f.transferID, &stallingReader{block}, abort) }()
	<-block.started
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := f.dst.svc.AwaitStream(short, f.serverID, f.transferID, 1); runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatal(err)
	}
	if err := <-received; codeOf(err) != "transfer_target_unavailable" {
		t.Fatal(err)
	}
	if recovery, _ := os.ReadDir(filepath.Join(f.dst.dir, f.serverID, "recovery")); len(recovery) != 0 {
		t.Fatalf("staging left: %v", recovery)
	}
}

// stallingReader blocks until released and then reports the canceled
// connection, as a peer whose request context ended.
type stallingReader struct{ b *blockingReader }

func (s *stallingReader) Read(p []byte) (int, error) {
	if _, err := s.b.Read(p[:0]); err != nil {
		return 0, err
	}
	return 0, context.Canceled
}

// H1 (review): a new attempt claimed while the old attempt's stream still
// blocks in a body read first ends that stream (cancel, read abort) and
// waits for it to journal its end; the old stream's end never touches the
// new attempt, and the journal never goes back to the old attempt.
func TestTransferNewAttemptDuringOldStream(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	wait1, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	block := &blockingReader{r: bytes.NewReader(sectionBytes(t, SectionData, 0, emptyStream(t))), started: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	abort := func() { once.Do(func() { close(block.release) }) }
	old := make(chan error, 1)
	go func() { old <- f.dst.svc.Receive(ctx, f.transferID, &stallingReader{block}, abort) }()
	<-block.started
	// Without a way to end the old stream within the claim's budget, the
	// claim is refused and nothing changes.
	short, cancel := context.WithCancel(ctx)
	cancel()
	if err = f.dst.svc.Claim(short, command("transfer-in", time.Hour), f.prepare(2, 600000, false)); runtime.Code(err) != "transfer_target_unavailable" {
		t.Fatalf("claim during a stream without time: %v", err)
	}
	if j, _ := f.dst.db.Transfer(ctx, f.serverID); j.Attempt != 1 {
		t.Fatalf("journal moved: %+v", j)
	}
	wait2, err := f.claim(t, f.prepare(2, 600000, false))
	must(t, err)
	if err = <-old; err == nil {
		t.Fatal("the old stream succeeded")
	}
	if got := <-wait1; got.err == nil {
		t.Fatal("the old attempt succeeded")
	}
	j, err := f.dst.db.Transfer(ctx, f.serverID)
	must(t, err)
	if j.Attempt != 2 || j.Phase != store.TransferClaimed || j.Stage.Name == "" {
		t.Fatalf("attempt 2 lost: %+v", j)
	}
	if _, jti, ok := f.dst.svc.Claimed(f.transferID); !ok || jti != "jti-2" {
		t.Fatal("attempt 2 not claimed", ok, jti)
	}
	// A stale write of attempt 1 is refused by the journal.
	stale := *j
	stale.Attempt, stale.Phase = 1, store.TransferFailed
	if err = f.dst.db.SaveTransfer(ctx, &stale, nil); !errors.Is(err, store.ErrTransferStale) {
		t.Fatalf("stale write: %v", err)
	}
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(2, f.peer.spki, false), f.limit)
	must(t, err)
	if got := <-wait2; got.err != nil || got.outcome.GetAttempt() != 2 {
		t.Fatal(got)
	}
}

// L2 (review): zero-output deflate blocks cannot keep a stream alive: the
// compressed bytes of a member are bounded by its plaintext.
func TestTransferCompressedBound(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 0, false))
	must(t, err)
	// A gzip header, then empty stored blocks (BFINAL=0, BTYPE=00, LEN=0).
	var m bytes.Buffer
	m.Write([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff})
	empty := []byte{0x00, 0x00, 0x00, 0xff, 0xff}
	for m.Len() < compressedSlack+64<<10 {
		m.Write(empty)
	}
	err = f.dst.svc.Receive(ctx, f.transferID, bytes.NewReader(sectionBytes(t, SectionData, 0, m.Bytes())), nil)
	if codeOf(err) != "archive_limit_exceeded" {
		t.Fatal(err)
	}
	<-wait
}

// M3 (review): a repository section with anything but the restic layout is
// refused before verified and removed, so the deletion protocol can always
// remove it later.
func TestTransferRepositoryLayoutRefused(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	f.repository(t, 4096)
	must(t, os.WriteFile(filepath.Join(repositories{f.src}.path(f.repoID), "notes.txt"), []byte("x"), 0600))
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 600000, true))
	must(t, err)
	if _, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit); runtime.Code(err) != "transfer_verification_failed" {
		t.Fatal(err)
	}
	<-wait
	if len(f.dst.checks) != 0 {
		t.Fatal("restic check ran on a foreign layout")
	}
	if exists, _ := (repositories{f.dst}).Exists(f.repoID); exists {
		t.Fatal("the refused repository stayed")
	}
}

// An attempt that ends while the repository is being published leaves a part
// of it in the repository directory. The next attempt starts from an empty
// directory, whether the publication was journaled or not.
func TestTransferRetriesAfterAnInterruptedRepositoryPublication(t *testing.T) {
	for _, tc := range []struct {
		name      string
		journaled bool
		end       func(ctx context.Context, f *fixture, j *store.TransferJournal, tg *target)
	}{
		{"the stream ends", true, func(ctx context.Context, f *fixture, j *store.TransferJournal, tg *target) {
			f.dst.svc.abandon(ctx, j, tg, "transfer_target_unavailable")
			must(t, f.dst.db.SaveTransfer(ctx, j, nil))
		}},
		{"the daemon restarts after the step was journaled", true, func(ctx context.Context, f *fixture, _ *store.TransferJournal, _ *target) {
			f.dst.restart()
			must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
		}},
		{"the daemon restarts before the step was journaled", false, func(ctx context.Context, f *fixture, _ *store.TransferJournal, _ *target) {
			f.dst.restart()
			must(t, f.dst.svc.Recover(ctx, func(string) int64 { return f.limit }))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.tree(t)
			f.repository(t, 4096)
			ctx := context.Background()
			wait, err := f.claim(t, f.prepare(1, 600000, true))
			must(t, err)
			tg := f.dst.svc.targets[f.transferID]
			j, err := f.dst.db.Transfer(ctx, f.serverID)
			must(t, err)
			j.Phase = store.TransferStreaming
			must(t, f.dst.db.SaveTransfer(ctx, j, nil))
			// The repository section arrived; one step of its publication ran.
			data := tarOf(t, "config", "restic-config", "data", "pack")
			body := member(t, data, 2, sha256.Sum256(data))
			lim := f.dst.svc.limits(1 << 20)
			_, err = archive.ExtractTransferStream(store.WithTempOwner(ctx, f.transferID), tg.repoStg, bytes.NewReader(body), archive.TransferLimits{RestoreLimits: lim, ClaimedBytes: 1 << 20}, nil)
			must(t, err)
			_, err = tg.repoRoot.VerifyTree(ctx, tg.repoStg.Record(), lim)
			must(t, err)
			cursor, finished, err := tg.repoRoot.PublishTree(ctx, tg.repoOwn, tg.repoStg.Record(), fs.PublishReplace, fs.PublishCursor{}, fs.Budget{Entries: 1})
			must(t, err)
			if left, _ := os.ReadDir(repositories{f.dst}.path(f.repoID)); finished || len(left) != 1 {
				t.Fatalf("the publication is not interrupted: finished=%v, %v", finished, left)
			}
			if j.RepositoryCursor, err = cursor.MarshalBinary(); tc.journaled {
				must(t, err)
				must(t, f.dst.db.SaveTransfer(ctx, j, nil))
			}
			tc.end(ctx, f, j, tg)
			<-wait

			wait, err = f.claim(t, f.prepare(2, 600000, true))
			must(t, err)
			_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(2, f.peer.spki, true), f.limit)
			must(t, err)
			must(t, (<-wait).err)
			_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 2))
			must(t, err)
			want, got := snapshot(t, repositories{f.src}.path(f.repoID)), snapshot(t, repositories{f.dst}.path(f.repoID))
			if !maps.Equal(want, got) {
				t.Fatalf("repository %v, want %v", got, want)
			}
		})
	}
}

// M3 (review): a reverted published target removes the repository it
// received; a normal deletion of a registered server keeps it.
func TestTransferRevertRemovesRepository(t *testing.T) {
	for _, reverted := range []bool{true, false} {
		f := newFixture(t)
		f.tree(t)
		f.repository(t, 4096)
		ctx := context.Background()
		wait, err := f.claim(t, f.prepare(1, 600000, true))
		must(t, err)
		_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
		must(t, err)
		must(t, (<-wait).err)
		_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
		must(t, err)
		must(t, f.dst.svc.Registered(ctx, f.serverID, f.transferID))
		if reverted {
			must(t, f.dst.svc.MarkReverted(ctx, f.serverID, f.transferID))
		}
		must(t, f.dst.svc.DeleteServer(ctx, f.serverID))
		if exists, _ := (repositories{f.dst}).Exists(f.repoID); exists == reverted {
			t.Fatalf("reverted=%v: repository exists=%v", reverted, exists)
		}
		known, err := f.dst.db.BackupRepositories(ctx)
		must(t, err)
		if slices.Contains(known, f.repoID) == reverted {
			t.Fatalf("reverted=%v: repository registered=%v", reverted, known)
		}
	}
}

// TASK-0110 AC-08: the committed target owns the transferred node-local
// repository, so its backup management (the restore-size stats a restore
// needs first, measure, prune) is not refused with backup_wrong_node. A
// commit retried after a crash (already published) registers it as well.
func TestTransferCommitRegistersRepository(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	f.repository(t, 4096)
	ctx := context.Background()
	wait, err := f.claim(t, f.prepare(1, 600000, true))
	must(t, err)
	_, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	if known, _ := f.dst.db.BackupRepositories(ctx); slices.Contains(known, f.repoID) {
		t.Fatalf("repository registered before commit: %v", known)
	}
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	known, err := f.dst.db.BackupRepositories(ctx)
	must(t, err)
	if !slices.Contains(known, f.repoID) {
		t.Fatalf("committed target does not own the repository: %v", known)
	}
	// A retried commit of a published transfer (lost result) re-registers a
	// registration lost before the crash.
	must(t, f.dst.db.UnregisterBackupRepository(ctx, f.repoID))
	_, _, err = f.dst.svc.Commit(ctx, commitOf(f, 1))
	must(t, err)
	if known, _ = f.dst.db.BackupRepositories(ctx); !slices.Contains(known, f.repoID) {
		t.Fatalf("retried commit does not own the repository: %v", known)
	}
	// A transfer without the repository registers nothing.
	g := newFixture(t)
	g.tree(t)
	wait, err = g.claim(t, g.prepare(1, 600000, false))
	must(t, err)
	_, err = g.src.svc.Out(ctx, command("transfer-out", time.Hour), g.out(1, g.peer.spki, false), g.limit)
	must(t, err)
	must(t, (<-wait).err)
	_, _, err = g.dst.svc.Commit(ctx, commitOf(g, 1))
	must(t, err)
	if known, _ = g.dst.db.BackupRepositories(ctx); len(known) != 0 {
		t.Fatalf("repository registered without a taken repository: %v", known)
	}
}

// L1 (review): a cancel on the source during a running stream ends the
// stream first and clears the durable fence before the in-memory one; M2:
// the stream's deadline is journaled from the measured bytes.
func TestTransferCancelSourceDuringStream(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	_, err := f.claim(t, f.prepare(1, 600000, false))
	must(t, err)
	peer := stallingDoer{ready: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	f.src.peer = func(ctx context.Context, url string, spki []byte) (Doer, error) {
		return peer, nil
	}
	out := make(chan error, 1)
	go func() {
		_, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit)
		out <- err
	}()
	<-peer.ready
	j, _ := f.src.db.Transfer(ctx, f.serverID)
	if budget := time.Until(j.Deadline); budget > 31*time.Minute || budget < 29*time.Minute {
		t.Fatalf("stream deadline %v, want the 30 min minimum for a small tree", budget)
	}
	type result struct {
		outcome *daemonv1.CancelTransferOutcome
		err     error
	}
	canceled := make(chan result, 1)
	go func() {
		o, err := f.src.svc.CancelSource(ctx, f.serverID, f.transferID)
		canceled <- result{o, err}
	}()
	// The peer keeps the canceled request open, so the cancel has to wait: a
	// correct one cannot answer here, however slow the machine is.
	<-peer.canceled
	select {
	case r := <-canceled:
		t.Fatal("the fence was released while the stream still ran:", r.outcome, r.err)
	case <-time.After(50 * time.Millisecond):
	}
	if !f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("not fenced while the stream still ran")
	}
	close(peer.release)
	if r := <-canceled; r.err != nil || !r.outcome.GetFenceReleased() {
		t.Fatal(r.outcome, r.err)
	}
	select {
	case err = <-out:
		if err == nil {
			t.Fatal("the canceled stream succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the canceled TransferOut did not return")
	}
	if f.src.svc.Fenced(ctx, f.serverID) {
		t.Fatal("still fenced")
	}
}

// stallingDoer is a slow peer: it holds the request until its context ends,
// and then until the test releases it.
type stallingDoer struct{ ready, canceled, release chan struct{} }

func (s stallingDoer) Do(r *http.Request) (*http.Response, error) {
	close(s.ready)
	<-r.Context().Done()
	close(s.canceled)
	<-s.release
	return nil, r.Context().Err()
}
func (s stallingDoer) CloseIdleConnections() {}

// A target that takes the whole stream and never answers ends the attempt at
// the deadline of the stream, or at once when the transfer is canceled. The
// repository of the server is not held longer than that.
//
// Task: TASK-0764 AC-02, AC-03
func TestTransferTargetNeverAnswers(t *testing.T) {
	const canceledAfter = 11 * time.Minute
	for name, after := range map[string]time.Duration{"deadline": minStream, "cancel": canceledAfter} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fixture{src: newNode(t), serverID: ids.New(ids.Server), transferID: ids.New(ids.Transfer), repoID: ids.New(ids.BackupRepository), limit: 256 << 20,
					peer: &peerServer{srv: &httptest.Server{URL: "https://node2.example:8443"}, spki: make([]byte, 32)}}
				defer f.src.svc.Close()
				must(t, storage{f.src}.Provision(t.Context(), f.serverID, f.limit))
				f.tree(t)
				f.repository(t, 1<<20)
				silent := silentDoer{taken: make(chan struct{}, 1)}
				f.src.peer = func(context.Context, string, []byte) (Doer, error) { return silent, nil }
				start, canceled := time.Now(), make(chan struct{})
				if name == "cancel" {
					time.AfterFunc(canceledAfter, func() {
						defer close(canceled)
						if o, err := f.src.svc.CancelSource(context.Background(), f.serverID, f.transferID); err != nil || !o.GetFenceReleased() {
							t.Error(o, err)
						}
					})
				}
				// The command itself could run much longer than the stream may.
				_, err := f.src.svc.Out(t.Context(), command("transfer-out", MaxStream), f.out(1, f.peer.spki, true), f.limit)
				if name == "cancel" {
					<-canceled
				}
				if took := time.Since(start); runtime.Code(err) != "transfer_target_unavailable" || took != after {
					t.Fatalf("ended after %v: %v, want transfer_target_unavailable after %v", took, err, after)
				}
				if len(silent.taken) != 1 {
					t.Fatal("the target did not take the whole stream")
				}
				if h := f.src.repoHoldState(); h != [2]int{1, 1} {
					t.Fatalf("repository holds granted and ended: %v", h)
				}
			})
		})
	}
}

// silentDoer is a target that takes the whole stream and then says nothing.
type silentDoer struct{ taken chan struct{} }

func (s silentDoer) Do(r *http.Request) (*http.Response, error) {
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, err
	}
	s.taken <- struct{}{}
	<-r.Context().Done()
	return nil, r.Context().Err()
}
func (silentDoer) CloseIdleConnections() {}

// N6 (review): the target URL is an https origin only.
func TestValidateOutTargetURL(t *testing.T) {
	f := newFixture(t)
	for u, ok := range map[string]bool{
		"https://node2.example:8443": true, "https://node2.example:8443/": true, "https://10.0.0.2": true,
		"http://node2.example": false, "https://node2.example/x": false, "https://node2.example?a=b": false, "https://node2.example#f": false,
		"https://user@node2.example": false, "https://": false, "https://node2.example?": false,
	} {
		o := f.out(1, make([]byte, 32), false)
		o.TargetUrl = u
		if (ValidateOut(o) == nil) != ok {
			t.Errorf("%q: want %v", u, ok)
		}
	}
}

// TASK-0105 H1 follow-up: a source cancel without a journal leaves a
// tombstone; a stale TransferOut or PrepareTransferIn of that transfer is
// refused and nothing is fenced or claimed.
func TestTransferTombstoneRefusesStaleCommands(t *testing.T) {
	f := newFixture(t)
	f.tree(t)
	ctx := context.Background()
	o, err := f.src.svc.CancelSource(ctx, f.serverID, f.transferID)
	if err != nil || o.GetState() != daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN {
		t.Fatal(o, err)
	}
	if _, err = f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, false), f.limit); runtime.Code(err) != "conflict" {
		t.Fatal("stale TransferOut:", err)
	}
	if f.src.svc.Fenced(ctx, f.serverID) || f.peer.requests != 0 {
		t.Fatal("a canceled transfer fenced or streamed")
	}
	must(t, f.dst.svc.Tombstone(ctx, f.transferID, f.serverID))
	if _, err = f.claim(t, f.prepare(1, 10, false)); runtime.Code(err) != "conflict" {
		t.Fatal("stale claim:", err)
	}
	if exists, _ := (storage{f.dst}).Exists(f.serverID); exists {
		t.Fatal("a canceled transfer provisioned a data directory")
	}
}

// D47(3), S-06: the repository section is funded on its own: a reservation
// against the repository budget and the backups filesystem, never the data
// one, that the staging writes draw on, held through the publication and
// released on every end; the published tree is bound to its quota before
// restic check. A refused reservation is 507 and leaves nothing behind; a
// failure after the publication releases the funding and removes the
// repository.
func TestTransferRepositorySectionFunding(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.tree(t)
	f.repository(t, 2<<20)
	p := f.prepare(1, 600000, true)
	p.ExpectedRepositoryBytes = 3 << 20
	wait, err := f.claim(t, p)
	must(t, err)
	out, err := f.src.svc.Out(ctx, command("transfer-out", time.Hour), f.out(1, f.peer.spki, true), f.limit)
	must(t, err)
	must(t, (<-wait).err)
	size := int64(out.GetRepositoryBytes()) //nolint:gosec // small fixture
	if len(f.dst.repoFunded) != 1 || f.dst.repoFunded[0] < size || f.dst.repoFunded[0] > f.dst.maxRepo {
		t.Fatalf("repository funding %v for %d bytes", f.dst.repoFunded, size)
	}
	if f.dst.repoReleased != 1 || f.dst.repoHeld() != 0 || f.dst.held() != 0 {
		t.Fatalf("funding held: %d released, %d repository and %d data bytes", f.dst.repoReleased, f.dst.repoHeld(), f.dst.held())
	}
	if f.dst.repoLeft[0] > f.dst.repoFunded[0]-size {
		t.Fatalf("staging writes did not draw on the funding: %d of %d left", f.dst.repoLeft[0], f.dst.repoFunded[0])
	}
	j, err := f.dst.db.Transfer(ctx, f.serverID)
	must(t, err)
	if len(f.dst.binds) != 1 || f.dst.binds[0] != fmt.Sprintf("%s:%d", f.repoID, repositoryQuota(j.AdmittedRepositoryBytes)) || len(f.dst.checks) != 1 {
		t.Fatalf("bind %v, check %v", f.dst.binds, f.dst.checks)
	}

	// A refused reservation: 507, no repository, no funding, no staging.
	for _, tc := range []struct {
		refusal error
		code    string
	}{
		{runtime.Failure("backup_storage_limit"), "transfer_target_insufficient"},
		{errors.New("backups filesystem unreadable"), "storage_failed"},
	} {
		g := newFixture(t)
		g.tree(t)
		g.repository(t, 4096)
		g.dst.repoReserveFn = func(int64) error { return tc.refusal }
		wait, err = g.claim(t, g.prepare(1, 600000, true))
		must(t, err)
		if _, err = g.src.svc.Out(ctx, command("transfer-out", time.Hour), g.out(1, g.peer.spki, true), g.limit); codeOf(err) != tc.code {
			t.Fatalf("%v: %v", tc.refusal, err)
		}
		if got := <-wait; codeOf(got.err) != tc.code {
			t.Fatal(got.err)
		}
		if entries, _ := os.ReadDir(repositories{g.dst}.path(g.repoID)); len(entries) != 0 || g.dst.repoHeld() != 0 || g.dst.held() != 0 || len(g.dst.binds) != 0 {
			t.Fatalf("refused section left %v, %d repository bytes, binds %v", entries, g.dst.repoHeld(), g.dst.binds)
		}
		if j, _ := g.dst.db.Transfer(ctx, g.serverID); j == nil || j.Phase != store.TransferFailed || j.FailureCode != tc.code || j.RepositoryStage.Name != "" || j.Stage.Name != "" {
			t.Fatalf("journal %+v", j)
		}
	}

	// A failure after the publication: funding released, repository gone.
	h := newFixture(t)
	h.tree(t)
	h.repository(t, 4096)
	h.dst.checkFn = func(string, secret.Secret) error { return runtime.Failure("backup_failed") }
	wait, err = h.claim(t, h.prepare(1, 600000, true))
	must(t, err)
	if _, err = h.src.svc.Out(ctx, command("transfer-out", time.Hour), h.out(1, h.peer.spki, true), h.limit); codeOf(err) != "transfer_verification_failed" {
		t.Fatal(err)
	}
	<-wait
	if h.dst.repoReleased != 1 || h.dst.repoHeld() != 0 || h.dst.held() != 0 {
		t.Fatalf("funding held after the failure: %d released, %d bytes", h.dst.repoReleased, h.dst.repoHeld())
	}
	if exists, _ := (repositories{h.dst}).Exists(h.repoID); exists {
		t.Fatal("failed repository kept")
	}
}
