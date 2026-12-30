package servers_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// tw is the SPEC-0011 transfer test world (TASK-0105): a source and a
// target node with allocations, a ready server on the source, and helpers
// that drive the engine synchronously (Advance) and answer as either node
// (NodeLink Process, bound to that node's identity).
type tw struct {
	t        *testing.T
	p        *paneltest.Panel
	admin    string
	root     paneltest.User
	src, dst *paneltest.Daemon
	owner    paneltest.User
	srv      string
	srcAlloc string
}

var (
	pinA = bytes.Repeat([]byte{0xa1}, 32)
	pinB = bytes.Repeat([]byte{0xb2}, 32)
)

func newTW(t *testing.T) *tw {
	t.Helper()
	return newTWWith(t, paneltest.Options{})
}

// newTWWith is newTW with panel options (a guarded registry, FT-R2).
func newTWWith(t *testing.T, o paneltest.Options) *tw {
	t.Helper()
	p := paneltest.New(t, o)
	root := p.CreateUser("root", true)
	w := &tw{t: t, p: p, root: root, admin: p.Login(root)}
	w.src = p.EnrollNode("source")
	w.dst = p.EnrollNode("target")
	w.dst.SPKI = pinA
	w.src.SPKI = pinB
	w.src.MustHello(t)
	w.dst.MustHello(t)
	w.owner = p.CreateUser("owner", false)
	w.allocs(w.src.NodeID, "25565", "25566")
	w.allocs(w.dst.NodeID, "30000", "30001", "30002")
	w.srcAlloc = w.allocID(w.src.NodeID, 25565)
	w.srv = w.server(w.src.NodeID, w.srcAlloc)
	return w
}

func (w *tw) allocs(node string, ports ...string) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + node + "/allocations", Cookie: w.admin,
		Body: map[string]any{"ip": "203.0.113.5", "ports": ports, "alias": nil}})
	if res.Status != http.StatusCreated {
		w.t.Fatalf("allocations: %d %s", res.Status, res.Body)
	}
}

func (w *tw) allocID(node string, port int) string {
	w.t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT id FROM infra.allocations WHERE node_id=$1 AND port=$2`, node, port).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// server creates a ready, offline server on node with primary alloc.
func (w *tw) server(node, alloc string) string {
	w.t.Helper()
	body := map[string]any{"name": "s", "node_id": node, "egg": "halvo-test-server", "owner_id": w.owner.ID,
		"limits": limits(512, 50, 1024)}
	if alloc != "" {
		body["allocations"] = map[string]any{"primary_id": alloc, "additional_ids": []string{}}
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.admin, Body: body})
	if res.Status != http.StatusCreated {
		w.t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	id := serverID(w.t, res)
	w.exec(`UPDATE servers.servers SET provisioning='ready', runtime_state='offline' WHERE id=$1`, id)
	return id
}

func (w *tw) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *tw) str(sql string, args ...any) string {
	w.t.Helper()
	var s *string
	if err := w.p.Pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	if s == nil {
		return ""
	}
	return *s
}

func (w *tw) n(sql string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *tw) start(serverID string, body map[string]any) paneltest.Response {
	if body == nil {
		body = map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}}
	}
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + serverID + "/transfer", Cookie: w.admin, Body: body})
}

// mustStart starts a transfer of the world's server and returns its ID.
func (w *tw) mustStart() string {
	w.t.Helper()
	res := w.start(w.srv, nil)
	if res.Status != http.StatusAccepted {
		w.t.Fatalf("start: %d %s\n%s", res.Status, res.Body, w.p.Logs.String())
	}
	var t struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	res.JSON(w.t, &t)
	if t.State != servers.TransferPending {
		w.t.Fatalf("state %s", t.State)
	}
	return t.ID
}

func (w *tw) advance(id string) {
	w.t.Helper()
	if err := w.p.App.Servers.Advance(context.Background(), id); err != nil {
		w.t.Fatalf("advance: %v", err)
	}
}

func (w *tw) state(id string) string {
	return w.str(`SELECT state FROM servers.transfers WHERE id=$1`, id)
}

func (w *tw) wantState(what, id, want string) {
	w.t.Helper()
	if got := w.state(id); got != want {
		w.t.Fatalf("%s: state %s, want %s (error %s)", what, got, want, w.str(`SELECT error_code FROM servers.transfers WHERE id=$1`, id))
	}
}

// cmd is the transfer's current command of a column.
func (w *tw) cmd(id, column string) string {
	w.t.Helper()
	c := w.str(`SELECT `+column+` FROM servers.transfers WHERE id=$1`, id)
	if c == "" {
		w.t.Fatalf("no %s", column)
	}
	return c
}

// cleanupCmd is the command of the transfer's cleanup record on node.
func (w *tw) cleanupCmd(id, node string) string {
	w.t.Helper()
	c := w.str(`SELECT command_id FROM servers.transfer_cleanups WHERE transfer_id=$1 AND node_id=$2`, id, node)
	if c == "" {
		w.t.Fatalf("no cleanup command on %s", node)
	}
	return c
}

func (w *tw) as(d *paneltest.Daemon, msg *daemonv1.ConnectRequest) error {
	_, err := w.p.App.NodeLink.Process(context.Background(), d.NodeID, int64(d.Epoch), msg) //nolint:gosec // epoch ≥ 1
	return err
}

func (w *tw) mustAs(d *paneltest.Daemon, msg *daemonv1.ConnectRequest) {
	w.t.Helper()
	if err := w.as(d, msg); err != nil {
		w.t.Fatalf("process: %v", err)
	}
}

func (w *tw) accept(d *paneltest.Daemon, cmdID string) {
	w.t.Helper()
	w.mustAs(d, paneltest.Accepted(cmdID, w.p.Clock.Now().Add(time.Hour)))
}

func (w *tw) result(d *paneltest.Daemon, cmdID, code string, mut func(*daemonv1.CommandResult)) {
	w.t.Helper()
	r := paneltest.ResultMsg(cmdID, code)
	if mut != nil {
		mut(r)
	}
	w.mustAs(d, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}})
}

func cancelState(s daemonv1.CancelTransferState) func(*daemonv1.CommandResult) {
	return func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{State: s}
	}
}

func (w *tw) progress(d *paneltest.Daemon, id string, attempt uint32, side daemonv1.TransferSide, phase daemonv1.TransferPhase) {
	w.t.Helper()
	w.mustAs(d, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_TransferProgress{TransferProgress: &daemonv1.TransferProgress{
		TransferId: id, Attempt: attempt, Side: side, Phase: phase, BytesDone: 10, BytesTotal: 100}}})
}

// toVerified drives a transfer from pending to verified (one attempt).
func (w *tw) toVerified(id string) {
	w.t.Helper()
	prep := w.cmd(id, "prepare_command_id")
	w.accept(w.dst, prep)
	w.advance(id)
	w.wantState("claimed", id, servers.TransferClaimed)
	out := w.cmd(id, "out_command_id")
	w.accept(w.src, out)
	w.progress(w.src, id, 1, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferPhase_TRANSFER_PHASE_SOURCE_STOPPED)
	w.wantState("source stopped", id, servers.TransferSourceStopped)
	w.progress(w.src, id, 1, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING)
	w.wantState("streaming", id, servers.TransferStreaming)
	w.result(w.src, out, "", func(r *daemonv1.CommandResult) {
		r.TransferOut = &daemonv1.TransferOutOutcome{Attempt: 1, DataBytes: 100, SkippedSpecialFiles: 2}
	})
	w.result(w.dst, prep, "", func(r *daemonv1.CommandResult) {
		r.PrepareTransferIn = &daemonv1.PrepareTransferInOutcome{Attempt: 1, Bytes: 100}
	})
}

func (w *tw) nodeOf(serverID string) string {
	return w.str(`SELECT node_id FROM servers.servers WHERE id=$1`, serverID)
}

// SPEC-0011 AC-03 (D1–D7, D25, D36, D42): the whole state machine of one
// transfer: the target holds under the admission, the claim before the
// source streams, the commit transaction (node switch, target holds desired,
// source allocations reserved as transfer_source), the committed result
// releasing the reservations with the source cleanup queued as a
// DeleteServer to the source, and done with the start and complete events.
// AC: SPEC-0011 AC-03
func TestTransferStateMachine(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	// D42: a single start carries no batch_id (catalog amendment 9defec8).
	ev := activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferStart, activitytest.Server(w.srv),
		activitytest.HasSubject("transfer", id), activitytest.Prop("target_node_id", w.dst.NodeID),
		activitytest.Actor(genactivity.UserActor, w.root.ID))
	if _, ok := ev.Properties["batch_id"]; ok {
		t.Fatalf("single start with batch_id: %v", ev.Properties)
	}
	// D2: one target allocation (the server has one) held for the transfer.
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND hold_state='transfer' AND hold_transfer_id=$2 AND hold_server_id=$3`, w.dst.NodeID, id, w.srv); n != 1 {
		t.Fatalf("target holds %d", n)
	}
	// The server is in the conflict state and shows transferring.
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv, Cookie: w.admin})
	var view struct {
		Server struct {
			Transferring *bool `json:"transferring"`
		} `json:"server"`
	}
	res.JSON(t, &view)
	if view.Server.Transferring == nil || !*view.Server.Transferring {
		t.Fatalf("transferring: %s", res.Body)
	}
	if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, w.cmd(id, "prepare_command_id")); got != servers.ActionTransferPrepare {
		t.Fatal(got)
	}
	if w.str(`SELECT node_id FROM servers.commands WHERE id=$1`, w.cmd(id, "prepare_command_id")) != w.dst.NodeID {
		t.Fatal("PrepareTransferIn not bound to the target (S-04)")
	}
	// D3: no TransferOut before the claim.
	w.advance(id)
	if w.str(`SELECT out_command_id FROM servers.transfers WHERE id=$1`, id) != "" {
		t.Fatal("TransferOut before the claim")
	}
	w.toVerified(id)
	w.advance(id)
	w.wantState("committing", id, servers.TransferCommitting)
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("node_id not switched at the commit")
	}
	if got := w.str(`SELECT hold_state FROM infra.allocations WHERE id=$1`, w.srcAlloc); got != "transfer_source" {
		t.Fatalf("source allocation hold %q, want transfer_source (D36)", got)
	}
	if w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND server_id=$2`, w.dst.NodeID, w.srv) != 1 {
		t.Fatal("target allocation not desired")
	}
	commit := w.cmd(id, "commit_command_id")
	if w.str(`SELECT node_id FROM servers.commands WHERE id=$1`, commit) != w.dst.NodeID {
		t.Fatal("CommitTransferIn not bound to the target")
	}
	w.result(w.dst, commit, "", func(r *daemonv1.CommandResult) {
		r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
	})
	w.advance(id)
	w.wantState("committed", id, servers.TransferCommitted)
	if got := w.str(`SELECT hold_state FROM infra.allocations WHERE id=$1`, w.srcAlloc); got != "" {
		t.Fatalf("source reservation kept after committed: %q", got)
	}
	cleanup := w.cleanupCmd(id, w.src.NodeID)
	if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, cleanup); got != servers.ActionTransferCleanup {
		t.Fatalf("source cleanup %s", got)
	}
	// D27: the source's Hello still reporting the server is classified,
	// never adopted.
	if class, err := servers.TransferClassification(context.Background(), w.p.Pool, w.src.NodeID, w.srv); err != nil || class != servers.CleanupPendingTransfer {
		t.Fatalf("classification %q %v", class, err)
	}
	if _, err := w.src.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}}, nil); err != nil {
		t.Fatal(err)
	}
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("the source's Hello adopted the server")
	}
	w.result(w.src, cleanup, "", nil)
	w.advance(id)
	w.wantState("done", id, servers.TransferDone)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferComplete, activitytest.Server(w.srv),
		activitytest.HasSubject("transfer", id), activitytest.Prop("bytes", int64(100)))
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.srv + "/transfer", Cookie: w.admin})
	var got struct {
		State               string `json:"state"`
		SkippedSpecialFiles int64  `json:"skipped_special_files"`
		FinishedAt          *string
	}
	res.JSON(t, &got)
	if res.Status != http.StatusOK || got.State != "done" || got.SkippedSpecialFiles != 2 {
		t.Fatalf("get: %d %s", res.Status, res.Body)
	}
}

// SPEC-0011 AC-03 negative S-04, D27: a node's result never moves another
// node's side of a transfer, and progress is accepted only from the side's
// node.
// AC: SPEC-0011 AC-03
func TestTransferForeignNodeResults(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	// The source answers the target's PrepareTransferIn: dropped.
	w.accept(w.src, prep)
	w.result(w.src, prep, "", nil)
	w.advance(id)
	w.wantState("foreign prepare", id, servers.TransferPending)
	if st := w.str(`SELECT status FROM servers.commands WHERE id=$1`, prep); st != servers.StatusPending {
		t.Fatalf("prepare status %s", st)
	}
	w.accept(w.dst, prep)
	w.advance(id)
	out := w.cmd(id, "out_command_id")
	// The target answers the source's TransferOut: dropped.
	w.result(w.dst, out, "transfer_target_unavailable", nil)
	w.advance(id)
	w.wantState("foreign out", id, servers.TransferClaimed)
	// Progress of the source side from the target: dropped.
	w.progress(w.dst, id, 1, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING)
	w.wantState("foreign progress", id, servers.TransferClaimed)
	// An older attempt's sample is ignored.
	w.progress(w.src, id, 7, daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING)
	w.wantState("old attempt", id, servers.TransferClaimed)
}

// SPEC-0011 AC-03 concurrency (D1, S-11): two transfers of one server at
// once start exactly one; a transfer and a create on the target racing for
// its last allocation admit exactly one.
// AC: SPEC-0011 AC-03
func TestTransferConcurrency(t *testing.T) {
	w := newTW(t)
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	codes := make([]string, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := w.start(w.srv, nil)
			statuses[i], codes[i] = res.Status, res.Code()
		}()
	}
	wg.Wait()
	ok, conflict := 0, 0
	for i := range 2 {
		switch {
		case statuses[i] == http.StatusAccepted:
			ok++
		case statuses[i] == http.StatusConflict && codes[i] == "server_transferring":
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("starts: %v %v", statuses, codes)
	}
	if w.n(`SELECT count(*) FROM servers.transfers WHERE server_id=$1`, w.srv) != 1 {
		t.Fatal("two transfers stored")
	}

	// Transfer vs. create on the target: one free target allocation left.
	w2 := newTW(t)
	w2.exec(`DELETE FROM infra.allocations WHERE node_id=$1 AND port<>30000`, w2.dst.NodeID)
	last := w2.allocID(w2.dst.NodeID, 30000)
	var create paneltest.Response
	var transfer paneltest.Response
	wg.Add(2)
	go func() {
		defer wg.Done()
		create = w2.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w2.admin,
			Body: map[string]any{"name": "c", "node_id": w2.dst.NodeID, "egg": "halvo-test-server", "owner_id": w2.owner.ID,
				"limits": limits(512, 50, 1024), "allocations": map[string]any{"primary_id": last, "additional_ids": []string{}}}})
	}()
	go func() {
		defer wg.Done()
		transfer = w2.start(w2.srv, map[string]any{"target_node_id": w2.dst.NodeID, "allocations": map[string]any{"primary_id": last, "additional_ids": []string{}}})
	}()
	wg.Wait()
	won := 0
	if create.Status == http.StatusCreated {
		won++
	}
	if transfer.Status == http.StatusAccepted {
		won++
	}
	if won != 1 || (create.Status != http.StatusCreated && create.Code() != "allocation_in_use") ||
		(transfer.Status != http.StatusAccepted && transfer.Code() != "allocation_in_use") {
		t.Fatalf("create %d %s, transfer %d %s", create.Status, create.Body, transfer.Status, transfer.Body)
	}
}

// SPEC-0011 AC-03 (D9, D35(6)): cancel before committing purges both sides
// and releases the target holds; at or after committing it is 409
// transfer_committing and never a success.
// AC: SPEC-0011 AC-03
func TestTransferCancel(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.accept(w.dst, w.cmd(id, "prepare_command_id"))
	w.advance(id)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel", res, http.StatusAccepted, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferCancel, activitytest.Server(w.srv), activitytest.HasSubject("transfer", id))
	w.wantState("canceling", id, servers.TransferCanceling)
	w.advance(id)
	tgt, src := w.cleanupCmd(id, w.dst.NodeID), w.cleanupCmd(id, w.src.NodeID)
	for _, c := range []string{tgt, src} {
		if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, c); got != servers.ActionTransferCancel {
			t.Fatalf("cancel command %s", got)
		}
	}
	w.result(w.dst, tgt, "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.advance(id)
	w.wantState("waits for the source", id, servers.TransferCanceling)
	w.result(w.src, src, "", func(r *daemonv1.CommandResult) {
		r.CancelTransfer = &daemonv1.CancelTransferOutcome{FenceReleased: true}
	})
	w.advance(id)
	w.wantState("canceled", id, servers.TransferCanceled)
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE hold_transfer_id=$1`, id); n != 0 {
		t.Fatalf("%d target holds left", n)
	}
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("server moved by a cancel")
	}
	// The server left the conflict state.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel without transfer", res, http.StatusNotFound, "not_found")

	// At committing: 409 transfer_committing.
	id = w.mustStart()
	w.toVerified(id)
	w.advance(id)
	w.wantState("committing", id, servers.TransferCommitting)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel at committing", res, http.StatusConflict, "transfer_committing")
	w.wantState("still committing", id, servers.TransferCommitting)
}

// SPEC-0011 AC-03 (D10, D30, D40): a failed attempt retries with backoff,
// a fresh token and the target's fresh pin; transfer_target_insufficient
// fails without retry and runs the cancel cleanup.
// AC: SPEC-0011 AC-03
func TestTransferRetryAndInsufficient(t *testing.T) {
	w := newTW(t)
	stream := w.src.Connect(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	jti := w.str(`SELECT token_jti FROM servers.transfers WHERE id=$1`, id)
	w.accept(w.dst, prep)
	w.advance(id)
	out := w.cmd(id, "out_command_id")
	// The delivered TransferOut pins the target's current key (D40).
	msg := w.deliver(stream, out)
	if !bytes.Equal(msg.GetTransferOut().GetTargetSpkiSha256(), pinA) || msg.GetTransferOut().GetToken() == "" || msg.GetTransferOut().GetAttempt() != 1 {
		t.Fatalf("TransferOut %v", msg.GetTransferOut().GetTargetSpkiSha256())
	}
	// The certificate rotates; the stale pin fails the attempt.
	w.dst.SPKI = pinB
	w.dst.MustHello(t)
	w.result(w.src, out, "transfer_target_unavailable", nil)
	w.advance(id)
	w.wantState("retry pending", id, servers.TransferPending)
	if w.str(`SELECT prepare_command_id FROM servers.transfers WHERE id=$1`, id) != "" {
		t.Fatal("retried before the backoff")
	}
	w.p.Clock.Advance(31 * time.Second)
	w.advance(id)
	if got := w.n(`SELECT attempt FROM servers.transfers WHERE id=$1`, id); got != 2 {
		t.Fatalf("attempt %d", got)
	}
	if w.str(`SELECT token_jti FROM servers.transfers WHERE id=$1`, id) == jti {
		t.Fatal("retry reused the token")
	}
	prep2 := w.cmd(id, "prepare_command_id")
	// A late result of the first attempt changes nothing (fencing).
	w.result(w.dst, prep, "", nil)
	w.advance(id)
	w.wantState("late result", id, servers.TransferPending)
	w.accept(w.dst, prep2)
	w.advance(id)
	out2 := w.cmd(id, "out_command_id")
	msg = w.deliver(stream, out2)
	if !bytes.Equal(msg.GetTransferOut().GetTargetSpkiSha256(), pinB) || msg.GetTransferOut().GetAttempt() != 2 {
		t.Fatal("the retry does not use the fresh pin")
	}
	// D30: no retry after transfer_target_insufficient.
	w.result(w.dst, prep2, "transfer_target_insufficient", nil)
	w.advance(id)
	w.wantState("failing", id, servers.TransferCanceling)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING))
	w.result(w.src, w.cleanupCmd(id, w.src.NodeID), "", nil)
	w.advance(id)
	w.wantState("failed", id, servers.TransferFailed)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferFail, activitytest.Server(w.srv),
		activitytest.HasSubject("transfer", id), activitytest.Prop("error_code", "transfer_target_insufficient"), activitytest.Prop("commit_failed", false))
	if n := w.n(`SELECT count(*) FROM infra.allocations WHERE hold_transfer_id=$1`, id); n != 0 {
		t.Fatalf("%d holds after failed", n)
	}
}

// SPEC-0011 D3, D30 (TASK-0110 E2E): the first attempt's PrepareTransferIn
// admits the server's last measured disk usage (bytes_total is still 0), so
// a non-empty server is never claimed with expected_bytes 0.
func TestTransferPrepareExpectedBytes(t *testing.T) {
	w := newTW(t)
	w.exec(`INSERT INTO servers.resource_samples (server_id, sampled_at, sample) VALUES ($1, now(), $2)`, w.srv, `{"disk_used_bytes": 314572800}`)
	stream := w.dst.Connect(t)
	id := w.mustStart()
	if got := w.deliver(stream, w.cmd(id, "prepare_command_id")).GetPrepareTransferIn().GetExpectedBytes(); got != 300<<20 {
		t.Fatalf("expected_bytes %d, want the measured 300 MiB", got)
	}
}

// deliver runs the command's delivery and returns what the node received.
func (w *tw) deliver(s *paneltest.Stream, cmdID string) *daemonv1.Command {
	w.t.Helper()
	// The panel may not have registered the stream yet, and then sends nothing.
	paneltest.Eventually(w.t, 10*time.Second, "the delivery", func() bool {
		if _, err := w.p.App.Servers.Deliver(context.Background(), cmdID); err != nil {
			w.t.Fatal(err)
		}
		return w.str(`SELECT status FROM servers.commands WHERE id=$1`, cmdID) == servers.StatusSent
	})
	for {
		m, err := s.Next(w.t)
		if err != nil {
			w.t.Fatal(err)
		}
		if c := m.GetCommand(); c != nil && c.GetCommandId() == cmdID {
			return c
		}
	}
}

// SPEC-0011 AC-03 (D24, D36, D37): a terminal commit failure is
// commit_failed; meanwhile the source allocation stays reserved
// (transfer_source) and cannot go to another server; a revert asks the
// online target first and only after its answer moves the server back.
// AC: SPEC-0011 AC-03
func TestTransferCommitFailedAndRevert(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	w.toVerified(id)
	shown := configGeneration(t, w.p, w.srv)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
	w.advance(id)
	w.wantState("commit_failed", id, servers.TransferCommitFailed)
	// The node and the allocations changed: forms of before are outdated.
	if got := configGeneration(t, w.p, w.srv); got != shown+1 {
		t.Errorf("shown generation %d after the move, want %d", got, shown+1)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferFail, activitytest.HasSubject("transfer", id), activitytest.Prop("commit_failed", true))
	// D36: the source's primary allocation cannot be assigned meanwhile.
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: w.admin,
		Body: map[string]any{"name": "x", "node_id": w.src.NodeID, "egg": "halvo-test-server", "owner_id": w.owner.ID,
			"limits": limits(512, 50, 1024), "allocations": map[string]any{"primary_id": w.srcAlloc, "additional_ids": []string{}}}})
	wantStatus(t, "reuse during commit_failed", res, http.StatusConflict, "allocation_in_use")
	// Cancel is no longer possible; revert is.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/cancel", Cookie: w.admin})
	wantStatus(t, "cancel in commit_failed", res, http.StatusConflict, "transfer_committing")
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.wantState("reverting waits for the target", id, servers.TransferReverting)
	if w.nodeOf(w.srv) != w.dst.NodeID {
		t.Fatal("reverted before the target answered (D37)")
	}
	gen := w.n(`SELECT generation FROM servers.servers WHERE id=$1`, w.srv)
	w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	w.advance(id)
	w.sourceReleased(id)
	w.wantState("reverted", id, servers.TransferReverted)
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("not reverted to the source")
	}
	// SPEC-0017 D2: the crash defaults of the source may have changed.
	if got := w.n(`SELECT generation FROM servers.servers WHERE id=$1`, w.srv); got <= gen {
		t.Errorf("generation %d after %d: the source starts the server with its old spec", got, gen)
	}
	if got := configGeneration(t, w.p, w.srv); got != shown+2 {
		t.Errorf("shown generation %d after the revert, want %d", got, shown+2)
	}
	if w.str(`SELECT server_id FROM infra.allocations WHERE id=$1`, w.srcAlloc) != w.srv || w.str(`SELECT primary_allocation_id FROM servers.servers WHERE id=$1`, w.srv) != w.srcAlloc {
		t.Fatal("source allocation not restored as desired primary")
	}
	if w.n(`SELECT count(*) FROM infra.allocations WHERE node_id=$1 AND (server_id=$2 OR hold_server_id=$2)`, w.dst.NodeID, w.srv) != 0 {
		t.Fatal("target allocations kept")
	}
	if w.str(`SELECT target_cancel_state FROM servers.transfers WHERE id=$1`, id) != "published" {
		t.Fatal("target state not recorded")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerTransferRevert, activitytest.HasSubject("transfer", id),
		activitytest.Prop("target_state", "online"), activitytest.Actor(genactivity.UserActor, w.root.ID))
	// The source releases its fence.
	if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, w.cleanupCmd(id, w.src.NodeID)); got != servers.ActionTransferCancel {
		t.Fatal(got)
	}
}

// SPEC-0011 AC-03 (D37 (a)): a revert with an offline target runs under
// the target's deletion record (reverted_transfer_cleanup); the target's
// later Hello with a published server is never adopted and gets a
// CancelTransfer again until it confirms.
// AC: SPEC-0011 AC-03
func TestTransferRevertOfflineTarget(t *testing.T) {
	w := newTW(t)
	// TASK-0107 review M3-B: a taken node-local repository; the daemon
	// removes it from the target on the CancelTransfer of the cleanup.
	repo := "brp_01m834d12we2e8b2v8d8353hcz"
	w.exec(`INSERT INTO backups.targets (id, name, kind, created_at) VALUES ('bkt_01m834d12we2e8b2v8d8353hcz', 'local', 'node_local', now())`)
	w.exec(`INSERT INTO backups.repositories (id, server_id, origin_server_id, origin_server_name, target_id, node_id, path, server_key,
		credential_user, credential_password, state, bound_bytes, created_at)
		VALUES ($1, $2, $2, 's', 'bkt_01m834d12we2e8b2v8d8353hcz', $3, $1, '\x00', $1, '\x00', 'ready', 1073741824, now())`, repo, w.srv, w.src.NodeID)
	res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "take_node_local_repository": true})
	wantStatus(t, "start with the repository", res, http.StatusAccepted, "")
	id := w.str(`SELECT id FROM servers.transfers WHERE server_id=$1`, w.srv)
	if w.n(`SELECT count(*) FROM servers.transfers WHERE id=$1 AND take_node_local_repository`, id) != 1 {
		t.Fatal("repository not taken")
	}
	w.toVerified(id)
	w.advance(id)
	if w.str(`SELECT node_id FROM backups.repositories WHERE id=$1`, repo) != w.dst.NodeID {
		t.Fatal("repository not rebound to the target at the commit (D26)")
	}
	w.result(w.dst, w.cmd(id, "commit_command_id"), "internal", nil)
	w.advance(id)
	w.wantState("commit_failed", id, servers.TransferCommitFailed)
	// The target goes offline: only the source keeps sending Hello.
	w.p.Clock.Advance(10 * time.Minute)
	w.src.MustHello(t)
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin})
	wantStatus(t, "revert", res, http.StatusAccepted, "")
	w.advance(id)
	w.sourceReleased(id)
	w.wantState("reverted under the record", id, servers.TransferReverted)
	if w.nodeOf(w.srv) != w.src.NodeID {
		t.Fatal("not on the source")
	}
	if w.str(`SELECT node_id FROM backups.repositories WHERE id=$1`, repo) != w.src.NodeID {
		t.Fatal("repository not bound back to the source")
	}
	first := w.cleanupCmd(id, w.dst.NodeID)
	if got := w.str(`SELECT action FROM servers.commands WHERE id=$1`, first); got != servers.ActionTransferCancel ||
		w.str(`SELECT node_id FROM servers.commands WHERE id=$1`, first) != w.dst.NodeID {
		t.Fatalf("target cleanup %s", got)
	}
	if class, _ := servers.TransferClassification(context.Background(), w.p.Pool, w.dst.NodeID, w.srv); class != servers.CleanupRevertedTransfer {
		t.Fatalf("classification %q", class)
	}
	// The target reconnects reporting the published server: not adopted.
	w.exec(`UPDATE servers.commands SET status='expired', error_code='command_expired' WHERE id=$1`, first)
	if _, err := w.dst.Hello([]*daemonv1.ServerObservation{{ServerId: w.srv, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}, nil); err != nil {
		t.Fatal(err)
	}
	if w.nodeOf(w.srv) != w.src.NodeID || w.str(`SELECT runtime_state FROM servers.servers WHERE id=$1`, w.srv) == "running" {
		t.Fatal("target report adopted")
	}
	again := w.cleanupCmd(id, w.dst.NodeID)
	if again == first {
		t.Fatal("no new CancelTransfer from the target's Hello")
	}
	w.result(w.dst, again, "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
	if class, _ := servers.TransferClassification(context.Background(), w.p.Pool, w.dst.NodeID, w.srv); class != "" {
		t.Fatalf("still classified %q after the cleanup", class)
	}
}

// SPEC-0011 AC-03 (D6, D35(2)): a result lost on the stream is settled
// from the node's Hello (CommandStatus).
// AC: SPEC-0011 AC-03
func TestTransferLostResultFromHello(t *testing.T) {
	w := newTW(t)
	id := w.mustStart()
	prep := w.cmd(id, "prepare_command_id")
	w.accept(w.dst, prep)
	w.advance(id)
	out := w.cmd(id, "out_command_id")
	w.result(w.src, out, "", nil)
	if _, err := w.dst.Hello(nil, []*daemonv1.CommandStatus{{CommandId: prep, Result: paneltest.ResultMsg(prep, ""),
		ExecutionDeadline: timestamppb.New(w.p.Clock.Now().Add(time.Hour))}}); err != nil {
		t.Fatal(err)
	}
	w.advance(id)
	w.wantState("settled from Hello", id, servers.TransferCommitting)
}

// SPEC-0011 AC-03 (D12, D35(8), D41(5)): a batch creates one pending
// transfer per server, at most transfers.concurrency streams per node run,
// and a batch cancel cancels every transfer before committing.
// AC: SPEC-0011 AC-03
func TestTransferBatch(t *testing.T) {
	w := newTW(t)
	w.allocs(w.src.NodeID, "25570", "25571")
	second := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25570))
	third := w.server(w.src.NodeID, w.allocID(w.src.NodeID, 25571))
	w.exec(`INSERT INTO platform.settings (key, value, updated_at) VALUES ('transfers.concurrency', '1', now())
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`)
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin,
		Body: map[string]any{"server_ids": []string{w.srv, second, third}, "target_node_id": w.dst.NodeID,
			"allocation_strategy": map[string]any{"auto": autoAny()}}})
	if res.Status != http.StatusAccepted {
		t.Fatalf("batch: %d %s\n%s", res.Status, res.Body, w.p.Logs.String())
	}
	var b struct {
		ID      string `json:"id"`
		Summary struct {
			Total, Pending int
		} `json:"summary"`
		Transfers []struct {
			TransferID string `json:"transfer_id"`
		} `json:"transfers"`
	}
	res.JSON(t, &b)
	if b.Summary.Total != 3 || len(b.Transfers) != 3 {
		t.Fatalf("batch %s", res.Body)
	}
	if n := w.n(`SELECT count(*) FROM servers.transfers WHERE batch_id=$1 AND prepare_command_id IS NOT NULL`, b.ID); n != 1 {
		t.Fatalf("%d streams with concurrency 1", n)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminServerTransferStart, activitytest.Prop("batch_id", b.ID)); n != 3 {
		t.Fatalf("%d start events", n)
	}
	// A second batch with a server of the first is 409 transfer_exists.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batch", Cookie: w.admin,
		Body: map[string]any{"server_ids": []string{w.srv}, "target_node_id": w.dst.NodeID,
			"allocation_strategy": map[string]any{"auto": autoAny()}}})
	wantStatus(t, "batch again", res, http.StatusConflict, "transfer_exists")
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/transfers/batches/" + b.ID + "/cancel", Cookie: w.admin})
	wantStatus(t, "batch cancel", res, http.StatusAccepted, "")
	if n := w.n(`SELECT count(*) FROM servers.transfers WHERE batch_id=$1 AND state='canceling'`, b.ID); n != 3 {
		t.Fatalf("%d canceling", n)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/transfers?batch_id=" + b.ID + "&state=active", Cookie: w.admin})
	var list struct {
		Data []map[string]any `json:"data"`
	}
	res.JSON(t, &list)
	if res.Status != http.StatusOK || len(list.Data) != 3 {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
}

// SPEC-0011 AC-03 (D2, D40): the target must be online with a reported
// pin; the same node is refused.
// AC: SPEC-0011 AC-03
func TestTransferTargetChecks(t *testing.T) {
	w := newTW(t)
	res := w.start(w.srv, map[string]any{"target_node_id": w.src.NodeID, "allocations": map[string]any{"auto": autoAny()}})
	wantStatus(t, "same node", res, http.StatusUnprocessableEntity, "validation_failed")
	w.dst.SPKI = nil
	w.dst.MustHello(t)
	res = w.start(w.srv, nil)
	wantStatus(t, "no pin", res, http.StatusServiceUnavailable, "transfer_target_unavailable")
	if w.n(`SELECT count(*) FROM servers.transfers`) != 0 {
		t.Fatal("a refused start stored a transfer")
	}
}

// autoAny is an AutoAllocationRequest without bounds and without count.
func autoAny() map[string]any {
	return map[string]any{"ip": nil, "port_start": nil, "port_end": nil, "dedicated_ip": false}
}

// An accepted resource update whose result is still missing survives a
// transfer: at the commit and at the revert the server keeps the generation
// that the update started from, and the node gets the spec afterwards. The ports
// that change after it do not cost the update either.
//
// Task: TASK-0535 AC-02, TASK-0719 AC-01
func TestTransferKeepsAnOpenUpdate(t *testing.T) {
	t.Parallel()
	for _, revert := range []bool{false, true} {
		t.Run(fmt.Sprintf("revert %v", revert), func(t *testing.T) {
			t.Parallel()
			w := newTW(t)
			w.exec(`UPDATE servers.servers SET runtime_state = 'running', observed_generation = generation WHERE id = $1`, w.srv)
			gen, shown := w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv), configGeneration(t, w.p, w.srv)
			res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.srv + "/resources", Cookie: w.admin, Body: map[string]any{
				"expected_generation": shown, "limits": limits(600, 50, 1024), "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false}})
			wantStatus(t, "update", res, http.StatusAccepted, "")
			cmd := commandID(t, res)
			w.mustAs(w.src, paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second)))
			w.p.Clock.Advance(2 * time.Minute)
			if err := w.p.App.Servers.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.exec(`UPDATE infra.nodes SET last_seen_at = $1`, w.p.Clock.Now())
			id, node, moves := w.mustStart(), w.dst.NodeID, int64(1)
			w.toVerified(id)
			w.advance(id)
			if revert {
				node, moves = w.src.NodeID, 2
				w.result(w.dst, w.cmd(id, "commit_command_id"), "not_found", nil)
				w.advance(id)
				w.exec(`UPDATE servers.servers SET spec_sync_pending = false WHERE id = $1`, w.srv)
				wantStatus(t, "revert", w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.srv + "/transfer/revert", Cookie: w.admin}), http.StatusAccepted, "")
				w.advance(id)
				w.result(w.dst, w.cleanupCmd(id, w.dst.NodeID), "", cancelState(daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED))
				w.advance(id)
			}
			if n := w.n(`SELECT count(*) FROM servers.servers WHERE id = $1 AND node_id = $2 AND generation = $3 AND spec_sync_pending`, w.srv, node, gen); n != 1 {
				t.Errorf("on %s with generation %d after %d; or the node does not get the spec", w.nodeOf(w.srv), w.n(`SELECT generation FROM servers.servers WHERE id = $1`, w.srv), gen)
			}
			if got := configGeneration(t, w.p, w.srv); got != shown+moves {
				t.Errorf("shown generation %d after %d moves, want %d", got, moves, shown+moves)
			}
			// The transfer is over, so the ports can change again before the answer.
			if revert {
				w.sourceReleased(id)
			} else {
				w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
				w.advance(id)
			}
			port := w.str(`SELECT max(id) FROM infra.allocations WHERE node_id = $1 AND server_id IS NULL AND hold_state IS NULL`, node)
			wantStatus(t, "allocations", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.srv + "/allocations", Cookie: w.admin, Body: map[string]any{
				"expected_generation": configGeneration(t, w.p, w.srv), "add_ids": []string{port}, "remove_ids": []string{}, "primary_id": port}}), http.StatusOK, "")
			w.mustAs(w.src, outcome(cmd, "", nil))
			if n := w.n(`SELECT count(*) FROM servers.servers WHERE id = $1 AND memory_mib = 600 AND primary_allocation_id = $2 AND spec_sync_pending`, w.srv, port); n != 1 {
				t.Errorf("a change is lost: %d MiB", w.n(`SELECT memory_mib FROM servers.servers WHERE id = $1`, w.srv))
			}
		})
	}
}
