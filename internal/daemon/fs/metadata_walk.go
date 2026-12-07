//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// ErrMetadataSkipped means the walk finished but omitted entries/subtrees due
// to lossy names, path bounds or replacement before a checked directory open.
var ErrMetadataSkipped = errors.New("metadata entries omitted")

// MetadataEntry is lstat-only metadata, including links and special files.
// Type is file, dir, symlink or other; Size is zero except for regular files.
type MetadataEntry struct {
	Name, Type string
	Size       uint64
	ModTime    time.Time
}

// WalkMetadata walks the pinned os.Root's data directory in component-wise
// name order, directories before descendants. It opens only identity-checked,
// no-follow directories: no regular file, link target or special file is read.
// Memory is O(depth): each retained directory has at most 256 pending names.
// Wide directories are rescanned for the next sorted page: O(n²/256) readdir
// work, bounded by the deadline and comparison rate limits, trades work for a
// fixed memory bound. Every page/entry checks cancellation; the local deadline
// is at most 60 seconds. Callbacks run outside the metadata gate. Concurrent
// tenant changes can make the scan incomplete; this is not a snapshot.
func (r *Root) WalkMetadata(ctx context.Context, maxEntries int, visit func(MetadataEntry) error) error {
	if maxEntries < 1 || maxEntries > 1_000_000 || visit == nil {
		return ErrInvalidArgument
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	w := metadataWalk{r: r, ctx: ctx, max: maxEntries, visit: visit}
	var dir *os.File
	err := w.step(func() (err error) {
		dir, err = r.open(".", unix.O_RDONLY|unix.O_DIRECTORY)
		return err
	})
	if dir != nil {
		defer func() { _ = dir.Close() }()
	}
	if err == nil {
		err = w.dir(dir, "", 0)
	}
	if err == nil && w.skipped {
		err = ErrMetadataSkipped
	}
	return err
}

type metadataWalk struct {
	r          *Root
	ctx        context.Context
	max, count int
	visit      func(MetadataEntry) error
	skipped    bool
	// openDir is a test seam for a replacement between stat and checked open.
	openDir func(*os.File, string, unix.Stat_t) (*os.File, error)
}

func (w *metadataWalk) step(fn func() error) error {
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

func (w *metadataWalk) dir(dir *os.File, relative string, depth int) error {
	if depth >= min(w.r.cfg.Limits.Depth, 64) {
		w.skipped = true
		return nil
	}
	after := ""
	for {
		page, err := w.page(dir, after)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, name := range page {
			if err = w.entry(dir, relative, name, depth); err != nil {
				return err
			}
		}
		after = page[len(page)-1]
	}
}

func (w *metadataWalk) page(dir *os.File, after string) ([]string, error) {
	var scan *os.File
	err := w.step(func() (err error) {
		scan, err = openAt(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		return err
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = scan.Close() }()
	const batch = 256
	names := make([]string, 0, batch)
	for {
		var entries []os.DirEntry
		var end error
		if err = w.step(func() error {
			entries, end = scan.ReadDir(min(batch, w.r.cfg.Limits.PageEntries))
			if end != nil && !errors.Is(end, io.EOF) {
				return end
			}
			return nil
		}); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if err = w.ctx.Err(); err != nil {
				return nil, err
			}
			name := entry.Name()
			if name <= after {
				continue
			}
			i, found := slices.BinarySearch(names, name)
			if found || i == batch {
				continue
			}
			if len(names) == batch {
				names = names[:batch-1]
			}
			names = slices.Insert(names, i, name)
		}
		if errors.Is(end, io.EOF) || len(entries) == 0 {
			return names, nil
		}
	}
}

func (w *metadataWalk) entry(parent *os.File, relative, name string, depth int) error {
	if w.count >= w.max {
		return ErrLimitExceeded
	}
	if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "/\x00") {
		return ErrInvalidPath
	}
	rel := name
	if relative != "" {
		rel = relative + "/" + name
	}
	// This trusted metadata walk uses raw directory-entry names, never the
	// public tenant-path resolver: backslash and .halvo-tmp are literal names.
	// JSON cannot preserve invalid bytes; omitting U+FFFD too avoids collisions
	// with restic's replacement of those bytes on the snapshot side.
	unrepresentable := len(rel) > min(w.r.cfg.Limits.PathBytes, 4096) || strings.Count(rel, "/") >= min(w.r.cfg.Limits.Depth, 64) || !utf8.ValidString(rel) || strings.ContainsRune(rel, utf8.RuneError)
	var st unix.Stat_t
	var child *os.File
	dropped := false
	err := w.step(func() error {
		if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			dropped = errors.Is(err, unix.ENOENT)
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR && !unrepresentable {
			var err error
			openDir := w.openDir
			if openDir == nil {
				openDir = openMetadataDir
			}
			child, err = openDir(parent, name, st)
			dropped = errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) || errors.Is(err, ErrBusy) || errors.Is(err, ErrSymlinkRefused) || errors.Is(err, ErrNotRegular)
			return err
		}
		return nil
	})
	if err != nil {
		// A running server may unlink or replace an entry after readdir/stat.
		// Count nothing for it; the replacement is never followed or opened.
		if dropped {
			if !errors.Is(err, unix.ENOENT) {
				w.skipped = true
			}
			return nil
		}
		return err
	}
	if unrepresentable {
		w.skipped = true
		w.count++
		if w.count >= w.max {
			return ErrLimitExceeded
		}
		return nil
	}
	if child != nil {
		defer func() { _ = child.Close() }()
	}
	e := MetadataEntry{Name: rel, Type: "other", ModTime: modificationTime(st)}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		e.Type, e.Size = "file", uint64(max(st.Size, 0))
	case unix.S_IFDIR:
		e.Type = "dir"
	case unix.S_IFLNK:
		e.Type = "symlink"
	}
	if err = w.visit(e); err != nil {
		return err
	}
	w.count++
	if w.count >= w.max {
		return ErrLimitExceeded
	}
	if child != nil {
		return w.dir(child, rel, depth+1)
	}
	return nil
}

func openMetadataDir(parent *os.File, name string, expected unix.Stat_t) (*os.File, error) {
	// O_DIRECTORY refuses a file/special-file replacement before any I/O open,
	// including when an inode number was recycled after the lstat. openAt
	// retains the root's no-follow, beneath-root and no-mount-crossing policy.
	f, err := openAt(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err == nil && (st.Dev != expected.Dev || st.Ino != expected.Ino || st.Mode&unix.S_IFMT != unix.S_IFDIR) {
		err = ErrBusy
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
