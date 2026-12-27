//go:build linux || darwin

// Package transfer is the daemon side of SPEC-0011 server transfers: the
// target's claim, staging receive, verification and commit, the source's
// stop, write fence and outgoing stream, and the cancellation of both sides
// (D3–D11, D22, D24, D26–D30, D35, D37, D40, D41, D44, D47).
//
// Server files are touched only through internal/daemon/fs and the transfer
// stream only through internal/daemon/archive (StreamTree on the source,
// ExtractTransferStream into a restore staging tree on the target); outbound
// HTTP goes only through safehttp.PinnedPeer (D28). The journal is in the
// local store (ADR-0026); the stream token and the repository password are
// held only in memory for their attempt.
package transfer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Storage provisions and opens server data directories (datadir, layout and
// the shared ledger in the daemon).
type Storage interface {
	// Provision creates the server's data directory with its quota (SPEC-0004
	// admission of the disk limit); it is idempotent.
	Provision(ctx context.Context, id string, limit int64) error
	// Exists reports whether a data directory of id exists.
	Exists(id string) (bool, error)
	// OpenRoot opens the data directory's root with its recovery area.
	OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, error)
	// Gate is the repair gate of the root identity (the write fence).
	Gate(id string, limit int64) *fs.RepairGate
	// Reserve admits bytes against the data filesystem above the node reserve
	// (S-06); the reservation funds the staging writes.
	Reserve(ctx context.Context, bytes int64) (*fs.Reservation, error)
}

// Repositories provides node-local backup repositories in --backups-dir
// (SPEC-0006 D49, SPEC-0011 D26, D47).
type Repositories interface {
	Exists(id string) (bool, error)
	// MaxBytes is backup_local_max_bytes: the node's repository budget.
	MaxBytes(ctx context.Context) (int64, error)
	// Provision creates the repository directory, admitted against the
	// repository budget; it is bound to its quota only by Bind.
	Provision(ctx context.Context, id string, limit int64) error
	// OpenRoot opens the repository directory as a root with a private
	// recovery area and its repair gate.
	OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, *fs.RepairGate, error)
	// Hold keeps the daemon's backup commands out of the repository until
	// release; it waits (bounded, until ctx ends) for the commands that
	// already run on it and refuses with backup_repository_busy after that.
	Hold(ctx context.Context, id string) (release func(), err error)
	// Reserve admits bytes against the repository budget and the backups
	// filesystem (D47(3), S-06); the reservation funds the repository
	// section's staging writes. release returns both and is idempotent.
	Reserve(ctx context.Context, bytes int64) (hold *fs.Reservation, release func(), err error)
	// Bind applies the repository's quota (its self bind mount and project)
	// to the published tree; the caller holds no fence of its gate.
	Bind(ctx context.Context, id string, limit int64) error
	// CheckLayout refuses anything but the restic repository layout.
	CheckLayout(ctx context.Context, id string) error
	// Check runs restic check on the repository with its key (D26).
	Check(ctx context.Context, attemptID, id string, password secret.Secret) error
	// Remove purges and deprovisions the repository directory.
	Remove(ctx context.Context, id string) error
}

// Doer sends the stream request (safehttp.Peer).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

// Options configure a Service.
type Options struct {
	Store        *store.Store
	Storage      Storage
	Repositories Repositories
	// Peer opens the pinned client of a target (safehttp.PinnedPeer).
	Peer func(ctx context.Context, url string, spki []byte) (Doer, error)
	// Drain closes the server's sessions and drains its file operations
	// before the source fence is acquired; CloseSessions closes sessions
	// again once the fence is pending.
	Drain         func(ctx context.Context, id string) error
	CloseSessions func(id string)
	// Limits bound the stream walk and extraction (zero fields: fs defaults).
	Limits fs.RestoreLimits
	// PublishBudget bounds one publication step (zero: 10 000 entries, 1 s).
	PublishBudget fs.Budget
	Logger        *slog.Logger
}

// Service runs both sides of transfers on one node.
type Service struct {
	o Options

	mu       sync.Mutex
	targets  map[string]*target // by transfer ID
	sources  map[string]*source // by server ID
	progress map[string]*daemonv1.TransferProgress
	locks    map[string]*sync.Mutex
}

// New returns a Service; Recover must run before commands are served.
func New(o Options) (*Service, error) {
	if o.Store == nil || o.Storage == nil {
		return nil, errors.New("transfer: missing dependency")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Service{o: o, targets: map[string]*target{}, sources: map[string]*source{}, progress: map[string]*daemonv1.TransferProgress{}, locks: map[string]*sync.Mutex{}}, nil
}

// SetDrain installs the session and file-operation drain of the source
// fence; it is called once at startup, before commands are served (the
// revocation authority and file operations exist only after the manager).
func (s *Service) SetDrain(drain func(context.Context, string) error, closeSessions func(string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.o.Drain, s.o.CloseSessions = drain, closeSessions
}

// Close releases every in-memory fence and root (daemon shutdown); the
// journals stay, and Recover takes the source fences again.
func (s *Service) Close() {
	s.mu.Lock()
	targets, sources := s.targets, s.sources
	s.targets, s.sources = map[string]*target{}, map[string]*source{}
	s.mu.Unlock()
	for _, t := range targets {
		if t.cancel != nil {
			t.cancel()
		}
		t.close()
		t.finish(nil, failure("transfer_target_unavailable"))
	}
	for _, src := range sources {
		src.owner.Release()
		_ = src.root.Close(context.Background())
	}
}

// lock serializes the effects of one server's transfer journal.
func (s *Service) lock(id string) func() {
	s.mu.Lock()
	l := s.locks[id]
	if l == nil {
		l = new(sync.Mutex)
		s.locks[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Deadlines of SPEC-0011 D10, fixed at acceptance.
const (
	ClaimBudget  = 5 * time.Minute
	CommitBudget = 10 * time.Minute
	minStream    = 30 * time.Minute
	// MaxStream is the longest stream D10 allows (24 h).
	MaxStream  = 24 * time.Hour
	streamRate = 50 << 20 // bytes per second
)

// StreamBudget is max(30 min, 2 × bytes ÷ 50 MiB/s), at most 24 h (D10).
func StreamBudget(bytes uint64) time.Duration {
	seconds := 2 * (bytes / streamRate)
	if seconds > uint64(MaxStream/time.Second) {
		return MaxStream
	}
	return max(minStream, time.Duration(seconds)*time.Second)
}

// Failure is a catalog code (contracts/errors.yaml).
type Failure = runtime.Failure

func failure(code string) error { return runtime.Failure(code) }

// streamCode maps an extraction, verification or storage error to the
// catalog code of streamTransfer.
func streamCode(err error) string {
	var f runtime.Failure
	switch {
	case errors.As(err, &f):
		return string(f)
	case errors.Is(err, ErrFraming):
		return "validation_failed"
	case errors.Is(err, archive.ErrStreamMismatch), errors.Is(err, fs.ErrRestoreSealed), errors.Is(err, fs.ErrRestoreUnverified):
		return "transfer_verification_failed"
	case errors.Is(err, archive.ErrUnsafeEntry):
		return "archive_entry_unsafe"
	case errors.Is(err, archive.ErrLimit), errors.Is(err, fs.ErrLimitExceeded):
		return "archive_limit_exceeded"
	case errors.Is(err, archive.ErrInvalid), errors.Is(err, fs.ErrInvalidArgument), errors.Is(err, fs.ErrNotRegular), errors.Is(err, fs.ErrIdentityUnproven):
		return "archive_invalid"
	case errors.Is(err, fs.ErrNoSpace), errors.Is(err, fs.ErrQuotaExceeded):
		return "transfer_target_insufficient"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "transfer_target_unavailable"
	}
	return "storage_failed"
}

// percent105 is bytes + 5 % (D3), saturating.
func percent105(bytes uint64) int64 {
	if bytes > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return int64(bytes + bytes/20)
}

// sampleProgress records a TransferProgress sample (at most one per transfer
// and side is kept; the link sends the latest).
func (s *Service) sampleProgress(p *daemonv1.TransferProgress) {
	s.mu.Lock()
	s.progress[p.GetTransferId()+"/"+p.GetSide().String()] = p
	s.mu.Unlock()
}

func (s *Service) dropProgress(transferID string) {
	s.mu.Lock()
	for _, side := range []daemonv1.TransferSide{daemonv1.TransferSide_TRANSFER_SIDE_SOURCE, daemonv1.TransferSide_TRANSFER_SIDE_TARGET} {
		delete(s.progress, transferID+"/"+side.String())
	}
	s.mu.Unlock()
}

// Reports returns the current progress samples (D22: never a result).
func (s *Service) Reports() []*daemonv1.ConnectRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*daemonv1.ConnectRequest, 0, len(s.progress))
	for _, p := range s.progress {
		out = append(out, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_TransferProgress{TransferProgress: p}})
	}
	return out
}

// Fenced reports a server whose writes are fenced by a transfer: the source
// side keeps its fence until DeleteServer or CancelTransfer (D35(5)). Store
// errors fail closed.
func (s *Service) Fenced(ctx context.Context, id string) bool {
	j, err := s.o.Store.Transfer(ctx, id)
	return err != nil || (j != nil && j.Side == store.TransferSource)
}

// Tombstone records that transferID was canceled on this node, so a later,
// stale TransferOut or PrepareTransferIn of it is refused (TASK-0105 H1
// follow-up).
func (s *Service) Tombstone(ctx context.Context, transferID, serverID string) error {
	return s.o.Store.AddTransferTombstone(ctx, transferID, serverID, time.Now())
}

// Canceled reports a transfer this node recorded a cancel for. Store errors
// fail closed.
func (s *Service) Canceled(ctx context.Context, transferID string) bool {
	// The lookup is local and short: an ending caller context does not turn
	// it into a refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	ok, err := s.o.Store.TransferTombstoned(ctx, transferID)
	return err != nil || ok
}

// Journal returns the server's transfer journal (nil without one).
func (s *Service) Journal(ctx context.Context, id string) (*store.TransferJournal, error) {
	return s.o.Store.Transfer(ctx, id)
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
