package infra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// runWorld is a service without a database: the runs need none.
type runWorld struct {
	*Service
	t    *testing.T
	sent []*daemonv1.Command
}

func newRunWorld(t *testing.T, clk clock.Clock) *runWorld {
	w := &runWorld{Service: &Service{clock: clk, runs: newNodeRuns(clk)}, t: t}
	w.SetNodeStreams(w)
	return w
}

func (w *runWorld) ConnectedEpoch(string, int64) bool { return true }

func (w *runWorld) SendEpoch(_ context.Context, _ string, _ int64, cmd *daemonv1.Command) error {
	w.sent = append(w.sent, cmd)
	return nil
}

// start begins a run and returns its command ID.
func (w *runWorld) start(node string, epoch int64, op NodeOperation, want NodeRun) string {
	w.t.Helper()
	now := w.clock.Now()
	want.State, want.CreatedAt = RunPending, now
	run := &nodeRun{NodeRun: want, operation: op, nodeID: node, epoch: epoch, command: fmt.Sprintf("cmd_%d", len(w.sent)), deadline: now.Add(runLifetime[op])}
	if pending, _ := w.runs.begin(run, now); pending != nil {
		w.t.Fatal("a run is pending")
	}
	if err := w.runs.deliver(w.t.Context(), run, now); err != nil {
		w.t.Fatal(err)
	}
	return run.command
}

func (w *runWorld) latest(node string, epoch int64, op NodeOperation) NodeRun {
	w.t.Helper()
	run, ok := w.runs.latest(node, epoch, op, w.clock.Now())
	if !ok {
		w.t.Fatalf("no run on %s in epoch %d", node, epoch)
	}
	return run
}

// chunks sends text in parts of size.
func (w *runWorld) chunks(node string, epoch int64, command, text string, size int) {
	for offset := 0; offset < len(text); offset += size {
		w.ApplyDiagnosticsChunk(node, epoch, &daemonv1.DiagnosticsChunk{CommandId: command, Offset: uint64(offset), Data: []byte(text[offset:min(offset+size, len(text))])})
	}
}

func succeeded(command string) *daemonv1.CommandResult {
	return &daemonv1.CommandResult{CommandId: command, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
}

func bundleResult(command, text string, redacted ...string) *daemonv1.CommandResult {
	sum := sha256.Sum256([]byte(text))
	res := succeeded(command)
	res.CollectDiagnostics = &daemonv1.CollectDiagnosticsOutcome{SizeBytes: uint64(len(text)), Sha256: hex.EncodeToString(sum[:]), Redacted: redacted}
	return res
}

// bundleOf runs a whole diagnostics run with text.
func (w *runWorld) bundleOf(node, text string) {
	command := w.start(node, 1, OperationDiagnostics, NodeRun{})
	w.chunks(node, 1, command, text, maxDiagnosticsChunk)
	w.ApplyNodeResult(node, 1, bundleResult(command, text))
}

func (w *runWorld) held() (n int) {
	w.runs.mu.Lock()
	defer w.runs.mu.Unlock()
	for _, set := range w.runs.nodes {
		for _, run := range set.all() {
			n += len(run.text) + run.size()
		}
	}
	return n
}

func usageResult(command string) *daemonv1.CommandResult {
	res := succeeded(command)
	res.ReadDockerDiskUsage = &daemonv1.ReadDockerDiskUsageOutcome{ContainersBytes: 1, ImagesTotal: 3, ImagesActive: 2, ImagesBytes: 4, BuildCacheBytes: 5,
		MeasuredAt: timestamppb.New(time.Unix(1000, 0))}
	return res
}

func pruneResult(command string, dryRun bool, images ...string) *daemonv1.CommandResult {
	res := succeeded(command)
	res.PruneImages = &daemonv1.PruneImagesOutcome{DryRun: dryRun, ImagesRemoved: uint32(len(images)), ReclaimedBytes: 7, Images: images} //nolint:gosec // small
	return res
}

var manualTime = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// A result and a text count only for a run of the node and the enrollment
// they came from. Everything else changes nothing, and the run still finishes
// with its own result afterwards (S-04).
//
// Task: TASK-0581 AC-01
func TestNodeRunsAreBoundToNodeAndEnrollment(t *testing.T) {
	const text = "== Versions ==\ndaemon: 1.0.0\n"
	w := newRunWorld(t, clock.NewManual(manualTime))
	usage := w.start("node_a", 2, OperationDiskUsage, NodeRun{})
	prune := w.start("node_a", 2, OperationImagePrune, NodeRun{DryRun: true})
	bundle := w.start("node_a", 2, OperationDiagnostics, NodeRun{})
	results := []*daemonv1.CommandResult{usageResult(usage), pruneResult(prune, true, "a:1"), bundleResult(bundle, text)}
	w.start("node_b", 2, OperationDiskUsage, NodeRun{}) // the other node has runs of its own

	for _, from := range []struct {
		node  string
		epoch int64
	}{{"node_b", 2}, {"node_a", 1}, {"node_a", 3}, {"node_c", 2}} {
		for _, res := range results {
			if w.OwnsNodeCommand(from.node, from.epoch, res.GetCommandId()) {
				t.Errorf("%s in epoch %d owns %s", from.node, from.epoch, res.GetCommandId())
			}
			w.ApplyNodeResult(from.node, from.epoch, res)
		}
		if w.ApplyDiagnosticsChunk(from.node, from.epoch, &daemonv1.DiagnosticsChunk{CommandId: bundle, Data: []byte(text)}) {
			t.Errorf("a text of %s in epoch %d was taken", from.node, from.epoch)
		}
	}
	for op := range nodeOperationCount {
		if run := w.latest("node_a", 2, op); run.State != RunPending {
			t.Errorf("operation %d: %+v after foreign results", op, run)
		}
		if _, ok := w.runs.latest("node_a", 3, op, w.clock.Now()); ok {
			t.Errorf("operation %d of an earlier enrollment is served", op)
		}
	}
	if run := w.latest("node_b", 2, OperationDiskUsage); run.State != RunPending {
		t.Errorf("the other node's run: %+v", run)
	}

	w.chunks("node_a", 2, bundle, text, 10)
	for _, res := range results {
		w.ApplyNodeResult("node_a", 2, res)
	}
	if run := w.latest("node_a", 2, OperationDiskUsage); run.State != RunSucceeded ||
		*run.DiskUsage != (DiskUsage{ContainersBytes: 1, ImagesTotal: 3, ImagesActive: 2, ImagesBytes: 4, BuildCacheBytes: 5, MeasuredAt: time.Unix(1000, 0).UTC()}) {
		t.Errorf("disk usage: %+v %+v", run, run.DiskUsage)
	}
	if run := w.latest("node_a", 2, OperationImagePrune); run.State != RunSucceeded ||
		!reflect.DeepEqual(*run.ImagePrune, ImagePrune{DryRun: true, ImagesRemoved: 1, ReclaimedBytes: 7, Images: []string{"a:1"}}) {
		t.Errorf("image prune: %+v %+v", run, run.ImagePrune)
	}
	if run := w.latest("node_a", 2, OperationDiagnostics); run.State != RunSucceeded || run.Diagnostics.Content != text {
		t.Errorf("diagnostics: %+v %+v", run, run.Diagnostics)
	}

	// The node enrolls again: its first run ends what the panel kept of the
	// earlier enrollment.
	w.start("node_a", 3, OperationDiskUsage, NodeRun{})
	if _, ok := w.runs.bundle("node_a", 3, w.clock.Now()); ok || w.held() != 0 {
		t.Errorf("%d bytes of the earlier enrollment are left", w.held())
	}
}

// An outcome that is missing, belongs to another operation or leaves its
// bounds fails the run; it is never shown as a result (S-07).
//
// Task: TASK-0581 AC-01
func TestNodeRunRefusesInvalidOutcomes(t *testing.T) {
	usage := func(change func(*daemonv1.ReadDockerDiskUsageOutcome)) *daemonv1.CommandResult {
		res := usageResult("cmd_0")
		change(res.ReadDockerDiskUsage)
		return res
	}
	prune := func(change func(*daemonv1.PruneImagesOutcome)) *daemonv1.CommandResult {
		res := pruneResult("cmd_0", false, "a:1", "b:1")
		change(res.PruneImages)
		return res
	}
	for name, c := range map[string]struct {
		op  NodeOperation
		res *daemonv1.CommandResult
	}{
		"no usage":             {OperationDiskUsage, succeeded("cmd_0")},
		"usage of a prune":     {OperationDiskUsage, pruneResult("cmd_0", false, "a:1")},
		"no measuring time":    {OperationDiskUsage, usage(func(o *daemonv1.ReadDockerDiskUsageOutcome) { o.MeasuredAt = nil })},
		"huge containers":      {OperationDiskUsage, usage(func(o *daemonv1.ReadDockerDiskUsageOutcome) { o.ContainersBytes = math.MaxUint64 })},
		"huge images":          {OperationDiskUsage, usage(func(o *daemonv1.ReadDockerDiskUsageOutcome) { o.ImagesBytes = math.MaxUint64 })},
		"huge build cache":     {OperationDiskUsage, usage(func(o *daemonv1.ReadDockerDiskUsageOutcome) { o.BuildCacheBytes = math.MaxUint64 })},
		"more active images":   {OperationDiskUsage, usage(func(o *daemonv1.ReadDockerDiskUsageOutcome) { o.ImagesActive = 4 })},
		"no prune":             {OperationImagePrune, succeeded("cmd_0")},
		"prune of a usage":     {OperationImagePrune, usageResult("cmd_0")},
		"other dry run":        {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.DryRun = true })},
		"more names":           {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.ImagesRemoved = 1 })},
		"huge reclaimed bytes": {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.ReclaimedBytes = math.MaxUint64 })},
		"empty name":           {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.Images[0] = "" })},
		"long name":            {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.Images[0] = strings.Repeat("a", maxImageNameBytes+1) })},
		"control character":    {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) { o.Images[0] = "a\x1b[2J" })},
		"101 names": {OperationImagePrune, prune(func(o *daemonv1.PruneImagesOutcome) {
			o.Images, o.ImagesRemoved = slices.Repeat([]string{"a:1"}, maxPrunedImages+1), 500
		})},
	} {
		w := newRunWorld(t, clock.NewManual(manualTime))
		w.start("node_a", 1, c.op, NodeRun{})
		w.ApplyNodeResult("node_a", 1, c.res)
		if run := w.latest("node_a", 1, c.op); run.State != RunFailed || run.Error != apierrors.CommandLost || run.DiskUsage != nil || run.ImagePrune != nil {
			t.Errorf("%s: %+v", name, run)
		}
	}

	w := newRunWorld(t, clock.NewManual(manualTime))
	w.start("node_a", 1, OperationDiskUsage, NodeRun{})
	w.ApplyNodeResult("node_a", 1, &daemonv1.CommandResult{CommandId: "cmd_0", Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: "runtime_failed"})
	if run := w.latest("node_a", 1, OperationDiskUsage); run.State != RunFailed || run.Error != apierrors.RuntimeFailed || !run.FinishedAt.Equal(manualTime) {
		t.Errorf("a failed command: %+v", run)
	}
}

// A bundle counts only when its text arrived whole and in order, within its
// bounds. Any other run fails and keeps no text.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsTextArrivesWholeOrNotAtAll(t *testing.T) {
	const text = "0123456789"
	type part struct {
		offset uint64
		data   string
	}
	whole := bundleResult("cmd_0", text, "panel_url")
	large := strings.Repeat("a", maxDiagnosticsChunk)
	many := func(n int) []string {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("name_%d", i)
		}
		return names
	}
	for name, c := range map[string]struct {
		parts []part
		res   *daemonv1.CommandResult
		ok    bool
	}{
		"in one part":     {[]part{{0, text}}, whole, true},
		"in three parts":  {[]part{{0, "0123"}, {4, "456"}, {7, "789"}}, whole, true},
		"no text":         {nil, whole, false},
		"the end missing": {[]part{{0, "0123"}, {4, "456"}}, whole, false},
		"a gap":           {[]part{{0, "0123"}, {7, "789"}}, whole, false},
		"a part twice":    {[]part{{0, "0123"}, {0, "0123"}, {4, "456789"}}, whole, false},
		"an empty part":   {[]part{{0, ""}, {0, text}}, whole, false},
		"other text":      {[]part{{0, "012345678X"}}, whole, false},
		"a large part":    {[]part{{0, large + "a"}}, bundleResult("cmd_0", large+"a"), false},
		"1 MiB":           {[]part{{0, large}, {1 << 18, large}, {2 << 18, large}, {3 << 18, large}}, bundleResult("cmd_0", strings.Repeat(large, 4)), true},
		"above 1 MiB":     {[]part{{0, large}, {1 << 18, large}, {2 << 18, large}, {3 << 18, large}, {4 << 18, "a"}}, bundleResult("cmd_0", strings.Repeat(large, 4)+"a"), false},
		"no outcome":      {[]part{{0, text}}, succeeded("cmd_0"), false},
		"not UTF-8":       {[]part{{0, "\xff"}}, bundleResult("cmd_0", "\xff"), false},
		"a value as name": {[]part{{0, text}}, bundleResult("cmd_0", text, "10.0.0.1"), false},
		"64 names":        {[]part{{0, text}}, bundleResult("cmd_0", text, many(64)...), true},
		"65 names":        {[]part{{0, text}}, bundleResult("cmd_0", text, many(65)...), false},
	} {
		w := newRunWorld(t, clock.NewManual(manualTime))
		w.start("node_a", 1, OperationDiagnostics, NodeRun{})
		for _, p := range c.parts {
			w.ApplyDiagnosticsChunk("node_a", 1, &daemonv1.DiagnosticsChunk{CommandId: "cmd_0", Offset: p.offset, Data: []byte(p.data)})
		}
		if w.held() > maxDiagnosticsBytes {
			t.Errorf("%s: %d bytes held before the result", name, w.held())
		}
		w.ApplyNodeResult("node_a", 1, c.res)
		run := w.latest("node_a", 1, OperationDiagnostics)
		_, held := w.runs.bundle("node_a", 1, manualTime)
		if c.ok != (run.State == RunSucceeded) || c.ok != held || !c.ok && (run.Error != apierrors.CommandLost || w.held() != 0) {
			t.Errorf("%s: %s %s, %d bytes held", name, run.State, run.Error, w.held())
		}
		if c.ok && (run.Diagnostics.SHA256 != c.res.GetCollectDiagnostics().GetSha256() || uint64(len(run.Diagnostics.Content)) != c.res.GetCollectDiagnostics().GetSizeBytes()) {
			t.Errorf("%s: another text was stored", name)
		}
	}
}

// The panel redacts a bundle itself before it keeps it, whatever the daemon
// did, and size and digest are those of the text it keeps (S-13).
//
// Task: TASK-0581 AC-02
func TestPanelRedactsDiagnosticsAgain(t *testing.T) {
	const kept = "daemon: 1.0.0"
	secrets := []string{"hunter2hunter2", "s3cr3t-pass", "eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJub2RlIn0.c2lnbmF0dXJlLXZhbHVl"}
	text := kept + "\npassword=" + secrets[0] + "\ndsn: postgres://halvo:" + secrets[1] + "@db/halvo\nAuthorization: Bearer " + secrets[2] + "\n"
	w := newRunWorld(t, clock.NewManual(manualTime))
	command := w.start("node_a", 1, OperationDiagnostics, NodeRun{})
	w.chunks("node_a", 1, command, text, 16)
	w.ApplyNodeResult("node_a", 1, bundleResult(command, text, "trusted_proxies", "credentials"))
	run := w.latest("node_a", 1, OperationDiagnostics)
	if run.State != RunSucceeded {
		t.Fatalf("%+v", run)
	}
	d := *run.Diagnostics
	for _, secret := range secrets {
		if strings.Contains(d.Content, secret) {
			t.Errorf("%q was kept", secret)
		}
	}
	sum := sha256.Sum256([]byte(d.Content))
	if !strings.Contains(d.Content, kept) || d.SHA256 != hex.EncodeToString(sum[:]) || !slices.Equal(d.Redacted, []string{"credentials", "trusted_proxies"}) {
		t.Errorf("%+v", d)
	}
}

// A pending run ends at its deadline, not when the node goes offline, and a
// result behind it changes nothing. The next run then starts.
//
// Task: TASK-0581 AC-01
func TestNodeRunsExpire(t *testing.T) {
	for op, lifetime := range runLifetime {
		op := NodeOperation(op)
		clk := clock.NewManual(manualTime)
		w := newRunWorld(t, clk)
		command := w.start("node_a", 1, op, NodeRun{})
		w.chunks("node_a", 1, command, "text", 4)
		clk.Advance(lifetime - time.Nanosecond)
		if run := w.latest("node_a", 1, op); run.State != RunPending {
			t.Errorf("operation %d before its deadline: %+v", op, run)
		}
		clk.Advance(time.Nanosecond)
		for _, res := range []*daemonv1.CommandResult{usageResult(command), pruneResult(command, false), bundleResult(command, "text")} {
			w.ApplyNodeResult("node_a", 1, res)
		}
		if run := w.latest("node_a", 1, op); run.State != RunFailed || run.Error != apierrors.CommandExpired || !run.FinishedAt.Equal(manualTime.Add(lifetime)) || w.held() != 0 {
			t.Errorf("operation %d after its deadline: %+v, %d bytes held", op, run, w.held())
		}
		w.start("node_a", 1, op, NodeRun{})
	}
}

// A start that fails leaves the latest run as it was, and the next one starts.
//
// Task: TASK-0581 AC-01
func TestNodeRunStartIsUndone(t *testing.T) {
	w := newRunWorld(t, clock.NewManual(manualTime))
	w.bundleOf("node_a", "text")
	before := w.latest("node_a", 1, OperationDiagnostics)
	run := &nodeRun{NodeRun: NodeRun{State: RunPending}, operation: OperationDiagnostics, nodeID: "node_a", epoch: 1, command: "cmd_x", deadline: manualTime.Add(time.Minute)}
	_, undo := w.runs.begin(run, manualTime)
	if got := w.latest("node_a", 1, OperationDiagnostics); got.State != RunPending {
		t.Errorf("while it starts: %+v", got)
	}
	undo()
	if got := w.latest("node_a", 1, OperationDiagnostics); got != before {
		t.Errorf("%+v, want %+v", got, before)
	}
	run.nodeID = "node_b"
	_, undo = w.runs.begin(run, manualTime)
	undo()
	if len(w.runs.nodes) != 1 {
		t.Errorf("runs of %d nodes are held", len(w.runs.nodes))
	}
}

// A bundle leaves the memory after its time and the text of a run that never
// ends with the run, also when nobody asks for them again.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsAreRemovedAfterAFixedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newRunWorld(t, clock.System{})
		w.bundleOf("node_a", "text")
		command := w.start("node_b", 1, OperationDiagnostics, NodeRun{})
		w.chunks("node_b", 1, command, "half", 4)
		if w.held() != 8 {
			t.Fatalf("%d bytes held", w.held())
		}
		synctest.Sleep(runLifetime[OperationDiagnostics])
		if w.held() != 4 {
			t.Errorf("%d bytes held after the deadline of the pending run", w.held())
		}
		synctest.Sleep(DiagnosticsTTL - runLifetime[OperationDiagnostics])
		if w.held() != 0 {
			t.Errorf("%d bytes held after %s", w.held(), DiagnosticsTTL)
		}
		if _, ok := w.runs.latest("node_a", 1, OperationDiagnostics, time.Now()); ok {
			t.Error("the run is still served without its bundle")
		}
	})
}

// The latest bundle stays available while a newer run is pending and after
// that one failed. A node never holds more than two texts, and all nodes
// together never more than the limit: the oldest bundles go first.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsMemoryIsBounded(t *testing.T) {
	clk := clock.NewManual(manualTime)
	w := newRunWorld(t, clk)
	if w.runs.room != 32<<20 {
		t.Errorf("room for %d bytes", w.runs.room)
	}
	const size, nodes = 1 << 10, 8
	w.runs.room = nodes * size
	full := strings.Repeat("text ", size)[:size]
	for range 3 {
		w.bundleOf("node_00", full)
	}
	command := w.start("node_00", 1, OperationDiagnostics, NodeRun{})
	w.chunks("node_00", 1, command, full, size/2)
	if w.held() != 2*size {
		t.Errorf("one node holds %d bytes", w.held())
	}
	w.ApplyDiagnosticsChunk("node_00", 1, &daemonv1.DiagnosticsChunk{CommandId: command, Data: []byte("x")})
	if d, ok := w.runs.bundle("node_00", 1, clk.Now()); !ok || d.Content != full || w.held() != size {
		t.Errorf("the earlier bundle after a failed run: %t, %d bytes held", ok, w.held())
	}

	name := func(i int) string { return fmt.Sprintf("node_%02d", i) }
	for i := 1; i <= nodes; i++ {
		clk.Advance(time.Second)
		w.bundleOf(name(i), full)
	}
	if _, ok := w.runs.bundle(name(0), 1, clk.Now()); ok || w.held() != nodes*size {
		t.Errorf("the oldest bundle is held: %t, %d bytes in total", ok, w.held())
	}
	if _, ok := w.runs.bundle(name(1), 1, clk.Now()); !ok {
		t.Error("a newer bundle was dropped")
	}

	// Texts that still arrive are never dropped for each other: when they
	// take the whole room, the run that needs more fails.
	commands := make([]string, nodes+1)
	for i := range commands {
		commands[i] = w.start(name(i), 1, OperationDiagnostics, NodeRun{})
		w.chunks(name(i), 1, commands[i], full, size/2)
	}
	if w.held() != nodes*size {
		t.Errorf("%d bytes in total", w.held())
	}
	for i := range commands {
		want := RunPending
		if i == nodes {
			want = RunFailed
		}
		if run := w.latest(name(i), 1, OperationDiagnostics); run.State != want {
			t.Errorf("%s: %s, want %s", name(i), run.State, want)
		}
	}
}
