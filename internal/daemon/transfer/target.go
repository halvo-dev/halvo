//go:build linux || darwin

package transfer

import (
	"context"
	"errors"
	"io"
	"math"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/proto"
)

// target is the in-memory handle of one claimed attempt: the fenced data
// root with its staging tree, the repository root with its staging tree,
// the repository key (never persisted) and the attempt's outcome.
type target struct {
	transferID, serverID string
	attempt              uint32
	deadline             time.Time
	jti                  string
	repository           bool

	root     *fs.Root
	owner    *fs.FenceOwner
	stage    *fs.RestoreStaging
	repoRoot *fs.Root
	repoGate *fs.RepairGate
	repoOwn  *fs.FenceOwner
	repoStg  *fs.RestoreStaging
	password secret.Secret

	streaming bool
	cancel    context.CancelFunc
	done      chan struct{}
	outcome   *daemonv1.PrepareTransferInOutcome
	err       error
}

func (t *target) finish(outcome *daemonv1.PrepareTransferInOutcome, err error) {
	select {
	case <-t.done:
		return
	default:
	}
	t.outcome, t.err = outcome, err
	close(t.done)
}

func (t *target) close() {
	if t.owner != nil {
		t.owner.Release()
	}
	if t.root != nil {
		_ = t.root.Close(context.Background())
	}
	if t.repoOwn != nil {
		t.repoOwn.Release()
	}
	if t.repoRoot != nil {
		_ = t.repoRoot.Close(context.Background())
	}
	t.owner, t.root, t.repoOwn, t.repoRoot, t.stage, t.repoStg = nil, nil, nil, nil, nil, nil
}

// limits are the restore limits of one section: the payload bounded by its
// declared size (MaxTotalBytes must be positive).
func (s *Service) limits(size int64) fs.RestoreLimits {
	l := s.o.Limits
	l.MaxTotalBytes = max(1, size)
	return l
}

// diskLimit is the spec's disk limit (datadir.Unlimited for unlimited disk).
func diskLimit(spec *daemonv1.ServerSpec) int64 { return resources.DiskLimit(spec) }

// Claim is the target claim of PrepareTransferIn (D3, D26, D30, D35(4),
// D41(3), D47): it provisions the data directory (and the repository
// directory) in staging state, takes the fence with the transfer ID, opens
// the staging trees and journals the claim; the caller sends
// CommandAccepted only after it returned nil. The caller has refused a live
// registry entry and a deletion that is not done; a deletion tombstone
// allows a transfer back. Existing servers and data are never touched.
func (s *Service) Claim(ctx context.Context, c *store.Command, p *daemonv1.PrepareTransferIn) (err error) {
	if err = ValidatePrepare(p); err != nil {
		return err
	}
	spec := p.GetServerSpec()
	id, take := spec.GetServerId(), p.GetTakeNodeLocalRepository()
	if take && s.o.Repositories == nil {
		return failure("not_implemented")
	}
	limit := diskLimit(spec)
	if limit == 0 {
		return errInvalid
	}
	if s.Canceled(ctx, p.GetTransferId()) {
		return failure("conflict") // a canceled transfer is never claimed again
	}
	// H1: an older attempt's running stream ends (and journals its end)
	// before this attempt touches anything; Receive marks streaming under
	// the server lock, so the check under the lock is final.
	var unlock func()
	for {
		if err = s.endOlderStream(ctx, p.GetTransferId(), p.GetAttempt()); err != nil {
			return err
		}
		unlock = s.lock(id)
		if s.olderStreaming(p.GetTransferId(), p.GetAttempt()) == nil {
			break
		}
		unlock()
	}
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, id)
	if err != nil {
		return err
	}
	if j != nil {
		switch {
		case j.TransferID != p.GetTransferId() || j.Side != store.TransferTarget:
			return failure("transfer_target_conflict")
		case p.GetAttempt() <= j.Attempt:
			return failure("conflict") // an older or a repeated attempt (fencing, D10)
		case j.Phase != store.TransferClaimed && j.Phase != store.TransferStreaming && j.Phase != store.TransferFailed:
			return failure("transfer_target_conflict")
		case (j.RepositoryID != "") != take || (take && j.RepositoryID != p.GetRepositoryId()):
			return errInvalid
		}
	} else {
		exists, e := s.o.Storage.Exists(id)
		if e != nil {
			return e
		}
		if exists {
			return failure("transfer_target_stale_data")
		}
		if take {
			if exists, e = s.o.Repositories.Exists(p.GetRepositoryId()); e != nil {
				return e
			}
			if exists {
				return failure("transfer_target_conflict")
			}
		}
	}
	// D3: expected_bytes + 5 %, never above the disk limit (the data
	// quota); a server larger than its limit cannot be claimed.
	admitted := percent105(p.GetExpectedBytes())
	if limit != datadir.Unlimited {
		if int64(p.GetExpectedBytes()) > limit { //nolint:gosec // validated ≤ MaxInt64
			return failure("transfer_target_insufficient")
		}
		admitted = min(admitted, limit)
	}
	var admittedRepo int64
	if take {
		maxBytes, e := s.o.Repositories.MaxBytes(ctx)
		if e != nil {
			return e
		}
		// At least 1 MiB of room for the repository's own metadata, never
		// above the node's remaining repository budget.
		admittedRepo = min(max(percent105(p.GetExpectedRepositoryBytes()), 1<<20), maxBytes)
		if int64(p.GetExpectedRepositoryBytes()) > maxBytes || admittedRepo <= 0 { //nolint:gosec // validated ≤ MaxInt64
			return failure("transfer_target_insufficient")
		}
	}
	// SPEC-0004 admission of the claim's bytes on the data filesystem (a
	// probe; the stream re-admits the measured size and holds it, D30).
	hold, err := s.o.Storage.Reserve(ctx, admitted)
	if err != nil {
		return insufficient(err)
	}
	hold.Release()
	specBytes, err := proto.Marshal(spec)
	if err != nil {
		return err
	}
	if j != nil {
		// N2: the previous attempt is abandoned only once this one passed
		// its admission.
		s.abandon(ctx, j, s.current(j), "transfer_target_unavailable")
	}
	if j == nil {
		j = &store.TransferJournal{TransferID: p.GetTransferId(), ServerID: id, Side: store.TransferTarget, RepositoryID: p.GetRepositoryId()}
	}
	j.Attempt, j.Phase, j.CommandID, j.Deadline, j.FailureCode = p.GetAttempt(), store.TransferClaimed, c.ID, c.ExecutionDeadline, ""
	j.SourceNodeID, j.TokenJTI, j.Spec, j.DiskLimit, j.AdmittedBytes, j.AdmittedRepositoryBytes = p.GetSourceNodeId(), p.GetTokenJti(), specBytes, limit, admitted, admittedRepo
	j.StreamStarted, j.Stage, j.RepositoryStage, j.ReceivedBytes, j.ReceivedFiles, j.ReceivedTotal = false, fs.TempRecord{}, fs.TempRecord{}, 0, 0, 0
	if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
		if errors.Is(err, store.ErrTransferConflict) {
			return failure("transfer_target_conflict")
		}
		if errors.Is(err, store.ErrTransferStale) {
			return failure("conflict")
		}
		return err
	}
	t := &target{transferID: j.TransferID, serverID: id, attempt: j.Attempt, deadline: j.Deadline, jti: j.TokenJTI, repository: take, done: make(chan struct{})}
	defer func() {
		if err != nil {
			s.failClaim(ctx, j, t, err)
		}
	}()
	if !j.DataProvisioned {
		if err = s.o.Storage.Provision(ctx, id, limit); err != nil {
			return insufficient(err)
		}
		j.DataProvisioned = true
		if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
			return err
		}
	}
	if take && !j.RepositoryProvisioned {
		if err = s.o.Repositories.Provision(ctx, j.RepositoryID, admittedRepo); err != nil {
			return insufficient(err)
		}
		j.RepositoryProvisioned = true
		if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
			return err
		}
	}
	if err = s.openTarget(ctx, j, t); err != nil {
		return err
	}
	owned := store.WithTempOwner(ctx, j.TransferID)
	// D5, D30: the data staging is bounded by the disk limit, not by the
	// claim's estimate; the stream re-admits and bounds the declared size.
	if t.stage, err = t.root.OpenRestoreStaging(owned, t.owner, s.limits(stagingBound(limit))); err != nil {
		return err
	}
	j.Stage = t.stage.Record()
	if take {
		t.password = secret.New(p.GetRepository().GetPassword())
		if t.repoStg, err = t.repoRoot.OpenRestoreStaging(owned, t.repoOwn, s.limits(admittedRepo)); err != nil {
			return err
		}
		j.RepositoryStage = t.repoStg.Record()
	}
	if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
		return err
	}
	s.mu.Lock()
	s.targets[j.TransferID] = t
	s.mu.Unlock()
	s.sampleProgress(&daemonv1.TransferProgress{TransferId: j.TransferID, Attempt: j.Attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_TARGET, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_CLAIMED})
	return nil
}

// stagingBound is the data staging's payload bound: the disk limit, or no
// bound of its own for unlimited disk (the section's limits and its
// reservation bound the stream).
func stagingBound(limit int64) int64 {
	if limit == datadir.Unlimited {
		return math.MaxInt64
	}
	return limit
}

// repositoryQuota is the quota of a transferred repository's root (its
// staging and published tree, then its project limit) for admitted payload
// bytes: the payload is bounded by the section's declared size and the
// restore limits, the quota adds the restic layout's metadata (261
// directories) and the block rounding of its files, which a 105 % estimate
// of the payload does not cover.
func repositoryQuota(admitted int64) int64 {
	return saturatingAdd(admitted, admitted/32, 8<<20)
}

// insufficient maps an admission or provisioning refusal to the claim's code.
func insufficient(err error) error {
	switch runtime.Code(err) {
	case "disk_allocation_exceeded", "disk_reserve_exceeded", "quota_exceeded", "backup_storage_limit":
		return failure("transfer_target_insufficient")
	}
	if errors.Is(err, fs.ErrNoSpace) || errors.Is(err, fs.ErrQuotaExceeded) {
		return failure("transfer_target_insufficient")
	}
	return err
}

// openTarget opens the data root (and the repository root while the
// repository is not published) and takes their fences with the transfer ID.
// A published repository is bound to its quota and no longer shares its
// recovery area's project; it is only ever removed (Repositories.Remove).
func (s *Service) openTarget(ctx context.Context, j *store.TransferJournal, t *target) error {
	var err error
	if t.root, err = s.o.Storage.OpenRoot(ctx, j.ServerID, j.DiskLimit); err != nil {
		return err
	}
	if t.owner, err = s.o.Storage.Gate(j.ServerID, j.DiskLimit).AcquireFence(ctx, j.TransferID, t.root); err != nil {
		return err
	}
	if j.RepositoryID != "" && j.RepositoryProvisioned && !j.RepositoryPublished {
		if t.repoRoot, t.repoGate, err = s.o.Repositories.OpenRoot(ctx, j.RepositoryID, repositoryQuota(j.AdmittedRepositoryBytes)); err != nil {
			return err
		}
		if t.repoOwn, err = t.repoGate.AcquireFence(ctx, j.TransferID, t.repoRoot); err != nil {
			return err
		}
	}
	return nil
}

// failClaim records a failed claim: its staging is discarded, its fences
// released; the data directory stays for a retry or the cancel cleanup.
func (s *Service) failClaim(ctx context.Context, j *store.TransferJournal, t *target, cause error) {
	s.discard(ctx, j, t)
	t.close()
	s.dropProgress(j.TransferID)
	j.Phase, j.FailureCode = store.TransferFailed, runtime.Code(cause)
	if err := s.o.Store.SaveTransfer(context.WithoutCancel(ctx), j, nil); err != nil {
		s.o.Logger.Warn("transfer claim failure not journaled", "transfer_id", j.TransferID, "server_id", j.ServerID, "error", err.Error())
	}
}

// discard removes the attempt's staging trees and the repository directory
// it provisioned. It opens the roots when the attempt has no handle (after a
// restart).
func (s *Service) discard(ctx context.Context, j *store.TransferJournal, t *target) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	if t.root == nil && j.DataProvisioned && (j.Stage.Name != "" || j.RepositoryStage.Name != "" || j.RepositoryPublished) {
		if err := s.openTarget(ctx, j, t); err != nil {
			s.o.Logger.Warn("transfer staging cleanup deferred to the cancel cleanup", "transfer_id", j.TransferID, "server_id", j.ServerID, "error", err.Error())
			t.close()
			return
		}
	}
	if t.root != nil && t.owner != nil && j.Stage.Name != "" {
		if err := t.root.DiscardRestoreStaging(ctx, t.owner, j.Stage); err != nil {
			s.o.Logger.Warn("transfer staging not discarded", "transfer_id", j.TransferID, "server_id", j.ServerID, "error", err.Error())
		} else {
			j.Stage = fs.TempRecord{}
		}
	}
	if t.repoRoot != nil && t.repoOwn != nil {
		if j.RepositoryStage.Name != "" {
			if err := t.repoRoot.DiscardRestoreStaging(ctx, t.repoOwn, j.RepositoryStage); err == nil {
				j.RepositoryStage = fs.TempRecord{}
			}
		}
	}
	if j.RepositoryProvisioned && (j.Phase == store.TransferClaimed || j.Phase == store.TransferStreaming || j.Phase == store.TransferFailed) {
		// The repository of a failed attempt is removed with its directory;
		// the retry provisions it again. That includes one whose publication
		// did not end: a part of it is in the directory, even when the
		// daemon stopped before it journaled the first step. A verified or
		// committed one is DeleteServer's to decide.
		t.repoOwn.Release()
		if t.repoRoot != nil {
			_ = t.repoRoot.Close(context.Background())
		}
		t.repoOwn, t.repoRoot, t.repoStg = nil, nil, nil
		if err := s.removeRepository(ctx, j); err != nil {
			s.o.Logger.Warn("failed transfer repository not removed; the cancel cleanup removes it", "transfer_id", j.TransferID, "repository_id", j.RepositoryID, "error", err.Error())
		}
	}
}

// removeRepository removes the claim's repository directory and its
// recovery records.
func (s *Service) removeRepository(ctx context.Context, j *store.TransferJournal) error {
	if err := s.o.Repositories.Remove(ctx, j.RepositoryID); err != nil {
		return err
	}
	if err := s.o.Store.UnregisterBackupRepository(ctx, j.RepositoryID); err != nil {
		return err
	}
	if err := s.o.Store.ClearManifest(ctx, j.RepositoryID); err != nil {
		return err
	}
	j.RepositoryProvisioned, j.RepositoryPublished, j.RepositoryCursor, j.RepositoryStage = false, false, nil, fs.TempRecord{}
	return nil
}

// current returns the in-memory handle of j's attempt, or nil.
func (s *Service) current(j *store.TransferJournal) *target {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.targets[j.TransferID]; t != nil && t.attempt == j.Attempt && t.serverID == j.ServerID {
		return t
	}
	return nil
}

// abandon fails j's attempt with its handle t (nil: none in memory); a
// retry claims again (D10). The caller holds the server lock and has
// checked that j is t's attempt; only t is unregistered, never a newer one.
func (s *Service) abandon(ctx context.Context, j *store.TransferJournal, t *target, code string) {
	s.mu.Lock()
	if t != nil && s.targets[t.transferID] == t {
		delete(s.targets, t.transferID)
	}
	s.mu.Unlock()
	if t == nil {
		t = &target{done: make(chan struct{})}
	} else if t.cancel != nil {
		t.cancel()
	}
	s.discard(ctx, j, t)
	t.close()
	t.finish(nil, failure(code))
	s.dropProgress(j.TransferID)
	if j.Phase == store.TransferClaimed || j.Phase == store.TransferStreaming {
		j.Phase, j.FailureCode = store.TransferFailed, code
	}
}

// olderStreaming returns the running stream of an attempt of transferID
// older than attempt, or nil.
func (s *Service) olderStreaming(transferID string, attempt uint32) *target {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.targets[transferID]
	if t == nil || t.attempt >= attempt || !t.streaming {
		return nil
	}
	select {
	case <-t.done:
		return nil
	default:
		return t
	}
}

// endOlderStream cancels an older attempt's running stream and waits until
// it has finished (and journaled) its end, without holding the server lock
// (the stream needs it for that). ctx bounds the wait.
func (s *Service) endOlderStream(ctx context.Context, transferID string, attempt uint32) error {
	t := s.olderStreaming(transferID, attempt)
	if t == nil {
		return nil
	}
	s.cancelStream(t)
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return failure("transfer_target_unavailable")
	}
}

// streamGrace bounds how long a canceled stream may take to end (its read
// deadline interrupts a blocked read; its next step sees the context).
var streamGrace = 2 * time.Minute

// waitDone waits for t's outcome, at most streamGrace.
func waitDone(t *target) (*daemonv1.PrepareTransferInOutcome, error) {
	timer := time.NewTimer(streamGrace)
	defer timer.Stop()
	select {
	case <-t.done:
		return t.outcome, t.err
	case <-timer.C:
		return nil, failure("transfer_target_unavailable")
	}
}

// Claimed returns the server and the token jti of transferID's claimed
// attempt; ok is false for an unknown transfer or an attempt that is not
// waiting for its stream.
func (s *Service) Claimed(transferID string) (serverID, jti string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.targets[transferID]
	if t == nil {
		return "", "", false
	}
	select {
	case <-t.done:
		return "", "", false
	default:
	}
	return t.serverID, t.jti, true
}

// AwaitStream waits until the claimed attempt's stream was verified or
// failed (the PrepareTransferIn command stays open until then, D5), or
// until ctx (the attempt deadline) ends, which fails the attempt.
func (s *Service) AwaitStream(ctx context.Context, id, transferID string, attempt uint32) (*daemonv1.PrepareTransferInOutcome, error) {
	s.mu.Lock()
	t := s.targets[transferID]
	s.mu.Unlock()
	if t == nil || t.attempt != attempt || t.serverID != id {
		// The attempt ended (its stream journaled the result under the lock)
		// or, after a restart, has no handle: Recover failed it.
		unlock := s.lock(id)
		j, err := s.o.Store.Transfer(ctx, id)
		unlock()
		if err != nil {
			return nil, err
		}
		if j != nil && j.TransferID == transferID && j.Attempt == attempt && j.Phase == store.TransferVerified {
			return verifiedOutcome(j), nil
		}
		if j != nil && j.TransferID == transferID && j.Attempt == attempt && j.FailureCode != "" {
			return nil, failure(j.FailureCode)
		}
		return nil, failure("transfer_target_unavailable")
	}
	select {
	case <-t.done:
		return t.outcome, t.err
	case <-ctx.Done():
	}
	// A running stream fails at its next step and finishes the attempt
	// itself (it needs the server lock for that, so it is never awaited
	// while holding it). Receive marks streaming under the server lock, so
	// the check under the lock is final.
	if s.cancelStream(t) {
		return waitDone(t)
	}
	unlock := s.lock(id)
	if s.cancelStream(t) {
		unlock()
		return waitDone(t)
	}
	j, err := s.o.Store.Transfer(context.WithoutCancel(ctx), id)
	if err == nil && j != nil && j.TransferID == t.transferID && j.Attempt == t.attempt {
		s.abandon(ctx, j, t, "transfer_target_unavailable")
		err = s.o.Store.SaveTransfer(context.WithoutCancel(ctx), j, nil)
	} else if err == nil {
		// A newer attempt or a cancel took the journal: only t ends.
		s.abandonHandle(t, "transfer_target_unavailable")
	}
	unlock()
	if err != nil && !errors.Is(err, store.ErrTransferStale) {
		return nil, err
	}
	return waitDone(t)
}

// abandonHandle ends an attempt whose journal belongs to another attempt:
// only its own handles are released, the journal is not touched.
func (s *Service) abandonHandle(t *target, code string) {
	s.mu.Lock()
	if s.targets[t.transferID] == t {
		delete(s.targets, t.transferID)
	}
	s.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
	}
	t.close()
	t.finish(nil, failure(code))
}

// cancelStream cancels the attempt's running stream; false without one.
func (s *Service) cancelStream(t *target) bool {
	s.mu.Lock()
	streaming, cancel := t.streaming, t.cancel
	s.mu.Unlock()
	if streaming && cancel != nil {
		cancel()
	}
	return streaming
}

func verifiedOutcome(j *store.TransferJournal) *daemonv1.PrepareTransferInOutcome {
	return &daemonv1.PrepareTransferInOutcome{Attempt: j.Attempt, PhaseReached: daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED, AdmittedBytes: uint64(max(0, j.AdmittedBytes)), Bytes: j.ReceivedBytes, Entries: j.ReceivedTotal}
}

// StreamError is a refused stream request with its catalog code.
type StreamError struct{ Code string }

func (e StreamError) Error() string { return "transfer stream refused: " + e.Code }

// Receive runs the attempt's one stream request (D5, D30, D44, D47): it
// parses the framed body, re-admits each section's declared size in its own
// storage domain, extracts each member through archive.ExtractTransferStream
// into its staging tree, verifies the trees (fs.VerifyTree, and restic check
// of a taken repository), and then reports verified. Every failure discards
// both staging trees and fails the attempt; the returned error is a
// StreamError with the code to answer. The caller has verified the token
// (scope transfer, aud this node, srv the claimed server) and its jti.
//
// abort, when set, interrupts a body read that blocks (the data path sets
// the connection's read deadline); it runs once the attempt's deadline or
// a cancel ends the stream.
func (s *Service) Receive(ctx context.Context, transferID string, body io.Reader, abort func()) error {
	s.mu.Lock()
	t := s.targets[transferID]
	s.mu.Unlock()
	if t == nil {
		return StreamError{Code: "token_invalid"}
	}
	unlock := s.lock(t.serverID)
	j, err := s.o.Store.Transfer(ctx, t.serverID)
	if err != nil {
		unlock()
		return StreamError{Code: s.streamFailure(transferID, "journal", err)}
	}
	s.mu.Lock()
	started := t.streaming
	select {
	case <-t.done:
		started = true
	default:
	}
	if j == nil || j.TransferID != transferID || j.Attempt != t.attempt || j.Phase != store.TransferClaimed || j.StreamStarted || started {
		s.mu.Unlock()
		unlock()
		return StreamError{Code: "conflict"} // one request per attempt (D47(2))
	}
	ctx, cancel := context.WithDeadline(ctx, t.deadline)
	defer cancel()
	if abort != nil {
		stop := context.AfterFunc(ctx, abort)
		defer stop()
	}
	t.streaming, t.cancel = true, cancel
	s.mu.Unlock()
	j.StreamStarted, j.Phase = true, store.TransferStreaming
	err = s.o.Store.SaveTransfer(ctx, j, nil)
	unlock()
	if err != nil {
		t.finish(nil, err)
		return StreamError{Code: s.streamFailure(transferID, "journal", err)}
	}
	outcome, code := s.receive(ctx, t, j, ctxReader{ctx: ctx, r: body})
	unlock = s.lock(t.serverID)
	defer unlock()
	persist := context.WithoutCancel(ctx)
	// H1: the end is journaled only while the journal is still this
	// attempt's; otherwise only this attempt's own handles go.
	cur, err := s.o.Store.Transfer(persist, t.serverID)
	if err != nil || cur == nil || cur.TransferID != t.transferID || cur.Attempt != t.attempt {
		s.abandonHandle(t, "conflict")
		return StreamError{Code: "conflict"}
	}
	if code != "" {
		s.abandon(persist, j, t, code)
		j.Phase, j.FailureCode = store.TransferFailed, code
		if err = s.o.Store.SaveTransfer(persist, j, nil); err != nil {
			s.o.Logger.Warn("transfer stream failure not journaled", "transfer_id", transferID, "error", err.Error())
		}
		return StreamError{Code: code}
	}
	j.Phase = store.TransferVerified
	j.ReceivedBytes, j.ReceivedTotal = outcome.GetBytes(), outcome.GetEntries()
	if err = s.o.Store.SaveTransfer(persist, j, nil); err != nil {
		s.o.Logger.Warn("transfer verification not journaled", "transfer_id", transferID, "error_code", "storage_failed", "error", err.Error())
		s.abandon(persist, j, t, "storage_failed")
		_ = s.o.Store.SaveTransfer(persist, j, nil)
		return StreamError{Code: "storage_failed"}
	}
	// The staging trees stay sealed and journaled for CommitTransferIn
	// (D24); the fences are taken again by the commit.
	s.mu.Lock()
	if s.targets[transferID] == t {
		delete(s.targets, transferID)
	}
	s.mu.Unlock()
	t.password = secret.Secret{}
	t.close()
	s.sampleProgress(&daemonv1.TransferProgress{TransferId: transferID, Attempt: j.Attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_TARGET, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED, BytesDone: outcome.GetBytes(), BytesTotal: outcome.GetBytes()})
	t.finish(outcome, nil)
	return nil
}

// receive handles the sections; it returns the catalog code of a failure.
func (s *Service) receive(ctx context.Context, t *target, j *store.TransferJournal, body io.Reader) (*daemonv1.PrepareTransferInOutcome, string) {
	fr := newFramer(body, t.repository)
	outcome := &daemonv1.PrepareTransferInOutcome{Attempt: j.Attempt, PhaseReached: daemonv1.TransferPhase_TRANSFER_PHASE_VERIFIED, AdmittedBytes: uint64(max(0, j.AdmittedBytes))}
	sec, err := fr.next()
	if err != nil {
		return nil, s.streamFailure(t.transferID, "data", err)
	}
	// D30, D47(3): the data section is refused above the server's disk
	// limit only. The claim's admission is the panel's estimate; section
	// re-admits the declared size on the data filesystem (a reservation of
	// the whole section, held while it is staged and released on every end,
	// cancel included) and refuses when the filesystem cannot hold it.
	if j.DiskLimit != datadir.Unlimited && sec.Size > j.DiskLimit {
		return nil, "transfer_target_insufficient"
	}
	if sec.Size > j.AdmittedBytes {
		j.AdmittedBytes = sec.Size
		outcome.AdmittedBytes = uint64(sec.Size) //nolint:gosec // ≥ 0 (ParseSection)
	}
	release, code := s.fund(ctx, t, t.root, t.owner, "data", func() (*fs.Reservation, func(), error) {
		hold, err := s.o.Storage.Reserve(ctx, saturatingAdd(sec.Size, sec.Size/100, 64<<20))
		if err != nil {
			return nil, nil, err
		}
		return hold, hold.Release, nil
	})
	if code != "" {
		return nil, code
	}
	// The data staging is published by the commit with a fresh fence; its
	// funding ends with the section.
	defer release()
	res, code := s.section(ctx, t, fr, sec, t.root, t.stage, func(p archive.Progress) {
		s.sampleProgress(&daemonv1.TransferProgress{TransferId: t.transferID, Attempt: t.attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_TARGET, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING, BytesDone: uint64(max(0, p.ProcessedBytes)), BytesTotal: uint64(max(0, sec.Size))})
	}, "data")
	release()
	if code != "" {
		return nil, code
	}
	j.Stage = t.stage.Record()
	outcome.Bytes, outcome.Entries = uint64(max(0, res.Bytes)), uint64(max(0, int64(res.Entries)))
	if t.repository {
		if sec, err = fr.next(); err != nil {
			return nil, s.streamFailure(t.transferID, "repository", err)
		}
		maxBytes, err := s.o.Repositories.MaxBytes(ctx)
		if err != nil {
			return nil, s.streamFailure(t.transferID, "repository", err)
		}
		if sec.Size > j.AdmittedRepositoryBytes || sec.Size > maxBytes {
			return nil, "transfer_target_insufficient"
		}
		// D47(3): the section is funded against the repository budget and
		// the backups filesystem, never against the data filesystem; the
		// funding is held through the publication (its checkpoints draw on
		// it) and released on every end.
		releaseRepo, code := s.fund(ctx, t, t.repoRoot, t.repoOwn, "repository", func() (*fs.Reservation, func(), error) {
			return s.o.Repositories.Reserve(ctx, min(repositoryQuota(sec.Size), maxBytes))
		})
		if code != "" {
			return nil, code
		}
		defer releaseRepo()
		rres, code := s.section(ctx, t, fr, sec, t.repoRoot, t.repoStg, nil, "repository")
		if code != "" {
			return nil, code
		}
		outcome.Entries += uint64(max(0, int64(rres.Entries)))
		// The repository is published into its own, still unregistered
		// directory and checked there with its key before verified (D26,
		// D47(1)); a failure purges it.
		rec := t.repoStg.Record()
		if code = s.publish(ctx, t.repoRoot, t.repoOwn, j, rec, &j.RepositoryCursor, func() { j.RepositoryPublished = true }); code != "" {
			return nil, code
		}
		// The emptied staging directory, its seal and its records go (as
		// after a backup restore's publication).
		if err = t.repoRoot.DiscardRestoreStaging(ctx, t.repoOwn, rec); err != nil {
			return nil, s.streamFailure(t.transferID, "repository", err)
		}
		j.RepositoryStage = fs.TempRecord{}
		if err = s.o.Store.SaveTransfer(context.WithoutCancel(ctx), j, nil); err != nil {
			return nil, s.streamFailure(t.transferID, "repository", err)
		}
		releaseRepo()
		// The staging is gone: the repository's fence and root are released,
		// so its quota can be applied (the repair takes the gate).
		t.repoOwn.Release()
		_ = t.repoRoot.Close(context.WithoutCancel(ctx))
		t.repoOwn, t.repoRoot, t.repoStg = nil, nil, nil
		// M3: only the restic layout, so the repository can always be
		// deleted later; checked while it is still unbound.
		if err = s.o.Repositories.CheckLayout(ctx, j.RepositoryID); err != nil {
			s.o.Logger.Warn("transferred repository is not a restic layout", "transfer_id", t.transferID, "repository_id", j.RepositoryID, "error_code", runtime.Code(err))
			return nil, "transfer_verification_failed"
		}
		// The published tree gets its self bind mount and project only now:
		// nothing can be renamed into a bound directory (EXDEV).
		if err = s.o.Repositories.Bind(ctx, j.RepositoryID, repositoryQuota(j.AdmittedRepositoryBytes)); err != nil {
			return nil, s.streamFailure(t.transferID, "repository", err)
		}
		if err = s.o.Repositories.Check(ctx, j.CommandID, j.RepositoryID, t.password); err != nil {
			s.o.Logger.Warn("transferred repository failed restic check", "transfer_id", t.transferID, "repository_id", j.RepositoryID, "error_code", runtime.Code(err), "error", err.Error())
			return nil, "transfer_verification_failed"
		}
	} else if j.RepositoryID != "" {
		return nil, "validation_failed"
	}
	if err = fr.end(); err != nil {
		return nil, s.streamFailure(t.transferID, "end", err)
	}
	return outcome, ""
}

// streamFailure maps a failed stream step to its catalog code and logs the
// cause with it, so no storage_failed is silent.
func (s *Service) streamFailure(transferID, section string, err error) string {
	code := streamCode(err)
	s.o.Logger.Warn("transfer stream step failed", "transfer_id", transferID, "section", section, "error_code", code, "error", err.Error())
	return code
}

// fund re-admits one section (D30, D47(3)): reserve takes the section's
// reservation (data: the data filesystem; repository: the repository budget
// and the backups filesystem) and the staging root's owner draws its writes
// on it. The caller releases it on every end, cancel included.
func (s *Service) fund(ctx context.Context, t *target, root *fs.Root, owner *fs.FenceOwner, name string, reserve func() (*fs.Reservation, func(), error)) (func(), string) {
	hold, release, err := reserve()
	if err != nil {
		code := "transfer_target_insufficient"
		if name != "data" && runtime.Code(insufficient(err)) != code {
			code = "storage_failed"
		}
		s.o.Logger.Warn("transfer section not admitted", "transfer_id", t.transferID, "section", name, "error_code", code, "error", err.Error())
		return nil, code
	}
	// L4: a reservation the staging root cannot draw on is a wiring
	// fault; the stream would count its bytes twice.
	if err = root.BindRestoreFunding(ctx, owner, fs.RestoreFundingOptions{Reservation: hold}); err != nil {
		release()
		s.o.Logger.Error("transfer staging funding not bound", "transfer_id", t.transferID, "section", name, "error", err.Error())
		return nil, "storage_failed"
	}
	return release, ""
}

// section extracts and verifies one funded section into stage.
func (s *Service) section(ctx context.Context, t *target, fr *framer, sec Section, root *fs.Root, stage *fs.RestoreStaging, report func(archive.Progress), name string) (archive.TransferResult, string) {
	lim := s.limits(sec.Size)
	member, stop := fr.member()
	res, err := archive.ExtractTransferStream(store.WithTempOwner(ctx, t.transferID), stage, member, archive.TransferLimits{RestoreLimits: lim, ClaimedBytes: sec.Size}, report)
	shadowErr := stop()
	if errors.Is(shadowErr, ErrCompressedLimit) {
		return res, "archive_limit_exceeded"
	}
	if err != nil {
		return res, s.streamFailure(t.transferID, name, err)
	}
	if shadowErr != nil {
		return res, "archive_invalid"
	}
	stats, err := root.VerifyTree(ctx, stage.Record(), lim)
	if err != nil {
		return res, s.streamFailure(t.transferID, name, err)
	}
	if name != "data" && stats.Symlinks > 0 {
		// A restic repository holds no links; the backups directory's
		// measurement refuses them (SPEC-0006 D62).
		return res, "transfer_verification_failed"
	}
	return res, ""
}

// publish publishes a verified staging tree into root (resumable from the
// journaled cursor) and calls done once it is complete.
func (s *Service) publish(ctx context.Context, root *fs.Root, owner *fs.FenceOwner, j *store.TransferJournal, rec fs.TempRecord, cursorBytes *[]byte, done func()) string {
	var cursor fs.PublishCursor
	if len(*cursorBytes) > 0 {
		if err := cursor.UnmarshalBinary(*cursorBytes); err != nil {
			return s.streamFailure(j.TransferID, "publish", err)
		}
	}
	budget := s.o.PublishBudget
	if budget.Entries == 0 {
		budget = fs.Budget{Entries: 10000, Duration: time.Second}
	}
	for finished := false; !finished; {
		var err error
		cursor, finished, err = root.PublishTree(ctx, owner, rec, fs.PublishReplace, cursor, budget)
		b, merr := cursor.MarshalBinary()
		if merr == nil {
			*cursorBytes = b
		}
		if err != nil {
			return s.streamFailure(j.TransferID, "publish", err)
		}
		if merr != nil {
			return s.streamFailure(j.TransferID, "publish", merr)
		}
		if err = s.o.Store.SaveTransfer(context.WithoutCancel(ctx), j, nil); err != nil {
			return s.streamFailure(j.TransferID, "publish", err)
		}
	}
	done()
	return ""
}

// Commit publishes the verified staging tree as the live data directory
// (CommitTransferIn, D6, D24, D41(3)); it is idempotent per (transfer_id,
// attempt) and resumes from the journaled cursor after a restart. It returns
// the spec to register; the caller registers the server and then calls
// Registered. The gateway credentials of the command are not stored: every
// backup command carries its repository access (SPEC-0006 D6).
func (s *Service) Commit(ctx context.Context, c *daemonv1.CommitTransferIn) (*daemonv1.CommitTransferInOutcome, []byte, error) {
	if err := ValidateCommit(c); err != nil {
		return nil, nil, err
	}
	unlock := s.lock(c.GetServerId())
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, c.GetServerId())
	if err != nil {
		return nil, nil, err
	}
	if j == nil || j.TransferID != c.GetTransferId() || j.Side != store.TransferTarget {
		return nil, nil, failure("not_found")
	}
	if j.Attempt != c.GetAttempt() {
		return nil, nil, failure("conflict")
	}
	outcome := &daemonv1.CommitTransferInOutcome{Attempt: j.Attempt, Bytes: j.ReceivedBytes, Files: j.ReceivedFiles}
	switch j.Phase {
	case store.TransferPublished:
		// A retried commit (lost result, crash after publication) repeats
		// the idempotent repository registration.
		if err = s.ownRepository(ctx, j); err != nil {
			return nil, nil, err
		}
		return outcome, j.Spec, nil
	case store.TransferVerified, store.TransferPublishing:
	default:
		return nil, nil, failure("conflict")
	}
	t := &target{done: make(chan struct{})}
	defer t.close()
	if err = s.openTarget(ctx, j, t); err != nil {
		return nil, nil, err
	}
	j.Phase = store.TransferPublishing
	if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
		return nil, nil, err
	}
	s.sampleProgress(&daemonv1.TransferProgress{TransferId: j.TransferID, Attempt: j.Attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_TARGET, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_PUBLISHING})
	if !j.Published {
		if code := s.publish(ctx, t.root, t.owner, j, j.Stage, &j.PublishCursor, func() { j.Published = true }); code != "" {
			return nil, nil, failure(code)
		}
	}
	// The emptied staging directory, its seal and its publication marker go
	// (as after the repository section and a backup restore's publication).
	// A marker left in the root refuses every later restore's verification
	// and purge as a foreign publication (restore_verification_failed). The
	// discard is idempotent: a retry after a crash finds the stage gone.
	if j.Stage.Name != "" {
		if err = t.root.DiscardRestoreStaging(ctx, t.owner, j.Stage); err != nil {
			s.o.Logger.Warn("transfer staging not discarded after publication", "transfer_id", j.TransferID, "server_id", j.ServerID, "error", err.Error())
			return nil, nil, failure("storage_failed")
		}
	}
	// The panel's commit rebinds the node-local repository to this node
	// (SPEC-0011 D26): from now on this node owns it, so its backup
	// management (restore-size stats, measure, prune) is accepted here and
	// not refused as another node's (backup_wrong_node). Registered before
	// the published phase is journaled, so a reported success implies it.
	if err = s.ownRepository(ctx, j); err != nil {
		return nil, nil, err
	}
	j.Phase, j.Stage, j.RepositoryStage = store.TransferPublished, fs.TempRecord{}, fs.TempRecord{}
	if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
		return nil, nil, err
	}
	s.dropProgress(j.TransferID)
	return outcome, j.Spec, nil
}

// ownRepository registers a taken, published node-local repository as this
// node's (the registry the backup service checks before management).
func (s *Service) ownRepository(ctx context.Context, j *store.TransferJournal) error {
	if j.RepositoryID == "" || !j.RepositoryPublished || j.Reverted {
		return nil
	}
	return s.o.Store.RegisterBackupRepository(ctx, j.RepositoryID)
}

// Registered records that the caller registered the published server.
func (s *Service) Registered(ctx context.Context, serverID, transferID string) error {
	unlock := s.lock(serverID)
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, serverID)
	if err != nil || j == nil || j.TransferID != transferID {
		return err
	}
	j.Registered = true
	return s.o.Store.SaveTransfer(ctx, j, nil)
}

// DeleteServer releases every transfer effect of the server before the
// deletion protocol purges its data directory (it runs in the drained
// phase): the target's staging trees and an unregistered repository, the
// source's write fence; then the journal is cleared.
func (s *Service) DeleteServer(ctx context.Context, id string) error {
	unlock := s.lock(id)
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, id)
	if err != nil || j == nil {
		return err
	}
	switch j.Side {
	case store.TransferTarget:
		s.abandon(ctx, j, s.current(j), "server_deleting")
		// An unbound repository, or the repository of a reverted (D37)
		// published transfer, goes with the target.
		if j.RepositoryProvisioned && (!j.Registered || j.Reverted) && s.o.Repositories != nil {
			if err = s.removeRepository(ctx, j); err != nil {
				return err
			}
		}
	case store.TransferSource:
		s.releaseSource(id)
	}
	s.dropProgress(j.TransferID)
	return s.o.Store.ClearTransferForDelete(ctx, id)
}

// MarkReverted records that a cancel removes a published target (D37):
// the deletion that follows removes the transferred repository as well.
func (s *Service) MarkReverted(ctx context.Context, serverID, transferID string) error {
	unlock := s.lock(serverID)
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, serverID)
	if err != nil || j == nil || j.TransferID != transferID || j.Side != store.TransferTarget {
		return err
	}
	j.Reverted = true
	return s.o.Store.SaveTransfer(ctx, j, nil)
}

// CancelState is what a cancel finds on the target (D37).
func (s *Service) CancelState(ctx context.Context, serverID, transferID string) (daemonv1.CancelTransferState, *store.TransferJournal, error) {
	j, err := s.o.Store.Transfer(ctx, serverID)
	if err != nil {
		return 0, nil, err
	}
	if j == nil || j.TransferID != transferID {
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN, j, nil
	}
	if j.Side == store.TransferSource {
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNSPECIFIED, j, nil
	}
	if j.Published {
		return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_PUBLISHED, j, nil
	}
	return daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_STAGING, j, nil
}

// Recover runs at daemon start before commands are served (D10, D24,
// D35(5)): a source journal takes its write fence again; a target attempt
// that was claimed or streaming failed with the crash (its staging is
// discarded, the panel retries); verified and publishing attempts stay for
// CommitTransferIn.
func (s *Service) Recover(ctx context.Context, limit func(id string) int64) error {
	journals, err := s.o.Store.Transfers(ctx)
	if err != nil {
		return err
	}
	for id, j := range journals {
		switch {
		case j.Side == store.TransferSource:
			l := j.DiskLimit
			if l == 0 && limit != nil {
				l = limit(id)
			}
			if err = s.fenceSource(ctx, j, l); err != nil {
				s.o.Logger.Error("transfer write fence not restored; writes stay refused", "server_id", id, "transfer_id", j.TransferID, "error", err.Error())
			}
		case j.Phase == store.TransferClaimed || j.Phase == store.TransferStreaming:
			t := &target{done: make(chan struct{})}
			s.discard(ctx, j, t)
			t.close()
			j.Phase, j.FailureCode = store.TransferFailed, "transfer_target_unavailable"
			if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// ctxReader refuses every read once the stream's context ended (a read that
// already blocks is ended by abort).
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// saturatingAdd adds non-negative values and saturates at MaxInt64 (N1).
func saturatingAdd(values ...int64) int64 {
	var sum int64
	for _, v := range values {
		if v < 0 {
			return 0
		}
		if sum > math.MaxInt64-v {
			return math.MaxInt64
		}
		sum += v
	}
	return sum
}
