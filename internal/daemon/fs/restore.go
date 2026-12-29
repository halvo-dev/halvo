//go:build linux || darwin

package fs

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const restoreMaxEntries int64 = 10_000_000
const restoreNameBudget int64 = 256 << 20

// RestoreLimits are independent of the tenant-facing archive/path limits.
// Zero structural fields select D35's hard ceilings; MaxTotalBytes defaults
// to the finite root quota. Unlimited roots must provide an explicit bound.
type RestoreLimits struct {
	MaxEntries    int64
	MaxTotalBytes int64
	// MaxMemoryBytes bounds retained entry/link indexes, including conservative
	// map overhead and owned strings. Zero selects 256 MiB; never above it.
	MaxMemoryBytes                                     int64
	MaxDepth, MaxPathBytes, MaxNameBytes, MaxLinkBytes int
	MaxDuration, IdleTimeout                           time.Duration
}

func (l RestoreLimits) normalized(quota int64) (RestoreLimits, error) {
	if l.MaxEntries == 0 {
		l.MaxEntries = restoreMaxEntries
	}
	if l.MaxMemoryBytes == 0 {
		l.MaxMemoryBytes = restoreNameBudget
	}
	if l.MaxTotalBytes == 0 {
		l.MaxTotalBytes = quota
	}
	if l.MaxDepth == 0 {
		l.MaxDepth = 256
	}
	if l.MaxPathBytes == 0 {
		l.MaxPathBytes = 4096
	}
	if l.MaxNameBytes == 0 {
		l.MaxNameBytes = 255
	}
	if l.MaxLinkBytes == 0 {
		l.MaxLinkBytes = 4096
	}
	if l.MaxDuration == 0 {
		l.MaxDuration = 48 * time.Hour
	}
	if l.IdleTimeout == 0 {
		l.IdleTimeout = 60 * time.Second
	}
	if l.MaxEntries < 1 || l.MaxEntries > restoreMaxEntries || l.MaxTotalBytes < 1 || l.MaxMemoryBytes < 1 || l.MaxMemoryBytes > restoreNameBudget ||
		l.MaxDepth < 1 || l.MaxDepth > 256 || l.MaxPathBytes < 1 || l.MaxPathBytes > 4096 ||
		l.MaxNameBytes < 1 || l.MaxNameBytes > 255 || l.MaxLinkBytes < 1 || l.MaxLinkBytes > 4096 ||
		l.MaxDuration < 0 || l.MaxDuration > 48*time.Hour || l.IdleTimeout < 0 || l.IdleTimeout > 10*time.Minute {
		return l, ErrInvalidArgument
	}
	return l, nil
}

// NormalizeRestoreLimits validates restore-only budgets for streaming callers.
func NormalizeRestoreLimits(l RestoreLimits, quota int64) (RestoreLimits, error) {
	return l.normalized(quota)
}

func restorePath(name string, l RestoreLimits) error {
	if len(name) > l.MaxPathBytes || strings.Count(name, "/")+1 > l.MaxDepth {
		return ErrLimitExceeded
	}
	if name == "" || !utf8.ValidString(name) || strings.ContainsAny(name, "\x00\\") {
		return ErrInvalidPath
	}
	if name[0] == '/' {
		return ErrOutsideRoot
	}
	for _, p := range strings.Split(name, "/") {
		if p == ".." {
			return ErrOutsideRoot
		}
		if p == "" || p == "." {
			return ErrInvalidPath
		}
		if len(p) > l.MaxNameBytes {
			return ErrLimitExceeded
		}
	}
	return nil
}

// restoreTarget checks the literal target lexically, never resolving a link.
func restoreTarget(target, name string, l RestoreLimits) error {
	if len(target) > l.MaxLinkBytes {
		return ErrLimitExceeded
	}
	if target == "" || !utf8.ValidString(target) || strings.ContainsAny(target, "\x00\\") {
		return ErrInvalidPath
	}
	if target[0] == '/' {
		return ErrOutsideRoot
	}
	depth := strings.Count(name, "/")
	for _, p := range strings.Split(target, "/") {
		switch p {
		case "", ".":
		case "..":
			depth--
		default:
			if len(p) > 255 {
				return ErrLimitExceeded
			}
			depth++
		}
		if depth < 0 {
			return ErrOutsideRoot
		}
	}
	return nil
}

type restoreEntry struct {
	id   Identity
	kind uint32
	// mtime is the directory's requested modification time (SPEC-0011 D44);
	// timed is false when none was requested.
	mtime unix.Timespec
	timed bool
}

// restoreTimes is the times argument for a requested modification time:
// access and modification time both, as CopyTree sets them.
func restoreTimes(mtime unix.Timespec) []unix.Timespec { return []unix.Timespec{mtime, mtime} }

func timespecOf(t time.Time) unix.Timespec {
	return unix.Timespec{Sec: t.Unix(), Nsec: int64(t.Nanosecond())}
}

// keepParentTime restores the requested modification time of name's parent
// directory after a child was created in it (dir is the pinned parent).
func (s *RestoreStaging) keepParentTime(dir *os.File, name string) error {
	parent := path.Dir(name)
	if parent == "." {
		return nil
	}
	if e, ok := s.entries[parent]; ok && e.timed {
		return unix.UtimesNanoAt(int(dir.Fd()), ".", restoreTimes(e.mtime), 0)
	}
	return nil
}

// RestoreStaging owns a private, manifest-backed tree. It exposes no descriptor
// or host pathname. A handle is deliberately single-tree and serializes calls;
// its creating FenceOwner must remain current for every operation.
type RestoreStaging struct {
	mu               sync.Mutex
	root             *Root
	owner            *FenceOwner
	record           TempRecord
	lim              RestoreLimits
	entries          map[string]restoreEntry
	nameBytes, bytes int64
	discarded        bool
	omittable        bool // links wait for OmitLeavingSymlinks
}

func (s *RestoreStaging) Record() TempRecord { return s.record }

func (r *Root) OpenRestoreStaging(ctx context.Context, owner *FenceOwner, lim RestoreLimits) (stage *RestoreStaging, err error) {
	ctx, finish, err := r.restoreOperation(ctx, owner)
	if err != nil {
		return nil, failure("restore-staging", ".", err)
	}
	defer finish(&err)
	lim, err = lim.normalized(r.QuotaBytes())
	if err != nil {
		return nil, failure("restore-staging", ".", err)
	}
	if r.tmp == nil || r.cfg.TempManifest == nil {
		return nil, ErrNoRecovery
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return nil, failure("restore-staging", ".", err)
	}
	token, err := r.reserveRestore(ctx, owner, 2*block, 2*block)
	if err != nil {
		return nil, r.writeFailure("restore-staging", ".", err)
	}
	defer token.release()
	name, f, own, err := r.createRecorded(ctx, TempStaging, func(int) string { return "restore-" + rand.Text() }, func(n string) (*os.File, error) {
		if e := unix.Mkdirat(int(r.tmp.Fd()), n, 0700); e != nil {
			return nil, e
		}
		return openAt(int(r.tmp.Fd()), n, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	})
	if err != nil {
		return nil, r.writeFailure("restore-staging", ".", err)
	}
	defer func() { _ = f.Close() }()
	// Unlike tenant extraction, the staging anchor is daemon-owned 0700.
	// Its contents map to the server owner but are never container-visible.
	var parent unix.Stat_t
	err = unix.Fstat(int(r.tmp.Fd()), &parent)
	if err == nil {
		err = unix.Fchmod(int(f.Fd()), 0700)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = r.tmp.Sync()
	}
	if err != nil {
		r.discardTemp(r.tmp, name, own)
		return nil, r.writeFailure("restore-staging", ".", err)
	}
	r.remember(own, block, true)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	if err = owner.restoreMaterialized(0, 2*block); err != nil {
		r.discardTemp(r.tmp, name, own)
		r.invalidate(err)
		return nil, r.writeFailure("restore-staging", ".", err)
	}
	rec := TempRecord{RootID: r.cfg.RootID, Name: name, Kind: TempStaging, ID: identityOf(own), ParentID: identityOf(parent), Created: time.Now()}
	return &RestoreStaging{root: r, owner: owner, record: rec, lim: lim, entries: make(map[string]restoreEntry)}, nil
}

func (s *RestoreStaging) admitName(name string) error {
	if int64(len(s.entries)) >= s.lim.MaxEntries || int64(len(name)) > restoreNameBudget-s.nameBytes {
		return ErrLimitExceeded
	}
	if int64(len(s.entries)+1)*restoreEntryMemory+s.nameBytes+int64(len(name)) > s.lim.MaxMemoryBytes {
		return &RestoreMemoryError{LimitBytes: s.lim.MaxMemoryBytes}
	}
	return nil
}
func (s *RestoreStaging) remember(name string, st unix.Stat_t) {
	s.entries[name] = restoreEntry{id: identityOf(st), kind: rawMode(st) & unix.S_IFMT}
	s.nameBytes += int64(len(name))
}

// parent opens each parent relative to a verified descriptor. Missing parents
// are created only here, and every created directory counts against budgets.
func (s *RestoreStaging) parent(ctx context.Context, name string) (*os.File, string, error) {
	if err := restorePath(name, s.lim); err != nil {
		return nil, "", err
	}
	dir, err := s.root.openStaging(s.record)
	if err != nil {
		return nil, "", err
	}
	parts := strings.Split(name, "/")
	for i, p := range parts[:len(parts)-1] {
		rel := strings.Join(parts[:i+1], "/")
		if err = s.directory(ctx, dir, p, rel, s.root.cfg.Options.DirMode); err != nil {
			_ = dir.Close()
			return nil, "", err
		}
		next, e := openAt(int(dir.Fd()), p, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		_ = dir.Close()
		if e != nil {
			return nil, "", e
		}
		dir = next
	}
	return dir, parts[len(parts)-1], nil
}

func (s *RestoreStaging) directory(ctx context.Context, dir *os.File, base, name string, mode iofs.FileMode) error {
	if entry, ok := s.entries[name]; ok && entry.kind == 0 {
		return ErrExists
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		known, ok := s.entries[name]
		if !ok || st.Mode&unix.S_IFMT != unix.S_IFDIR || identityOf(st) != known.id {
			return ErrIdentityUnproven
		}
		return nil
	}
	if !errors.Is(err, unix.ENOENT) {
		return err
	}
	if err = s.admitName(name); err != nil {
		return err
	}
	_, block, err := space(int(s.root.dir.Fd()))
	if err != nil {
		return err
	}
	token, err := s.root.reserveRestore(ctx, s.owner, 2*block, 2*block)
	if err != nil {
		return err
	}
	defer token.release()
	created, err := s.root.mkdirAt(dir, base, mode.Perm(), &st)
	if err != nil {
		return err
	}
	if !created {
		return ErrExists
	}
	s.remember(name, st)
	s.root.remember(st, block, true)
	s.root.rememberDirectory(int(dir.Fd()), block)
	if err = s.keepParentTime(dir, name); err != nil {
		return err
	}
	f, err := openAt(int(dir.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err = f.Sync(); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	return s.owner.restoreMaterialized(0, 2*block)
}

func (s *RestoreStaging) Mkdir(ctx context.Context, name string, mode iofs.FileMode) error {
	return s.MkdirTime(ctx, name, mode, time.Time{})
}

// MkdirTime is Mkdir that also keeps mtime as the directory's modification
// time (SPEC-0011 D44): creating children in it later restores that time,
// and PublishTree applies it to the published directory. A zero mtime
// requests none.
func (s *RestoreStaging) MkdirTime(ctx context.Context, name string, mode iofs.FileMode, mtime time.Time) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discarded {
		return ErrIdentityUnproven
	}
	ctx, finish, err := s.root.restoreOperation(ctx, s.owner)
	if err != nil {
		return failure("restore-mkdir", name, err)
	}
	defer finish(&err)
	if err = s.root.restoreWritable(s.record); err != nil {
		return err
	}
	parent, base, err := s.parent(ctx, name)
	if err != nil {
		return s.root.writeFailure("restore-mkdir", name, err)
	}
	defer func() { _ = parent.Close() }()
	_, block, err := space(int(s.root.dir.Fd()))
	if err != nil {
		return s.root.writeFailure("restore-mkdir", name, err)
	}
	token, err := s.root.reserveRestore(ctx, s.owner, 2*block, 0)
	if err != nil {
		return s.root.writeFailure("restore-mkdir", name, err)
	}
	defer token.release()
	err = s.directory(ctx, parent, base, name, mode)
	// An explicit header may follow an implied parent; apply its mode by fd.
	if err == nil {
		var f *os.File
		f, err = openAt(int(parent.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err == nil {
			err = f.Chmod(mode.Perm())
			if err == nil && !mtime.IsZero() {
				entry := s.entries[name]
				entry.mtime, entry.timed = timespecOf(mtime), true
				s.entries[name] = entry
				err = unix.UtimesNanoAt(int(f.Fd()), ".", restoreTimes(entry.mtime), 0)
			}
			if err == nil {
				err = f.Sync()
			}
			_ = f.Close()
		}
	}
	if err == nil {
		err = s.owner.restoreMaterialized(0, 2*block)
	}
	return s.root.writeFailure("restore-mkdir", name, err)
}

func (s *RestoreStaging) CreateFile(ctx context.Context, name string, src io.Reader, size int64, mode iofs.FileMode) error {
	return s.CreateFileTime(ctx, name, src, size, mode, time.Time{})
}

// CreateFileTime is CreateFile that also sets mtime as the file's
// modification time (SPEC-0011 D44; publication renames keep it). A zero
// mtime requests none.
func (s *RestoreStaging) CreateFileTime(ctx context.Context, name string, src io.Reader, size int64, mode iofs.FileMode, mtime time.Time) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, stopDuration := context.WithTimeout(ctx, s.lim.MaxDuration)
	defer stopDuration()
	if s.discarded {
		return ErrIdentityUnproven
	}
	leave, err := s.root.holdOwner(s.owner)
	if err != nil {
		return failure("restore-create", name, err)
	}
	defer leave()
	_, done, err := s.root.enter(ctx)
	if err != nil {
		return failure("restore-create", name, err)
	}
	defer func() { done(); s.owner.finishCheckpoint(ctx, &err) }()
	if src == nil || size < 0 {
		return ErrInvalidArgument
	}
	if size > s.lim.MaxTotalBytes-s.bytes {
		return ErrLimitExceeded
	}
	if err = s.root.restoreWritable(s.record); err != nil {
		return err
	}
	parent, base, err := s.parent(ctx, name)
	if err != nil {
		return s.root.writeFailure("restore-create", name, err)
	}
	defer func() { _ = parent.Close() }()
	if err = s.admitName(name); err != nil {
		return err
	}
	if _, exists := s.entries[name]; exists {
		return ErrExists
	}
	r := s.root
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("restore-create", name, err)
	}
	charge, err := add(size, block-1)
	if err == nil {
		charge = charge / block * block
		charge, err = add(charge, 2*block)
	}
	if err != nil {
		return err
	}
	token, err := r.reserveRestore(ctx, s.owner, 2*block, charge)
	if err != nil {
		return r.writeFailure("restore-create", name, err)
	}
	defer token.release()
	f, err := openAt(int(parent.Fd()), base, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return r.writeFailure("restore-create", name, err)
	}
	defer func() { _ = f.Close() }()
	var own unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &own); err != nil {
		return failure("restore-create", name, err)
	}
	token.trackTemp(own)
	complete := false
	defer func() {
		// The pinned parent is in an inaccessible tree. Failure cleanup
		// unlinks only our own inode and joins the metadata gate for scans.
		done()
		r.gate <- struct{}{}
		defer func() { <-r.gate }()
		if !complete {
			var st unix.Stat_t
			if unix.Fstatat(int(parent.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && identityOf(st) == identityOf(own) {
				_ = unix.Unlinkat(int(parent.Fd()), base, 0)
			}
		}
		r.rememberDirectory(int(parent.Fd()), block)
	}()
	// Keep the owner pinned across the source read, but never the root's
	// metadata or account lock. No RepairGate.Enter is involved.
	done()
	if err = s.owner.restoreCheckpoint(ctx); err != nil {
		return err
	}
	streamCtx, progress, cancel := progressContext(ctx, s.lim.IdleTimeout)
	defer cancel()
	// The metadata admission timeout must not expire a successful stream.
	// The caller's deadline and the restore idle budget govern reads.
	return s.writeFileContent(streamCtx, src, f, parent, base, name, size, mode, mtime, token, own, block, charge, progress, &complete)
}

func (s *RestoreStaging) writeFileContent(ctx context.Context, src io.Reader, f, parent *os.File, base, name string, size int64, mode iofs.FileMode, mtime time.Time, token *reservation, own unix.Stat_t, block, charge int64, progress func(), complete *bool) error {
	r := s.root
	chunk := (r.cfg.ReservationChunkBytes + block - 1) / block * block
	buf := make([]byte, min(int64(32<<10), chunk))
	var written int64
	for empty := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		var n int
		var e error
		if cr, ok := src.(ContextReader); ok {
			n, e = cr.ReadContext(ctx, buf)
		} else {
			n, e = src.Read(buf)
		}
		if n < 0 || n > len(buf) {
			return ErrIO
		}
		if int64(n) > size-written {
			return ErrLimitExceeded
		}
		if n > 0 {
			consumed, err := token.prepareContent(ctx, int(r.dir.Fd()), written+int64(n), 0, charge-2*block, chunk, block)
			if err != nil {
				return r.writeFailureSized("restore-create", name, err, int64(n))
			}
			k, err := writeContent(f, buf[:n])
			if err == nil && k != n {
				err = io.ErrShortWrite
			}
			if err != nil {
				return r.writeFailureSized("restore-create", name, err, int64(n))
			}
			token.consumeContent(consumed)
			written += int64(n)
			progress()
			if err = s.owner.restoreMaterialized(int64(n), 0); err != nil {
				return r.writeFailure("restore-create", name, err)
			}
			if err = s.owner.restoreCheckpoint(ctx); err != nil {
				return err
			}
			empty = 0
		} else {
			empty++
			if empty > 100 {
				return ErrIO
			}
		}
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return failure("restore-create", name, e)
		}
	}
	if written != size {
		return ErrIO
	}
	_, done, err := r.enter(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err = token.checkPolicy(); err == nil {
		err = fchown(int(f.Fd()), r.cfg.Options.Owner)
	}
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if err == nil && !mtime.IsZero() {
		// By the pinned parent, never following a link, as CopyTree does;
		// the identity check below proves the name is still our inode.
		err = unix.UtimesNanoAt(int(parent.Fd()), base, restoreTimes(timespecOf(mtime)), unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil {
		err = f.Sync()
	}
	var st, byName unix.Stat_t
	if err == nil {
		err = unix.Fstat(int(f.Fd()), &st)
	}
	if err == nil {
		err = unix.Fstatat(int(parent.Fd()), base, &byName, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil && (identityOf(st) != identityOf(own) || identityOf(byName) != identityOf(own) || st.Nlink != 1 || st.Size != size) {
		err = ErrIdentityUnproven
	}
	if err == nil {
		err = token.coverAllocated(allocated(st, block))
	}
	if err == nil {
		err = s.keepParentTime(parent, name)
	}
	if err == nil {
		err = parent.Sync()
	}
	if err != nil {
		return r.writeFailure("restore-create", name, err)
	}
	token.publishTemp()
	r.remember(st, block, true)
	s.remember(name, st)
	s.bytes += size
	*complete = true
	return r.writeFailure("restore-create", name, s.owner.restoreMaterialized(0, 2*block))
}

func (s *RestoreStaging) Symlink(ctx context.Context, target, name string) error {
	return s.link(ctx, target, name, linkSymbolic)
}

// SymlinkOmittable is Symlink for a relative link that OmitLeavingSymlinks may
// leave out: whether it leaves the root depends on links that come later.
// Nothing is ever written through a staged link, and VerifyTree refuses a tree
// with one that leaves the root.
//
// A container can give a link any text up to the limit of its file system. One
// that this tree cannot have (a backslash, no UTF-8, a component or a whole
// target that is too long) is left out at once: skipped is true and its name
// stays reserved, as with SkipAbsoluteSymlink. A target over MaxLinkBytes is
// ErrLimitExceeded; no file system of Linux holds one.
func (s *RestoreStaging) SymlinkOmittable(ctx context.Context, target, name string) (skipped bool, err error) {
	if len(target) <= s.lim.MaxLinkBytes {
		err = restoreTarget(target, name, s.lim)
		skipped = errors.Is(err, ErrInvalidPath) || errors.Is(err, ErrLimitExceeded)
	}
	if !skipped {
		err = s.link(ctx, target, name, linkOmittable)
		var journal *RestoreCheckpointError
		skipped = errors.Is(err, errLinkTooLong) && !errors.As(err, &journal)
	}
	if skipped {
		err = s.SkipAbsoluteSymlink(ctx, name)
	}
	return skipped && err == nil, err
}

// errLinkTooLong is a target that the file system does not hold: XFS ends at
// 1024 bytes, ext4 and Btrfs at 4095.
var errLinkTooLong = errors.New("link target too long for the file system")

func (s *RestoreStaging) Link(ctx context.Context, existing, name string) error {
	return s.link(ctx, existing, name, linkHard)
}

// OmitLeavingSymlinks removes every staged link that leaves the root, by its
// text or through other links, or is too long to follow, and returns their names in order. A link leaves
// it wherever another one does that it leads through, so the answer does not
// depend on the order in which they were staged, and the links that stay do
// not lead through one that is removed. The names stay reserved. progress is
// called for every link.
func (s *RestoreStaging) OmitLeavingSymlinks(ctx context.Context, progress func()) (omitted []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discarded {
		return nil, ErrIdentityUnproven
	}
	if !s.omittable {
		return nil, nil
	}
	ctx, finish, err := s.root.restoreOperationDuration(ctx, s.owner, s.lim.MaxDuration)
	if err != nil {
		return nil, failure("restore-link", ".", err)
	}
	defer finish(&err)
	if err = s.root.restoreWritable(s.record); err != nil {
		return nil, err
	}
	stage, err := s.root.openStaging(s.record)
	if err != nil {
		return nil, failure("restore-link", ".", err)
	}
	defer func() { _ = stage.Close() }()
	roots := []*os.File{stage}
	for name, entry := range s.entries {
		if entry.kind != unix.S_IFLNK {
			continue
		}
		progress()
		target, found, e := restoreLookup(roots, name, s.lim, false)
		if e == nil && !found {
			e = ErrIdentityUnproven
		}
		if e == nil {
			e = restoreResolve(ctx, roots, target, name, s.lim)
		}
		switch {
		case errors.Is(e, ErrOutsideRoot), errors.Is(e, ErrLimitExceeded): // or too long to follow
			omitted = append(omitted, name)
		case e != nil:
			return nil, failure("restore-link", name, e)
		}
	}
	slices.Sort(omitted)
	for _, name := range omitted {
		progress()
		if err = s.removeLink(stage, name); err != nil {
			return nil, failure("restore-link", name, err)
		}
	}
	s.omittable = false
	return omitted, nil
}

// removeLink removes a staged link; its name stays reserved.
func (s *RestoreStaging) removeLink(stage *os.File, name string) error {
	parent, err := openAt(int(stage.Fd()), path.Dir(name), unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	var st unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if identityOf(st) != s.entries[name].id || st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return ErrIdentityUnproven
	}
	if err = unix.Unlinkat(int(parent.Fd()), path.Base(name), 0); err != nil {
		return err
	}
	s.entries[name] = restoreEntry{}
	if err = s.keepParentTime(parent, name); err != nil {
		return err
	}
	return parent.Sync()
}

// linkKind is what link creates.
type linkKind int

const (
	linkSymbolic  linkKind = iota // refused when it leaves the root
	linkOmittable                 // symbolic, decided by OmitLeavingSymlinks
	linkHard
)

// SkipAbsoluteSymlink reserves an omitted member's name without materializing
// it. Duplicate headers cannot replace an omitted entry with different content.
func (s *RestoreStaging) SkipAbsoluteSymlink(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, done, err := s.root.ownerEnter(ctx, s.owner)
	if err != nil {
		return err
	}
	defer done()
	if s.discarded {
		return ErrIdentityUnproven
	}
	if err := s.root.restoreWritable(s.record); err != nil {
		return err
	}
	if err := restorePath(name, s.lim); err != nil {
		return err
	}
	if _, ok := s.entries[name]; ok {
		return ErrExists
	}
	if err := s.admitName(name); err != nil {
		return err
	}
	s.entries[name] = restoreEntry{}
	s.nameBytes += int64(len(name))
	return nil
}

// link creates a hard or symbolic link.
func (s *RestoreStaging) link(ctx context.Context, target, name string, kind linkKind) (err error) {
	hard := kind == linkHard
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discarded {
		return ErrIdentityUnproven
	}
	ctx, finish, err := s.root.restoreOperation(ctx, s.owner)
	if err != nil {
		return failure("restore-link", name, err)
	}
	defer finish(&err)
	switch kind {
	case linkHard:
		err = restorePath(target, s.lim)
	case linkOmittable:
		// SymlinkOmittable checked the text; where it leads is decided later.
		if err = restoreLinkSyntax(target, name, s.lim); errors.Is(err, ErrOutsideRoot) && target[0] != '/' {
			err = nil
		}
	default:
		err = restoreLinkSyntax(target, name, s.lim)
		if err == nil {
			var stage *os.File
			stage, err = s.root.openStaging(s.record)
			if err == nil {
				err = restoreResolve(ctx, []*os.File{stage}, target, name, s.lim)
				_ = stage.Close()
			}
		}
	}
	if err != nil {
		return failure("restore-link", name, err)
	}
	if err = s.admitName(name); err != nil {
		return err
	}
	if _, ok := s.entries[name]; ok {
		return ErrExists
	}
	if err = s.root.restoreWritable(s.record); err != nil {
		return err
	}
	parent, base, err := s.parent(ctx, name)
	if err != nil {
		return failure("restore-link", name, err)
	}
	defer func() { _ = parent.Close() }()
	if err = s.admitName(name); err != nil {
		return err
	}
	_, block, err := space(int(s.root.dir.Fd()))
	if err != nil {
		return failure("restore-link", name, err)
	}
	var expected Identity
	if hard {
		known, ok := s.entries[target]
		if !ok || known.kind != unix.S_IFREG {
			return ErrHardlinkRefused
		}
		stage, e := s.root.openStaging(s.record)
		if e != nil {
			return failure("restore-link", name, e)
		}
		defer func() { _ = stage.Close() }()
		from, e := openAt(int(stage.Fd()), path.Dir(target), unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if e != nil {
			return failure("restore-link", name, e)
		}
		defer func() { _ = from.Close() }()
		var st unix.Stat_t
		if e = unix.Fstatat(int(from.Fd()), path.Base(target), &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
			return failure("restore-link", name, e)
		}
		if identityOf(st) != known.id || st.Mode&unix.S_IFMT != unix.S_IFREG {
			return ErrIdentityUnproven
		}
		expected = known.id
		charge, e := add(allocated(st, block), 2*block)
		if e != nil {
			return e
		}
		token, e := s.root.reserveRestore(ctx, s.owner, 2*block, charge)
		if e != nil {
			return s.root.writeFailure("restore-link", name, e)
		}
		defer token.release()
		err = unix.Linkat(int(from.Fd()), path.Base(target), int(parent.Fd()), base, 0)
	} else {
		token, e := s.root.reserveRestore(ctx, s.owner, 2*block, 2*block)
		if e != nil {
			return s.root.writeFailure("restore-link", name, e)
		}
		defer token.release()
		err = unix.Symlinkat(target, int(parent.Fd()), base)
		if kind == linkOmittable && errors.Is(err, unix.ENAMETOOLONG) {
			return errLinkTooLong // name is no longer than MaxNameBytes
		}
		if err == nil {
			err = unix.Fchownat(int(parent.Fd()), base, s.root.cfg.Options.Owner.UID, s.root.cfg.Options.Owner.GID, unix.AT_SYMLINK_NOFOLLOW)
		}
	}
	if err != nil {
		return s.root.writeFailure("restore-link", name, err)
	}
	var st unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return failure("restore-link", name, err)
	}
	if hard && (identityOf(st) != expected || st.Mode&unix.S_IFMT != unix.S_IFREG) {
		_ = unix.Unlinkat(int(parent.Fd()), base, 0)
		return ErrIdentityUnproven
	}
	s.remember(name, st)
	s.omittable = s.omittable || kind == linkOmittable
	s.root.remember(st, block, true)
	s.root.rememberDirectory(int(parent.Fd()), block)
	if err = s.keepParentTime(parent, name); err == nil {
		err = parent.Sync()
	}
	if err == nil {
		err = s.owner.restoreMaterialized(0, 2*block)
	}
	return s.root.writeFailure("restore-link", name, err)
}

// Discard removes only this manifest-proven tree, using bounded purge steps
// under the owner. Deep trees use the existing descriptor-bounded flattening.
func (s *RestoreStaging) Discard(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.root.DiscardRestoreStaging(ctx, s.owner, s.record); err != nil {
		return err
	}
	s.discarded = true
	return nil
}

// DiscardRestoreStaging is the restart cleanup counterpart of Discard. It
// accepts the manifest record from the durable restore journal, so recovery
// does not need an in-memory staging handle or the public writer gate.
func (r *Root) DiscardRestoreStaging(ctx context.Context, owner *FenceOwner, rec TempRecord) error {
	ctx, done, err := r.ownerEnter(ctx, owner)
	if err != nil {
		return failure("restore-discard", ".", err)
	}
	defer done()
	if r.tmp == nil || r.cfg.TempManifest == nil {
		return ErrNoRecovery
	}
	if rec.RootID != r.cfg.RootID || rec.Kind != TempStaging || !rec.Confirmed() || !validRecoveryName(rec.Name) {
		return ErrIdentityUnproven
	}
	if err = r.proveParent(rec); err != nil {
		return failure("restore-discard", ".", err)
	}
	var cursor PurgeCursor
	for {
		// Validate before every destructive step, including after a retry.
		var st unix.Stat_t
		err = unix.Fstatat(int(r.tmp.Fd()), rec.Name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil && (identityOf(st) != rec.ID || st.Mode&unix.S_IFMT != unix.S_IFDIR) {
			return ErrIdentityUnproven
		}
		if err != nil && !errors.Is(err, unix.ENOENT) {
			return failure("restore-discard", ".", err)
		}
		var finished bool
		cursor, finished, err = purge(ctx, r.tmp, rec.Name, cursor, PurgeBudget{}, PurgeOptions{})
		if err != nil {
			r.invalidate(err)
			return failure("restore-discard", ".", err)
		}
		if finished {
			break
		}
	}
	if err = r.tmp.Sync(); err != nil {
		return failure("restore-discard", ".", err)
	}
	if err = r.discardRestoreState(ctx, rec); err != nil {
		return failure("restore-discard", ".", err)
	}
	if err = r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, rec.Name); err != nil {
		return failure("restore-discard", ".", err)
	}
	_, err = r.refresh(ctx)
	return failure("restore-discard", ".", err)
}
