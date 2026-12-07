//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"time"

	"golang.org/x/sys/unix"
)

type CopyOptions struct {
	Budget ScanBudget
	// Funding is an optional ledger reservation of the caller (the
	// migration's copy reservation on the destination's account) that
	// funds the content windows while each file streams: the reservation
	// shrinks by the bytes written, instead of the windows being admitted on
	// top of it (final review X4). A reservation on another account is not
	// used.
	Funding *Reservation
	// Progress is called after every copied regular file with the bytes
	// copied so far (TASK-0032 audit F06: the migration checkpoints its
	// reservation) and, while a file streams, before every further chunk
	// read with the bytes already written (materialized) so far (re-review
	// Y2); the values never decrease. A non-nil error ends the copy. It runs
	// holding no accounting lock or gate and must not use these roots.
	Progress func(copiedBytes int64) error
}
type CopyStats struct {
	Files, Dirs, Symlinks, Hardlinks, Skipped int64
	Bytes                                     int64
}

type copiedInode struct {
	name     string
	identity Identity
}

// copySource is constructible only inside fs. Private migration files use
// ordinary per-inode fsync followed by one final storage barrier; tenant
// writes keep their per-file full durability barriers.
type copySource struct {
	io.Reader
	metadata unix.Stat_t
}

// progressReader reports the materialized bytes of a streaming copy before
// each further read (see CopyOptions.Progress).
type progressReader struct {
	r      io.Reader
	base   int64
	done   int64
	report func(int64) error
}

func (p *progressReader) Read(b []byte) (int, error) {
	if p.done > 0 {
		if err := p.report(p.base + p.done); err != nil {
			return 0, err
		}
	}
	n, err := p.r.Read(b)
	p.done += int64(n)
	return n, err
}

// copyLinkLimits bound CopyTree's in-tree hardlink map separately from the
// entry budget (S-07): only multiply-linked inodes are kept, at most
// copyLinkEntries of them with at most copyLinkBytes of path names.
var copyLinkEntries, copyLinkBytes = 1_000_000, int64(256 << 20)

// copyOwner keeps numeric owners but never root: UID or GID 0 becomes the
// destination's container owner, which Config requires to be non-root.
func (r *Root) copyOwner(st unix.Stat_t) (Owner, error) {
	if uint64(st.Uid) > maxID || uint64(st.Gid) > maxID {
		return Owner{}, ErrInvalidArgument
	}
	o := Owner{UID: int(st.Uid), GID: int(st.Gid)}
	if o.UID == 0 {
		o.UID = r.cfg.Options.Owner.UID
	}
	if o.GID == 0 {
		o.GID = r.cfg.Options.Owner.GID
	}
	return o, nil
}

func copyTimes(st unix.Stat_t) []unix.Timespec {
	mtime := modificationTime(st)
	stamp := unix.Timespec{Sec: mtime.Unix(), Nsec: int64(mtime.Nanosecond())}
	return []unix.Timespec{stamp, stamp}
}

// CopyTree is a trusted migration primitive. Source files may have hardlinks;
// normal tenant Open still refuses them. The caller opens a read-only source
// and an inaccessible, empty staging destination; partial failures leave that
// staging tree for the migration journal to clean before retrying.
func CopyTree(ctx context.Context, src, dst *Root, opts CopyOptions) (CopyStats, error) {
	var stats CopyStats
	if src == nil || dst == nil || src.key == dst.key || opts.Budget.MaxEntries < 0 || opts.Budget.MaxEntries > 10000000 || opts.Budget.MaxDuration < 0 || opts.Budget.MaxDuration > 24*time.Hour {
		return stats, failure("copy", ".", ErrInvalidArgument)
	}
	entries, duration := src.scanEntries(), src.scanDuration()
	if opts.Budget.MaxEntries > 0 {
		entries = opts.Budget.MaxEntries
	}
	if opts.Budget.MaxDuration > 0 {
		duration = opts.Budget.MaxDuration
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	_, done, err := src.enterDuration(ctx, duration)
	if err != nil {
		return stats, err
	}
	defer done()
	dir, err := src.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return stats, failure("copy", ".", err)
	}
	defer func() { _ = dir.Close() }()
	if err = dst.copyEmpty(ctx); err != nil {
		return stats, failure("copy", ".", err)
	}
	if opts.Funding != nil {
		dst.accounting.Lock()
		dst.copyFunding = opts.Funding
		dst.accounting.Unlock()
		defer func() {
			dst.accounting.Lock()
			dst.copyFunding = nil
			dst.accounting.Unlock()
		}()
	}
	links := make(map[Identity]copiedInode)
	var linkBytes int64
	var count int64
	visit := func(parent *os.File, name, rel string, st unix.Stat_t, f *os.File, after bool) error {
		if e := validate(rel, false, dst.cfg.Limits); e != nil {
			return e
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if after {
				return dst.copyMetadata(ctx, rel, st)
			}
			if e := dst.Mkdir(ctx, rel, 0700); e != nil {
				return e
			}
			stats.Dirs++
		case unix.S_IFREG:
			id := identityOf(st)
			if prior, ok := links[id]; ok {
				if e := dst.copyLink(ctx, prior, rel); e != nil {
					return e
				}
				stats.Hardlinks++
				return nil
			}
			source := io.LimitReader(f, st.Size+1)
			if opts.Progress != nil {
				// Re-review Y2: progress within a file. A Read starts only
				// after Create wrote the previous chunk, so the bytes of the
				// earlier reads are materialized when it reports them.
				source = &progressReader{r: source, base: stats.Bytes, report: opts.Progress}
			}
			if e := dst.Create(ctx, rel, copySource{source, st}, st.Size, 0600); e != nil {
				return e
			}
			entry, e := dst.Lstat(ctx, rel)
			if e != nil {
				return e
			}
			if st.Nlink > 1 {
				linkBytes += int64(len(rel))
				if len(links) >= copyLinkEntries || linkBytes > copyLinkBytes {
					return ErrLimitExceeded
				}
				links[id] = copiedInode{rel, entry.Identity}
			}
			stats.Files++
			stats.Bytes += st.Size
			if opts.Progress != nil {
				if e := opts.Progress(stats.Bytes); e != nil {
					return e
				}
			}
		case unix.S_IFLNK:
			buf := make([]byte, 4097)
			n, e := unix.Readlinkat(int(parent.Fd()), name, buf)
			if e != nil {
				return e
			}
			if n == len(buf) {
				return ErrLimitExceeded
			}
			if e = dst.copySymlink(ctx, rel, string(buf[:n]), st); e != nil {
				return e
			}
			stats.Symlinks++
		default:
			stats.Skipped++
		}
		return nil
	}
	err = src.visitTree(ctx, dir, "", 0, &count, entries, false, visit)
	if err == nil {
		err = dst.finishCopy(ctx)
	}
	return stats, dst.writeFailure("copy", ".", err)
}

func (r *Root) copyEmpty(ctx context.Context) error {
	_, done, err := r.enterWrite(ctx)
	if err != nil {
		return err
	}
	defer done()
	var st unix.Stat_t
	if err = unix.Fstat(int(r.dir.Fd()), &st); err != nil {
		return err
	}
	if euid := os.Geteuid(); euid < 0 || uint64(st.Uid) != uint64(euid) || st.Mode&07777 != 0700 {
		return ErrInvalidConfig
	}
	dir, err := r.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(1)
	if len(entries) > 0 {
		return ErrNotEmpty
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (r *Root) copyMetadata(ctx context.Context, name string, st unix.Stat_t) error {
	_, done, err := r.enterWrite(ctx)
	if err != nil {
		return err
	}
	defer done()
	owner, err := r.copyOwner(st)
	if err != nil {
		return err
	}
	parent, base, err := r.parent(name)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	var current unix.Stat_t
	if err = unix.Fstatat(int(parent.Fd()), base, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if current.Mode&unix.S_IFMT != st.Mode&unix.S_IFMT {
		return ErrBusy
	}
	var opened *os.File
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		if err = unix.Fchownat(int(parent.Fd()), base, owner.UID, owner.GID, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	} else {
		f, e := openTreeFile(parent, base, current)
		if e != nil {
			return e
		}
		defer func() { _ = f.Close() }()
		opened = f
		if err = unix.Fchown(int(f.Fd()), owner.UID, owner.GID); err != nil {
			return err
		}
		if err = unix.Fchmod(int(f.Fd()), rawMode(st)&0777); err != nil {
			return err
		}
	}
	if err = unix.UtimesNanoAt(int(parent.Fd()), base, copyTimes(st), unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if opened != nil {
		if err = unix.Fsync(int(opened.Fd())); err != nil {
			return err
		}
	}
	return unix.Fsync(int(parent.Fd()))
}

func (r *Root) finishCopy(ctx context.Context) error {
	_, done, err := r.enterWrite(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err = syncCopyFS(r.dir); err != nil {
		return err
	}
	return ctx.Err()
}

func (r *Root) copySymlink(ctx context.Context, name, target string, st unix.Stat_t) error {
	_, done, err := r.enterWrite(ctx)
	if err != nil {
		return err
	}
	parent, base, err := r.parent(name)
	if err != nil {
		done()
		return err
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		_ = parent.Close()
		done()
		return err
	}
	token, err := r.reserve(ctx, 2*block, true)
	if err != nil {
		_ = parent.Close()
		done()
		return err
	}
	err = unix.Symlinkat(target, int(parent.Fd()), base)
	if err == nil {
		var made unix.Stat_t
		err = unix.Fstatat(int(parent.Fd()), base, &made, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			r.remember(made, block, true)
		}
	}
	token.release()
	_ = parent.Close()
	done()
	if err != nil {
		return err
	}
	return r.copyMetadata(ctx, name, st)
}

func (r *Root) copyLink(ctx context.Context, prior copiedInode, name string) error {
	_, done, err := r.enterWrite(ctx)
	if err != nil {
		return err
	}
	defer done()
	from, err := r.open(path.Dir(prior.name), unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	to, base, err := r.parent(name)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	var st unix.Stat_t
	if err = unix.Fstatat(int(from.Fd()), path.Base(prior.name), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || identityOf(st) != prior.identity {
		return ErrBusy
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return err
	}
	token, err := r.reserveAmounts(ctx, 2*block, allocated(st, block)+2*block)
	if err != nil {
		return err
	}
	defer token.release()
	if err = unix.Linkat(int(from.Fd()), path.Base(prior.name), int(to.Fd()), base, 0); err != nil {
		return err
	}
	var again unix.Stat_t
	if err = unix.Fstatat(int(to.Fd()), base, &again, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if identityOf(again) != prior.identity || again.Mode&unix.S_IFMT != unix.S_IFREG {
		return ErrBusy
	}
	r.remember(again, block, true)
	return nil
}
