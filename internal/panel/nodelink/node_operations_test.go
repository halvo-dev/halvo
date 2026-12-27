package nodelink_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

const bundleText = "daemon: 1.0.0\n"

func chunkOf(command, text string) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_DiagnosticsChunk{DiagnosticsChunk: &daemonv1.DiagnosticsChunk{CommandId: command, Data: []byte(text)}}}
}

// answers are the results of a disk usage, a dry run of the image prune and a
// bundle, in the order of the operations.
func answers(at time.Time, commands [3]string) (out [3]*daemonv1.CommandResult) {
	sum := sha256.Sum256([]byte(bundleText))
	for i, id := range commands {
		out[i] = &daemonv1.CommandResult{CommandId: id, Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
	}
	out[infra.OperationDiskUsage].ReadDockerDiskUsage = &daemonv1.ReadDockerDiskUsageOutcome{ImagesTotal: 1, MeasuredAt: timestamppb.New(at)}
	out[infra.OperationImagePrune].PruneImages = &daemonv1.PruneImagesOutcome{DryRun: true, ImagesRemoved: 1, Images: []string{"a:1"}}
	out[infra.OperationDiagnostics].CollectDiagnostics = &daemonv1.CollectDiagnosticsOutcome{SizeBytes: uint64(len(bundleText)), Sha256: hex.EncodeToString(sum[:])}
	return out
}

func resultMessage(res *daemonv1.CommandResult) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}
}

type operationsWorld struct {
	t *testing.T
	p *paneltest.Panel
}

func (w *operationsWorld) connect(d *paneltest.Daemon) *paneltest.Stream {
	w.t.Helper()
	d.Contract = infra.NodeOperationsContractVersion
	d.MustHello(w.t)
	s := d.Connect(w.t)
	paneltest.Eventually(w.t, 20*time.Second, "the stream is attached", func() bool {
		return w.p.App.Registry.ConnectedEpoch(d.NodeID, epoch(d))
	})
	return s
}

// startAll starts every operation on the node and returns the command IDs the
// node got, in the order of the operations.
func (w *operationsWorld) startAll(d *paneltest.Daemon, s *paneltest.Stream) (commands [3]string) {
	w.t.Helper()
	ctx, svc := context.Background(), w.p.App.Infra
	_, err := svc.StartDiskUsage(ctx, d.NodeID)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err = svc.StartImagePrune(ctx, d.NodeID, true); err != nil {
		w.t.Fatal(err)
	}
	if _, err = svc.StartDiagnostics(ctx, d.NodeID, infra.DiagnosticsOptions{IncludeLogs: true, LogLines: 10}); err != nil {
		w.t.Fatal(err)
	}
	for i := range commands {
		msg, err := s.NextIgnoringNodeSettings(w.t)
		if err != nil || msg.GetCommand() == nil {
			w.t.Fatalf("command %d: %v %v", i, msg, err)
		}
		commands[i] = msg.GetCommand().GetCommandId()
	}
	return commands
}

func (w *operationsWorld) run(nodeID string, op infra.NodeOperation) infra.NodeRun {
	w.t.Helper()
	run, err := w.p.App.Infra.LatestRun(context.Background(), nodeID, op)
	if err != nil {
		w.t.Fatal(err)
	}
	return run
}

func (w *operationsWorld) wantAll(what, nodeID, state string) {
	w.t.Helper()
	for op := range infra.NodeOperation(3) {
		if run := w.run(nodeID, op); run.State != state {
			w.t.Errorf("%s: operation %d is %s %s, want %s", what, op, run.State, run.Error, state)
		}
	}
}

func (w *operationsWorld) send(s *paneltest.Stream, messages ...*daemonv1.ConnectRequest) {
	w.t.Helper()
	for _, m := range messages {
		if err := s.Send(m); err != nil {
			w.t.Fatal(err)
		}
	}
}

// Only the node that got the commands can end its runs, and only in the
// enrollment it got them in: not another node over its stream or its Hello,
// not a stream of the earlier enrollment, and not the node after it enrolled
// again (S-04).
//
// Task: TASK-0581 AC-01
func TestNodeOperationsAreBoundToTheNode(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &operationsWorld{t: t, p: p}
	a, b := p.EnrollNode("a"), p.EnrollNode("b")
	aLink, bLink := w.connect(a), w.connect(b)
	commands := w.startAll(a, aLink)
	res := answers(p.Clock.Now(), commands)
	all := []*daemonv1.ConnectRequest{chunkOf(commands[2], bundleText), resultMessage(res[0]), resultMessage(res[1]), resultMessage(res[2])}

	w.send(bLink, all...)
	waitForAck(t, bLink, b.Epoch)
	w.wantAll("after the other node's stream", a.NodeID, infra.RunPending)
	var entries []*daemonv1.CommandStatus
	for _, r := range res {
		entries = append(entries, &daemonv1.CommandStatus{CommandId: r.GetCommandId(), Result: r})
	}
	if _, err := b.Hello(nil, entries); err != nil {
		t.Fatal(err)
	}
	w.wantAll("after the other node's Hello", a.NodeID, infra.RunPending)
	if strings.Count(p.Logs.String(), "unknown NodeLink stream commands dropped") == 0 {
		t.Error("the foreign results were not logged")
	}

	// The node enrolls again: its earlier enrollment cannot answer any more,
	// and the new one has no runs.
	enr, err := p.App.Infra.IssueEnrollmentToken(context.Background(), a.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := p.EnrollWith(enr.Token)
	if err != nil {
		t.Fatal(err)
	}
	againLink := w.connect(again)
	for _, m := range all {
		if _, err := p.App.NodeLink.Process(context.Background(), a.NodeID, epoch(a), m); err == nil {
			t.Errorf("a message of the earlier enrollment was taken: %v", m)
		}
	}
	w.send(againLink, all...)
	waitForAck(t, againLink, again.Epoch)
	for op := range infra.NodeOperation(3) {
		if run, err := p.App.Infra.LatestRun(context.Background(), a.NodeID, op); err == nil {
			t.Errorf("the new enrollment has a run: %+v", run)
		}
	}

	// The right node in the right enrollment ends them.
	commands = w.startAll(again, againLink)
	res = answers(p.Clock.Now(), commands)
	w.send(againLink, chunkOf(commands[2], bundleText), resultMessage(res[0]), resultMessage(res[1]), resultMessage(res[2]))
	waitForAck(t, againLink, again.Epoch)
	w.wantAll("after its own answers", a.NodeID, infra.RunSucceeded)
}

// A panel that was restarted knows no run. The late answers of the node are
// dropped, over the stream and with Hello, and neither ends the stream or
// holds up what the node sends behind them. The same holds for parts of a
// bundle that are out of bounds.
//
// Task: TASK-0581 AC-01
func TestLateNodeAnswersBlockNothing(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &operationsWorld{t: t, p: p}
	d := p.EnrollNode("node")
	s := w.connect(d)
	commands := [3]string{ids.New(ids.Command), ids.New(ids.Command), ids.New(ids.Command)}
	res := answers(p.Clock.Now(), commands)
	w.send(s, chunkOf(commands[2], bundleText), resultMessage(res[0]), resultMessage(res[1]), resultMessage(res[2]),
		chunkOf("no command", "x"), chunkOf(commands[2], ""), chunkOf(commands[2], strings.Repeat("x", 300<<10)))
	waitForAck(t, s, d.Epoch)
	if logs := p.Logs.String(); !strings.Contains(logs, `"kind":"DiagnosticsChunk"`) || !strings.Contains(logs, commands[2]) {
		t.Errorf("the text of no run is not in the log:\n%s", logs)
	}

	server, _ := p.CreateServer(p.Login(p.CreateUser("root", true)), d.NodeID, p.CreateUser("owner", false).ID)
	w.send(s, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: &daemonv1.ServerStateChanged{
		ServerId: server, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, Epoch: d.Epoch, Seq: 1, OccurredAt: timestamppb.New(p.Clock.Now())}}})
	for {
		msg, err := s.NextIgnoringNodeSettings(t)
		if err != nil {
			t.Fatal(err)
		}
		if ack := msg.GetEventAck(); ack != nil {
			if ack.GetSeq() != 1 {
				t.Errorf("acknowledged up to %d", ack.GetSeq())
			}
			break
		}
	}

	entries := []*daemonv1.CommandStatus{{CommandId: commands[0], Result: res[0]}, {CommandId: commands[1], Result: res[1]}, {CommandId: commands[2], Result: res[2]}}
	if hello, err := d.Hello(nil, entries); err != nil || hello.GetAckedEventSeq() != 1 {
		t.Errorf("Hello with late answers: %v, acknowledged up to %d", err, hello.GetAckedEventSeq())
	}
}

// A stream of an earlier enrollment, or of another node, does not count.
//
// Task: TASK-0581 AC-01
func TestRegistryKnowsTheEnrollmentOfAStream(t *testing.T) {
	r := nodelink.NewMemRegistry()
	r.Attach("a", 2)
	if !r.ConnectedEpoch("a", 2) || r.ConnectedEpoch("a", 1) || r.ConnectedEpoch("a", 3) || r.ConnectedEpoch("b", 2) {
		t.Error("ConnectedEpoch answers for another enrollment or node")
	}
	r.CloseNode("a")
	if r.ConnectedEpoch("a", 2) {
		t.Error("a closed stream counts as connected")
	}
}

// The answers a node gives with its next Hello end the runs as well. The text
// of a bundle never comes with Hello, so its run fails; a command the node
// still works on stays pending.
//
// Task: TASK-0581 AC-01 AC-02
func TestNodeAnswersWithHello(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &operationsWorld{t: t, p: p}
	d := p.EnrollNode("node")
	commands := w.startAll(d, w.connect(d))
	res := answers(p.Clock.Now(), commands)
	if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: commands[0], Open: true}, {CommandId: commands[1], Result: res[1]}, {CommandId: commands[2], Result: res[2]}}); err != nil {
		t.Fatal(err)
	}
	if run := w.run(d.NodeID, infra.OperationDiskUsage); run.State != infra.RunPending {
		t.Errorf("the open command: %+v", run)
	}
	if run := w.run(d.NodeID, infra.OperationImagePrune); run.State != infra.RunSucceeded || run.ImagePrune.ImagesRemoved != 1 {
		t.Errorf("the image prune: %+v", run)
	}
	if run := w.run(d.NodeID, infra.OperationDiagnostics); run.State != infra.RunFailed || run.Error != apierrors.CommandLost || run.Diagnostics != nil {
		t.Errorf("the bundle without its text: %+v", run)
	}
	if _, err := d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: commands[0], Result: res[0]}}); err != nil {
		t.Fatal(err)
	}
	if run := w.run(d.NodeID, infra.OperationDiskUsage); run.State != infra.RunSucceeded {
		t.Errorf("the disk usage: %+v", run)
	}
}
