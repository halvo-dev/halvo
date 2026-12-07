//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// TreeKind is the type of one entry of a trusted tree walk.
type TreeKind uint8

// The entry kinds WalkTree emits. Special files are never emitted.
const (
	TreeDir TreeKind = iota + 1
	TreeFile
	TreeSymlink
	// TreeHardlink is a further name of a multiply-linked regular file whose
	// first name was emitted earlier as TreeFile (Target).
	TreeHardlink
)

// TreeEntry is one entry of a trusted tree walk (SPEC-0011 D4). Name is
// relative to the root and satisfies the restore path rules (D35), so the
// receiving restore staging can represent it.
type TreeEntry struct {
	Name    string
	Kind    TreeKind
	Perm    iofs.FileMode // permission bits only
	ModTime time.Time
	Size    int64  // TreeFile: payload bytes; 0 otherwise
	Target  string // TreeSymlink: literal link target; TreeHardlink: Name of the TreeFile entry
}

// WalkStats summarize a trusted tree walk. The emitted counters (Entries to
// Usage) describe exactly the entries a visitor received.
type WalkStats struct {
	// Entries counts the emitted entries: Dirs + Files + Symlinks + Hardlinks.
	Entries, Dirs, Files, Symlinks, Hardlinks int64
	// Bytes is the payload of the TreeFile entries, each inode once (a
	// further hardlink name carries no payload).
	Bytes int64
	// Usage is the charge of the emitted entries as fs accounting counts it:
	// max(apparent size, allocated blocks, one block) per name, hardlinks
	// per name (D30: the size a receiver admits).
	Usage int64
	// Skipped counts FIFOs, sockets and devices (never opened).
	Skipped int64
	// SkippedSymlinks counts symlinks with an absolute or lexically escaping
	// target; the restore staging would omit or refuse them.
	SkippedSymlinks int64
	// Unrepresentable counts entries whose name or link target the restore
	// path rules refuse (invalid UTF-8, a backslash, beyond the depth or
	// path bound). An unrepresentable directory is not entered.
	Unrepresentable int64
	// SkippedNames holds at most 16 sanitized names (each at most 256 UTF-8
	// bytes) of skipped symlinks and unrepresentable entries.
	SkippedNames []string
}

// treeLinkCharge approximates the retained bytes per multiply-linked inode of
// the walk's hardlink index (map entry plus identity), on top of its name.
const treeLinkCharge = 128

// WalkTree is a trusted, read-only walk of the whole root for the transfer
// stream (SPEC-0011 D4). It is never tenant-accessible. It follows no link
// and crosses no mount: directories are entered through identity-checked
// no-follow descriptors, regular files are opened only through a checked
// descriptor (multiply-linked files included, like CopyTree), symlinks are
// read with readlinkat and FIFOs, sockets and devices are counted, never
// opened. The walk is pre-order; visit is called once per emitted entry.
// For TreeFile, content yields exactly Size bytes; a file that grew or
// shrank fails with ErrBusy. content is valid only until visit returns and
// adds no write capability. A non-nil visit error ends the walk and is
// returned unchanged.
//
// lim carries the restore limits (zero fields select D35's ceilings,
// MaxTotalBytes defaults to the finite quota): MaxEntries bounds every
// visited directory entry, MaxTotalBytes the payload, MaxMemoryBytes the
// hardlink index and MaxDuration the walk (ErrLimitExceeded, or the context
// error). The metadata gate is held only around each directory page and
// each entry's metadata and open, never while visit runs, so a stream of
// any duration never blocks the root's other metadata operations; a
// closed root ends the walk with ErrClosed at the next step. The walk does
// not enter the RepairGate and works while a fence is held.
func (r *Root) WalkTree(ctx context.Context, lim RestoreLimits, visit func(TreeEntry, io.Reader) error) (WalkStats, error) {
	if visit == nil {
		return WalkStats{}, failure("walk", ".", ErrInvalidArgument)
	}
	return r.walkTree(ctx, lim, visit)
}

// MeasureTree measures the tree WalkTree would emit, with the same rules and
// bounds, without opening any regular file (SPEC-0011 D30: the exact size
// of the stream header, measured after stop and fence).
func (r *Root) MeasureTree(ctx context.Context, lim RestoreLimits) (WalkStats, error) {
	return r.walkTree(ctx, lim, nil)
}

type treeWalk struct {
	r        *Root
	ctx      context.Context
	lim      RestoreLimits
	visit    func(TreeEntry, io.Reader) error
	block    int64
	count    int64
	links    map[Identity]string
	linkMem  int64
	stats    WalkStats
	visitErr error
	rootDir  *os.File // the walk's pinned root descriptor
}

func (r *Root) walkTree(ctx context.Context, lim RestoreLimits, visit func(TreeEntry, io.Reader) error) (WalkStats, error) {
	l, err := lim.normalized(r.QuotaBytes())
	if err != nil {
		return WalkStats{}, failure("walk", ".", err)
	}
	ctx, cancel := context.WithTimeout(ctx, l.MaxDuration)
	defer cancel()
	w := &treeWalk{r: r, ctx: ctx, lim: l, visit: visit, links: make(map[Identity]string)}
	var dir *os.File
	err = w.step(func() error {
		var e error
		if dir, e = r.open(".", unix.O_RDONLY|unix.O_DIRECTORY); e != nil {
			return e
		}
		_, w.block, e = space(int(dir.Fd()))
		return e
	})
	if dir != nil {
		defer func() { _ = dir.Close() }()
	}
	if err == nil {
		w.rootDir = dir
		err = w.dir(dir, "")
	}
	if w.visitErr != nil {
		return w.stats, w.visitErr
	}
	return w.stats, failure("walk", ".", err)
}

// step runs fn under the root's metadata gate with the operation bound.
func (w *treeWalk) step(fn func() error) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	_, done, err := w.r.enter(w.ctx)
	if err != nil {
		return err
	}
	defer done()
	return fn()
}

func (w *treeWalk) dir(d *os.File, relative string) error {
	for {
		var entries []os.DirEntry
		var page error
		if err := w.step(func() error {
			entries, page = d.ReadDir(w.r.cfg.Limits.PageEntries)
			if page != nil && !errors.Is(page, io.EOF) {
				return page
			}
			return nil
		}); err != nil {
			return err
		}
		for _, entry := range entries {
			if err := w.entry(d, entry.Name(), relative); err != nil {
				return err
			}
		}
		if errors.Is(page, io.EOF) || len(entries) == 0 {
			return nil
		}
	}
}

func (w *treeWalk) skipName(name string, counter *int64) {
	*counter++
	if len(w.stats.SkippedNames) < 16 {
		w.stats.SkippedNames = append(w.stats.SkippedNames, sampleName(name))
	}
}

func (w *treeWalk) entry(parent *os.File, name, relative string) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.count++
	if w.count > w.lim.MaxEntries {
		return ErrLimitExceeded
	}
	rel := name
	if relative != "" {
		rel = relative + "/" + name
	}
	if restorePath(rel, w.lim) != nil {
		w.skipName(rel, &w.stats.Unrepresentable)
		return nil
	}
	var st unix.Stat_t
	var f *os.File
	var target string
	var linked string
	tooLong := false
	err := w.step(func() error {
		if e := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
			return e
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			var e error
			f, e = openTreeFile(parent, name, st)
			return e
		case unix.S_IFREG:
			if st.Nlink > 1 {
				linked = w.links[identityOf(st)]
			}
			if linked != "" || w.visit == nil {
				return nil
			}
			var e error
			f, e = openTreeFile(parent, name, st)
			return e
		case unix.S_IFLNK:
			buf := make([]byte, w.lim.MaxLinkBytes+1)
			n, e := unix.Readlinkat(int(parent.Fd()), name, buf)
			if e != nil {
				return e
			}
			tooLong = n > w.lim.MaxLinkBytes
			target = string(buf[:min(n, w.lim.MaxLinkBytes)])
		}
		return nil
	})
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	if err != nil {
		return err
	}
	charge := allocated(st, w.block)
	e := TreeEntry{Name: rel, Perm: iofs.FileMode(st.Mode & 0777), ModTime: modificationTime(st)}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		e.Kind = TreeDir
		if err = w.emit(e, charge, &w.stats.Dirs, nil); err != nil {
			return err
		}
		return w.dir(f, rel)
	case unix.S_IFREG:
		if linked != "" {
			e.Kind, e.Target = TreeHardlink, linked
			return w.emit(e, charge, &w.stats.Hardlinks, nil)
		}
		if st.Size > w.lim.MaxTotalBytes-w.stats.Bytes {
			return ErrLimitExceeded
		}
		if st.Nlink > 1 {
			w.linkMem += treeLinkCharge + int64(len(rel))
			if w.linkMem > w.lim.MaxMemoryBytes {
				return ErrLimitExceeded
			}
			w.links[identityOf(st)] = rel
		}
		e.Kind, e.Size = TreeFile, st.Size
		w.stats.Bytes += st.Size
		var content io.Reader
		if f != nil {
			content = &treeContent{ctx: w.ctx, f: f, remaining: st.Size, st: st}
		}
		return w.emit(e, charge, &w.stats.Files, content)
	case unix.S_IFLNK:
		if tooLong {
			w.skipName(rel, &w.stats.Unrepresentable)
			return nil
		}
		if terr := restoreTarget(target, rel, w.lim); errors.Is(terr, ErrOutsideRoot) {
			w.skipName(rel, &w.stats.SkippedSymlinks)
			return nil
		} else if terr != nil {
			w.skipName(rel, &w.stats.Unrepresentable)
			return nil
		}
		// SPEC-0011 D44: the receiver's verification also resolves the
		// chain (D112); a link that would fail it is skipped here and
		// reported, so it can never fail the transfer at VerifyTree.
		var resolveErr error
		if err = w.step(func() error {
			resolveErr = restoreResolve(w.ctx, []*os.File{w.rootDir}, target, rel, w.lim)
			return w.ctx.Err()
		}); err != nil {
			return err
		}
		if resolveErr != nil {
			w.skipName(rel, &w.stats.SkippedSymlinks)
			return nil
		}
		e.Kind, e.Target = TreeSymlink, target
		return w.emit(e, charge, &w.stats.Symlinks, nil)
	}
	w.stats.Skipped++
	return nil
}

func (w *treeWalk) emit(e TreeEntry, charge int64, counter *int64, content io.Reader) error {
	usage, err := add(w.stats.Usage, charge)
	if err != nil {
		return ErrLimitExceeded
	}
	w.stats.Usage = usage
	w.stats.Entries++
	*counter++
	if w.visit == nil {
		return nil
	}
	if err = w.visit(e, content); err != nil {
		w.visitErr = err
	}
	return err
}

// treeContent yields exactly remaining bytes of a checked descriptor, then
// verifies with a one-byte probe that the file ends there.
type treeContent struct {
	ctx       context.Context
	f         *os.File
	remaining int64
	st        unix.Stat_t // the metadata the entry was emitted with
	err       error
}

func (c *treeContent) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if err := c.ctx.Err(); err != nil {
		c.err = err
		return 0, err
	}
	if c.remaining == 0 {
		var probe [1]byte
		n, err := c.f.Read(probe[:])
		switch {
		case n > 0:
			c.err = ErrBusy // the file grew since its metadata was read
		case err == nil || errors.Is(err, io.EOF):
			// A same-size rewrite during the read changes mtime or ctime.
			var now unix.Stat_t
			if e := unix.Fstat(int(c.f.Fd()), &now); e != nil {
				c.err = failure("walk", ".", e)
			} else if now.Size != c.st.Size || now.Mtim != c.st.Mtim || now.Ctim != c.st.Ctim {
				c.err = ErrBusy
			} else {
				c.err = io.EOF
			}
		default:
			c.err = failure("walk", ".", err)
		}
		return 0, c.err
	}
	if int64(len(p)) > c.remaining {
		p = p[:c.remaining]
	}
	n, err := c.f.Read(p)
	c.remaining -= int64(n)
	if errors.Is(err, io.EOF) {
		if c.remaining > 0 {
			c.err = ErrBusy // the file shrank since its metadata was read
			return n, c.err
		}
		err = nil
	}
	if err != nil {
		c.err = failure("walk", ".", err)
		return n, c.err
	}
	return n, nil
}

// sampleName renders a name for a bounded diagnostic sample: control and
// format characters become '?', invalid UTF-8 becomes U+FFFD, at most 256
// bytes.
func sampleName(name string) string {
	var out strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = '?'
		}
		if out.Len()+utf8.RuneLen(r) > 256 {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}
