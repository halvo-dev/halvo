package server

import (
	"context"
	"errors"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"google.golang.org/protobuf/proto"
)

// Transfers is the SPEC-0011 transfer service (internal/daemon/transfer).
// The actor owns the commands, the stop, the registration of a received
// server and the deletion protocol of a canceled target; the service owns
// the transfer journal, the fences, the staging trees and the stream.
type Transfers interface {
	Claim(ctx context.Context, c *store.Command, p *daemonv1.PrepareTransferIn) error
	AwaitStream(ctx context.Context, serverID, transferID string, attempt uint32) (*daemonv1.PrepareTransferInOutcome, error)
	Commit(ctx context.Context, c *daemonv1.CommitTransferIn) (*daemonv1.CommitTransferInOutcome, []byte, error)
	Registered(ctx context.Context, serverID, transferID string) error
	Out(ctx context.Context, c *store.Command, t *daemonv1.TransferOut, limit int64) (*daemonv1.TransferOutOutcome, error)
	CancelSource(ctx context.Context, serverID, transferID string) (*daemonv1.CancelTransferOutcome, error)
	CancelState(ctx context.Context, serverID, transferID string) (daemonv1.CancelTransferState, *store.TransferJournal, error)
	MarkReverted(ctx context.Context, serverID, transferID string) error
	DeleteServer(ctx context.Context, id string) error
	Journal(ctx context.Context, id string) (*store.TransferJournal, error)
	// Tombstone and Canceled: a transfer canceled on this node is never
	// fenced or claimed again by a stale command (TASK-0105 H1 follow-up).
	Tombstone(ctx context.Context, transferID, serverID string) error
	Canceled(ctx context.Context, transferID string) bool
	Reports() []*daemonv1.ConnectRequest
}

// Transfer command actions.
const (
	actionTransferIn     = "transfer-in"
	actionTransferOut    = "transfer-out"
	actionTransferCommit = "transfer-commit"
	actionTransferCancel = "transfer-cancel"
)

// IsTransfer reports a SPEC-0011 transfer command action.
func IsTransfer(action string) bool { return strings.HasPrefix(action, "transfer-") }

// transferRefusal refuses every command but stop, kill, delete and the
// transfer commands while this node is a transfer's source: the server is
// stopped and write-fenced until DeleteServer or CancelTransfer (D29,
// D35(5)). Store errors fail closed.
func (a *actor) transferRefusal(action string) error {
	tr := a.manager.options.Transfers
	if tr == nil || IsTransfer(action) || action == "delete" || action == "stop" || action == "kill" {
		return nil
	}
	j, err := tr.Journal(a.ctx(), a.record.ID)
	if err != nil {
		return journalError{err}
	}
	if j != nil && j.Side == store.TransferSource {
		return runtime.Failure("server_transferring")
	}
	// M1: from the acceptance of TransferOut on, before its stop and its
	// journaled fence, nothing may start the server or write to it.
	if len(a.open(actionTransferOut)) > 0 {
		return runtime.Failure("server_transferring")
	}
	return nil
}

func (a *actor) acceptTransfer(req request, action string) error {
	tr := a.manager.options.Transfers
	if tr == nil {
		return reject(req, runtime.Failure("not_implemented"))
	}
	switch action {
	case actionTransferIn:
		return a.acceptTransferIn(req, tr)
	case actionTransferOut:
		return a.acceptTransferOut(req, tr)
	case actionTransferCommit:
		return a.acceptTransferCommit(req, tr)
	case actionTransferCancel:
		return a.acceptTransferCancel(req, tr)
	}
	return reject(req, runtime.Failure("validation_failed"))
}

// acceptTransferIn is the target's claim: refused (a failed result, never
// CommandAccepted) for a live registry entry (transfer_target_conflict) or
// a deletion that is not done (transfer_target_stale_data); a deletion
// tombstone allows a transfer back (D35(4)). CommandAccepted is sent only
// after the claim is journaled (D3); the command stays open until the
// attempt's stream is verified (D5).
func (a *actor) acceptTransferIn(req request, tr Transfers) error {
	p := req.command.GetPrepareTransferIn()
	if tr.Canceled(a.ctx(), p.GetTransferId()) {
		return reject(req, runtime.Failure("conflict"))
	}
	rec, err := a.manager.options.Store.Deletion(a.ctx(), a.record.ID)
	if err != nil {
		return journalError{err}
	}
	j, err := tr.Journal(a.ctx(), a.record.ID)
	if err != nil {
		return journalError{err}
	}
	ours := j != nil && j.TransferID == p.GetTransferId() && j.Side == store.TransferTarget
	switch {
	case !ours && (len(a.record.Spec) > 0 || a.record.VolumeReady || a.record.ContainerID != "" || a.record.ObservationFailed):
		return reject(req, runtime.Failure("transfer_target_conflict"))
	case rec != nil && rec.Phase != PhaseDone, len(a.open("delete")) > 0:
		return reject(req, runtime.Failure("transfer_target_stale_data"))
	}
	now := time.Now()
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: actionTransferIn, ReceivedAt: now, TransferID: p.GetTransferId(), TransferAttempt: p.GetAttempt(),
		ExecutionDeadline: now.Add(transfer.ClaimBudget + transfer.StreamBudget(saturating(p.GetExpectedBytes(), p.GetExpectedRepositoryBytes())))}
	defer a.manager.beginClaim(c.ID)()
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	if !fresh {
		req.reply <- response{message: report(c)}
		return nil
	}
	a.pending = append(a.pending, c)
	ctx := a.ctx()
	if req.ctx != nil {
		ctx = req.ctx
	}
	if err = tr.Claim(ctx, c, p); err != nil {
		if e := a.finishTransfer(c, &daemonv1.CommandResult{PrepareTransferIn: &daemonv1.PrepareTransferInOutcome{Attempt: p.GetAttempt()}}, err); e != nil {
			return e
		}
		req.reply <- response{message: report(c)}
		return nil
	}
	if rec != nil {
		// L6: only a successful claim replaces the tombstone of an earlier
		// transfer away (or a deletion).
		if err = a.manager.options.Store.ClearDeletionTombstone(a.ctx(), a.record.ID); err != nil {
			return journalError{err}
		}
		a.deleting, a.deletionChecked = false, true
	}
	req.reply <- response{message: report(c)}
	a.awaitStream(c, tr)
	return nil
}

func (a *actor) awaitStream(c *store.Command, tr Transfers) {
	id, transferID, attempt := a.record.ID, c.TransferID, c.TransferAttempt
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		o, err := tr.AwaitStream(ctx, id, transferID, attempt)
		if o == nil {
			o = &daemonv1.PrepareTransferInOutcome{Attempt: attempt}
		}
		return &daemonv1.CommandResult{PrepareTransferIn: o}, err
	})
}

// acceptTransferOut stops the server (egg stop, kill at the stop timeout)
// and then runs the stream with the write fence (D4); only a server of this
// node is transferred out (S-04).
func (a *actor) acceptTransferOut(req request, tr Transfers) error {
	t := req.command.GetTransferOut()
	if len(a.record.Spec) == 0 || (a.manager.options.Egg.Storage != nil && (!a.record.VolumeReady || !a.record.DataDir)) {
		return reject(req, runtime.Failure("not_found"))
	}
	if a.deleting {
		return reject(req, runtime.Failure("server_deleting"))
	}
	if tr.Canceled(a.ctx(), t.GetTransferId()) {
		// A stale TransferOut of a canceled transfer: refused before the
		// stop, so the server keeps running and is not fenced.
		return reject(req, runtime.Failure("conflict"))
	}
	if err := a.restoreRefusal(actionTransferOut); err != nil {
		return reject(req, err)
	}
	if a.installing() || len(a.open("backup")) > 0 || len(a.open("restore")) > 0 || len(a.open("start")) > 0 || len(a.open(actionTransferOut)) > 0 {
		return reject(req, runtime.Failure("server_busy"))
	}
	spec := a.spec
	if spec == nil {
		var err error
		if spec, err = a.record.ServerSpec(); err != nil {
			return journalError{err}
		}
	}
	limit := a.record.RestoredDiskLimit(resources.DiskLimit(spec))
	if limit == 0 {
		return reject(req, runtime.Failure("validation_failed"))
	}
	stopTimeout := time.Duration(spec.GetStopTimeoutSeconds()) * time.Second
	now := time.Now()
	// M2: the stream's own deadline follows the bytes measured after the
	// stop (data and repository, D10, set by the service); the command's
	// window is the stop plus the longest stream D10 allows.
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: actionTransferOut, ReceivedAt: now, TransferID: t.GetTransferId(), TransferAttempt: t.GetAttempt(),
		ExecutionDeadline: now.Add(stopTimeout + stopGrace + transfer.MaxStream)}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	if isUp(a.record.State) && len(a.open("stop")) == 0 {
		stop := &store.Command{ID: "internal-stop:transfer:" + a.record.ID + "-" + now.UTC().Format("20060102T150405.000000000"), ServerID: a.record.ID, Action: "stop", Phase: "accepted", ReceivedAt: now, ExecutionDeadline: now.Add(stopTimeout + stopGrace)}
		if err = a.commit([]*store.Command{stop}, nil); err != nil {
			return err
		}
		a.pending = append(a.pending, stop)
		if err = a.stop(stop, false); err != nil {
			return err
		}
	}
	copied := *c
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		if err := a.waitRestoreOffline(ctx); err != nil {
			return &daemonv1.CommandResult{TransferOut: &daemonv1.TransferOutOutcome{Attempt: t.GetAttempt()}}, err
		}
		o, err := tr.Out(ctx, &copied, t, limit)
		if o == nil {
			o = &daemonv1.TransferOutOutcome{Attempt: t.GetAttempt()}
		}
		return &daemonv1.CommandResult{TransferOut: o}, err
	})
	return nil
}

type commitValue struct {
	result *daemonv1.CommandResult
	spec   []byte
}

// acceptTransferCommit publishes the verified staging tree and registers
// the server (D6, D24), idempotent per (transfer_id, attempt).
func (a *actor) acceptTransferCommit(req request, tr Transfers) error {
	x := req.command.GetCommitTransferIn()
	now := time.Now()
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: actionTransferCommit, ReceivedAt: now, TransferID: x.GetTransferId(), TransferAttempt: x.GetAttempt(), ExecutionDeadline: now.Add(transfer.CommitBudget)}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	a.runCommit(c, tr, proto.Clone(x).(*daemonv1.CommitTransferIn))
	return nil
}

func (a *actor) runCommit(c *store.Command, tr Transfers, x *daemonv1.CommitTransferIn) {
	a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
		o, spec, err := tr.Commit(ctx, x)
		if o == nil {
			o = &daemonv1.CommitTransferInOutcome{Attempt: x.GetAttempt()}
		}
		return commitValue{result: &daemonv1.CommandResult{CommitTransferIn: o}, spec: spec}, err
	})
}

// acceptTransferCancel cancels one side (D9, D24, D37): the source releases
// its fence and keeps the server stopped; the target purges staging or
// unregisters and purges a published tree through the deletion protocol
// and confirms only then; an unknown transfer succeeds with UNKNOWN.
func (a *actor) acceptTransferCancel(req request, tr Transfers) error {
	x := req.command.GetCancelTransfer()
	now := time.Now()
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: a.record.ID, Action: actionTransferCancel, ReceivedAt: now, TransferID: x.GetTransferId(), ExecutionDeadline: now.Add(DeleteAttemptWindow)}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	return a.runCancel(c, tr)
}

func (a *actor) runCancel(c *store.Command, tr Transfers) error {
	// Recorded first, on both sides and also without a journal, so a stale
	// TransferOut or PrepareTransferIn of this transfer is refused.
	if err := tr.Tombstone(a.ctx(), c.TransferID, a.record.ID); err != nil {
		return journalError{err}
	}
	state, j, err := tr.CancelState(a.ctx(), a.record.ID, c.TransferID)
	if err != nil {
		return journalError{err}
	}
	switch {
	case j != nil && j.TransferID == c.TransferID && j.Side == store.TransferSource:
		// L1: a running TransferOut ends first; the service waits for its
		// stream before it releases the fence.
		for _, o := range a.open(actionTransferOut) {
			a.cancelWork(o.ID)
		}
		id, transferID := a.record.ID, c.TransferID
		a.async(c, c.ExecutionDeadline, func(ctx context.Context) (any, error) {
			o, err := tr.CancelSource(ctx, id, transferID)
			return &daemonv1.CommandResult{CancelTransfer: o}, err
		})
		return nil
	case state == daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING || state == daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED:
		b, err := proto.Marshal(&daemonv1.CommandResult{CancelTransfer: &daemonv1.CancelTransferOutcome{State: state}})
		if err != nil {
			return err
		}
		c.Transfer = b
		if state == daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED {
			// D37 revert: the received repository goes with the server.
			if err = tr.MarkReverted(a.ctx(), a.record.ID, c.TransferID); err != nil {
				return journalError{err}
			}
		}
		rec, err := a.manager.options.Store.Deletion(a.ctx(), a.record.ID)
		if err != nil {
			return journalError{err}
		}
		if rec == nil || rec.Phase == PhaseDone {
			rec = &store.Deletion{ServerID: a.record.ID}
		}
		rec.Attempts++
		if err = a.manager.options.Store.SetDeletion(a.ctx(), rec); err != nil {
			return journalError{err}
		}
		if err = a.commit([]*store.Command{c}, nil); err != nil {
			return err
		}
		a.deleting, a.deletionChecked = true, true
		a.runDeletion(c)
		return nil
	}
	return a.finishTransfer(c, &daemonv1.CommandResult{CancelTransfer: &daemonv1.CancelTransferOutcome{State: daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN}}, nil)
}

// transferFinished settles a transfer command's asynchronous phase; a
// commit registers the received server first.
func (a *actor) transferFinished(c *store.Command, r workResult) error {
	var result *daemonv1.CommandResult
	switch v := r.value.(type) {
	case *daemonv1.CommandResult:
		result = v
	case commitValue:
		result = v.result
		// L7: a retried commit of a registered server answers its stored
		// outcome; the record is never replaced again.
		if r.err == nil && len(a.record.Spec) == 0 {
			if err := a.register(c, v.spec); err != nil {
				return err
			}
		}
	}
	return a.finishTransfer(c, result, r.err)
}

// register makes the published server a known server of this node: its
// record with the claimed spec, a provisioned data directory and offline
// state; the Hello after it observes the server here.
func (a *actor) register(c *store.Command, specBytes []byte) error {
	spec := &daemonv1.ServerSpec{}
	if err := proto.Unmarshal(specBytes, spec); err != nil || spec.GetServerId() != a.record.ID {
		return journalError{errors.New("server: transferred spec does not match its server")}
	}
	a.spec = spec
	a.adopted()
	a.record = &store.Server{ID: a.record.ID, VolumeReady: true, DataDir: true, AppliedDisk: resources.DiskLimit(spec)}
	a.record.Adopt(specBytes, a.manager.options.Store.Restores())
	if err := a.commit(nil, a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)); err != nil {
		return err
	}
	if err := a.manager.options.Transfers.Registered(a.ctx(), a.record.ID, c.TransferID); err != nil {
		return journalError{err}
	}
	return nil
}

func (a *actor) finishTransfer(c *store.Command, result *daemonv1.CommandResult, cause error) error {
	if result != nil {
		b, err := proto.Marshal(result)
		if err != nil {
			return err
		}
		c.Transfer = b
	}
	code := ""
	if cause != nil {
		code = runtime.Code(cause)
		if errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, context.Canceled) {
			code = "transfer_target_unavailable"
		}
		if code == "runtime_failed" {
			a.manager.options.Logger.Warn("transfer command failed", "server_id", a.record.ID, "command_id", c.ID, "action", c.Action, "error", cause.Error())
			code = "storage_failed"
		}
	}
	return a.finish(c, code)
}

// onlyTransfers reports an actor that knows nothing of its server but open
// target transfer commands (an incoming claim): it never pulls a spec.
func (a *actor) onlyTransfers() bool {
	if len(a.record.Spec) > 0 || len(a.pending) == 0 {
		return false
	}
	for _, c := range a.pending {
		if c.Phase != "done" && !IsTransfer(c.Action) {
			return false
		}
	}
	return true
}

// resumeTransfer continues an open transfer command after a restart: a
// claim's wait reads the attempt the recovery failed (D10), a source
// attempt failed with the crash, a commit resumes from its cursor (D24) and
// a target cancel continues its deletion.
func (a *actor) resumeTransfer(c *store.Command) error {
	tr := a.manager.options.Transfers
	if tr == nil {
		return a.finish(c, "not_implemented")
	}
	switch c.Action {
	case actionTransferIn:
		a.awaitStream(c, tr)
		return nil
	case actionTransferOut:
		return a.finishTransfer(c, &daemonv1.CommandResult{TransferOut: &daemonv1.TransferOutOutcome{Attempt: c.TransferAttempt}}, runtime.Failure("transfer_target_unavailable"))
	case actionTransferCommit:
		a.runCommit(c, tr, &daemonv1.CommitTransferIn{TransferId: c.TransferID, Attempt: c.TransferAttempt, ServerId: a.record.ID})
		return nil
	case actionTransferCancel:
		rec, err := a.manager.options.Store.Deletion(a.ctx(), a.record.ID)
		if err != nil {
			return journalError{err}
		}
		if rec != nil && rec.Phase != PhaseDone && len(c.Transfer) > 0 {
			return a.deleteResume(c)
		}
		return a.runCancel(c, tr)
	}
	return a.finish(c, "validation_failed")
}

// saturating adds byte counts without wrapping.
func saturating(a, b uint64) uint64 {
	if a > ^uint64(0)-b {
		return ^uint64(0)
	}
	return a + b
}
