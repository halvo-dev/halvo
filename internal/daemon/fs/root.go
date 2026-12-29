//go:build linux || darwin

// Package fs is the daemon's descriptor-relative server-file sandbox.
package fs

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var (
	ErrOutsideRoot     = errors.New("outside server root")
	ErrQuotaExceeded   = errors.New("server disk quota exceeded")
	ErrNoSpace         = errors.New("filesystem free reserve exceeded")
	ErrNotFound        = errors.New("file not found")
	ErrInvalidPath     = errors.New("invalid relative path")
	ErrSymlinkRefused  = errors.New("symlinks are refused")
	ErrLinkTarget      = errors.New("link target refused")
	ErrHardlinkRefused = errors.New("multiply linked files are refused")
	ErrNotRegular      = errors.New("not a regular file or directory")
	ErrLimitExceeded   = errors.New("operation limit exceeded")
	ErrExists          = errors.New("destination exists")
	ErrClosed          = errors.New("root is closed")
	ErrFenced          = errors.New("server root is fenced for restore")
	ErrIO              = errors.New("file operation failed")
	ErrUnsupported     = errors.New("required filesystem operation unsupported")
	ErrInvalidConfig   = errors.New("invalid sandbox configuration")
	ErrInvalidArgument = errors.New("invalid operation argument")
	ErrBusy            = errors.New("accounting changed during reconciliation")
	ErrNotEmpty        = errors.New("directory is not empty")
	ErrPermission      = errors.New("permission denied")
)

// Error deliberately renders only a validated relative path and a public cause.
type Error struct {
	Op, Path string
	Cause    error
}

func (e *Error) Error() string { return fmt.Sprintf("%s %q: %v", e.Op, e.Path, e.Cause) }
func (e *Error) Unwrap() error { return e.Cause }

func failure(op, name string, err error) error {
	if err == nil {
		return nil
	}
	// Invalid user input is not echoed: it could itself contain host paths.
	if validate(name, true, DefaultLimits()) != nil {
		name = "[invalid]"
	}
	return &Error{Op: op, Path: name, Cause: publicCause(err)}
}

// publicCause maps err to one sanitized sentinel; a degraded-root refusal
// keeps ErrUsageUnknown around the sanitized cause of the failed scan.
func publicCause(err error) error {
	var memory *RestoreMemoryError
	if errors.As(err, &memory) {
		return memory
	}
	var checkpoint *RestoreCheckpointError
	if errors.As(err, &checkpoint) {
		return checkpoint
	}
	var d *degradedError
	if errors.As(err, &d) {
		if d.cause == nil || errors.As(d.cause, new(*degradedError)) {
			return &degradedError{}
		}
		return &degradedError{cause: publicCause(d.cause)}
	}
	cause := ErrIO
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, ErrOutsideRoot, ErrQuotaExceeded, ErrNoSpace, ErrNotFound, ErrInvalidPath, ErrSymlinkRefused, ErrLinkTarget, ErrHardlinkRefused, ErrNotRegular, ErrLimitExceeded, ErrExists, ErrClosed, ErrFenced, ErrFenceMismatch, ErrPublishCursor, ErrRestoreSealed, ErrRestoreUnverified, ErrPublishStarted, ErrUnsupported, ErrInvalidConfig, ErrInvalidArgument, ErrIdentityUnproven, ErrPurgeCursor, ErrUsageUnknown, ErrBusy, ErrNotEmpty, ErrPermission, ErrDenylistPending, ErrDenied, ErrNameExhausted} {
		if errors.Is(err, known) {
			cause = known
			break
		}
	}
	switch {
	case errors.Is(err, unix.ENOENT):
		cause = ErrNotFound
	case errors.Is(err, unix.ELOOP):
		cause = ErrSymlinkRefused
	case errors.Is(err, unix.EXDEV):
		cause = ErrOutsideRoot
	case errors.Is(err, unix.EEXIST):
		cause = ErrExists
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.EISDIR), errors.Is(err, unix.ENXIO), errors.Is(err, unix.ENODEV):
		cause = ErrNotRegular
	case errors.Is(err, unix.EDQUOT):
		cause = ErrQuotaExceeded
	case errors.Is(err, unix.ENOSPC):
		cause = ErrNoSpace
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EOPNOTSUPP):
		cause = ErrUnsupported
	case errors.Is(err, unix.ENAMETOOLONG):
		cause = ErrLimitExceeded
	case errors.Is(err, unix.ENOTEMPTY):
		cause = ErrNotEmpty
	case errors.Is(err, unix.EINVAL):
		cause = ErrInvalidArgument
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		cause = ErrPermission
	}
	return cause
}

// Structural limits have hard bounds. Stream size and metadata duration are
// configurable budgets; streams use Config.IdleTimeout, not a total duration.
type Limits struct {
	PathBytes, Depth, PageEntries, WalkEntries, RemoveEntries int
	ReadBytes                                                 int64
	Duration                                                  time.Duration
}

func DefaultLimits() Limits {
	return Limits{PathBytes: 4096, Depth: 64, PageEntries: 256, WalkEntries: 100000, RemoveEntries: 10000, ReadBytes: 8 << 30, Duration: 30 * time.Second}
}

// Owner is the host UID/GID that owns everything a root creates (SPEC-0002
// D36, D37: the effective host IDs of the container user).
type Owner struct{ UID, GID int }

// Options are the per-root policies of a root (SPEC-0002 § fs extensions).
type Options struct {
	// MinFreeBytes is the inner reserve: free bytes the root's filesystem must
	// keep after every admission. 0 selects min(16 MiB, QuotaBytes/20), rounded
	// down to the filesystem block size; negative → ErrInvalidConfig.
	MinFreeBytes int64
	// Owner is applied with fchown to every file and directory created by
	// Create, WriteFile, Mkdir and MkdirAll before it becomes visible.
	// UID < 1 or GID < 1 → ErrInvalidConfig.
	Owner Owner
	// FileMode and DirMode are the permission bits of new files and
	// directories, applied with fchmod (umask-independent). 0 selects 0644 and
	// 0755; bits outside 0777 → ErrInvalidConfig.
	FileMode, DirMode iofs.FileMode
}

// Config requires an explicit positive quota and a non-root owner.
type Config struct {
	QuotaBytes int64
	Policy     *QuotaPolicy
	Gate       *RepairGate
	ScanBudget ScanBudget
	// HostAccount selects (device, 0), using HostReserveBytes as the host
	// reserve once and omitting the commitments provider (D64). Policy overrides it.
	HostAccount bool
	// HostReserveBytes is the node reserve, separate from the inner reserve.
	// Zero selects 1 GiB. Integrations pass --disk-reserve here (D64, D86).
	HostReserveBytes      int64
	Options               Options // replaces the former Config.MinFreeBytes
	Limits                Limits
	IdleTimeout           time.Duration
	ReservationChunkBytes int64
	// Ledger is the daemon's shared disk reservation account (SPEC-0003
	// D5, S1). Nil uses a package-wide ledger (tests, development callers);
	// the daemon passes its one Ledger to every root and to every other
	// host-filesystem reservation.
	Ledger *Ledger
	// RecoveryDir, TempManifest and RootID enable the private recovery area
	// (SPEC-0003 D44, D48, D50): every private temporary file of
	// Create/WriteFile and every staging directory lives in RecoveryDir,
	// recorded durably in TempManifest (keyed by RootID, the server ID)
	// before creation and confirmed with its identity after. RecoveryDir is
	// an operator-selected host directory outside the root, on the same
	// filesystem, owned by the daemon with mode 0700 and never mounted into a
	// container (`<server-dir>/<id>/recovery` next to the root `…/data`);
	// provisioning creates it (SPEC-0002, SPEC-0004). The three are set
	// together or not at all (ErrInvalidConfig); an unacceptable RecoveryDir
	// fails New. Without them Root.RecoveryActive is false: archive and SFTP
	// refuse such a root, and Create/WriteFile keep the earlier in-place
	// temporary names (legacy callers until TASK-0023 configures every root).
	RecoveryDir  string
	TempManifest TempManifest
	RootID       string
	// Logger receives recovery-area findings (refused area, unproven
	// identities). Nil uses slog.Default. No host path is logged.
	Logger *slog.Logger
	// Denylist is the server's egg file denylist source (SPEC-0014 D15,
	// DenylistSource): one per server, shared by every Root opened for it,
	// so a re-opened root never loses the list. Nil enforces no denylist
	// (trusted roots: migration, backup and restore sandboxes, tests).
	Denylist *DenylistSource
}

// maxIDs bounds owner IDs to the 32-bit Unix ID space without the -1 value
// that fchown treats as "unchanged".
const maxID = 1<<32 - 2

// innerReserve is the default inner reserve of SPEC-0002 D36.
func innerReserve(quota, block int64) int64 {
	reserve := min(16<<20, quota/20)
	return reserve / block * block
}

func normalize(cfg Config) (Config, error) {
	o := cfg.Options
	if set := cfg.TempManifest != nil; set != (cfg.RootID != "") || set != (cfg.RecoveryDir != "") {
		return cfg, ErrInvalidConfig
	}
	quota, host := cfg.QuotaBytes, cfg.HostAccount
	if cfg.Policy != nil {
		quota, host = cfg.Policy.Get()
	}
	if !validPolicy(quota, host) || o.MinFreeBytes < 0 || cfg.HostReserveBytes < 0 || o.Owner.UID < 1 || o.Owner.GID < 1 || o.Owner.UID > maxID || o.Owner.GID > maxID || o.FileMode&^0777 != 0 || o.DirMode&^0777 != 0 || cfg.ScanBudget.MaxEntries < 0 || cfg.ScanBudget.MaxEntries > 10000000 || cfg.ScanBudget.MaxDuration < 0 || cfg.ScanBudget.MaxDuration > 24*time.Hour {
		return cfg, ErrInvalidConfig
	}
	if cfg.HostReserveBytes == 0 {
		cfg.HostReserveBytes = 1 << 30
	}
	if o.FileMode == 0 {
		cfg.Options.FileMode = 0644
	}
	if o.DirMode == 0 {
		cfg.Options.DirMode = 0755
	}
	d := DefaultLimits()
	for _, v := range []struct {
		p   *int
		max int
	}{{&cfg.Limits.PathBytes, d.PathBytes}, {&cfg.Limits.Depth, d.Depth}, {&cfg.Limits.PageEntries, d.PageEntries}, {&cfg.Limits.WalkEntries, 1000000}, {&cfg.Limits.RemoveEntries, d.RemoveEntries}} {
		if *v.p == 0 {
			*v.p = v.max
			if v.p == &cfg.Limits.WalkEntries {
				*v.p = d.WalkEntries
			}
		}
		if *v.p < 1 || *v.p > v.max {
			return cfg, ErrLimitExceeded
		}
	}
	if cfg.Limits.ReadBytes == 0 {
		cfg.Limits.ReadBytes = d.ReadBytes
	}
	if cfg.Limits.Duration == 0 {
		cfg.Limits.Duration = d.Duration
	}
	if cfg.Limits.ReadBytes < 1 || cfg.Limits.Duration < 1 {
		return cfg, ErrLimitExceeded
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = 30 * time.Second
	}
	if cfg.IdleTimeout < 0 {
		return cfg, ErrInvalidConfig
	}
	if cfg.ReservationChunkBytes == 0 {
		cfg.ReservationChunkBytes = 8 << 20
	}
	if cfg.ReservationChunkBytes < 0 || cfg.ReservationChunkBytes > math.MaxInt64-(1<<20) {
		return cfg, ErrInvalidConfig
	}
	return cfg, nil
}

func validate(name string, rootOK bool, limits Limits) error {
	if len(name) > limits.PathBytes {
		return ErrLimitExceeded
	}
	if name == "." && rootOK {
		return nil
	}
	if name == "" || !utf8.ValidString(name) || strings.ContainsAny(name, "\x00\\") {
		return ErrInvalidPath
	}
	if strings.HasPrefix(name, "/") {
		return ErrOutsideRoot
	}
	parts := strings.Split(name, "/")
	if len(parts) > limits.Depth {
		return ErrLimitExceeded
	}
	// The private recovery area is never a tenant path (SPEC-0003 D44).
	if parts[0] == recoveryDir {
		return ErrInvalidPath
	}
	for _, part := range parts {
		if part == ".." {
			return ErrOutsideRoot
		}
		if part == "" || part == "." || len(part) > 255 {
			return ErrInvalidPath
		}
	}
	return nil
}

type Root struct {
	root           *os.Root
	dir            *os.File
	cfg            Config
	closed         bool // guarded by the shared root-identity metadata gate
	gate           chan struct{}
	accounting     *filesystemAccount
	hostAccounting *filesystemAccount
	usageState     *usageAccount
	key            string
	// copyFunding is the caller's ledger reservation that funds CopyTree's
	// content windows into this root (CopyOptions.Funding), guarded by the
	// filesystem account mutex; nil outside a funded copy.
	copyFunding *Reservation
	// tmp pins the private recovery area (Config.RecoveryDir) when one is
	// configured; nil otherwise.
	tmp    *os.File
	logger *slog.Logger
	// onRemove runs between the denylist check and a removal (tests).
	onRemove func()
}

// New opens a trusted, operator-provided server root once. Tenant input must
// never select this host path; the parent must be inaccessible to containers.
func New(ctx context.Context, trustedPath string, cfg Config) (*Root, error) {
	if err := ctx.Err(); err != nil {
		return nil, failure("new", ".", err)
	}
	cfg, err := normalize(cfg)
	if err != nil {
		return nil, failure("new", ".", err)
	}
	anchor, err := os.OpenRoot(trustedPath)
	if err != nil {
		return nil, failure("new", ".", err)
	}
	dir, err := anchor.Open(".")
	if err != nil {
		_ = anchor.Close()
		return nil, failure("new", ".", err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	r := &Root{root: anchor, dir: dir, cfg: cfg, gate: make(chan struct{}, 1), logger: logger}
	// Probe the required resolver now, never silently weaken it on old Linux.
	probe, err := openAt(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		_ = dir.Close()
		_ = anchor.Close()
		return nil, failure("new", ".", err)
	}
	_ = probe.Close()
	if err = probePlatform(int(dir.Fd())); err != nil {
		_ = dir.Close()
		_ = anchor.Close()
		return nil, failure("new", ".", err)
	}
	if r.cfg.Options.MinFreeBytes == 0 {
		_, block, e := space(int(dir.Fd()))
		if e != nil {
			_ = dir.Close()
			_ = anchor.Close()
			return nil, failure("new", ".", e)
		}
		quota, host := cfg.QuotaBytes, cfg.HostAccount
		if cfg.Policy != nil {
			quota, host = cfg.Policy.Get()
		}
		if host {
			r.cfg.Options.MinFreeBytes = r.cfg.HostReserveBytes
		} else {
			r.cfg.Options.MinFreeBytes = innerReserve(quota, block)
		}
	}
	if cfg.TempManifest != nil {
		// The area is opened first, so the initial scan charges its content.
		if r.tmp, err = r.openRecoveryDir(cfg.RecoveryDir); err != nil {
			_ = dir.Close()
			_ = anchor.Close()
			return nil, failure("new", ".", err)
		}
		rootProject, e1 := projectOf(r.dir)
		tempProject, e2 := projectOf(r.tmp)
		if e1 != nil || e2 != nil || rootProject != tempProject {
			_ = r.tmp.Close()
			_ = dir.Close()
			_ = anchor.Close()
			return nil, failure("new", ".", ErrInvalidConfig)
		}
	}
	initCtx, cancel := context.WithTimeout(ctx, r.scanDuration())
	defer cancel()
	first, err := r.attach(initCtx)
	if err == nil && cfg.TempManifest != nil {
		if err = r.recoverFiles(initCtx, first); err != nil {
			r.detach()
		}
	}
	if err != nil {
		if r.tmp != nil {
			_ = r.tmp.Close()
		}
		_ = dir.Close()
		_ = anchor.Close()
		return nil, failure("new", ".", err)
	}
	return r, nil
}

// RecoveryActive reports whether the root has its private recovery area
// (D44, D50). archive and SFTP refuse a root without one (fail closed).
func (r *Root) RecoveryActive() bool { return r.tmp != nil }

func (r *Root) enter(ctx context.Context) (context.Context, func(), error) {
	return r.enterDuration(ctx, r.cfg.Limits.Duration)
}

func (r *Root) enterDuration(ctx context.Context, duration time.Duration) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, duration)
	select {
	case r.gate <- struct{}{}:
	case <-ctx.Done():
		cancel()
		return ctx, func() {}, ctx.Err()
	}
	released := false
	done := func() {
		if !released {
			released = true
			<-r.gate
			cancel()
		}
	}
	if err := ctx.Err(); err != nil {
		done()
		return ctx, func() {}, err
	}
	if r.closed {
		done()
		return ctx, func() {}, ErrClosed
	}
	return ctx, done, nil
}

func (r *Root) Close(ctx context.Context) error {
	_, done, err := r.enter(ctx)
	if errors.Is(err, ErrClosed) {
		return nil
	}
	if err != nil {
		return failure("close", ".", err)
	}
	defer done()
	r.closed = true
	r.detach()
	var tmpErr error
	if r.tmp != nil {
		tmpErr = r.tmp.Close()
	}
	return failure("close", ".", errors.Join(tmpErr, r.dir.Close(), r.root.Close()))
}

func (r *Root) open(name string, flags int) (*os.File, error) {
	return openAt(int(r.dir.Fd()), name, flags, 0)
}

func checkFile(f *os.File, directoryOK bool) (iofs.FileInfo, error) {
	i, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !i.Mode().IsRegular() && (!directoryOK || !i.IsDir()) {
		return nil, ErrNotRegular
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if i.Mode().IsRegular() && st.Nlink != 1 {
		return nil, ErrHardlinkRefused
	}
	return i, nil
}

func (r *Root) Stat(ctx context.Context, name string) (iofs.FileInfo, error) {
	_, done, err := r.enter(ctx)
	if err != nil {
		return nil, failure("stat", name, err)
	}
	defer done()
	if err = validate(name, true, r.cfg.Limits); err != nil {
		return nil, failure("stat", name, err)
	}
	st, err := nodeStatAt(int(r.dir.Fd()), name)
	if err == nil {
		err = checkNode(st, true)
	}
	if err != nil {
		return nil, failure("stat", name, err)
	}
	return nodeInfo{name: path.Base(name), st: st}, nil
}

// Reader exposes no writable descriptor, seek, truncate or kernel copy bypass.
// The caller owns Close. The context and byte cap apply to every Read.
type Reader struct {
	file      *os.File
	ctx       context.Context
	cancel    context.CancelFunc
	remaining int64
	maxBytes  int64
	name      string
	progress  func()
	opened    Entry // snapshot at Open, the fallback of Stat
}

// ReadAt reads len(p) bytes at off with pread on the checked descriptor
// (SPEC-0003 D5). It never moves the sequential Read offset, is safe for
// concurrent use and honors the reader's idle and caller contexts. A read
// reaching beyond maxBytes returns the bytes up to maxBytes and
// ErrLimitExceeded if the file holds more; at the end of a file within the
// cap it returns io.EOF. It adds no write capability.
func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	if err := streamError(r.ctx); err != nil {
		return 0, failure("read", r.name, err)
	}
	if off < 0 {
		return 0, failure("read", r.name, ErrInvalidArgument)
	}
	if len(p) == 0 {
		return 0, nil
	}
	want := p
	if off >= r.maxBytes {
		want = nil
	} else if int64(len(p)) > r.maxBytes-off {
		want = p[:r.maxBytes-off]
	}
	n := 0
	if len(want) > 0 {
		var err error
		n, err = r.file.ReadAt(want, off)
		if n > 0 {
			r.progress()
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return n, io.EOF
			}
			return n, failure("read", r.name, err)
		}
		if len(want) == len(p) {
			return n, nil
		}
	}
	// The request reaches beyond the cap: refuse if the file holds more.
	var probe [1]byte
	if k, _ := r.file.ReadAt(probe[:], r.maxBytes); k > 0 {
		return n, failure("read", r.name, ErrLimitExceeded)
	}
	return n, io.EOF
}

// Stat describes the open file from its descriptor (fstat), so it stays
// correct after the path was renamed or replaced.
func (r *Reader) Stat() Entry {
	var st unix.Stat_t
	if err := unix.Fstat(int(r.file.Fd()), &st); err != nil {
		return r.opened
	}
	return entryOf(r.opened.Name, st, true)
}

func (r *Reader) Read(p []byte) (int, error) {
	if err := streamError(r.ctx); err != nil {
		return 0, failure("read", r.name, err)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.file.Read(p)
	r.remaining -= int64(n)
	if n > 0 {
		r.progress()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		err = failure("read", r.name, err)
	}
	return n, err
}

func (r *Reader) Close() error { r.cancel(); return failure("close", r.name, r.file.Close()) }

// Open rejects files already larger than maxBytes; zero uses the default cap.
// Concurrent growth can never make the returned reader exceed that cap.
func (r *Root) Open(ctx context.Context, name string, maxBytes int64) (*Reader, error) {
	_, done, err := r.enter(ctx)
	if err != nil {
		return nil, failure("open", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return nil, failure("open", name, err)
	}
	if err = r.denied(ctx, name, false); err != nil {
		return nil, failure("open", name, err)
	}
	if maxBytes == 0 {
		maxBytes = r.cfg.Limits.ReadBytes
	}
	if maxBytes < 0 {
		return nil, failure("open", name, ErrLimitExceeded)
	}
	f, err := checkedOpenAt(int(r.dir.Fd()), name, false)
	if err != nil {
		return nil, failure("open", name, err)
	}
	i, err := checkFile(f, false)
	if err == nil && i.Size() > maxBytes {
		err = ErrLimitExceeded
	}
	if err != nil {
		_ = f.Close()
		return nil, failure("open", name, err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, failure("open", name, err)
	}
	readCtx, progress, cancel := progressContext(ctx, r.cfg.IdleTimeout)
	return &Reader{file: f, ctx: readCtx, cancel: cancel, remaining: maxBytes, maxBytes: maxBytes, name: name, progress: progress, opened: entryOf(path.Base(name), st, true)}, nil
}

// Entry is an eager, descriptor-relative snapshot; no lazy dirent.Info survives
// a closed directory handle. Symlinks are listed, but never traversed.
type Entry struct {
	Name        string
	Mode        uint32 // Unix mode (including file type); metadata only
	Size        int64
	Addressable bool // false for names rejected by the public path policy
	// ModTime is the modification time (ns precision where available).
	ModTime time.Time
	// Identity is an opaque value over device and inode, stable while the
	// entry exists (SPEC-0003 D5, D35, D44).
	Identity Identity
	// Links is the hard link count; Open and Chmod refuse a regular file
	// with more than one.
	Links uint64
}

func entryOf(name string, st unix.Stat_t, addressable bool) Entry {
	return Entry{Name: name, Mode: rawMode(st), Size: st.Size, Addressable: addressable, ModTime: modificationTime(st), Identity: identityOf(st), Links: uint64(st.Nlink)} //nolint:unconvert,nolintlint // Nlink is uint16 on darwin
}

// ReadDir returns filesystem-order pages. Offset is bounded by WalkEntries;
// concurrent directory changes can repeat or omit entries between calls.
// Deprecated: use OpenDir and its opaque cursor for scalable sequential pages.
func (r *Root) ReadDir(ctx context.Context, name string, offset, limit int) ([]Entry, error) {
	ctx, done, err := r.enter(ctx)
	if err != nil {
		return nil, failure("readdir", name, err)
	}
	defer done()
	if err = validate(name, true, r.cfg.Limits); err != nil {
		return nil, failure("readdir", name, err)
	}
	if err = r.denied(ctx, name, true); err != nil {
		return nil, failure("readdir", name, err)
	}
	if offset < 0 || offset > r.cfg.Limits.WalkEntries || limit < 1 || limit > r.cfg.Limits.PageEntries {
		return nil, failure("readdir", name, ErrLimitExceeded)
	}
	f, err := r.open(name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return nil, failure("readdir", name, err)
	}
	defer func() { _ = f.Close() }()
	for offset > 0 {
		if err = ctx.Err(); err != nil {
			return nil, failure("readdir", name, err)
		}
		entries, e := f.ReadDir(min(offset, r.cfg.Limits.PageEntries))
		offset -= len(entries)
		if e == io.EOF {
			return []Entry{}, nil
		}
		if e != nil {
			return nil, failure("readdir", name, e)
		}
	}
	entries, err := f.ReadDir(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, failure("readdir", name, err)
	}
	result := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if err = ctx.Err(); err != nil {
			return nil, failure("readdir", name, err)
		}
		var st unix.Stat_t
		if err = unix.Fstatat(int(f.Fd()), e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, failure("readdir", name, err)
		}
		result = append(result, entryOf(e.Name(), st, validate(path.Join(name, e.Name()), false, r.cfg.Limits) == nil))
	}
	return result, nil
}

func (r *Root) parent(name string) (*os.File, string, error) {
	f, err := r.open(path.Dir(name), unix.O_RDONLY|unix.O_DIRECTORY)
	return f, path.Base(name), err
}

func inspectAt(parent *os.File, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return st, ErrSymlinkRefused
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG && st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return st, ErrNotRegular
	}
	if st.Mode&unix.S_IFMT == unix.S_IFREG && st.Nlink != 1 {
		return st, ErrHardlinkRefused
	}
	return st, nil
}

func (r *Root) Chmod(ctx context.Context, name string, mode iofs.FileMode) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("chmod", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return r.writeFailure("chmod", name, err)
	}
	f, err := checkedOpenAt(int(r.dir.Fd()), name, true)
	if err != nil {
		return r.writeFailure("chmod", name, err)
	}
	defer func() { _ = f.Close() }()
	info, err := checkFile(f, true)
	if err != nil {
		return r.writeFailure("chmod", name, err)
	}
	if err = r.denied(ctx, name, info.IsDir()); err != nil {
		return r.writeFailure("chmod", name, err)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("chmod", name, err)
	}
	token, err := r.reserve(ctx, 2*block, false)
	if err != nil {
		return r.writeFailure("chmod", name, err)
	}
	defer token.release()
	return r.writeFailure("chmod", name, f.Chmod(mode.Perm()))
}

// Chtimes sets the access and modification time of a regular file or a
// directory (SPEC-0003 D57). It changes the entry by name on the checked
// parent without following a link, so an entry swapped in after the check
// can only be another entry of the same directory, never a link's target.
// That entry then gets the times although the denylist was asked for the old
// one: a process in the container that swaps names inside one directory can
// have the times of any of its own files changed, which it can do anyway.
func (r *Root) Chtimes(ctx context.Context, name string, atime, mtime time.Time) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	defer func() { _ = parent.Close() }()
	st, err := inspectAt(parent, base)
	if err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	if err = r.denied(ctx, name, st.Mode&unix.S_IFMT == unix.S_IFDIR); err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	token, err := r.reserve(ctx, 2*block, false)
	if err != nil {
		return r.writeFailure("chtimes", name, err)
	}
	defer token.release()
	times := []unix.Timespec{timespecOf(atime), timespecOf(mtime)}
	return r.writeFailure("chtimes", name, unix.UtimesNanoAt(int(parent.Fd()), base, times, unix.AT_SYMLINK_NOFOLLOW))
}

func (r *Root) Rename(ctx context.Context, oldName, newName string) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("rename", newName, err)
	}
	defer done()
	for _, name := range []string{oldName, newName} {
		if err = validate(name, false, r.cfg.Limits); err != nil {
			return r.writeFailure("rename", name, err)
		}
	}
	src, from, err := r.parent(oldName)
	if err != nil {
		return r.writeFailure("rename", oldName, err)
	}
	defer func() { _ = src.Close() }()
	dst, to, err := r.parent(newName)
	if err != nil {
		return r.writeFailure("rename", newName, err)
	}
	defer func() { _ = dst.Close() }()
	st, err := inspectAt(src, from)
	if err != nil {
		return r.writeFailure("rename", oldName, err)
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	if isDir && strings.HasPrefix(newName, oldName+"/") {
		return r.writeFailure("rename", newName, ErrInvalidArgument)
	}
	// SPEC-0014 D15: source and target, and for a directory every
	// descendant under its old and its new name (a moved tree must neither
	// carry a denied file out of the list nor place one under it). Links in
	// the tree must not become a second name for a denied path (denyLinkTarget)
	// nor start to leave the root, with or without a list (leavingLink); a link
	// itself is never renamed (inspectAt).
	list, err := r.activeDenylist(ctx)
	if err != nil {
		return r.writeFailure("rename", oldName, err)
	}
	if err = deny(list, oldName, isDir); err != nil {
		return r.writeFailure("rename", oldName, err)
	}
	if err = deny(list, newName, isDir); err != nil {
		return r.writeFailure("rename", newName, err)
	}
	if isDir {
		move := &dirMove{from: oldName, to: newName}
		if list != nil {
			err = r.denyTree(ctx, list, src, from, move, oldName, newName)
		} else {
			err = r.keepLinksInside(ctx, src, from, move)
		}
		if err != nil {
			return r.writeFailure("rename", oldName, err)
		}
	}
	if _, err = inspectAt(dst, to); err == nil {
		return r.writeFailure("rename", newName, ErrExists)
	} else if !errors.Is(err, unix.ENOENT) {
		return r.writeFailure("rename", newName, err)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("rename", newName, err)
	}
	token, err := r.reserve(ctx, 2*block, false)
	if err != nil {
		return r.writeFailure("rename", newName, err)
	}
	defer token.release()
	err = renameExclusive(int(src.Fd()), from, int(dst.Fd()), to)
	if err == nil {
		r.rememberDirectory(int(src.Fd()), block)
		r.rememberDirectory(int(dst.Fd()), block)
	}
	return r.writeFailure("rename", newName, err)
}

// allocated charges apparent size (sparse files), actual blocks, and at least
// one filesystem block per entry (many tiny/empty files and directory metadata).
func allocated(st unix.Stat_t, block int64) int64 {
	if st.Blocks < 0 || st.Blocks > math.MaxInt64/512 {
		return math.MaxInt64
	}
	return max(block, st.Size, st.Blocks*512)
}

func add(a, b int64) (int64, error) {
	if b < 0 || a > math.MaxInt64-b {
		return 0, ErrQuotaExceeded
	}
	return a + b, nil
}

func space(fd int) (free, block int64, err error) {
	var st unix.Statfs_t
	if err = unix.Fstatfs(fd, &st); err != nil {
		return 0, 0, err
	}
	return statfsSpace(st)
}

func statfsSpace(st unix.Statfs_t) (free, block int64, err error) {
	block = blockSize(st)
	fragment := fragmentSize(st)
	if block <= 0 || block > 1<<20 || fragment <= 0 || fragment > 1<<20 {
		return 0, 0, ErrIO
	}
	if st.Bavail > uint64(math.MaxInt64)/uint64(fragment) {
		return math.MaxInt64, block, nil
	}
	bytes := st.Bavail * uint64(fragment)
	if bytes > math.MaxInt64 {
		return math.MaxInt64, block, nil
	}
	return int64(bytes), block, nil
}

// walk never follows links or crosses mounts. Every visit, batch and recursion
// is bounded; a changing tree may fail closed and never resets a usage cache.
func (r *Root) walk(ctx context.Context, dir *os.File, depth int, count *int, block int64, known map[string]inodeCharge, temps map[string]struct{}) (int64, error) {
	// Accounting must also cover a D35 restore (256 components plus the
	// recovery-area staging anchor) after restart. This is a scan bound,
	// never the tenant-facing validation depth (which stays at 64).
	if depth > 257 {
		return 0, ErrLimitExceeded
	}
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		entries, err := dir.ReadDir(r.cfg.Limits.PageEntries)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		for _, e := range entries {
			*count++
			if int64(*count) > r.scanEntries() {
				return 0, ErrLimitExceeded
			}
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			var st unix.Stat_t
			if err := unix.Fstatat(int(dir.Fd()), e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return 0, err
			}
			charge := allocated(st, block)
			key := identity(st)
			if _, skip := temps[key]; skip {
				continue
			}
			old := known[key]
			if old.names > 0 && old.each != charge {
				return 0, ErrBusy
			}
			known[key] = inodeCharge{each: charge, names: old.names + 1}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				child, err := openAt(int(dir.Fd()), e.Name(), unix.O_RDONLY|unix.O_DIRECTORY, 0)
				if err != nil {
					return 0, err
				}
				usage, err := r.walk(ctx, child, depth+1, count, block, known, temps)
				_ = child.Close()
				if err != nil {
					return 0, err
				}
				charge, err = add(charge, usage)
				if err != nil {
					return 0, err
				}
			}
			total, err = add(total, charge)
			if err != nil {
				return 0, err
			}
		}
		if errors.Is(err, io.EOF) {
			return total, nil
		}
	}
}

func (r *Root) scan(ctx context.Context, block int64, temps map[string]struct{}) (int64, map[string]inodeCharge, error) {
	dir, err := r.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = dir.Close() }()
	count := 0
	known := make(map[string]inodeCharge)
	usage, err := r.walk(ctx, dir, 0, &count, block, known, temps)
	if err != nil || r.tmp == nil {
		return usage, known, err
	}
	// The recovery area counts against the server too (D50: same filesystem
	// and quota): its staging trees and leftovers, not the in-flight temps.
	area, err := openAt(int(r.tmp.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = area.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(area.Fd()), &st); err != nil {
		return 0, nil, err
	}
	charge := allocated(st, block)
	known[identity(st)] = inodeCharge{each: charge, names: 1}
	inArea, err := r.walk(ctx, area, 0, &count, block, known, temps)
	if err == nil {
		usage, err = add(usage, charge)
	}
	if err == nil {
		usage, err = add(usage, inArea)
	}
	return usage, known, err
}

func (r *Root) DiskUsage(ctx context.Context) (int64, error) {
	ctx, done, err := r.enterDuration(ctx, r.scanDuration())
	if err != nil {
		return 0, failure("usage", ".", err)
	}
	defer done()
	usage, err := r.refresh(ctx)
	return usage, failure("usage", ".", err)
}

// SizeUnknown as the reservation of Create or WriteFile streams a source of
// unknown size (SFTP): quota is admitted in windows of ReservationChunkBytes
// as bytes arrive; a window that does not fit fails with ErrQuotaExceeded, the
// temporary file is removed and the old destination stays unchanged
// (SPEC-0003 D5). It never disables the quota.
const SizeUnknown int64 = -1

// WriteFile atomically replaces a regular destination. reservation is a hard
// upper bound on streamed bytes, reserved in full before reading the source,
// or SizeUnknown. Both the old file and the temporary copy count until
// publication. With an active denylist it is ErrNotFound when the folder of name
// was moved during the stream (Create too).
func (r *Root) WriteFile(ctx context.Context, name string, source io.Reader, reservation int64, mode iofs.FileMode) error {
	return r.write(ctx, nil, name, source, reservation, mode, false)
}

// Create publishes only if the destination is absent, atomically in the kernel.
func (r *Root) Create(ctx context.Context, name string, source io.Reader, reservation int64, mode iofs.FileMode) error {
	return r.write(ctx, nil, name, source, reservation, mode, true)
}

// CheckSpace reports whether a new file of size bytes fits into the quota and
// above the free-space reserve right now, by the rule of WriteFile: both the
// old file and its new copy count. It only compares and never reserves, not
// even for a moment: other servers on the same disk do not notice it. The
// write itself is admitted again. It lets a caller refuse a request before
// its first byte.
func (r *Root) CheckSpace(ctx context.Context, size int64) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("write", ".", err)
	}
	defer done()
	if size < 0 {
		return r.writeFailure("write", ".", ErrInvalidArgument)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("write", ".", err)
	}
	charge, err := add(size, block-1)
	if err == nil {
		charge, err = add(charge/block*block, 2*block)
	}
	if err != nil {
		return r.writeFailure("write", ".", err)
	}
	if err = r.compareAmounts(ctx, charge, charge); err != nil {
		return r.writeFailureSized("write", ".", err, size)
	}
	return nil
}

// write streams source into a private temporary file and publishes it at
// name, relative to the root or (staging != nil) to a verified staging
// directory of the recovery area.
func (r *Root) write(ctx context.Context, staging *TempRecord, name string, source io.Reader, reservation int64, mode iofs.FileMode, exclusive bool) error {
	streamCtx := ctx
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return r.writeFailure("write", name, err)
	}
	// Staging writes (restore, extract) build a private tree; extract
	// checks its targets itself (archive, D15).
	var list *Denylist // kept for the whole write (D16)
	if staging == nil {
		if list, err = r.activeDenylist(ctx); err != nil {
			return r.writeFailure("write", name, err)
		}
		if err = deny(list, name, false); err != nil {
			return r.writeFailure("write", name, err)
		}
	}
	unknown := reservation == SizeUnknown
	if (reservation < 0 && !unknown) || source == nil {
		return r.writeFailure("write", name, ErrInvalidArgument)
	}
	if unknown {
		reservation = 0
	}
	if mode == 0 {
		mode = r.cfg.Options.FileMode
	}
	base, closeBase, err := r.baseDir(staging)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	defer closeBase()
	parent, err := openAt(int(base.Fd()), path.Dir(name), unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	baseName := path.Base(name)
	defer func() { _ = parent.Close() }()
	if st, e := inspectAt(parent, baseName); e == nil {
		if exclusive {
			return r.writeFailure("write", name, ErrExists)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			return r.writeFailure("write", name, ErrNotRegular)
		}
	} else if !errors.Is(e, unix.ENOENT) {
		return r.writeFailure("write", name, e)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	// Round payload and reserve two more blocks for inode/directory overhead.
	charge, err := add(reservation, block-1)
	if err == nil {
		charge = charge / block * block
		charge, err = add(charge, 2*block)
	}
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	chunk, err := add(r.cfg.ReservationChunkBytes, block-1)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	chunk = chunk / block * block
	// The declared bound reserves tenant-local quota only. Filesystem metadata
	// is admitted now; payload space is acquired in windows after source reads.
	token, err := r.reserveAmounts(ctx, 2*block, charge)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	// The private temporary file lives in the recovery area when one is
	// configured (D44), otherwise next to the destination.
	tdir := parent
	var temp string
	var f *os.File
	var own unix.Stat_t
	created, published := false, false
	defer func() {
		// Cleanup participates in the same metadata gate as reconciliation and
		// publication, including on panic, cancellation or a closed Root. It
		// does not enter the RepairGate: removing this writer's own temporary
		// inode creates nothing a project repair must cover, and SetProjectTree
		// skips entries that vanish under it. A long repair therefore no longer
		// strands the temp and forces a rescan.
		done()
		r.gate <- struct{}{}
		defer func() { <-r.gate }()
		if created && !published {
			r.discardTemp(tdir, temp, own)
		}
		if f != nil {
			_ = f.Close()
		}
		if created {
			r.rememberDirectory(int(tdir.Fd()), block)
		}
		token.release()
	}()
	if r.cfg.TempManifest != nil {
		if r.tmp == nil {
			return r.writeFailure("write", name, errRecoveryUnavailable)
		}
		tdir = r.tmp
		temp, f, own, err = r.createRecorded(ctx, TempFile, func(int) string { return "w-" + rand.Text() }, func(n string) (*os.File, error) {
			return openAt(int(r.tmp.Fd()), n, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		})
		if err != nil {
			return r.writeFailure("write", name, err)
		}
		created = true
	} else {
		temp = ".halvo-write-" + rand.Text()
		f, err = openAt(int(parent.Fd()), temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		if err != nil {
			return r.writeFailure("write", name, err)
		}
		created = true
		if err = unix.Fstat(int(f.Fd()), &own); err != nil {
			return r.writeFailure("write", name, err)
		}
	}
	token.trackTemp(own)
	// Only transient counters remain reserved during the untrusted read. Neither
	// a filesystem lock nor this Root's metadata gate is held by the stream.
	done()
	ctx, progress, cancel := progressContext(streamCtx, r.cfg.IdleTimeout)
	defer cancel()
	buf := make([]byte, 32<<10)
	if int64(len(buf)) > chunk {
		buf = buf[:chunk]
	}
	var written, held int64 // held: the size reserved ahead (FinalSizer)
	emptyReads := 0
	for {
		if err = streamError(ctx); err != nil {
			return r.writeFailure("write", name, err)
		}
		var n int
		var readErr error
		if reader, ok := source.(ContextReader); ok {
			n, readErr = reader.ReadContext(ctx, buf)
		} else {
			n, readErr = source.Read(buf)
		}
		if n < 0 || n > len(buf) {
			return r.writeFailure("write", name, ErrIO)
		}
		if !unknown && int64(n) > reservation-written {
			return r.writeFailure("write", name, ErrQuotaExceeded)
		}
		hold := held
		if sizer, ok := source.(FinalSizer); ok && unknown {
			hold = max(held, sizer.FinalSize())
		}
		if n > 0 || hold > held {
			if err = streamError(ctx); err != nil {
				return r.writeFailure("write", name, err)
			}
			end, err := add(written, int64(n))
			if err != nil {
				return r.writeFailure("write", name, err)
			}
			if err = token.writeChunk(ctx, f, buf[:n], end, hold, charge-2*block, chunk, block, unknown); err != nil {
				return r.writeFailureSized("write", name, err, int64(n))
			}
			written, held = end, hold
			progress()
			emptyReads = 0
		} else {
			emptyReads++
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			if err = streamError(ctx); err != nil {
				return r.writeFailure("write", name, err)
			}
			return r.writeFailure("write", name, readErr)
		}
		if emptyReads > 100 {
			return r.writeFailure("write", name, io.ErrNoProgress)
		}
	}
	_, publishDone, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	defer publishDone()
	if err = token.checkPolicy(); err != nil {
		return r.writeFailure("write", name, err)
	}
	// Owner and mode are set on the private temporary inode, so the published
	// name never exists with other IDs or bits. A failure publishes nothing.
	copied, copying := source.(copySource)
	owner := r.cfg.Options.Owner
	if copying {
		if owner, err = r.copyOwner(copied.metadata); err != nil {
			return r.writeFailure("write", name, err)
		}
		mode = iofs.FileMode(rawMode(copied.metadata) & 0777)
	}
	if pm, ok := source.(PublishModer); ok {
		if m, set := pm.PublishMode(); set {
			mode = m
		}
	}
	if err = fchown(int(f.Fd()), owner); err != nil {
		return r.writeFailure("write", name, err)
	}
	if err = f.Chmod(mode.Perm()); err != nil {
		return r.writeFailure("write", name, err)
	}
	if pt, ok := source.(PublishTimer); ok {
		if atime, mtime, set := pt.PublishTimes(); set {
			times := []unix.Timespec{timespecOf(atime), timespecOf(mtime)}
			if err = unix.UtimesNanoAt(int(tdir.Fd()), temp, times, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return r.writeFailure("write", name, err)
			}
		}
	}
	if copying {
		err = unix.UtimesNanoAt(int(tdir.Fd()), temp, copyTimes(copied.metadata), unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			err = unix.Fsync(int(f.Fd()))
		}
	} else {
		err = f.Sync()
	}
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	if err = streamError(ctx); err != nil {
		return r.writeFailure("write", name, err)
	}
	// Detect path replacement/hardlinking of the temporary inode before commit.
	var byName, byFD unix.Stat_t
	if err = unix.Fstatat(int(tdir.Fd()), temp, &byName, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return r.writeFailure("write", name, err)
	}
	if err = statContent(int(f.Fd()), &byFD); err != nil {
		return r.writeFailure("write", name, err)
	}
	if byName.Dev != byFD.Dev || byName.Ino != byFD.Ino || byFD.Nlink != 1 || byFD.Size != written {
		return r.writeFailure("write", name, ErrIO)
	}
	if err = token.coverAllocated(allocated(byFD, block)); err != nil {
		return r.writeFailure("write", name, err)
	}
	if err = f.Close(); err != nil {
		return r.writeFailure("write", name, err)
	}
	f = nil
	// The denylist knows name only. Without this check a rename of the folder
	// during the stream would publish the file under a name it never saw. The
	// gate held since enterWrite keeps every other rename out until the end.
	if list != nil {
		if err = stillAt(base, parent, path.Dir(name)); err != nil {
			return r.writeFailure("write", name, err)
		}
	}
	var replaced unix.Stat_t
	replacing := unix.Fstatat(int(parent.Fd()), baseName, &replaced, unix.AT_SYMLINK_NOFOLLOW) == nil
	if exclusive {
		err = renameExclusive(int(tdir.Fd()), temp, int(parent.Fd()), baseName)
	} else {
		err = unix.Renameat(int(tdir.Fd()), temp, int(parent.Fd()), baseName)
	}
	if err != nil {
		return r.writeFailure("write", name, err)
	}
	published = true
	token.publishTemp()
	if r.cfg.TempManifest != nil {
		r.forgetRecord(temp)
	}
	var old *unix.Stat_t
	if replacing {
		old = &replaced
	}
	token.publish(byFD, old, block)
	r.rememberDirectory(int(parent.Fd()), block)
	if copying {
		return r.writeFailure("write", name, unix.Fsync(int(parent.Fd())))
	}
	return r.writeFailure("write", name, parent.Sync())
}

// stillAt returns ErrNotFound when the open directory dir is no longer the one
// at name below base.
func stillAt(base, dir *os.File, name string) error {
	now, err := openAt(int(base.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = now.Close() }()
	var a, b unix.Stat_t
	if err = unix.Fstat(int(dir.Fd()), &a); err != nil {
		return err
	}
	if err = unix.Fstat(int(now.Fd()), &b); err != nil {
		return err
	}
	if a.Dev != b.Dev || a.Ino != b.Ino {
		return ErrNotFound
	}
	return nil
}

func (r *Root) Mkdir(ctx context.Context, name string, mode iofs.FileMode) error {
	return r.mkdir(ctx, nil, name, mode, false)
}
func (r *Root) MkdirAll(ctx context.Context, name string, mode iofs.FileMode) error {
	return r.mkdir(ctx, nil, name, mode, true)
}

func (r *Root) mkdir(ctx context.Context, staging *TempRecord, name string, mode iofs.FileMode, all bool) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	if staging == nil {
		if err = r.denied(ctx, name, true); err != nil {
			return r.writeFailure("mkdir", name, err)
		}
	}
	parts := strings.Split(name, "/")
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	token, err := r.reserve(ctx, int64(len(parts))*2*block, true)
	if err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	defer token.release()
	base, closeBase, err := r.baseDir(staging)
	if err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	defer closeBase()
	dir, err := openAt(int(base.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return r.writeFailure("mkdir", name, err)
	}
	defer func() { _ = dir.Close() }()
	if mode == 0 {
		mode = r.cfg.Options.DirMode
	}
	for i, part := range parts {
		if err = ctx.Err(); err != nil {
			return r.writeFailure("mkdir", name, err)
		}
		if all || i == len(parts)-1 {
			var st unix.Stat_t
			created, e := r.mkdirAt(dir, part, mode, &st)
			if e != nil && (!all || !errors.Is(e, unix.EEXIST)) {
				return r.writeFailure("mkdir", name, e)
			}
			if created {
				r.remember(st, block, true)
			}
		}
		next, e := openAt(int(dir.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if e != nil {
			return r.writeFailure("mkdir", name, e)
		}
		r.rememberDirectory(int(dir.Fd()), block)
		_ = dir.Close()
		dir = next
	}
	return nil
}

// mkdirAt creates one directory under a private temporary name, applies the
// owner and mode through its descriptor and renames it into place without
// replace, so the published name never exists with other IDs or bits. On any
// failure the temporary directory is removed and nothing is published; an
// existing destination returns EEXIST. The caller holds the metadata gate, so
// a scan never observes the temporary name.
func (r *Root) mkdirAt(dir *os.File, part string, mode iofs.FileMode, st *unix.Stat_t) (bool, error) {
	if _, err := inspectAt(dir, part); err == nil {
		return false, unix.EEXIST
	} else if !errors.Is(err, unix.ENOENT) {
		return false, err
	}
	temp := ".halvo-mkdir-" + rand.Text()
	if err := unix.Mkdirat(int(dir.Fd()), temp, 0700); err != nil {
		return false, err
	}
	published := false
	defer func() {
		if !published {
			if e := unix.Unlinkat(int(dir.Fd()), temp, unix.AT_REMOVEDIR); e != nil && !errors.Is(e, unix.ENOENT) {
				r.invalidate(e)
			}
		}
	}()
	f, err := openAt(int(dir.Fd()), temp, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if err = fchown(int(f.Fd()), r.cfg.Options.Owner); err != nil {
		return false, err
	}
	if err = unix.Fchmod(int(f.Fd()), uint32(mode.Perm())); err != nil {
		return false, err
	}
	if err = unix.Fstat(int(f.Fd()), st); err != nil {
		return false, err
	}
	if err = renameExclusive(int(dir.Fd()), temp, int(dir.Fd()), part); err != nil {
		return false, err
	}
	published = true
	return true, nil
}

func (r *Root) Remove(ctx context.Context, name string) error    { return r.remove(ctx, name, false) }
func (r *Root) RemoveAll(ctx context.Context, name string) error { return r.remove(ctx, name, true) }

func (r *Root) remove(ctx context.Context, name string, recursive bool) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return failure("remove", name, err)
	}
	defer done()
	if err = validate(name, false, r.cfg.Limits); err != nil {
		return failure("remove", name, err)
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return failure("remove", name, err)
	}
	defer func() { _ = parent.Close() }()
	list, err := r.activeDenylist(ctx)
	if err != nil {
		return failure("remove", name, err)
	}
	var guard *denyCursor
	if list != nil {
		if guard = list.cursorOf(path.Dir(name)); guard == nil {
			return failure("remove", name, ErrDenied) // over budget: fail closed
		}
		// SPEC-0014 D15: the entry, and for a recursive removal every
		// descendant, checked before anything is removed.
		var st unix.Stat_t
		if err = unix.Fstatat(int(parent.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return failure("remove", name, err)
		}
		isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
		if err = deny(list, name, isDir); err != nil {
			return failure("remove", name, err)
		}
		if isDir && recursive {
			if err = r.denyTree(ctx, list, parent, base, nil, name); err != nil {
				return failure("remove", name, err)
			}
		}
	}
	token, err := r.reserve(ctx, 0, false)
	if err != nil {
		return failure("remove", name, err)
	}
	defer token.release()
	if r.onRemove != nil {
		r.onRemove()
	}
	remaining := r.cfg.Limits.RemoveEntries
	return failure("remove", name, r.removeAt(ctx.Err, parent, base, guard, recursive, strings.Count(name, "/")+1, &remaining))
}

// removeAt removes name below parent; stop is checked before every visit.
// guard is the denylist state of parent (nil: nothing is denied). The callers
// have checked the whole tree already, but the container can move a denied
// entry into it afterwards, so every entry is checked again under the name and
// the kind it is removed as; a denied one ends the removal with ErrDenied.
func (r *Root) removeAt(stop func() error, parent *os.File, name string, guard *denyCursor, recursive bool, depth int, remaining *int) error {
	if err := stop(); err != nil {
		return err
	}
	if depth > r.cfg.Limits.Depth || *remaining <= 0 {
		return ErrLimitExceeded
	}
	*remaining--
	var st unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return err
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	below, denied := guard.child(name, isDir)
	if denied {
		return ErrDenied
	}
	if !isDir {
		err = unix.Unlinkat(int(parent.Fd()), name, 0)
		if err == nil {
			r.forget(st)
		}
		return err
	}
	if !recursive {
		err = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
		if err == nil {
			r.forget(st)
		}
		return err
	}
	dir, err := openAt(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, err := dir.ReadDir(min(r.cfg.Limits.PageEntries, *remaining+1))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, e := range entries {
			if err := r.removeAt(stop, dir, e.Name(), below, true, depth+1, remaining); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	err = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
	if err == nil {
		r.forget(st)
	}
	return err
}
