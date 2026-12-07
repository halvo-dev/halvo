// Package roots is the root registry of SPEC-0003 § 1 (D20, D31, D32, S5,
// S8): it opens the fs.Root of each server's data directory on first use,
// shares it between every File API request, SFTP session and file
// operation, reconciles its usage every 5 min while open, and closes it
// 10 min after the last release. It calls SPEC-0002's idempotent ensure and
// the D50 layout before opening and passes the SPEC-0002 options (owner from
// the idmap resolver), the shared ledger and the recovery area with the
// durable manifest to fs.New. It holds no domain state (ADR-0026).
package roots

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/layout"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Errors with catalog codes.
var (
	ErrNotFound = runtime.Failure("not_found")
	ErrNotReady = runtime.Failure("server_not_ready")
	ErrInternal = runtime.Failure("internal")
	// ErrDeleting refuses acquisitions of a retired server (SPEC-0005 D47
	// (2), the daemon.yaml server_deleting of D73).
	ErrDeleting = runtime.Failure("server_deleting")
)

// Timing of § 1 and § Limits.
const (
	IdleClose       = 10 * time.Minute
	ReconcileEvery  = 5 * time.Minute
	ReconcileJitter = 30 * time.Second
)

// Servers is the server manager side (internal/daemon/server).
type Servers interface {
	FileServer(ctx context.Context, id string) (server.FileServer, error)
}

// Storage is the data-directory side (internal/daemon/datadir, SPEC-0004
// § 1.9): a non-mutating check before a root opens, and the shared live
// quota policy and repair gate of each root identity (D56, D76).
type Storage interface {
	Check(ctx context.Context, id string, limit int64) error
	Identity(id string, limit int64) datadir.Identity
}

// Layout is the D50 layout (internal/daemon/layout).
type Layout interface {
	Ensure(ctx context.Context, id string) error
	DataPath(id string) string
	RecoveryPath(id string) string
}

// Config configures a Registry.
type Config struct {
	WriteFenced func(context.Context, string) bool
	Servers     Servers
	Storage     Storage
	Layout      Layout
	// GetSpec reads a server's spec from the panel when the node holds none
	// (an M1 server whose journal was pruned, S8).
	GetSpec  func(ctx context.Context, id string) (*daemonv1.ServerSpec, error)
	Options  fs.Options
	Ledger   *fs.Ledger
	Manifest fs.TempManifest
	Logger   *slog.Logger
	// HostReserve is --disk-reserve for host-account roots (D64).
	HostReserve int64
	// Open replaces fs.New (tests count opens).
	Open func(ctx context.Context, path string, cfg fs.Config) (*fs.Root, error)
	// CloseSessions closes every console, file and SFTP session of a
	// server, also without a revocation entry (Retire, S-03).
	CloseSessions func(serverID string)
	// Denylists holds the egg file denylists (SPEC-0014 D36); every root
	// opened for a server gets that server's source. Nil enforces nothing
	// (tests of other packages).
	Denylists *Denylists
	// DrainWait is how long Retire waits for holders before it force-closes
	// (30 s, D47 (2)); tests shorten it.
	DrainWait time.Duration
}

// Registry is the node's root registry.
type Registry struct {
	cfg Config

	mu      sync.Mutex
	entries map[string]*entry
	closed  bool
	wg      sync.WaitGroup
	// live holds every entry of a server until its root is closed,
	// including entries retired by a generation change that still have
	// holders; retired servers refuse acquisitions (D47 (2)).
	live     map[string]map[*entry]struct{}
	deleting map[string]bool

	// Acquisitions counts successful acquisitions (S-02 instrumentation).
	Acquisitions atomic.Int64
	// Opens counts fs.New calls.
	Opens atomic.Int64
}

type entry struct {
	id      string
	quota   int64
	gen     uint64
	root    *fs.Root
	refs    int
	retired bool
	ready   chan struct{} // closed once root or err is set
	err     error
	idle    *time.Timer
	stop    chan struct{}
	halted  sync.Once
	// gone is closed once the entry holds no root any more (closed, or
	// never opened).
	gone     chan struct{}
	goneOnce sync.Once
}

func (e *entry) finished() { e.goneOnce.Do(func() { close(e.gone) }) }

func (e *entry) halt() { e.halted.Do(func() { close(e.stop) }) }

// New returns a registry.
func New(cfg Config) *Registry {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Open == nil {
		cfg.Open = fs.New
	}
	return &Registry{cfg: cfg, entries: map[string]*entry{}, live: map[string]map[*entry]struct{}{}, deleting: map[string]bool{}}
}

// Acquire returns the shared root of serverID and its release function,
// which must be called exactly once on every exit path.
func (r *Registry) Acquire(ctx context.Context, serverID string) (*fs.Root, func(), error) {
	if !ids.Valid(ids.Server, serverID) {
		return nil, nil, ErrNotFound
	}
	if r.retired(serverID) {
		return nil, nil, ErrDeleting
	}
	info, err := r.cfg.Servers.FileServer(ctx, serverID)
	if err != nil {
		return nil, nil, ErrInternal
	}
	if !info.Known {
		return nil, nil, ErrNotFound
	}
	if !info.Provisioned || info.VolumeFailed {
		return nil, nil, ErrNotReady
	}
	size := info.DiskBytes
	if size == 0 && r.cfg.GetSpec != nil {
		spec, e := r.cfg.GetSpec(ctx, serverID)
		if e != nil {
			return nil, nil, ErrNotReady
		}
		size, info.Generation = resources.DiskLimit(spec), spec.GetGeneration()
		info.Denylist = spec.GetFileDenylist()
	}
	if size != 0 && r.cfg.Denylists != nil {
		// SPEC-0014 D36: the list of the spec this acquisition is based on
		// (the journaled spec, or the panel's for a node without one).
		r.cfg.Denylists.Set(serverID, info.Generation, info.Denylist)
	}
	if size == 0 || size < resources.UnlimitedDisk {
		return nil, nil, ErrNotReady
	}
	e, fresh, err := r.entry(serverID, size, info.Generation)
	if err != nil {
		return nil, nil, err
	}
	if fresh {
		r.open(ctx, e, info.VolumeReady)
	}
	select {
	case <-e.ready:
	case <-ctx.Done():
		r.release(e)
		return nil, nil, ctx.Err()
	}
	r.mu.Lock()
	root, openErr := e.root, e.err
	if openErr == nil && r.deleting[serverID] {
		// Retired between the open and this hand-out (D47 (2)).
		openErr = ErrDeleting
	}
	r.mu.Unlock()
	if openErr != nil || root == nil {
		r.release(e)
		if openErr == nil {
			openErr = ErrNotReady
		}
		return nil, nil, openErr
	}
	r.Acquisitions.Add(1)
	var once sync.Once
	return root, func() { once.Do(func() { r.release(e) }) }, nil
}

// entry returns the current entry of id with one reference taken; fresh
// means the caller opens it. A new quota or generation retires the old entry
// (it closes when its last holder releases it, D20).
func (r *Registry) entry(id string, quota int64, gen uint64) (*entry, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, false, ErrNotReady
	}
	if r.deleting[id] {
		return nil, false, ErrDeleting
	}
	if e := r.entries[id]; e != nil {
		// The quota is a live policy shared by every handle of the root
		// identity (SPEC-0004 D56): a changed limit never retires a root.
		if gen == 0 || e.gen == 0 || e.gen == gen {
			e.refs++
			if e.idle != nil {
				e.idle.Stop()
				e.idle = nil
			}
			return e, false, nil
		}
		e.retired = true
		delete(r.entries, id)
		r.maybeCloseLocked(e)
	}
	e := &entry{id: id, quota: quota, gen: gen, refs: 1, ready: make(chan struct{}), stop: make(chan struct{}), gone: make(chan struct{})}
	r.entries[id] = e
	if r.live[id] == nil {
		r.live[id] = map[*entry]struct{}{}
	}
	r.live[id][e] = struct{}{}
	return e, true, nil
}

// open runs ensure, the layout and fs.New for a fresh entry.
func (r *Registry) open(parent context.Context, e *entry, volumeReady bool) {
	// The open is shared by every waiter: a canceled first request must
	// not fail the others (volume ensure has its own bound, SPEC-0002).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 6*time.Minute)
	defer cancel()
	err := r.prepare(ctx, e.id, e.quota, volumeReady)
	var root *fs.Root
	if err == nil {
		r.Opens.Add(1)
		cfg := fs.Config{QuotaBytes: e.quota}
		if r.cfg.Storage != nil {
			identity := r.cfg.Storage.Identity(e.id, e.quota)
			cfg = fs.Config{Policy: identity.Policy, Gate: identity.Gate}
		}
		root, err = r.cfg.Open(ctx, r.cfg.Layout.DataPath(e.id), fs.Config{
			QuotaBytes:       cfg.QuotaBytes,
			Policy:           cfg.Policy,
			Gate:             cfg.Gate,
			HostReserveBytes: r.cfg.HostReserve,
			Options:          r.cfg.Options,
			Ledger:           r.cfg.Ledger,
			RecoveryDir:      r.cfg.Layout.RecoveryPath(e.id),
			TempManifest:     r.cfg.Manifest,
			RootID:           e.id,
			Logger:           r.cfg.Logger,
			Denylist:         r.denylist(e.id),
		})
		if err != nil {
			r.cfg.Logger.Error("server root not opened", "server_id", e.id, "error", err.Error())
			err = ErrInternal
		}
	}
	r.mu.Lock()
	if err == nil && r.deleting[e.id] {
		// SPEC-0005 D47 (2), D63: an opener that finishes after Retire
		// never publishes its root; it is closed here and every waiter gets
		// server_deleting.
		e.retired = true
		if r.entries[e.id] == e {
			delete(r.entries, e.id)
		}
		e.err = ErrDeleting
		close(e.ready)
		r.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if cerr := root.Close(closeCtx); cerr != nil {
			r.cfg.Logger.Warn("server root close failed", "server_id", e.id, "error", cerr.Error())
		}
		cancel()
		r.mu.Lock()
		r.goneLocked(e)
		r.mu.Unlock()
		return
	}
	e.root, e.err = root, err
	if err != nil {
		e.retired = true
		if r.entries[e.id] == e {
			delete(r.entries, e.id)
		}
		r.goneLocked(e)
	} else if e.retired && e.refs == 0 {
		// Retired while opening (Retire) and every waiter left.
		r.maybeCloseLocked(e)
	} else if !r.closed {
		r.wg.Go(func() { r.reconcile(e) })
	}
	close(e.ready)
	r.mu.Unlock()
	if err == nil {
		r.cfg.Logger.Info("server root opened", "server_id", e.id, "quota_bytes", e.quota)
	}
}

// denylist is the server's denylist source, nil without Denylists.
func (r *Registry) denylist(id string) *fs.DenylistSource {
	if r.cfg.Denylists == nil {
		return nil
	}
	return r.cfg.Denylists.Source(id)
}

// prepare is the non-mutating storage check of SPEC-0004 § 1.9 (an
// unfinished migration answers storage_migration_required, a foreign
// project storage_failed, a missing directory server_not_ready) and the D50
// layout. It never provisions: a server without a data directory is
// server_not_ready until its next start repairs it.
func (r *Registry) prepare(ctx context.Context, id string, size int64, volumeReady bool) error {
	if r.cfg.Storage != nil {
		if err := r.cfg.Storage.Check(ctx, id, size); err != nil {
			code := runtime.Code(err)
			r.cfg.Logger.Warn("server data directory not usable", "server_id", id, "error_code", code)
			switch code {
			case "storage_migration_required", "storage_failed":
				return runtime.Failure(code)
			}
			return ErrNotReady
		}
	} else if !volumeReady {
		return ErrNotReady
	}
	if err := r.cfg.Layout.Ensure(ctx, id); err != nil {
		if !errors.Is(err, layout.ErrInUse) {
			r.cfg.Logger.Error("server data directory layout failed", "server_id", id, "error", err.Error())
		}
		return ErrNotReady
	}
	return nil
}

func (r *Registry) release(e *entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.refs--
	if e.refs > 0 {
		return
	}
	if e.retired || r.closed {
		r.maybeCloseLocked(e)
		return
	}
	if e.root != nil && e.idle == nil {
		e.idle = time.AfterFunc(IdleClose, func() { r.idleClose(e) })
	}
}

func (r *Registry) idleClose(e *entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.refs > 0 || e.retired {
		return
	}
	e.retired = true
	if r.entries[e.id] == e {
		delete(r.entries, e.id)
	}
	r.maybeCloseLocked(e)
}

// maybeCloseLocked closes a retired entry without holders.
func (r *Registry) maybeCloseLocked(e *entry) {
	if e.refs > 0 || e.root == nil {
		if e.refs == 0 && e.root == nil && isClosed(e.ready) {
			r.goneLocked(e)
		}
		return
	}
	root := e.root
	e.root = nil
	e.halt()
	r.wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := root.Close(ctx); err != nil {
			r.cfg.Logger.Warn("server root close failed", "server_id", e.id, "error", err.Error())
		}
		r.mu.Lock()
		r.goneLocked(e)
		r.mu.Unlock()
	})
}

// goneLocked records that e holds no root any more.
func (r *Registry) goneLocked(e *entry) {
	if set := r.live[e.id]; set != nil {
		delete(set, e)
		if len(set) == 0 {
			delete(r.live, e.id)
		}
	}
	e.halt()
	e.finished()
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (r *Registry) retired(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleting[id]
}

// DrainWait is the drained phase's wait for holders (D47 (2)).
const DrainWait = 30 * time.Second

// Retire is the drained phase of SPEC-0005 D47 (2): from now on every
// acquisition of serverID fails server_deleting (also after a daemon
// restart, when the deletion calls it again), the reconciler stops, the
// server's sessions are closed (CloseSessions, also without a revocation
// entry), and it waits until every handle is released and every root of
// the server is closed. After DrainWait the remaining sessions are closed
// again and the roots force-closed under their holders, and it waits once
// more; still held after that, or ctx ending, is an error (the step is
// retried). Idempotent.
func (r *Registry) Retire(ctx context.Context, serverID string) error {
	r.mu.Lock()
	r.deleting[serverID] = true
	if e := r.entries[serverID]; e != nil {
		e.retired = true
		delete(r.entries, serverID)
		if e.idle != nil {
			e.idle.Stop()
			e.idle = nil
		}
		e.halt()
		r.maybeCloseLocked(e)
	}
	r.mu.Unlock()
	if r.cfg.CloseSessions != nil {
		r.cfg.CloseSessions(serverID)
	}
	wait := r.cfg.DrainWait
	if wait <= 0 {
		wait = DrainWait
	}
	if r.waitGone(ctx, serverID, wait) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.cfg.Logger.Warn("server root still held after the drain wait; force-closing its sessions and roots", "server_id", serverID)
	if r.cfg.CloseSessions != nil {
		r.cfg.CloseSessions(serverID)
	}
	r.forceClose(serverID)
	if r.waitGone(ctx, serverID, wait) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("roots: server root still held after the forced close")
}

// waitGone waits up to d until no entry of id holds a root.
func (r *Registry) waitGone(ctx context.Context, id string, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		r.mu.Lock()
		var next *entry
		for e := range r.live[id] {
			next = e
			break
		}
		r.mu.Unlock()
		if next == nil {
			return true
		}
		select {
		case <-next.gone:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// forceClose closes every open root of id under its holders; their later
// releases find the entry already closed.
func (r *Registry) forceClose(id string) {
	r.mu.Lock()
	var roots []*fs.Root
	for e := range r.live[id] {
		e.retired = true
		e.halt()
		if !isClosed(e.ready) {
			// An opener still runs: it is never acknowledged here; its
			// completion closes the root it made (open) and signals gone.
			continue
		}
		if e.root != nil {
			roots = append(roots, e.root)
			e.root = nil
		}
		r.goneLocked(e)
	}
	r.mu.Unlock()
	for _, root := range roots {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := root.Close(ctx); err != nil {
			r.cfg.Logger.Warn("server root force-close failed", "server_id", id, "error", err.Error())
		}
		cancel()
	}
}

// Retired reports whether serverID was retired (tests).
func (r *Registry) Retired(serverID string) bool { return r.retired(serverID) }

// reconcile runs DiskUsage every 5 min ± 30 s while the entry is open
// (fs.New already reconciled at open).
func (r *Registry) reconcile(e *entry) {
	for {
		jitter := time.Duration(rand.Int64N(int64(2*ReconcileJitter))) - ReconcileJitter //nolint:gosec // scheduling jitter
		timer := time.NewTimer(ReconcileEvery + jitter)
		select {
		case <-e.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		r.mu.Lock()
		root := e.root
		r.mu.Unlock()
		if root == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		if _, err := root.DiskUsage(ctx); err != nil {
			r.cfg.Logger.Warn("server disk usage not reconciled; allocations wait for the next reconciliation", "server_id", e.id, "error", err.Error())
		}
		cancel()
	}
}

// Evict retires the entry of serverID (the migration's quiescing, SPEC-0004
// § 4): it closes once its holders release it; new acquisitions are refused
// by the storage check while the migration blocks the server.
func (r *Registry) Evict(serverID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.entries[serverID]; e != nil {
		e.retired = true
		delete(r.entries, serverID)
		r.maybeCloseLocked(e)
	}
}

// Usage reports the last reconciled usage of an open root (statvfs, the
// usage of EntryList); ok is false when the root is not open.
func (r *Registry) Usage(serverID string) (used, quota int64, reconciledAt time.Time, ok bool) {
	r.mu.Lock()
	e := r.entries[serverID]
	var root *fs.Root
	if e != nil {
		root = e.root
	}
	r.mu.Unlock()
	if root == nil {
		return 0, 0, time.Time{}, false
	}
	_, used, reconciledAt = root.UsageState()
	return used, root.QuotaBytes(), reconciledAt, true
}

// Open reports whether serverID has an open root (tests).
func (r *Registry) Open(serverID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[serverID]
	return e != nil && e.root != nil
}

// Close closes every root once released and stops reconciliation.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	for id, e := range r.entries {
		e.retired = true
		delete(r.entries, id)
		if e.idle != nil {
			e.idle.Stop()
		}
		e.halt()
		r.maybeCloseLocked(e)
	}
	r.mu.Unlock()
	r.wg.Wait()
}
