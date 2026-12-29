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
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// recoveryDir is the name of the former in-root recovery area (SPEC-0003
// D44). The area now lives outside the root (D50); the path rules still
// refuse this name as the first component of a tenant path, as D44 says.
const recoveryDir = ".halvo-tmp"

// minRemovalProgress is the number of removal visits a RemoveRecovery step
// makes even when the caller's context has already expired, so cleanup under
// a tight step deadline still progresses across calls (D29).
const minRemovalProgress = 256

// maxNameAttempts bounds the fresh names tried when a recovery name is taken.
const maxNameAttempts = 8

var (
	// ErrIdentityUnproven matches a recovery-area entry that cleanup cannot
	// prove to be its own: its record is unconfirmed while an entry exists,
	// or its type, own identity or parent identity differs from the record.
	// Nothing is deleted, the record is kept and the mismatch is logged.
	ErrIdentityUnproven = errors.New("recovery entry identity not proven")

	// errRecoveryUnavailable fails operations that need the recovery area on
	// a root without one (renders as ErrIO, an internal error).
	errRecoveryUnavailable = errors.New("recovery area unavailable")

	// ErrNoRecovery is returned by users of fs (archive, SFTP) for a root
	// without a recovery area: they refuse it instead of running without the
	// identity-proven cleanup of D44 and D48 (fail closed).
	ErrNoRecovery = errors.New("root has no recovery area")
)

// Identity is an opaque value over device and inode, stable while the entry
// exists. It is never a host path.
type Identity string

func identityOf(st unix.Stat_t) Identity { return Identity(identity(st)) }

// TempKind is the kind of a recovery-area entry.
type TempKind string

const (
	// TempFile is the private temporary file of Create or WriteFile.
	TempFile TempKind = "file"
	// TempStaging is a staging directory (archive extraction).
	TempStaging TempKind = "staging"
)

// TempRecord is one manifest row: the name inside .halvo-tmp/, its kind and,
// once confirmed, its own and its parent's identity and creation time.
type TempRecord struct {
	RootID   string
	Name     string
	Kind     TempKind
	ID       Identity // empty until confirmed
	ParentID Identity // empty until confirmed
	Created  time.Time
}

// Confirmed reports whether the record carries the identities recorded right
// after creation.
func (t TempRecord) Confirmed() bool { return t.ID != "" && t.ParentID != "" }

// TempManifest is the crash-safe manifest of a root's recovery area (D38,
// D44), implemented durably by the daemon (SQLite). fs calls Reserve before it
// creates an entry and Confirm right after; Forget after publication or a
// verified removal.
type TempManifest interface {
	// Reserve durably records name before the entry is created. It must fail
	// with an error matching ErrExists if name is already recorded for rootID.
	Reserve(ctx context.Context, rootID, name string, kind TempKind) error
	// Confirm records the identities of the entry just created.
	Confirm(ctx context.Context, rootID, name string, id, parentID Identity, created time.Time) error
	// Forget deletes the record (absent is not an error).
	Forget(ctx context.Context, rootID, name string) error
	// List returns every record of rootID.
	List(ctx context.Context, rootID string) ([]TempRecord, error)
}

// openRecoveryDir opens the configured recovery area (D50). It is an
// operator-selected host directory, never tenant input; it must be a
// directory (no symlink) owned by this process with mode exactly 0700, on the
// root's filesystem, and neither the root nor below it (a directory inside
// the mounted tree could be renamed by the container, D50). Anything else is
// ErrInvalidConfig: a root that needs recovery never runs without it.
func (r *Root) openRecoveryDir(trusted string) (*os.File, error) {
	fd, err := unix.Open(trusted, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		r.logger.Warn("fs: recovery area not opened", "root_id", r.cfg.RootID, "error", publicCause(err))
		return nil, ErrInvalidConfig
	}
	f := os.NewFile(uintptr(fd), "recovery")
	refuse := func(reason string) (*os.File, error) {
		_ = f.Close()
		r.logger.Warn("fs: recovery area refused", "root_id", r.cfg.RootID, "reason", reason)
		return nil, ErrInvalidConfig
	}
	var area, root unix.Stat_t
	if err = unix.Fstat(fd, &area); err != nil {
		return refuse("unreadable")
	}
	if reason := recoveryRefusal(area); reason != "" {
		return refuse(reason)
	}
	if err = unix.Fstat(int(r.dir.Fd()), &root); err != nil {
		return refuse("root unreadable")
	}
	if area.Dev != root.Dev {
		return refuse("not on the root's filesystem")
	}
	// Walk up from the area: the root must not be the area or an ancestor.
	cur, err := unix.Dup(fd)
	if err != nil {
		return refuse("unreadable")
	}
	for depth := 0; depth < 4096; depth++ {
		var st unix.Stat_t
		if err = unix.Fstat(cur, &st); err != nil {
			_ = unix.Close(cur)
			return refuse("unreadable")
		}
		if st.Dev == root.Dev && st.Ino == root.Ino {
			_ = unix.Close(cur)
			return refuse("inside the root")
		}
		up, err := unix.Openat(cur, "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		_ = unix.Close(cur)
		if err != nil {
			return refuse("unreadable")
		}
		var parent unix.Stat_t
		if err = unix.Fstat(up, &parent); err != nil {
			_ = unix.Close(up)
			return refuse("unreadable")
		}
		if parent.Dev == st.Dev && parent.Ino == st.Ino { // reached "/"
			_ = unix.Close(up)
			if around, err := isAncestor(int(r.dir.Fd()), area); err != nil || around {
				return refuse("the root is inside the area")
			}
			return f, nil
		}
		cur = up
	}
	_ = unix.Close(cur)
	return refuse("too deep")
}

// isAncestor reports whether the directory with identity of dir is fd itself
// or one of its ancestors (walking "..", bounded).
func isAncestor(fd int, dir unix.Stat_t) (bool, error) {
	cur, err := unix.Dup(fd)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(cur) }()
	for depth := 0; depth < 4096; depth++ {
		var st unix.Stat_t
		if err := unix.Fstat(cur, &st); err != nil {
			return false, err
		}
		if st.Dev == dir.Dev && st.Ino == dir.Ino {
			return true, nil
		}
		up, err := unix.Openat(cur, "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return false, err
		}
		var parent unix.Stat_t
		if err := unix.Fstat(up, &parent); err != nil {
			_ = unix.Close(up)
			return false, err
		}
		_ = unix.Close(cur)
		cur = up
		if parent.Dev == st.Dev && parent.Ino == st.Ino {
			return false, nil
		}
	}
	return false, errors.New("fs: directory tree too deep")
}

// recoverFiles removes, for the first handle of this root, the recorded
// private temporary files whose identities are proven. A failed manifest or
// context aborts New.
func (r *Root) recoverFiles(ctx context.Context, first bool) error {
	if !first {
		return nil // another handle's in-flight temporaries are never recovered
	}
	_, done, err := r.enter(ctx)
	if err != nil {
		return err
	}
	defer done()
	records, err := r.cfg.TempManifest.List(ctx, r.cfg.RootID)
	if err != nil {
		return err
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		block = 1
	}
	for _, rec := range records {
		if rec.Kind != TempFile {
			continue // staging directories are cleaned by their operation (D29)
		}
		if _, err := r.removeRecordedFile(ctx, rec, block); err != nil && !errors.Is(err, ErrIdentityUnproven) {
			r.logger.Warn("fs: recovery of a temporary file failed", "root_id", r.cfg.RootID, "name", rec.Name, "error", publicCause(err))
		}
	}
	return nil
}

// recoveryRefusal returns why st cannot be the recovery area: it must be a
// directory owned by this process with mode exactly 0700.
func recoveryRefusal(st unix.Stat_t) string {
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return "not a directory"
	case int(st.Uid) != unix.Geteuid():
		return "foreign owner"
	case st.Mode&07777 != 0700:
		return "wrong mode"
	}
	return ""
}

func (r *Root) recoveryCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), r.cfg.Limits.Duration)
}

// forgetRecord forgets a recovery record after publication or verified
// removal; a failure is logged (the next verification finds the name gone).
func (r *Root) forgetRecord(name string) {
	ctx, cancel := r.recoveryCtx()
	defer cancel()
	if err := r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, name); err != nil {
		r.logger.Warn("fs: recovery record not forgotten", "root_id", r.cfg.RootID, "name", name, "error", err)
	}
}

// createRecorded creates one recovery-area entry: Reserve (durable) first,
// then create, then Confirm with its own and its parent's identity. A name
// that is already taken (recorded or present) is never reused; the next
// attempt uses another name and the foreign entry is left alone.
func (r *Root) createRecorded(ctx context.Context, kind TempKind, nameFor func(attempt int) string, create func(name string) (*os.File, error)) (string, *os.File, unix.Stat_t, error) {
	m := r.cfg.TempManifest
	var none unix.Stat_t
	for attempt := 0; attempt < maxNameAttempts; attempt++ {
		name := nameFor(attempt)
		if err := m.Reserve(ctx, r.cfg.RootID, name, kind); err != nil {
			if errors.Is(err, ErrExists) {
				continue
			}
			return "", nil, none, err
		}
		f, err := create(name)
		if errors.Is(err, unix.EEXIST) {
			r.logger.Warn("fs: recovery name already taken, using another", "root_id", r.cfg.RootID, "name", name)
			r.forgetRecord(name) // the record is ours; the entry is not
			continue
		}
		if err != nil {
			r.forgetRecord(name) // nothing was created
			return "", nil, none, err
		}
		var own, parent unix.Stat_t
		err = unix.Fstat(int(f.Fd()), &own)
		if err == nil {
			err = unix.Fstat(int(r.tmp.Fd()), &parent)
		}
		if err == nil {
			err = m.Confirm(ctx, r.cfg.RootID, name, identityOf(own), identityOf(parent), time.Now())
		}
		if err != nil {
			_ = f.Close()
			if own.Ino != 0 {
				r.discardTemp(r.tmp, name, own)
			}
			return "", nil, none, err
		}
		return name, f, own, nil
	}
	return "", nil, none, ErrExists
}

// discardTemp removes a temporary entry that was never published. In the
// recovery area it unlinks only an entry whose identity is still its own and
// keeps the record otherwise (D44, D48); in-place temporaries (no manifest)
// are unlinked by name as before.
func (r *Root) discardTemp(dir *os.File, name string, own unix.Stat_t) {
	if r.cfg.TempManifest == nil {
		if e := unix.Unlinkat(int(dir.Fd()), name, 0); e != nil && !errors.Is(e, unix.ENOENT) {
			r.invalidate(e)
		}
		return
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		r.forgetRecord(name)
	case err != nil:
		r.invalidate(err)
	case st.Dev != own.Dev || st.Ino != own.Ino || st.Mode&unix.S_IFMT != own.Mode&unix.S_IFMT:
		r.logger.Warn("fs: temporary entry replaced, not removed", "root_id", r.cfg.RootID, "name", name)
	default:
		flags := 0
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			flags = unix.AT_REMOVEDIR
		}
		if e := unix.Unlinkat(int(dir.Fd()), name, flags); e != nil && !errors.Is(e, unix.ENOENT) {
			r.invalidate(e)
			return
		}
		r.forgetRecord(name)
	}
}

// proveParent checks that the pinned recovery area is still the recorded
// parent of rec.
func (r *Root) proveParent(rec TempRecord) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(r.tmp.Fd()), &st); err != nil {
		return err
	}
	if identityOf(st) != rec.ParentID {
		return ErrIdentityUnproven
	}
	return nil
}

// removeRecordedFile removes the private temporary file of rec when its
// type, own identity and parent identity are proven. done reports that the
// entry is verified gone and the record forgotten.
func (r *Root) removeRecordedFile(ctx context.Context, rec TempRecord, block int64) (bool, error) {
	if !validRecoveryName(rec.Name) {
		r.logger.Warn("fs: recovery record with an invalid name", "root_id", r.cfg.RootID)
		return false, ErrIdentityUnproven
	}
	var st unix.Stat_t
	err := unix.Fstatat(int(r.tmp.Fd()), rec.Name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if !rec.Confirmed() {
		if errors.Is(err, unix.ENOENT) {
			// Recorded before creation, never created: nothing to delete.
			return forgotten(r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, rec.Name))
		}
		r.logger.Warn("fs: unconfirmed recovery record, entry left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, ErrIdentityUnproven
	}
	if perr := r.proveParent(rec); perr != nil {
		r.logger.Warn("fs: recovery parent changed, entry left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, perr
	}
	if errors.Is(err, unix.ENOENT) {
		return forgotten(r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, rec.Name))
	}
	if err != nil {
		return false, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || identityOf(st) != rec.ID {
		r.logger.Warn("fs: recovery entry is not the recorded file, left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, ErrIdentityUnproven
	}
	if err = unix.Unlinkat(int(r.tmp.Fd()), rec.Name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return false, err
	}
	r.forget(st)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	return forgotten(r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, rec.Name))
}

// validRecoveryName accepts one component inside the recovery area.
func validRecoveryName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && !strings.ContainsAny(name, "/\x00")
}

// baseDir returns the root directory, or the verified staging directory of
// rec, as the base of a write or mkdir.
func (r *Root) baseDir(rec *TempRecord) (*os.File, func(), error) {
	if rec == nil {
		return r.dir, func() {}, nil
	}
	f, err := r.openStaging(*rec)
	if err != nil {
		return nil, func() {}, err
	}
	return f, func() { _ = f.Close() }, nil
}

// openStaging opens the staging directory of rec after proving its parent,
// type and identity.
func (r *Root) openStaging(rec TempRecord) (*os.File, error) {
	if r.tmp == nil {
		return nil, errRecoveryUnavailable
	}
	if rec.Kind != TempStaging || !rec.Confirmed() || !validRecoveryName(rec.Name) || rec.RootID != r.cfg.RootID {
		return nil, ErrIdentityUnproven
	}
	if err := r.proveParent(rec); err != nil {
		return nil, err
	}
	f, err := openAt(int(r.tmp.Fd()), rec.Name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil || identityOf(st) != rec.ID {
		_ = f.Close()
		if err == nil {
			err = ErrIdentityUnproven
		}
		return nil, err
	}
	return f, nil
}

// CreateStaging creates a staging directory named name (one component, e.g.
// "extract-<operation_id>") in the recovery area (D10, D44): recorded before
// creation, confirmed with its identities right after, owned by the root's
// Owner with DirMode. If name is already taken, another name derived from it
// is used and the foreign entry is never touched; the returned record names
// the directory actually created. It reserves directory metadata like Mkdir.
func (r *Root) CreateStaging(ctx context.Context, name string) (TempRecord, error) {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return TempRecord{}, r.writeFailure("staging", ".", err)
	}
	defer done()
	if r.cfg.TempManifest == nil || r.tmp == nil {
		return TempRecord{}, r.writeFailure("staging", ".", errRecoveryUnavailable)
	}
	if !validRecoveryName(name) || len(name) > 200 || validate(name, false, r.cfg.Limits) != nil {
		return TempRecord{}, r.writeFailure("staging", ".", ErrInvalidPath)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return TempRecord{}, r.writeFailure("staging", ".", err)
	}
	token, err := r.reserve(ctx, 2*block, true)
	if err != nil {
		return TempRecord{}, r.writeFailure("staging", ".", err)
	}
	defer token.release()
	nameFor := func(attempt int) string {
		if attempt == 0 {
			return name
		}
		return name + "-" + strings.ToLower(rand.Text()[:10])
	}
	created, f, own, err := r.createRecorded(ctx, TempStaging, nameFor, func(n string) (*os.File, error) {
		if err := unix.Mkdirat(int(r.tmp.Fd()), n, 0700); err != nil {
			return nil, err
		}
		f, err := openAt(int(r.tmp.Fd()), n, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			_ = unix.Unlinkat(int(r.tmp.Fd()), n, unix.AT_REMOVEDIR)
			return nil, err
		}
		return f, nil
	})
	if err != nil {
		return TempRecord{}, r.writeFailure("staging", ".", err)
	}
	defer func() { _ = f.Close() }()
	if err = fchown(int(f.Fd()), r.cfg.Options.Owner); err == nil {
		err = unix.Fchmod(int(f.Fd()), uint32(r.cfg.Options.DirMode.Perm()))
	}
	var parent unix.Stat_t
	if err == nil {
		err = unix.Fstat(int(r.tmp.Fd()), &parent)
	}
	if err != nil {
		r.discardTemp(r.tmp, created, own)
		return TempRecord{}, r.writeFailure("staging", ".", err)
	}
	r.remember(own, block, true)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	return TempRecord{RootID: r.cfg.RootID, Name: created, Kind: TempStaging, ID: identityOf(own), ParentID: identityOf(parent), Created: time.Now()}, nil
}

// StagingMkdirAll is MkdirAll relative to the verified staging directory of
// rec (archive extraction).
func (r *Root) StagingMkdirAll(ctx context.Context, rec TempRecord, name string, mode iofs.FileMode) error {
	return r.mkdir(ctx, &rec, name, mode, true)
}

// StagingCreate is Create relative to the verified staging directory of rec
// (archive extraction): the only content write path into a staging tree.
func (r *Root) StagingCreate(ctx context.Context, rec TempRecord, name string, source io.Reader, reservation int64, mode iofs.FileMode) error {
	return r.write(ctx, &rec, name, source, reservation, mode, true)
}

// PublishStaging renames the verified staging directory of rec to the tenant
// path dest without replace (ErrExists if dest exists) and forgets its record.
// dest and every staged entry under dest go through the denylist first
// (SPEC-0014 D15): a denied name publishes nothing (ErrDenied).
func (r *Root) PublishStaging(ctx context.Context, rec TempRecord, dest string) error {
	ctx, done, err := r.enterWrite(ctx)
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	defer done()
	if err = validate(dest, false, r.cfg.Limits); err != nil {
		return r.writeFailure("publish", dest, err)
	}
	staging, err := r.openStaging(rec)
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	err = r.denyStaged(ctx, staging, dest)
	_ = staging.Close()
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	parent, base, err := r.parent(dest)
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	defer func() { _ = parent.Close() }()
	if _, err = inspectAt(parent, base); err == nil {
		return r.writeFailure("publish", dest, ErrExists)
	} else if !errors.Is(err, unix.ENOENT) {
		return r.writeFailure("publish", dest, err)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	token, err := r.reserve(ctx, 2*block, false)
	if err != nil {
		return r.writeFailure("publish", dest, err)
	}
	defer token.release()
	if err = renameExclusive(int(r.tmp.Fd()), rec.Name, int(parent.Fd()), base); err != nil {
		return r.writeFailure("publish", dest, err)
	}
	r.forgetRecord(rec.Name)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	r.rememberDirectory(int(parent.Fd()), block)
	return r.writeFailure("publish", dest, parent.Sync())
}

// RemoveRecovery runs one bounded removal step for rec (D29, D44): at most
// Limits.RemoveEntries visits, never following links, and only while the
// entry's type, own identity and parent identity match the record; otherwise
// it deletes nothing, keeps the record, logs and returns ErrIdentityUnproven.
// done is true only when the entry is verified gone and its record forgotten.
// A step always makes some progress, even if ctx has already expired; ctx
// only ends the step early.
func (r *Root) RemoveRecovery(ctx context.Context, rec TempRecord) (bool, error) {
	gateCtx, done, err := r.enterWrite(context.WithoutCancel(ctx))
	if err != nil {
		return false, failure("recovery", ".", err)
	}
	defer done()
	if r.cfg.TempManifest == nil || r.tmp == nil {
		return false, failure("recovery", ".", errRecoveryUnavailable)
	}
	if rec.RootID != r.cfg.RootID {
		return false, failure("recovery", ".", ErrIdentityUnproven)
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return false, failure("recovery", ".", err)
	}
	if rec.Kind == TempFile {
		ok, err := r.removeRecordedFile(gateCtx, rec, block)
		return ok, failure("recovery", ".", err)
	}
	if rec.Kind != TempStaging || !validRecoveryName(rec.Name) {
		return false, failure("recovery", ".", ErrIdentityUnproven)
	}
	var st unix.Stat_t
	err = unix.Fstatat(int(r.tmp.Fd()), rec.Name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if !rec.Confirmed() {
		if errors.Is(err, unix.ENOENT) {
			return forgotten(failure("recovery", ".", r.cfg.TempManifest.Forget(gateCtx, r.cfg.RootID, rec.Name)))
		}
		r.logger.Warn("fs: unconfirmed staging record, entry left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, failure("recovery", ".", ErrIdentityUnproven)
	}
	if perr := r.proveParent(rec); perr != nil {
		r.logger.Warn("fs: staging parent changed, entry left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, failure("recovery", ".", perr)
	}
	if errors.Is(err, unix.ENOENT) {
		return forgotten(failure("recovery", ".", r.cfg.TempManifest.Forget(gateCtx, r.cfg.RootID, rec.Name)))
	}
	if err != nil {
		return false, failure("recovery", ".", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || identityOf(st) != rec.ID {
		r.logger.Warn("fs: staging entry is not the recorded directory, left in place", "root_id", r.cfg.RootID, "name", rec.Name)
		return false, failure("recovery", ".", ErrIdentityUnproven)
	}
	token, err := r.reserve(gateCtx, 0, false)
	if err != nil {
		return false, failure("recovery", ".", err)
	}
	defer token.release()
	visits := 0
	stop := func() error {
		visits++
		if visits <= minRemovalProgress {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return gateCtx.Err()
	}
	remaining := r.cfg.Limits.RemoveEntries
	err = r.removeAt(stop, r.tmp, rec.Name, nil, true, 0, &remaining)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	switch {
	case err == nil:
	case errors.Is(err, ErrLimitExceeded), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false, nil // progressed; the caller runs the next step
	default:
		return false, failure("recovery", ".", err)
	}
	if err = unix.Fstatat(int(r.tmp.Fd()), rec.Name, &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return false, failure("recovery", ".", ErrIO)
	}
	return forgotten(failure("recovery", ".", r.cfg.TempManifest.Forget(gateCtx, r.cfg.RootID, rec.Name)))
}

// Lstat returns metadata of name without following it and without opening
// it for I/O (fstatat with AT_SYMLINK_NOFOLLOW on the parent; a FIFO or
// device is never opened). Symlinks, FIFOs, sockets and devices are
// reported, not refused; Identity is stable while the entry exists
// (SPEC-0003 D5, S4).
func (r *Root) Lstat(ctx context.Context, name string) (Entry, error) {
	_, done, err := r.enter(ctx)
	if err != nil {
		return Entry{}, failure("lstat", name, err)
	}
	defer done()
	if err = validate(name, true, r.cfg.Limits); err != nil {
		return Entry{}, failure("lstat", name, err)
	}
	var st unix.Stat_t
	if name == "." {
		if err = unix.Fstat(int(r.dir.Fd()), &st); err != nil {
			return Entry{}, failure("lstat", name, err)
		}
		return entryOf(".", st, true), nil
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return Entry{}, failure("lstat", name, err)
	}
	defer func() { _ = parent.Close() }()
	if err = unix.Fstatat(int(parent.Fd()), base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return Entry{}, failure("lstat", name, err)
	}
	return entryOf(path.Base(name), st, true), nil
}

// forgotten turns the result of a Forget into (done, err): done only when the
// record is really gone, so a caller never finalizes while it remains.
func forgotten(err error) (bool, error) { return err == nil, err }
