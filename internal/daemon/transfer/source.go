//go:build linux || darwin

package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// source is the source's write fence of one server (D35(5)): its root
// and the fence owner, held from TransferOut until DeleteServer or
// CancelTransfer, also across attempts.
type source struct {
	transferID string
	root       *fs.Root
	owner      *fs.FenceOwner
	// running is the stream of the current attempt: its cancel and its end.
	cancel  context.CancelFunc
	running chan struct{}
}

func (s *Service) releaseSource(id string) {
	s.mu.Lock()
	src := s.sources[id]
	delete(s.sources, id)
	s.mu.Unlock()
	if src == nil {
		return
	}
	src.owner.Release()
	_ = src.root.Close(context.Background())
}

// fenceSource takes the write fence with the transfer ID unless it is held.
// The journal row (the durable fence) is written by the caller before.
func (s *Service) fenceSource(ctx context.Context, j *store.TransferJournal, limit int64) error {
	s.mu.Lock()
	src := s.sources[j.ServerID]
	s.mu.Unlock()
	if src != nil && src.transferID == j.TransferID {
		return nil
	}
	if src != nil {
		s.releaseSource(j.ServerID)
	}
	s.mu.Lock()
	drain := s.o.Drain
	s.mu.Unlock()
	if drain != nil {
		if err := drain(ctx, j.ServerID); err != nil {
			return err
		}
	}
	root, err := s.o.Storage.OpenRoot(ctx, j.ServerID, limit)
	if err != nil {
		return err
	}
	owner, err := s.acquire(ctx, s.o.Storage.Gate(j.ServerID, limit), j, root)
	if err != nil {
		_ = root.Close(context.Background())
		return err
	}
	s.mu.Lock()
	s.sources[j.ServerID] = &source{transferID: j.TransferID, root: root, owner: owner}
	s.mu.Unlock()
	return nil
}

// acquire takes the fence and closes sessions again once it is pending, so
// a reconnect in the drain interval keeps no write handle (as a restore).
func (s *Service) acquire(ctx context.Context, gate *fs.RepairGate, j *store.TransferJournal, root *fs.Root) (*fs.FenceOwner, error) {
	owner, err := gate.AcquireFence(ctx, j.TransferID, root)
	s.mu.Lock()
	closeSessions := s.o.CloseSessions
	s.mu.Unlock()
	if err == nil && closeSessions != nil {
		closeSessions(j.ServerID)
	}
	return owner, err
}

// Out runs TransferOut on the source (D4, D26, D28, D30, D40, D44, D47):
// the caller has stopped the server; Out takes the write fence (its ID is
// the transfer ID, journaled first), measures the data directory and the
// taken repository through fs, and sends the attempt's one stream request
// through the pinned peer only. The server stays stopped and fenced after
// both success and failure.
func (s *Service) Out(ctx context.Context, c *store.Command, t *daemonv1.TransferOut, limit int64) (*daemonv1.TransferOutOutcome, error) {
	if err := ValidateOut(t); err != nil {
		return nil, err
	}
	if t.GetTakeNodeLocalRepository() && s.o.Repositories == nil {
		return nil, failure("not_implemented")
	}
	if s.o.Peer == nil {
		return nil, failure("not_implemented")
	}
	id := t.GetServerId()
	if s.Canceled(ctx, t.GetTransferId()) {
		return nil, failure("conflict")
	}
	unlock := s.lock(id)
	j, err := s.o.Store.Transfer(ctx, id)
	if err != nil {
		unlock()
		return nil, err
	}
	if j != nil && j.TransferID != t.GetTransferId() {
		if j.Side != store.TransferTarget || !j.Registered {
			unlock()
			return nil, failure("server_transferring")
		}
		// A server that arrived by an earlier transfer leaves again: its
		// finished target journal is replaced.
		if err = s.o.Store.ClearTransfer(ctx, id, j.TransferID); err != nil {
			unlock()
			return nil, err
		}
		j = nil
	}
	if j != nil && (j.Side != store.TransferSource || t.GetAttempt() <= j.Attempt && j.CommandID != c.ID) {
		unlock()
		return nil, failure("conflict")
	}
	if j == nil {
		j = &store.TransferJournal{TransferID: t.GetTransferId(), ServerID: id, Side: store.TransferSource}
	}
	j.Attempt, j.Phase, j.CommandID, j.Deadline, j.TargetNodeID, j.DiskLimit = t.GetAttempt(), store.TransferFenced, c.ID, c.ExecutionDeadline, t.GetTargetNodeId(), limit
	if err = s.o.Store.SaveTransfer(ctx, j, nil); err != nil {
		unlock()
		return nil, err
	}
	err = s.fenceSource(ctx, j, limit)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	running := make(chan struct{})
	defer close(running)
	s.mu.Lock()
	src := s.sources[id]
	if src != nil {
		src.cancel, src.running = cancel, running
	}
	s.mu.Unlock()
	unlock()
	if err != nil {
		return nil, err
	}
	s.sampleProgress(&daemonv1.TransferProgress{TransferId: j.TransferID, Attempt: j.Attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_SOURCE_STOPPED})
	defer s.dropProgress(j.TransferID)
	// D30: the exact bytes, measured after stop and fence (the walk's
	// payload bound is the tree itself; an unlimited root has no quota).
	lim := s.o.Limits
	if lim.MaxTotalBytes == 0 {
		lim.MaxTotalBytes = math.MaxInt64
	}
	data, err := src.root.MeasureTree(ctx, lim)
	if err != nil {
		return nil, sourceError(err)
	}
	var repoRoot *fs.Root
	var repo fs.WalkStats
	if t.GetTakeNodeLocalRepository() {
		// Until the attempt ends: a backup command that changed the
		// repository after the measurement would fail it. The stream's
		// deadline bounds the hold, a cancel of the transfer ends it.
		release, err := s.o.Repositories.Hold(ctx, t.GetRepositoryId())
		if err != nil {
			return nil, sourceError(err)
		}
		defer release()
		if repoRoot, _, err = s.o.Repositories.OpenRoot(ctx, t.GetRepositoryId(), 0); err != nil {
			return nil, sourceError(err)
		}
		defer func() { _ = repoRoot.Close(context.Background()) }()
		if repo, err = repoRoot.MeasureTree(ctx, lim); err != nil {
			return nil, sourceError(err)
		}
	}
	// M2, D10: the stream's deadline follows the measured bytes (data and
	// repository), journaled before the stream starts.
	budget := StreamBudget(uint64(max(0, data.Bytes)) + uint64(max(0, repo.Bytes)))
	ctx, cancelStream := context.WithTimeout(ctx, budget)
	defer cancelStream()
	unlock = s.lock(id)
	j.Deadline = time.Now().Add(budget)
	err = s.o.Store.SaveTransfer(ctx, j, nil)
	unlock()
	if err != nil {
		return nil, err
	}
	// D28, D40: only the pinned peer; any other certificate gets no byte.
	peer, err := s.o.Peer(ctx, t.GetTargetUrl(), t.GetTargetSpkiSha256())
	if err != nil {
		s.o.Logger.Warn("transfer target refused before connecting", "transfer_id", j.TransferID, "error", err.Error())
		return nil, failure("transfer_target_unavailable")
	}
	defer peer.CloseIdleConnections()
	pr, pw := io.Pipe()
	produced := make(chan produceResult, 1)
	go func() {
		r := s.produce(ctx, j, pw, src.root, data, repoRoot, repo)
		_ = pw.CloseWithError(r.err)
		produced <- r
	}()
	base := strings.TrimSuffix(t.GetTargetUrl(), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/transfers/"+t.GetTransferId()+"/stream", pr)
	if err != nil {
		_ = pr.CloseWithError(err)
		<-produced
		return nil, errInvalid
	}
	req.Header.Set("Authorization", "Bearer "+t.GetToken())
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := peer.Do(req)
	_ = pr.CloseWithError(errStopped)
	result := <-produced
	if err != nil {
		if errors.Is(err, safehttp.ErrPeerKeyMismatch) || result.err == nil || errors.Is(result.err, errStopped) {
			s.o.Logger.Warn("transfer stream failed", "transfer_id", j.TransferID, "error", err.Error())
			return nil, failure("transfer_target_unavailable")
		}
		return nil, sourceError(result.err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return nil, failure(responseCode(resp))
	}
	if result.err != nil {
		return nil, sourceError(result.err)
	}
	stats := result.data
	out := &daemonv1.TransferOutOutcome{Attempt: j.Attempt, DataBytes: uint64(max(0, data.Bytes)), RepositoryBytes: uint64(max(0, repo.Bytes)), Entries: uint64(max(0, stats.Entries+result.repo.Entries)),
		SkippedSpecialFiles: clampU32(stats.Skipped + result.repo.Skipped), SkippedSymlinks: clampU32(stats.SkippedSymlinks + result.repo.SkippedSymlinks), SkippedSample: sanitizedSample(stats.SkippedNames)}
	return out, nil
}

type produceResult struct {
	data, repo fs.WalkStats
	err        error
}

// produce writes the framed body: each section header carries the measured
// size, and each StreamTree walk is bounded by it, so a tree that grew since
// the measurement fails the attempt.
func (s *Service) produce(ctx context.Context, j *store.TransferJournal, w io.Writer, root *fs.Root, data fs.WalkStats, repoRoot *fs.Root, repo fs.WalkStats) produceResult {
	var r produceResult
	section := func(kind uint8, root *fs.Root, measured fs.WalkStats, out *fs.WalkStats) error {
		h, err := Section{Kind: kind, Size: measured.Bytes}.MarshalBinary()
		if err != nil {
			return err
		}
		if _, err = w.Write(h); err != nil {
			return err
		}
		lim := s.o.Limits
		lim.MaxTotalBytes = max(1, measured.Bytes)
		var report func(archive.Progress)
		if kind == SectionData {
			report = func(p archive.Progress) {
				s.sampleProgress(&daemonv1.TransferProgress{TransferId: j.TransferID, Attempt: j.Attempt, Side: daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, Phase: daemonv1.TransferPhase_TRANSFER_PHASE_STREAMING, BytesDone: uint64(max(0, p.ProcessedBytes)), BytesTotal: uint64(max(0, measured.Bytes))})
			}
		}
		res, err := archive.StreamTree(ctx, root, w, lim, report)
		*out = res.WalkStats
		return err
	}
	if r.err = section(SectionData, root, data, &r.data); r.err != nil {
		return r
	}
	if repoRoot != nil {
		r.err = section(SectionRepository, repoRoot, repo, &r.repo)
	}
	return r
}

// sourceError maps a source-side walk or stream error.
func sourceError(err error) error {
	var f runtime.Failure
	switch {
	case errors.As(err, &f):
		return err
	case errors.Is(err, fs.ErrBusy):
		return failure("server_busy")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return failure("transfer_target_unavailable")
	case errors.Is(err, archive.ErrLimit), errors.Is(err, fs.ErrLimitExceeded):
		return failure("archive_limit_exceeded")
	}
	return failure("storage_failed")
}

// responseCode reads the target's problem code (bounded); a code outside the
// stream's catalog is transfer_target_unavailable.
func responseCode(resp *http.Response) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&p)
	switch apierrors.Code(p.Code) {
	case apierrors.TransferTargetInsufficient, apierrors.TransferVerificationFailed, apierrors.TokenExpired, apierrors.TokenInvalid,
		apierrors.ValidationFailed, apierrors.Conflict, apierrors.ArchiveEntryUnsafe, apierrors.ArchiveInvalid, apierrors.ArchiveLimitExceeded,
		apierrors.DiskReserveExceeded, apierrors.StorageFailed:
		return p.Code
	}
	return "transfer_target_unavailable"
}

func clampU32(n int64) uint32 {
	if n <= 0 {
		return 0
	}
	if n > 1<<32-1 {
		return 1<<32 - 1
	}
	return uint32(n)
}

// sanitizedSample keeps at most 16 relative names of at most 256 bytes
// without control characters (TransferOutOutcome.skipped_sample).
func sanitizedSample(names []string) []string {
	var out []string
	for _, n := range names {
		if len(out) == 16 {
			break
		}
		n = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				return -1
			}
			return r
		}, n)
		for len(n) > 256 {
			_, size := utf8.DecodeLastRuneInString(n)
			n = n[:len(n)-size]
		}
		if n != "" && !strings.HasPrefix(n, "/") {
			out = append(out, n)
		}
	}
	return out
}

// CancelSource releases the source's write fence for transferID; the
// server stays stopped (D9). An unknown transfer answers fence_released
// false.
func (s *Service) CancelSource(ctx context.Context, serverID, transferID string) (*daemonv1.CancelTransferOutcome, error) {
	unlock := s.lock(serverID)
	defer unlock()
	j, err := s.o.Store.Transfer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	// TASK-0105 H1 follow-up: a canceled transfer never fences this server
	// again, also when its TransferOut arrives late.
	if err = s.Tombstone(ctx, transferID, serverID); err != nil {
		return nil, err
	}
	if j == nil || j.TransferID != transferID || j.Side != store.TransferSource {
		return &daemonv1.CancelTransferOutcome{State: daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNKNOWN}, nil
	}
	// L1: a running stream ends before the fence goes, and the durable
	// fence is cleared before the in-memory one is released.
	s.mu.Lock()
	src := s.sources[serverID]
	var running chan struct{}
	if src != nil && src.running != nil {
		src.cancel()
		running = src.running
	}
	s.mu.Unlock()
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err = s.o.Store.ClearTransfer(ctx, serverID, transferID); err != nil {
		return nil, err
	}
	s.releaseSource(serverID)
	s.dropProgress(transferID)
	return &daemonv1.CancelTransferOutcome{State: daemonv1.CancelTransferState_CANCEL_TRANSFER_STATE_UNSPECIFIED, FenceReleased: true}, nil
}
