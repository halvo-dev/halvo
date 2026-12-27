package link

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// journalBackend reports the journal like the server manager does.
type journalBackend struct {
	testBackend
	db *store.Store
}

func (b journalBackend) Reports(ctx context.Context) ([]*daemonv1.ConnectRequest, error) {
	rows, err := b.db.Commands(ctx, time.Time{}, 1000)
	var out []*daemonv1.ConnectRequest
	for _, c := range rows {
		out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: c.Result()}})
	}
	return out, err
}

// fakeOperator counts its runs; each waits for a value of release, if set.
type fakeOperator struct {
	release  chan struct{}
	err      error
	text     string
	redacted []string
	images   []string
	usage    int
	prunes   []bool
	bundles  int
}

func (f *fakeOperator) wait(ctx context.Context) error {
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return f.err
}

func (f *fakeOperator) DiskUsage(ctx context.Context) (*daemonv1.ReadDockerDiskUsageOutcome, error) {
	f.usage++
	return &daemonv1.ReadDockerDiskUsageOutcome{ImagesTotal: 3, ImagesBytes: 42}, f.wait(ctx)
}

func (f *fakeOperator) PruneImages(ctx context.Context, dryRun bool) (*daemonv1.PruneImagesOutcome, error) {
	f.prunes = append(f.prunes, dryRun)
	return &daemonv1.PruneImagesOutcome{ImagesRemoved: uint32(len(f.images)), Images: f.images}, f.wait(ctx) //nolint:gosec // a test list
}

func (f *fakeOperator) Diagnostics(ctx context.Context, _ *daemonv1.CollectDiagnostics) (string, []string, error) {
	f.bundles++
	return f.text, f.redacted, f.wait(ctx)
}

func usageCommand() *daemonv1.Command {
	return nodeCommand(&daemonv1.Command{Action: &daemonv1.Command_ReadDockerDiskUsage{ReadDockerDiskUsage: &daemonv1.ReadDockerDiskUsage{}}})
}

func pruneCommand(dryRun bool) *daemonv1.Command {
	return nodeCommand(&daemonv1.Command{Action: &daemonv1.Command_PruneImages{PruneImages: &daemonv1.PruneImages{DryRun: dryRun}}})
}

func diagnosticsCommand(logs bool, lines uint32) *daemonv1.Command {
	return nodeCommand(&daemonv1.Command{Action: &daemonv1.Command_CollectDiagnostics{CollectDiagnostics: &daemonv1.CollectDiagnostics{IncludeLogs: logs, LogLines: lines}}})
}

func nodeCommand(c *daemonv1.Command) *daemonv1.Command {
	c.CommandId, c.ExpiresAt = ids.New(ids.Command), timestamppb.New(time.Now().Add(time.Minute))
	return c
}

// nodeOpsLink is a link with node operations and a stream to its panel.
type nodeOpsLink struct {
	*linkHarness
	t    *testing.T
	op   *fakeOperator
	stop context.CancelFunc
	done chan error
	peer *peer
}

func newNodeOpsLink(t *testing.T, op *fakeOperator) *nodeOpsLink {
	t.Helper()
	l := &nodeOpsLink{linkHarness: newLinkHarness(t), t: t, op: op}
	l.client.Logger = slog.New(slog.DiscardHandler)
	l.client.Backend = journalBackend{db: l.store}
	l.client.Operations = NewNodeOperations(t.Context(), op, l.store, l.client.Logger)
	l.connect()
	return l
}

func (l *nodeOpsLink) connect() {
	ctx, cancel := context.WithCancel(l.t.Context())
	l.stop, l.done = cancel, make(chan error, 1)
	go func() { l.done <- l.client.session(ctx) }()
	l.peer = <-l.peers
	synctest.Wait() // until the session serves the stream
}

func (l *nodeOpsLink) disconnect() {
	l.stop()
	if err := <-l.done; !errors.Is(err, context.Canceled) {
		l.t.Error("session ended with", err)
	}
}

func (l *nodeOpsLink) close() {
	l.disconnect()
	l.client.Operations.Close()
	l.linkHarness.close()
}

// ask sends the command and returns what the node answered until it settled.
func (l *nodeOpsLink) ask(c *daemonv1.Command) []*daemonv1.ConnectRequest {
	l.peer.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Command{Command: c}}
	return l.answers()
}

func (l *nodeOpsLink) answers() []*daemonv1.ConnectRequest {
	synctest.Wait()
	var out []*daemonv1.ConnectRequest
	for {
		select {
		case m := <-l.peer.outgoing:
			if m.GetHeartbeat() == nil {
				out = append(out, m)
			}
		default:
			return out
		}
	}
}

// oneResult returns the only answer, the result of c.
func oneResult(t *testing.T, c *daemonv1.Command, answers []*daemonv1.ConnectRequest) *daemonv1.CommandResult {
	t.Helper()
	if len(answers) != 1 || answers[0].GetCommandResult().GetCommandId() != c.GetCommandId() {
		t.Fatalf("want one result of %s, got %v", c.GetCommandId(), answers)
	}
	return answers[0].GetCommandResult()
}

// The result of a run carries its outcome. A redelivered command gets the
// journaled result and does not run again, also after a restart of the
// daemon.
//
// Task: TASK-0581 AC-01
func TestNodeOperationsRunOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{images: []string{"ghcr.io/a:1", "sha256:0", strings.Repeat("x", 513), ""}}
		l := newNodeOpsLink(t, op)
		defer l.close()

		usage, prune, dry := usageCommand(), pruneCommand(false), pruneCommand(true)
		for range 2 {
			r := oneResult(t, usage, l.ask(usage))
			if d := r.GetReadDockerDiskUsage(); r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || d.GetImagesTotal() != 3 || d.GetImagesBytes() != 42 || !d.GetMeasuredAt().IsValid() {
				t.Fatal(r)
			}
			r = oneResult(t, prune, l.ask(prune))
			if p := r.GetPruneImages(); p == nil || p.GetDryRun() || p.GetImagesRemoved() != 4 || strings.Join(p.GetImages(), " ") != "ghcr.io/a:1 sha256:0" {
				t.Fatal(r)
			}
			if r = oneResult(t, dry, l.ask(dry)); !r.GetPruneImages().GetDryRun() {
				t.Fatal(r)
			}
		}
		if op.usage != 1 || len(op.prunes) != 2 || op.prunes[0] || !op.prunes[1] {
			t.Fatal("runs", op.usage, op.prunes)
		}

		l.client.Operations.Close()
		l.client.Operations = NewNodeOperations(t.Context(), op, l.store, l.client.Logger)
		l.disconnect()
		l.connect()
		l.answers() // the journal, reported again on the new stream
		oneResult(t, prune, l.ask(prune))
		if len(op.prunes) != 2 {
			t.Fatal("the prune ran again after a restart")
		}
	})
}

// One run of each kind at a time: a redelivery of the running command waits
// for its result, another one is refused, and another kind runs beside it.
//
// Task: TASK-0581 AC-01
func TestNodeOperationsRefuseASecondRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{release: make(chan struct{})}
		l := newNodeOpsLink(t, op)
		defer l.close()
		first, second := pruneCommand(false), pruneCommand(true)
		if got := l.ask(first); len(got) != 0 {
			t.Fatal("answered before it finished", got)
		}
		if got := l.ask(first); len(got) != 0 {
			t.Fatal("the redelivery was answered", got)
		}
		if r := oneResult(t, second, l.ask(second)); r.GetErrorCode() != "server_busy" {
			t.Fatal(r)
		}
		if got := l.ask(usageCommand()); len(got) != 0 || op.usage != 1 {
			t.Fatal("the disk usage did not run beside the prune", got)
		}
		op.release <- struct{}{}
		op.release <- struct{}{}
		if got := l.answers(); len(got) != 2 || len(op.prunes) != 1 {
			t.Fatal(got, op.prunes)
		}
		// The refused run was not journaled: it may be sent again.
		close(op.release)
		if r := oneResult(t, second, l.ask(second)); r.GetPruneImages() == nil {
			t.Fatal(r)
		}
	})
}

// Task: TASK-0581 AC-01 AC-02
func TestNodeOperationsRefuseInvalidCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{text: "x"}
		l := newNodeOpsLink(t, op)
		defer l.close()
		expired, noID, noExpiry := pruneCommand(false), pruneCommand(false), pruneCommand(false)
		expired.ExpiresAt = timestamppb.Now()
		noID.CommandId = "cmd_1"
		noExpiry.ExpiresAt = nil
		for _, tc := range []struct {
			command *daemonv1.Command
			code    string
		}{
			{expired, "command_expired"},
			{noID, "validation_failed"},
			{noExpiry, "validation_failed"},
			{diagnosticsCommand(true, 0), "validation_failed"},
			{diagnosticsCommand(true, 501), "validation_failed"},
			{diagnosticsCommand(false, 501), "validation_failed"},
		} {
			r := oneResult(t, tc.command, l.ask(tc.command))
			if r.GetErrorCode() != tc.code || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
				t.Error(tc.command, r)
			}
		}
		if len(op.prunes) != 0 || op.bundles != 0 {
			t.Fatal("an invalid command ran")
		}
		// Without node operations the commands are unknown, as before.
		l.client.Operations.Close()
		l.disconnect()
		l.client.Operations = nil
		l.connect()
		c := usageCommand()
		if r := oneResult(t, c, l.ask(c)); r.GetErrorCode() != "validation_failed" {
			t.Fatal(r)
		}
		l.client.Operations = NewNodeOperations(t.Context(), op, l.store, l.client.Logger)
	})
}

// The bundle leaves in gapless chunks ahead of its result, which names its
// size and digest. The text is in no file of the store.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsLeaveInChunksBeforeTheResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{text: strings.Repeat("bundle-marker\n", 40000), redacted: []string{"panel_url"}}
		l := newNodeOpsLink(t, op)
		defer l.close()
		c := diagnosticsCommand(true, 200)
		answers := l.ask(c)
		var text []byte
		for _, m := range answers[:len(answers)-1] {
			chunk := m.GetDiagnosticsChunk()
			if chunk.GetCommandId() != c.GetCommandId() || chunk.GetOffset() != uint64(len(text)) || len(chunk.GetData()) == 0 || len(chunk.GetData()) > 256<<10 {
				t.Fatal(chunk.GetCommandId(), chunk.GetOffset(), len(chunk.GetData()))
			}
			text = append(text, chunk.GetData()...)
		}
		r := oneResult(t, c, answers[len(answers)-1:]).GetCollectDiagnostics()
		sum := sha256.Sum256(text)
		if string(text) != op.text || r.GetSizeBytes() != uint64(len(text)) || r.GetSha256() != hex.EncodeToString(sum[:]) || strings.Join(r.GetRedacted(), " ") != "panel_url" {
			t.Fatal(len(text), r)
		}
		// Redelivered, only the result comes again.
		oneResult(t, c, l.ask(c))
		if op.bundles != 1 {
			t.Fatal("collected again")
		}
	})
}

// Task: TASK-0581 AC-02
func TestDiagnosticsAreNotStoredOnTheNode(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	o := NewNodeOperations(t.Context(), &fakeOperator{text: "bundle-marker"}, db, slog.New(slog.DiscardHandler))
	c := diagnosticsCommand(false, 0)
	if !o.submit(t.Context(), c, func(m *daemonv1.ConnectRequest) { t.Error("refused", m) }) {
		t.Fatal("not a node operation")
	}
	o.wg.Wait()
	if row, err := db.Command(t.Context(), c.GetCommandId()); err != nil || row.Result().GetCollectDiagnostics().GetSizeBytes() != 13 {
		t.Fatal(row, err)
	}
	files := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path) //nolint:gosec // a test directory
		if bytes.Contains(b, []byte("bundle-marker")) {
			t.Error("the bundle is in", path)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatal(files, err)
	}
}

// A run outlives the stream that asked for it: chunks and result leave on
// the stream of that moment.
//
// Task: TASK-0581 AC-01 AC-02
func TestNodeOperationsOutliveTheStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{text: "bundle", release: make(chan struct{})}
		l := newNodeOpsLink(t, op)
		defer l.close()
		c := diagnosticsCommand(false, 0)
		l.ask(c)
		l.disconnect()
		l.connect()
		op.release <- struct{}{}
		answers := l.answers()
		if len(answers) != 2 || string(answers[0].GetDiagnosticsChunk().GetData()) != "bundle" {
			t.Fatal(answers)
		}
		oneResult(t, c, answers[1:])

		// Finished while no stream is up: the text is lost, the result is not.
		c = diagnosticsCommand(false, 0)
		l.ask(c)
		l.disconnect()
		op.release <- struct{}{}
		synctest.Wait()
		l.connect()
		for _, m := range l.answers() {
			if m.GetDiagnosticsChunk() != nil {
				t.Fatal("a chunk of a lost text", m)
			}
		}
		oneResult(t, c, l.ask(c))
	})
}

// Task: TASK-0581 AC-01
func TestNodeOperationsFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{err: runtime.Failure("storage_failed")}
		l := newNodeOpsLink(t, op)
		defer l.close()
		c := pruneCommand(false)
		for range 2 {
			r := oneResult(t, c, l.ask(c))
			if r.GetErrorCode() != "storage_failed" || r.GetPruneImages() != nil {
				t.Fatal(r)
			}
		}
		op.err = errors.New("docker said something")
		c = usageCommand()
		if r := oneResult(t, c, l.ask(c)); r.GetErrorCode() != "runtime_failed" || r.GetReadDockerDiskUsage() != nil {
			t.Fatal(r)
		}
		// A bundle over the contract's bound never leaves the node.
		op.err, op.text = nil, strings.Repeat("x", 1<<20+1)
		c = diagnosticsCommand(false, 0)
		if r := oneResult(t, c, l.ask(c)); r.GetErrorCode() != "runtime_failed" {
			t.Fatal(r)
		}
	})
}

// The time limit ends a hanging run. A daemon that stops journals its runs as
// lost, so the panel learns it with the next Hello.
//
// Task: TASK-0581 AC-01 AC-02
func TestNodeOperationsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		op := &fakeOperator{release: make(chan struct{})}
		l := newNodeOpsLink(t, op)
		l.disconnect() // no heartbeats while the clock runs
		drop := func(*daemonv1.ConnectRequest) {}
		code := func(c *daemonv1.Command) string {
			row, err := l.store.Command(t.Context(), c.GetCommandId())
			if err != nil {
				t.Fatal(err)
			}
			return row.Result().GetErrorCode()
		}
		usage, prune, bundle := usageCommand(), pruneCommand(false), diagnosticsCommand(false, 0)
		start := time.Now()
		for _, c := range []*daemonv1.Command{usage, prune, bundle} {
			l.client.Operations.submit(t.Context(), c, drop)
		}
		l.client.Operations.wg.Wait()
		if took := time.Since(start); took != pruneTimeout || code(usage) != "runtime_failed" || code(prune) != "runtime_failed" || code(bundle) != "runtime_failed" {
			t.Fatal(took, code(usage), code(prune), code(bundle))
		}

		prune = pruneCommand(false)
		l.client.Operations.submit(t.Context(), prune, drop)
		synctest.Wait()
		l.client.Operations.Close()
		if code(prune) != "command_lost" {
			t.Fatal(code(prune))
		}
		late := usageCommand()
		var refused *daemonv1.CommandResult
		l.client.Operations.submit(t.Context(), late, func(m *daemonv1.ConnectRequest) { refused = m.GetCommandResult() })
		if refused.GetErrorCode() != "server_busy" {
			t.Fatal(refused)
		}
		l.linkHarness.close()
	})
}
