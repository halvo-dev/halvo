//go:build linux || darwin

package fs

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Trusted whole-root purge (SPEC-0005 D64, D69; TASK-0050). Purge is the only
// way the daemon removes a server root and its contents. It never uses the
// tenant-facing path rules (reserved names, depth 64) and never follows a link.
const (
	// purgeMaxDepth is the number of directory descriptors below the purge
	// root that one step holds open. A directory found at this depth is
	// moved to a flat name directly below the purge root instead of being
	// entered, so descriptors stay bounded independent of tree depth.
	purgeMaxDepth = 64
	// PurgeCursorMaxBytes bounds the serialized cursor (D64).
	PurgeCursorMaxBytes = 64 << 10
	// purgeFlatPrefix is the reserved name of moved deep subtrees.
	purgeFlatPrefix = ".halvo-purge-"

	purgeDefaultEntries  = 10000
	purgeMaxEntries      = 1000000
	purgeDefaultDuration = 10 * time.Second
	purgeMaxDuration     = 10 * time.Minute
)

// ErrPurgeCursor refuses a cursor that is corrupted or bound to another
// parent, name, root or option set. Such a cursor never causes an effect.
var ErrPurgeCursor = errors.New("purge cursor refused")

// PurgeBudget bounds one Purge step (S-07). Zero fields select the defaults
// (10 000 entries, 10 s); negative values or values above 1 000 000 entries
// or 10 min are ErrInvalidArgument. Every step visits at least one entry, so
// purges progress across steps even with a tiny duration.
type PurgeBudget struct {
	Entries  int
	Duration time.Duration
}

// PurgeOptions selects the purge mode. With KeepRoot the root directory
// (and any mount on it) is emptied but never removed or unmounted, and done
// means contents-done (D69): unmounting, the quota project and the final
// rmdir belong to quota.Deprovision.
type PurgeOptions struct {
	KeepRoot bool

	// Test seams (unexported): clock and a hook that runs after every
	// mutation; a hook error ends the step as an injected crash would.
	now  func() time.Time
	hook func(step string) error
}

// PurgeCursor is the durable state of a purge. The zero value starts a new
// purge; the caller persists MarshalBinary's output after every step and
// passes the decoded cursor to the next step. A cursor is bound to the
// parent's device and inode, to name, to KeepRoot and, after the first step
// that found the root, to the root's device and inode.
type PurgeCursor struct {
	bound        bool
	keepRoot     bool
	rootBound    bool
	contentsDone bool
	rootRemoved  bool
	parentDev    uint64
	parentIno    uint64
	rootDev      uint64
	rootIno      uint64
	flatNext     uint64 // next candidate suffix of purgeFlatPrefix
	visited      uint64 // entries visited so far (progress only)
	name         string
}

// IsZero reports whether c starts a new purge.
func (c PurgeCursor) IsZero() bool { return c == PurgeCursor{} }

// Visited is the number of entries visited by all steps so far.
func (c PurgeCursor) Visited() uint64 { return c.visited }

const (
	cursorMagic   = "HPC"
	cursorVersion = 1
	cursorSumLen  = 16

	flagKeepRoot     = 1 << 0
	flagRootBound    = 1 << 1
	flagContentsDone = 1 << 2
	flagRootRemoved  = 1 << 3
	flagKnown        = flagKeepRoot | flagRootBound | flagContentsDone | flagRootRemoved

	cursorFixedLen = len(cursorMagic) + 1 + 1 + 6*8 + 2
)

// MarshalBinary encodes c; the zero cursor encodes to an empty slice.
func (c PurgeCursor) MarshalBinary() ([]byte, error) {
	if c.IsZero() {
		return []byte{}, nil
	}
	if !c.bound || !validPurgeName(c.name) {
		return nil, ErrPurgeCursor
	}
	b := make([]byte, 0, cursorFixedLen+len(c.name)+cursorSumLen)
	b = append(b, cursorMagic...)
	b = append(b, cursorVersion)
	var flags byte
	if c.keepRoot {
		flags |= flagKeepRoot
	}
	if c.rootBound {
		flags |= flagRootBound
	}
	if c.contentsDone {
		flags |= flagContentsDone
	}
	if c.rootRemoved {
		flags |= flagRootRemoved
	}
	b = append(b, flags)
	for _, v := range []uint64{c.parentDev, c.parentIno, c.rootDev, c.rootIno, c.flatNext, c.visited} {
		b = binary.BigEndian.AppendUint64(b, v)
	}
	b = binary.BigEndian.AppendUint16(b, uint16(len(c.name))) // #nosec G115 -- validPurgeName bounds it to 255
	b = append(b, c.name...)
	sum := sha256.Sum256(b)
	return append(b, sum[:cursorSumLen]...), nil
}

// UnmarshalBinary decodes a cursor written by MarshalBinary. An empty input
// is the zero cursor; anything else that is not a consistent, checksummed
// encoding of at most PurgeCursorMaxBytes is ErrPurgeCursor.
func (c *PurgeCursor) UnmarshalBinary(b []byte) error {
	if len(b) == 0 {
		*c = PurgeCursor{}
		return nil
	}
	if len(b) > PurgeCursorMaxBytes || len(b) < cursorFixedLen+cursorSumLen {
		return ErrPurgeCursor
	}
	body, sum := b[:len(b)-cursorSumLen], b[len(b)-cursorSumLen:]
	want := sha256.Sum256(body)
	if string(want[:cursorSumLen]) != string(sum) || string(body[:len(cursorMagic)]) != cursorMagic || body[len(cursorMagic)] != cursorVersion {
		return ErrPurgeCursor
	}
	p := body[len(cursorMagic)+1:]
	flags := p[0]
	p = p[1:]
	if flags&^flagKnown != 0 {
		return ErrPurgeCursor
	}
	var v [6]uint64
	for i := range v {
		v[i] = binary.BigEndian.Uint64(p)
		p = p[8:]
	}
	n := int(binary.BigEndian.Uint16(p))
	p = p[2:]
	if n != len(p) {
		return ErrPurgeCursor
	}
	d := PurgeCursor{
		bound: true, keepRoot: flags&flagKeepRoot != 0, rootBound: flags&flagRootBound != 0,
		contentsDone: flags&flagContentsDone != 0, rootRemoved: flags&flagRootRemoved != 0,
		parentDev: v[0], parentIno: v[1], rootDev: v[2], rootIno: v[3], flatNext: v[4], visited: v[5],
		name: string(p),
	}
	if !validPurgeName(d.name) || (d.rootRemoved && (d.keepRoot || !d.contentsDone)) ||
		(!d.rootBound && (d.rootDev != 0 || d.rootIno != 0)) {
		return ErrPurgeCursor
	}
	*c = d
	return nil
}

// idBits widens a platform-sized device or inode number (int32 device on
// macOS, uint32 on Linux mips, uint64 elsewhere) to opaque identity bits;
// the same conversion is used everywhere, so comparisons stay consistent.
func idBits[T ~int32 | ~uint32 | ~uint64](v T) uint64 { return uint64(v) }

// validPurgeName accepts one literal directory-entry name chosen by the
// operator (a server ID), never a path.
func validPurgeName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\\x00")
}

// Purge runs one bounded step that removes the directory name below parent
// and everything in it, or with opts.KeepRoot only everything in it (D64,
// D69). It never follows a link: symlinks, FIFOs, sockets and devices are
// unlinked without being opened, directories are entered only through
// no-follow descriptors on the root's filesystem, and directories without
// owner permissions are fixed through their own checked descriptor. Every
// effect stays below parent/name. Directories deeper than 64 levels are
// first moved with a no-replace rename to a reserved flat name directly
// below the root. Every step is idempotent (ENOENT counts as done), so a
// crash anywhere resumes from the last persisted cursor.
//
// The returned cursor replaces the input and is valid to persist whenever
// err is nil or a context error; done is true when the root is gone, or
// with KeepRoot when it is verified empty. A refused cursor returns the
// input cursor unchanged with ErrPurgeCursor.
func Purge(ctx context.Context, parent *os.File, name string, cursor PurgeCursor, budget PurgeBudget, opts PurgeOptions) (PurgeCursor, bool, error) {
	out, done, err := purge(ctx, parent, name, cursor, budget, opts)
	if errors.Is(err, ErrPurgeCursor) {
		return cursor, false, failure("purge", ".", ErrPurgeCursor)
	}
	op := "."
	if validPurgeName(name) {
		op = name
	}
	return out, done, failure("purge", op, err)
}

func purge(ctx context.Context, parent *os.File, name string, c PurgeCursor, budget PurgeBudget, opts PurgeOptions) (PurgeCursor, bool, error) {
	if parent == nil || !validPurgeName(name) {
		return c, false, ErrInvalidArgument
	}
	if budget.Entries < 0 || budget.Duration < 0 || budget.Entries > purgeMaxEntries || budget.Duration > purgeMaxDuration {
		return c, false, ErrInvalidArgument
	}
	if budget.Entries == 0 {
		budget.Entries = purgeDefaultEntries
	}
	if budget.Duration == 0 {
		budget.Duration = purgeDefaultDuration
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.hook == nil {
		opts.hook = func(string) error { return nil }
	}
	if err := ctx.Err(); err != nil {
		return c, false, err
	}
	var pst unix.Stat_t
	if err := unix.Fstat(int(parent.Fd()), &pst); err != nil {
		return c, false, err
	}
	if pst.Mode&unix.S_IFMT != unix.S_IFDIR {
		return c, false, ErrInvalidArgument
	}
	pdev, pino := idBits(pst.Dev), idBits(pst.Ino)
	if c.IsZero() {
		c = PurgeCursor{bound: true, keepRoot: opts.KeepRoot, parentDev: pdev, parentIno: pino, name: name}
	} else if !c.bound || c.parentDev != pdev || c.parentIno != pino || c.name != name || c.keepRoot != opts.KeepRoot {
		return c, false, ErrPurgeCursor
	}
	if c.rootRemoved {
		return c, true, nil
	}
	var rst unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &rst, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		// Gone (this purge, quota.Deprovision or never created): done.
		c.contentsDone = true
		c.rootRemoved = !c.keepRoot
		return c, true, nil
	}
	if err != nil {
		return c, false, err
	}
	if c.rootBound && (idBits(rst.Dev) != c.rootDev || idBits(rst.Ino) != c.rootIno) {
		return c, false, ErrPurgeCursor
	}
	switch rst.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
	case unix.S_IFLNK:
		return c, false, ErrSymlinkRefused
	default:
		return c, false, ErrNotRegular
	}
	root, err := purgeOpenRoot(int(parent.Fd()), name)
	if err != nil {
		return c, false, err
	}
	defer func() { _ = root.Close() }()
	var held unix.Stat_t
	if err = unix.Fstat(int(root.Fd()), &held); err != nil {
		return c, false, err
	}
	if held.Dev != rst.Dev || held.Ino != rst.Ino || held.Mode&unix.S_IFMT != unix.S_IFDIR {
		return c, false, ErrIdentityUnproven
	}
	if held.Dev != pst.Dev {
		// Another filesystem mounted at the root (a self bind mount keeps
		// the device): the purge never leaves the parent's filesystem.
		return c, false, unix.EXDEV
	}
	if !c.rootBound {
		c.rootBound, c.rootDev, c.rootIno = true, idBits(held.Dev), idBits(held.Ino)
	}
	w := &purgeWalk{ctx: ctx, c: &c, budget: budget, opts: opts, start: opts.now(), root: root}
	empty, err := w.empty()
	if err != nil || !empty {
		return c, false, err
	}
	c.contentsDone = true
	if c.keepRoot {
		return c, true, nil
	}
	// Remove the root itself only while name still is the bound root.
	if err = unix.Fstatat(int(parent.Fd()), name, &rst, unix.AT_SYMLINK_NOFOLLOW); err == nil && (idBits(rst.Dev) != c.rootDev || idBits(rst.Ino) != c.rootIno) {
		return c, false, ErrIdentityUnproven
	}
	if err == nil {
		err = unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
	}
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return c, false, err
	}
	if err = opts.hook("rmroot"); err != nil {
		return c, false, err
	}
	c.rootRemoved = true
	return c, true, nil
}

type purgeFrame struct {
	dir      *os.File
	name     string // name in the parent frame's directory
	dev, ino uint64
	seen     bool // the current pass returned at least one entry (root only)
}

type purgeWalk struct {
	ctx    context.Context
	c      *PurgeCursor
	budget PurgeBudget
	opts   PurgeOptions
	start  time.Time
	root   *os.File
	visits int
}

// spend admits processing one more entry (an unlink, chmod, rename, rmdir or
// a vanished entry): at least one per step, then within the entry and time
// budget. Descending into a directory is not an entry of its own; it is
// bounded by purgeMaxDepth, so a step does at most (Entries+1) times
// (purgeMaxDepth+2) directory reads and always makes progress.
func (w *purgeWalk) spend() bool {
	if w.visits > 0 && (w.visits >= w.budget.Entries || w.opts.now().Sub(w.start) >= w.budget.Duration) {
		return false
	}
	w.visits++
	if w.c.visited < math.MaxUint64 {
		w.c.visited++
	}
	return true
}

// empty walks the root with an explicit stack of at most purgeMaxDepth+1
// descriptors. It reports true only after a full pass over the root found
// no entry; false with a nil error means the step's budget is spent.
func (w *purgeWalk) empty() (bool, error) {
	var rootSt unix.Stat_t
	if err := unix.Fstat(int(w.root.Fd()), &rootSt); err != nil {
		return false, err
	}
	stack := []*purgeFrame{{dir: w.root, dev: idBits(rootSt.Dev), ino: idBits(rootSt.Ino)}}
	defer func() {
		for _, f := range stack[1:] {
			_ = f.dir.Close()
		}
	}()
	for {
		if err := w.ctx.Err(); err != nil {
			return false, err
		}
		top := stack[len(stack)-1]
		names, err := top.dir.Readdirnames(1)
		if errors.Is(err, io.EOF) {
			if len(stack) == 1 {
				if !top.seen {
					return true, nil
				}
				// Flat renames may add entries behind the stream: another pass.
				top.seen = false
				if _, err = top.dir.Seek(0, io.SeekStart); err != nil {
					return false, err
				}
				continue
			}
			if !w.spend() {
				return false, nil
			}
			stack = stack[:len(stack)-1]
			if err = top.dir.Close(); err != nil {
				return false, err
			}
			if err = w.removeDir(stack[len(stack)-1], top); err != nil {
				return false, err
			}
			continue
		}
		if err != nil {
			return false, err
		}
		top.seen = true
		child, more, err := w.entry(top, names[0], len(stack)-1)
		if err != nil || !more {
			return false, err
		}
		if child != nil {
			stack = append(stack, child)
		}
	}
}

// entry handles one directory entry of frame at the given depth (0 = root).
// It returns a frame to descend into, if any, and more=false when the
// step's budget is spent.
func (w *purgeWalk) entry(frame *purgeFrame, name string, depth int) (*purgeFrame, bool, error) {
	fd := int(frame.dir.Fd())
	var st unix.Stat_t
	err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil, w.spend(), nil
	}
	if err != nil {
		return nil, false, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		// Symlinks, FIFOs, sockets, devices, regular files and hardlinks:
		// unlink the name, never open or follow it.
		if !w.spend() {
			return nil, false, nil
		}
		if err = unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return nil, false, err
		}
		return nil, true, w.opts.hook("unlink")
	}
	if rawMode(st)&0o700 != 0o700 {
		if !w.spend() {
			return nil, false, nil
		}
		if err = purgeChmodDir(fd, name, st, 0o700); err != nil {
			if errors.Is(err, unix.ENOENT) {
				return nil, true, nil
			}
			return nil, false, err
		}
		if err = w.opts.hook("chmod"); err != nil {
			return nil, false, err
		}
	}
	if depth >= purgeMaxDepth {
		if !w.spend() {
			return nil, false, nil
		}
		return nil, true, w.flatten(fd, name)
	}
	dir, err := openAt(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, w.spend(), nil
	}
	if err != nil {
		return nil, false, err
	}
	var held unix.Stat_t
	if err = unix.Fstat(int(dir.Fd()), &held); err != nil || held.Dev != st.Dev || held.Ino != st.Ino || held.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = dir.Close()
		if err == nil {
			// The name was swapped between fstatat and open.
			err = ErrIdentityUnproven
		}
		return nil, false, err
	}
	return &purgeFrame{dir: dir, name: name, dev: idBits(st.Dev), ino: idBits(st.Ino)}, true, nil
}

// flatten moves the deep directory name below fd to the next free reserved
// flat name directly below the root (no replace, same filesystem). A crash
// after the rename leaves an ordinary root entry that the next pass finds.
func (w *purgeWalk) flatten(fd int, name string) error {
	for {
		if w.c.flatNext == math.MaxUint64 {
			return ErrLimitExceeded
		}
		flat := purgeFlatPrefix + strconv.FormatUint(w.c.flatNext, 10)
		w.c.flatNext++
		err := renameExclusive(fd, name, int(w.root.Fd()), flat)
		switch {
		case err == nil:
			return w.opts.hook("rename")
		case errors.Is(err, unix.EEXIST):
			// Taken (a leftover of a crashed step or a tenant entry): next.
			if !w.spend() {
				return nil // budget spent; the next step continues
			}
		case errors.Is(err, unix.ENOENT):
			return nil
		default:
			return err
		}
	}
}

// removeDir removes the emptied child below parent only while the name still
// refers to the directory that was entered (a swap is refused).
func (w *purgeWalk) removeDir(parent, child *purgeFrame) error {
	fd := int(parent.dir.Fd())
	var st unix.Stat_t
	err := unix.Fstatat(fd, child.name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	if idBits(st.Dev) != child.dev || idBits(st.Ino) != child.ino {
		return ErrIdentityUnproven
	}
	if err = unix.Unlinkat(fd, child.name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return w.opts.hook("rmdir")
}
