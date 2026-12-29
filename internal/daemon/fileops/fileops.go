// Package fileops runs the asynchronous compress and extract operations of
// the File API (SPEC-0003 § 4, D9–D11, D27, D29, D44, D48): journaled in the
// daemon store, run by a node-wide FIFO pool, registered with the revocation
// authority for their whole life, and cleaned up in repeated, bounded,
// identity-checked and journaled steps that a restart resumes.
//
// A merge into an existing directory (D58) is not atomic: before its first
// publication the phase "publishing" is journaled, a stop keeps what it
// published (Partial), and it is never resumed, because the credential may
// be gone by then. It leaves its staging directory behind also when it
// succeeds, so it goes through the same cleanup before it is final.
//
// Archives are read and written only through internal/daemon/archive on a
// root acquired from the root registry; every recovery-area entry an
// operation causes is tagged with its ID in the manifest (store.WithTempOwner),
// so cleanup removes exactly those entries and only by proven identity.
package fileops

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Limits of § Limits.
const (
	Workers       = 4
	MaxQueued     = 32
	ListWindow    = 24 * time.Hour
	ListLimit     = 50
	StepTimeout   = 30 * time.Second
	BackoffMin    = time.Second
	BackoffMax    = 60 * time.Second
	ProgressEvery = time.Second
	// SlowCompressions bounds the tar.bz2 and tar.xz compressions that run at
	// the same time on the node (D59); others wait in the queue, where the
	// store admits store.MaxSlowOperations of them, store.MaxSlowPerUser per
	// user.
	SlowCompressions = 2
	// SlowOperations bounds these and the extractions that need one of the
	// archive.MaxHelpers helpers (D60) together, so that one worker is always
	// left for the operations that are done in a moment.
	SlowOperations = Workers - 1
)

// place is what an operation needs besides a worker. The node has only a few
// of each kind, and an operation that needs one is store.FileOperation.Slow.
type place int

const (
	noPlace place = iota
	compressionPlace
	helperPlace
)

var placesOf = [...]int{compressionPlace: SlowCompressions, helperPlace: archive.MaxHelpers}

// places counts the places that are taken.
type places [len(placesOf)]int

// Catalog codes of file operations.
const (
	CodeCanceled    = "operation_canceled"
	CodeInterrupted = "operation_interrupted"
	CodeRevoked     = "session_revoked"
	CodeStale       = "authorization_unavailable"
	CodeTimeout     = "file_operation_timeout"
)

// ErrBusy: the server already has an open operation, or the node queue or its
// part for slow operations is full.
var ErrBusy = errors.New("fileops: operation slot taken")

// ErrNotFound: unknown or foreign operation ID.
var ErrNotFound = errors.New("fileops: operation not found")

var errCanceled = errors.New("fileops: canceled by the user")

// ErrDeleting refuses operations of a server being deleted (SPEC-0005 D63).
var ErrDeleting = runtime.Failure("server_deleting")

// errDeleted cancels the operations of a server being deleted.
var errDeleted = errors.New("fileops: canceled for the server's deletion")

// Roots acquires server roots (the root registry).
type Roots interface {
	Acquire(ctx context.Context, serverID string) (*fs.Root, func(), error)
}

// Store is the durable part (internal/daemon/store).
type Store interface {
	InsertFileOperation(ctx context.Context, op *store.FileOperation, maxQueued int) error
	InsertPullOperation(ctx context.Context, op *store.FileOperation, perServer int) error
	UpdateFileOperation(ctx context.Context, op *store.FileOperation) error
	FileOperation(ctx context.Context, id string) (*store.FileOperation, error)
	FileOperations(ctx context.Context, serverID string, since time.Time, limit int) ([]*store.FileOperation, error)
}

// Owned lists the manifest records an operation caused.
type Owned interface {
	Owned(ctx context.Context, rootID, owner string) ([]fs.TempRecord, error)
}

// Manager runs file operations.
type Manager struct {
	Fenced    func(context.Context, string) bool
	Store     Store
	Manifest  Owned
	Roots     Roots
	Authority *revocation.Authority
	Limits    archive.Limits
	Logger    *slog.Logger
	// Hook injects pauses and crashes in tests at "started" (after the
	// watermark check, before the archive call), "publishing" (the phase is
	// journaled, nothing is published), "published" (after journaled
	// progress of a publishing merge) and "cleanup-step" (after a
	// journaled cleanup step); "final" reports a journaled final state. A
	// hook error stops the operation's goroutine as a crash would (nothing
	// more is written).
	Hook func(point string, op *store.FileOperation) error
	// StepTimeout overrides StepTimeout (tests).
	StepTimeout time.Duration
	// Pull configures pulls from a URL (SPEC-0014 D13, D39, D76).
	Pull PullConfig

	mu      sync.Mutex
	cond    *sync.Cond
	queue   []string
	slow    map[string]places // running SlowOperations by user
	places  places            // the same of all users
	ops     map[string]*live
	closed  bool
	wg      sync.WaitGroup
	baseCtx context.Context
	stop    context.CancelFunc
	// SPEC-0005 D63: servers whose deletion stopped their workers, and the
	// goroutines per server that may hold its root (run or cleanup).
	deleting map[string]bool
	holding  map[string]int
}

// live is the in-memory part of an open operation.
type live struct {
	serverID   string
	userID     string
	place      place
	cancel     context.CancelCauseFunc // set while running
	unregister func()
	closeCause error         // a revocation or staleness that arrived while queued
	done       chan struct{} // closed when the operation's goroutine ended
	doneOnce   sync.Once
}

// finished closes done once (Wait).
func (l *live) finished() {
	if l.done != nil {
		l.doneOnce.Do(func() { close(l.done) })
	}
}

func (m *Manager) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

func (m *Manager) hook(point string, op *store.FileOperation) error {
	if m.Hook != nil {
		return m.Hook(point, op)
	}
	return nil
}

func (m *Manager) init() {
	if m.ops == nil {
		m.ops, m.slow = map[string]*live{}, map[string]places{}
		m.cond = sync.NewCond(&m.mu)
	}
	if m.deleting == nil {
		m.deleting, m.holding = map[string]bool{}, map[string]int{}
	}
}

// hold counts a goroutine that may hold serverID's root; false when the
// server is being deleted (nothing new may start).
func (m *Manager) hold(serverID string) bool {
	if m.Fenced != nil && m.Fenced(context.Background(), serverID) {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	if m.deleting[serverID] {
		return false
	}
	m.holding[serverID]++
	return true
}

func (m *Manager) unhold(serverID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holding[serverID]--
	if m.holding[serverID] <= 0 {
		delete(m.holding, serverID)
	}
	m.cond.Broadcast()
}

func (m *Manager) deletingServer(serverID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleting[serverID]
}

// CancelServer is the worker fence of SPEC-0005 D63 for file operations
// (archive, extract and, once it exists, pull-from-URL): new submissions of
// serverID fail server_deleting, queued ones finish canceled, running ones
// are canceled and their cleanup is abandoned (the deletion purges the whole
// root), and it returns once every operation goroutine of the server has
// exited and released its root. Idempotent.
func (m *Manager) CancelServer(ctx context.Context, serverID string) error {
	m.mu.Lock()
	m.init()
	m.deleting[serverID] = true
	var ids []string
	for id, l := range m.ops {
		if l.serverID == serverID {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.closeOp(id, errDeleted)
	}
	stop := context.AfterFunc(ctx, func() {
		m.mu.Lock()
		m.cond.Broadcast()
		m.mu.Unlock()
	})
	defer stop()
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.holding[serverID] > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.cond.Wait()
	}
	return nil
}

// Resume applies the restart column of the state machine before the API
// starts: queued → failed (operation_interrupted); running → cleaning
// (pending failed, operation_interrupted); cleaning → cleanup resumed. It
// runs one cleanup pass per open operation synchronously; operations whose
// cleanup is not finished continue in the background with backoff.
func (m *Manager) Resume(ctx context.Context) error {
	m.mu.Lock()
	m.init()
	m.mu.Unlock()
	open, err := m.Store.FileOperations(ctx, "", time.Time{}, 100000)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, op := range open {
		switch op.State {
		case store.OpQueued:
			op.State, op.ErrorType, op.FinishedAt = store.OpFailed, CodeInterrupted, now
		case store.OpRunning:
			op.State, op.PendingState, op.ErrorType = store.OpCleaning, store.OpFailed, CodeInterrupted
			// An entry may have been published without its journal entry.
			op.Partial = op.Mode == store.ExtractMerge && op.Phase == store.PhasePublishing
		}
		if err = m.Store.UpdateFileOperation(ctx, op); err != nil {
			return err
		}
		if op.State != store.OpCleaning {
			continue
		}
		if done := m.cleanupPass(ctx, op); !done {
			m.retryCleanup(op)
		}
	}
	return nil
}

// Start runs the worker pool until Close.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.init()
	m.baseCtx, m.stop = context.WithCancel(ctx)
	m.mu.Unlock()
	for range Workers {
		m.wg.Go(m.worker)
	}
	m.wg.Go(func() {
		<-m.baseCtx.Done()
		m.mu.Lock()
		m.closed = true
		m.cond.Broadcast()
		m.mu.Unlock()
	})
}

// Close stops the workers (running operations end as at a restart).
func (m *Manager) Close() {
	m.mu.Lock()
	stop := m.stop
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	m.wg.Wait()
}

// Submit journals a queued operation (one open per server, MaxQueued queued
// per node and the bounds of slow ones, all in one transaction) and registers
// it.
func (m *Manager) Submit(ctx context.Context, op *store.FileOperation) error {
	if m.Fenced != nil && m.Fenced(ctx, op.ServerID) {
		return runtime.Failure("server_restoring")
	}
	m.mu.Lock()
	m.init()
	m.mu.Unlock()
	if m.deletingServer(op.ServerID) {
		return ErrDeleting
	}
	op.ID = ids.New(ids.FileOperation)
	op.State = store.OpQueued
	op.CreatedAt = time.Now()
	op.TotalBytes = -1
	need := placeFor(op)
	op.Slow = need != noPlace
	if err := m.Store.InsertFileOperation(ctx, op, MaxQueued); err != nil {
		if errors.Is(err, store.ErrOperationSlot) {
			return ErrBusy
		}
		return err
	}
	l := &live{serverID: op.ServerID, userID: op.UserID, place: need, done: make(chan struct{})}
	m.mu.Lock()
	m.ops[op.ID] = l
	m.mu.Unlock()
	id := op.ID
	l.unregister = m.Authority.Register(revocation.Session{UserID: op.UserID, ServerID: op.ServerID, AuthVersion: op.AuthVersion, GrantGeneration: op.GrantGeneration, Close: func(reason error) { m.closeOp(id, reason) }})
	m.mu.Lock()
	m.queue = append(m.queue, id)
	m.cond.Broadcast() // not only workers wait on cond
	m.mu.Unlock()
	return nil
}

// placeFor returns the place op needs. A compression says it by its format; an
// extraction is Slow if whoever submits it has seen a format that needs the
// helper (archive.NeedsHelper).
func placeFor(op *store.FileOperation) place {
	f := archive.Format(op.Format)
	switch {
	case op.Kind == "compress" && (f == archive.FormatTarBzip2 || f == archive.FormatTarXz):
		return compressionPlace
	case op.Kind == "extract" && op.Slow:
		return helperPlace
	}
	return noPlace
}

// closeOp is the Authority's Close: a revocation or staleness ends the
// operation (queued → final; running → cancel its work).
func (m *Manager) closeOp(id string, reason error) {
	m.mu.Lock()
	l := m.ops[id]
	if l == nil {
		m.mu.Unlock()
		return
	}
	if l.cancel != nil {
		l.cancel(reason)
		m.mu.Unlock()
		return
	}
	l.closeCause = reason
	m.mu.Unlock()
	m.finishQueued(id, reason)
}

// finishQueued ends a queued operation without running it.
func (m *Manager) finishQueued(id string, reason error) {
	ctx, cancel := context.WithTimeout(context.Background(), StepTimeout)
	defer cancel()
	m.mu.Lock()
	if !m.dequeueLocked(id) {
		m.mu.Unlock()
		return // a worker took it; it sees closeCause
	}
	l := m.ops[id]
	delete(m.ops, id)
	m.mu.Unlock()
	if l != nil && l.unregister != nil {
		l.unregister()
	}
	if l != nil {
		defer l.finished()
	}
	op, err := m.Store.FileOperation(ctx, id)
	if err != nil || op == nil || op.State != store.OpQueued {
		return
	}
	op.FinishedAt = time.Now()
	switch {
	case errors.Is(reason, errCanceled), errors.Is(reason, errDeleted):
		op.State, op.ErrorType = store.OpCanceled, CodeCanceled
	case errors.Is(reason, revocation.ErrRevoked):
		op.State, op.ErrorType = store.OpCanceled, CodeRevoked
	default:
		op.State, op.ErrorType = store.OpFailed, CodeStale
	}
	m.write(op)
}

func (m *Manager) dequeueLocked(id string) bool {
	for i, q := range m.queue {
		if q == id {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			return true
		}
	}
	return false
}

func (m *Manager) worker() {
	for {
		m.mu.Lock()
		id, l := m.nextLocked()
		for id == "" && !m.closed {
			m.cond.Wait()
			id, l = m.nextLocked()
		}
		m.mu.Unlock()
		if id == "" {
			return
		}
		if l == nil {
			continue
		}
		m.execute(id, l)
		if l.place != noPlace {
			m.mu.Lock()
			m.takeLocked(l, -1)
			m.cond.Broadcast()
			m.mu.Unlock()
		}
	}
}

// nextLocked takes the first queued operation that may run now: one that needs
// a place waits until one is free, the ones behind it do not. The turn goes to
// the first of a user who has no slow one running, if one waits (S-09). It
// returns "" when there is none or the manager is closed.
func (m *Manager) nextLocked() (string, *live) {
	if m.closed {
		return "", nil
	}
	for i, id := range m.queue {
		l := m.ops[id]
		if l != nil && l.place != noPlace {
			if !m.freeLocked(l) {
				continue
			}
			for j, other := range m.queue[i:] {
				if o := m.ops[other]; o != nil && o.place != noPlace && m.slow[o.userID] == (places{}) && m.freeLocked(o) {
					i, id, l = i+j, other, o
					break
				}
			}
			m.takeLocked(l, 1)
		}
		m.queue = append(m.queue[:i], m.queue[i+1:]...)
		return id, l
	}
	return "", nil
}

// freeLocked reports whether l may take its place now. A helper may work for an
// hour and the node has two, so a user with several servers gets only one.
func (m *Manager) freeLocked(l *live) bool {
	return m.places[l.place] < placesOf[l.place] &&
		m.places[compressionPlace]+m.places[helperPlace] < SlowOperations &&
		(l.place != helperPlace || m.slow[l.userID][helperPlace] == 0)
}

// takeLocked counts the place of l as taken with 1 and as given back with -1.
func (m *Manager) takeLocked(l *live, n int) {
	m.places[l.place] += n
	of := m.slow[l.userID]
	if of[l.place] += n; of == (places{}) {
		delete(m.slow, l.userID)
	} else {
		m.slow[l.userID] = of
	}
}

// execute runs one operation from queued to a final state.
func (m *Manager) execute(id string, l *live) {
	base := m.baseCtx
	defer func() {
		m.mu.Lock()
		delete(m.ops, id)
		m.mu.Unlock()
		if l.unregister != nil {
			l.unregister()
		}
		l.finished()
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(base), StepTimeout)
	op, err := m.Store.FileOperation(ctx, id)
	cancel()
	if err != nil || op == nil || op.State != store.OpQueued {
		return
	}
	if !m.hold(op.ServerID) {
		op.State, op.ErrorType, op.FinishedAt = store.OpCanceled, CodeCanceled, time.Now()
		m.write(op)
		return
	}
	defer m.unhold(op.ServerID)
	root, release, err := m.Roots.Acquire(base, op.ServerID)
	if err != nil {
		op.State, op.ErrorType, op.FinishedAt = store.OpFailed, rootCode(err), time.Now()
		m.write(op)
		return
	}
	defer release()
	work, stopWork := context.WithCancelCause(context.WithoutCancel(base))
	defer stopWork(nil)
	stopOnShutdown := context.AfterFunc(base, func() { stopWork(errShutdown) })
	defer stopOnShutdown()
	m.mu.Lock()
	l.cancel = stopWork
	if l.closeCause != nil {
		stopWork(l.closeCause)
	}
	m.mu.Unlock()
	op.State, op.StartedAt = store.OpRunning, time.Now()
	if op.Kind == "extract" {
		op.Phase = store.PhaseExtracting
	}
	if !m.write(op) {
		return
	}
	if err = m.Authority.Check(revocation.Session{UserID: op.UserID, ServerID: op.ServerID, AuthVersion: op.AuthVersion, GrantGeneration: op.GrantGeneration}); err != nil {
		stopWork(err)
	}
	if err = m.hook("started", op); err != nil {
		return
	}
	var result archive.Result
	if work.Err() == nil {
		result, err = m.run(work, stopWork, root, op)
	} else {
		err = context.Cause(work)
	}
	if errors.Is(context.Cause(work), errShutdown) {
		return // the daemon stops: the restart moves the operation to cleaning
	}
	merge := op.Kind == "extract" && op.Mode == store.ExtractMerge
	if err == nil && (work.Err() == nil || merge) {
		op.Entries, op.ProcessedBytes, op.Skipped = int64(result.Entries), result.Bytes, int64(result.Skipped)
		op.Published = result.Published
		if op.Kind == "extract" {
			op.SkippedBy = skippedBy(result.SkippedBy)
		}
		if !merge {
			op.State, op.FinishedAt = store.OpSucceeded, time.Now()
			m.write(op)
			return
		}
		// A cancel that arrives after the last entry changes nothing any more.
		op.State, op.PendingState = store.OpCleaning, store.OpSucceeded
	} else {
		if merge && result.Published > 0 {
			op.Published, op.Partial = result.Published, true
			op.Skipped, op.SkippedBy = int64(result.Skipped), skippedBy(result.SkippedBy)
		}
		op.State = store.OpCleaning
		op.PendingState, op.ErrorType = pending(context.Cause(work), err)
	}
	if !m.write(op) {
		return
	}
	if !m.cleanupLoop(base, root, op) {
		return
	}
}

var errShutdown = errors.New("fileops: daemon shutting down")

var errJournal = errors.New("fileops: journal write failed")

// run calls the archive package with progress reported at most once per
// second and at a merge's first publication. Recovery-area entries created
// under ctx are tagged with op.ID. crash ends ctx for a test's hook.
func (m *Manager) run(ctx context.Context, crash context.CancelCauseFunc, root *fs.Root, op *store.FileOperation) (archive.Result, error) {
	ctx = store.WithTempOwner(ctx, op.ID)
	if op.DenylistBypass {
		ctx = fs.BypassDenylist(ctx)
	}
	last := time.Time{}
	report := func(p archive.Progress) {
		first := p.Published > 0 && op.Published == 0
		if !first && time.Since(last) < ProgressEvery {
			return
		}
		last = time.Now()
		op.Entries, op.ProcessedBytes, op.TotalBytes = int64(p.Entries), p.ProcessedBytes, p.TotalBytes
		op.Published = p.Published
		if op.Kind == "extract" {
			by := skippedBy(p.SkippedBy)
			op.SkippedBy, op.Skipped = by, by.Links+by.Specials+by.Conflicts+by.Denied
		}
		m.write(op)
		if p.Published > 0 && m.hook("published", op) != nil {
			crash(errShutdown)
		}
	}
	publishing := func() error {
		op.Phase = store.PhasePublishing
		if !m.write(op) {
			return errJournal
		}
		if err := m.hook("publishing", op); err != nil {
			crash(errShutdown)
			return err
		}
		return nil
	}
	limits := m.Limits
	if !op.Slow {
		// The file has become another one since the submission. Without a
		// place it gets no helper and is refused.
		limits.Helper = nil
	}
	switch op.Kind {
	case "extract":
		staging, err := root.CreateStaging(ctx, "extract-"+op.ID)
		if err != nil {
			return archive.Result{}, err
		}
		if op.Mode == store.ExtractMerge {
			return archive.Merge(ctx, root, op.Inputs[0], op.Destination, staging, limits, publishing, report)
		}
		return archive.Extract(ctx, root, op.Inputs[0], op.Destination, staging, limits, report)
	case "compress":
		return archive.Compress(ctx, root, op.Inputs, op.Destination, archive.Format(op.Format), m.Limits, report)
	}
	return archive.Result{}, archive.ErrInvalid
}

func skippedBy(s archive.Skips) *store.SkippedEntries {
	return &store.SkippedEntries{Links: int64(s.Links), Specials: int64(s.Specials), Conflicts: int64(s.Conflicts), Denied: int64(s.Denied)}
}

// pending maps how the work ended to the final state and code (§ 4).
func pending(cause, err error) (string, string) {
	switch {
	case errors.Is(cause, errCanceled), errors.Is(cause, errDeleted), errors.Is(cause, revocation.ErrRestoring):
		return store.OpCanceled, CodeCanceled
	case errors.Is(cause, revocation.ErrRevoked):
		return store.OpCanceled, CodeRevoked
	case errors.Is(cause, revocation.ErrStale):
		return store.OpFailed, CodeStale
	}
	return store.OpFailed, Code(err)
}

// Code maps an archive or fs error to a catalog code.
func Code(err error) string {
	switch {
	case err == nil:
		return "internal"
	case errors.Is(err, fs.ErrDenied):
		// SPEC-0014 D15: a denied member, target or pull target.
		return "file_denied"
	case errors.Is(err, archive.ErrUnsafeEntry), errors.Is(err, fs.ErrInvalidPath):
		return "archive_entry_unsafe"
	case errors.Is(err, archive.ErrLimit):
		return "archive_limit_exceeded"
	case errors.Is(err, archive.ErrInvalid):
		return "archive_invalid"
	case errors.Is(err, archive.ErrUnavailable):
		return "host_requirement_failed"
	case errors.Is(err, archive.ErrDestination), errors.Is(err, fs.ErrExists):
		return "file_exists"
	case errors.Is(err, fs.ErrUsageUnknown):
		return "disk_usage_unknown"
	case errors.Is(err, fs.ErrQuotaExceeded):
		return "quota_exceeded"
	case errors.Is(err, fs.ErrNoSpace):
		return "disk_reserve_exceeded"
	case errors.Is(err, fs.ErrNotFound), errors.Is(err, fs.ErrOutsideRoot):
		return "not_found"
	case errors.Is(err, fs.ErrSymlinkRefused), errors.Is(err, fs.ErrHardlinkRefused), errors.Is(err, fs.ErrNotRegular):
		return "file_type_unsupported"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(err.Error(), "idle timeout"):
		return CodeTimeout
	case errors.Is(err, fs.ErrBusy):
		// A write waited 10 s for a quota repair's gate, as in FileCode.
		return "server_busy"
	}
	return "internal"
}

func rootCode(err error) string {
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return "internal"
}

// write journals op; false means the journal failed (logged), and the
// operation stops as at a crash: the restart resumes it.
func (m *Manager) write(op *store.FileOperation) bool {
	ctx, cancel := context.WithTimeout(context.Background(), StepTimeout)
	defer cancel()
	if err := m.Store.UpdateFileOperation(ctx, op); err != nil {
		m.logger().Error("file operation journal write failed", "operation_id", op.ID, "error", err.Error())
		return false
	}
	if op.Final() {
		_ = m.hook("final", op)
	}
	return true
}

func (m *Manager) stepTimeout() time.Duration {
	if m.StepTimeout > 0 {
		return m.StepTimeout
	}
	return StepTimeout
}

// cleanupLoop runs cleanup passes with backoff until the operation is final.
// false means it stopped early (shutdown or an injected crash).
func (m *Manager) cleanupLoop(base context.Context, root *fs.Root, op *store.FileOperation) bool {
	retry := backoff.New(BackoffMin, BackoffMax)
	for {
		if m.deletingServer(op.ServerID) {
			// The deletion purges the whole root (D63, D64).
			m.finalize(op, false)
			return true
		}
		done, ok := m.cleanupWith(root, op)
		if !ok {
			return false
		}
		if done {
			return true
		}
		if !backoff.Wait(base, retry.Next()) {
			return false
		}
	}
}

// cleanupPass acquires the root and runs one pass (restart path).
func (m *Manager) cleanupPass(ctx context.Context, op *store.FileOperation) bool {
	// A retained restore owns the fs write gate. Cleanup must wait and retry
	// after that fence is released, rather than abandoning its manifest as
	// deletion does. It is not a new tenant write admission.
	if m.Fenced != nil && m.Fenced(ctx, op.ServerID) {
		return false
	}
	if !m.hold(op.ServerID) {
		if m.Fenced != nil && m.Fenced(ctx, op.ServerID) {
			return false
		}
		m.finalize(op, false)
		return true
	}
	defer m.unhold(op.ServerID)
	root, release, err := m.Roots.Acquire(ctx, op.ServerID)
	if err != nil {
		m.logger().Warn("file operation cleanup waits for its root", "operation_id", op.ID, "error_code", rootCode(err))
		return false
	}
	defer release()
	done, _ := m.cleanupWith(root, op)
	return done
}

// retryCleanup continues an unfinished restart cleanup in the background.
func (m *Manager) retryCleanup(op *store.FileOperation) {
	m.wg.Go(func() {
		retry := backoff.New(BackoffMin, BackoffMax)
		for {
			m.mu.Lock()
			base := m.baseCtx
			m.mu.Unlock()
			var stop <-chan struct{}
			if base != nil {
				stop = base.Done()
			}
			if !backoff.WaitChan(stop, retry.Next()) {
				return
			}
			if m.cleanupPass(context.Background(), op) {
				return
			}
		}
	})
}

// cleanupWith runs bounded, journaled RemoveRecovery steps over the entries
// the operation caused, each under its own context (never the work
// context). It finalizes once every recorded entry is verified gone, or
// when an identity cannot be proven (left in place, logged). ok is false
// when a hook stopped it.
func (m *Manager) cleanupWith(root *fs.Root, op *store.FileOperation) (done, ok bool) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), m.stepTimeout())
		records, err := m.Manifest.Owned(ctx, op.ServerID, op.ID)
		cancel()
		if err != nil {
			m.logger().Warn("file operation cleanup step failed", "operation_id", op.ID, "error", err.Error())
			return false, true
		}
		if len(records) == 0 {
			m.finalize(op, false)
			return true, true
		}
		rec := records[0]
		step, cancel := context.WithTimeout(context.Background(), m.stepTimeout())
		// A step that is not done leaves the record; the loop lists the
		// records again, so the next bounded step continues the removal.
		_, err = root.RemoveRecovery(step, rec)
		cancel()
		op.CleanupSteps++
		op.LastCleanupAt = time.Now()
		if !m.write(op) {
			return false, false
		}
		if e := m.hook("cleanup-step", op); e != nil {
			return false, false
		}
		switch {
		case errors.Is(err, fs.ErrIdentityUnproven):
			m.logger().Warn("file operation cleanup left an unproven entry in place", "operation_id", op.ID, "name", rec.Name, "cleanup_unproven", true)
			m.finalize(op, true)
			return true, true
		case err != nil:
			m.logger().Warn("file operation cleanup step failed", "operation_id", op.ID, "error", err.Error())
			return false, true
		}
	}
}

func (m *Manager) finalize(op *store.FileOperation, unproven bool) {
	op.State = op.PendingState
	if op.State == "" {
		op.State = store.OpFailed
	}
	op.PendingState = ""
	op.FinishedAt = time.Now()
	if m.write(op) {
		m.logger().Info("file operation finished", "operation_id", op.ID, "state", op.State, "error_code", op.ErrorType, "cleanup_unproven", unproven)
	}
}

// Get returns an operation of serverID.
func (m *Manager) Get(ctx context.Context, serverID, id string) (*store.FileOperation, error) {
	if !ids.Valid(ids.FileOperation, id) {
		return nil, ErrNotFound
	}
	op, err := m.Store.FileOperation(ctx, id)
	if err != nil {
		return nil, err
	}
	if op == nil || op.ServerID != serverID {
		return nil, ErrNotFound
	}
	return op, nil
}

// List returns the operations of the last 24 h, newest first, at most 50.
func (m *Manager) List(ctx context.Context, serverID string) ([]*store.FileOperation, error) {
	return m.Store.FileOperations(ctx, serverID, time.Now().Add(-ListWindow), ListLimit)
}

// Cancel cancels an operation: queued → canceled; running → its work is
// canceled (→ cleaning); cleaning and final states are unchanged (no-op).
func (m *Manager) Cancel(ctx context.Context, serverID, id string) (*store.FileOperation, error) {
	op, err := m.Get(ctx, serverID, id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.init()
	l := m.ops[id]
	if l != nil && l.cancel != nil {
		l.cancel(errCanceled)
		m.mu.Unlock()
		return op, nil
	}
	if l != nil {
		l.closeCause = errCanceled // a worker may have dequeued it already
	}
	m.mu.Unlock()
	if op.State == store.OpQueued {
		m.finishQueued(id, errCanceled)
		return m.Get(ctx, serverID, id)
	}
	return op, nil
}
