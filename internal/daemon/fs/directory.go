//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

// Directory is an opaque cursor owning a pinned directory descriptor. Next does
// O(page size) work, without re-reading earlier entries or a total entry cap.
// The caller owns Close and must not call Next/Close concurrently.
type Directory struct {
	file     *os.File
	name     string
	limits   Limits
	ctx      context.Context
	progress func()
	cancel   context.CancelFunc
	closed   bool
}

func (r *Root) OpenDir(ctx context.Context, name string) (*Directory, error) {
	_, done, err := r.enter(ctx)
	if err != nil {
		return nil, failure("opendir", name, err)
	}
	defer done()
	if err = validate(name, true, r.cfg.Limits); err != nil {
		return nil, failure("opendir", name, err)
	}
	if err = r.denied(ctx, name, true); err != nil {
		return nil, failure("opendir", name, err)
	}
	f, err := r.open(name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return nil, failure("opendir", name, err)
	}
	stream, progress, cancel := progressContext(ctx, r.cfg.IdleTimeout)
	return &Directory{file: f, name: name, limits: r.cfg.Limits, ctx: stream, progress: progress, cancel: cancel}, nil
}

func (d *Directory) Next(ctx context.Context, limit int) ([]Entry, error) {
	if d.closed {
		return nil, failure("readdir", d.name, ErrClosed)
	}
	if limit < 1 || limit > d.limits.PageEntries {
		return nil, failure("readdir", d.name, ErrLimitExceeded)
	}
	if err := streamError(d.ctx); err != nil {
		return nil, failure("readdir", d.name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, d.limits.Duration)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, failure("readdir", d.name, err)
	}
	entries, err := d.file.ReadDir(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, failure("readdir", d.name, err)
	}
	result := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, failure("readdir", d.name, err)
		}
		var st unix.Stat_t
		if err := unix.Fstatat(int(d.file.Fd()), e.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, failure("readdir", d.name, err)
		}
		result = append(result, entryOf(e.Name(), st, validate(path.Join(d.name, e.Name()), false, d.limits) == nil))
	}
	if len(result) > 0 {
		d.progress()
	}
	return result, err
}

func (d *Directory) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.cancel()
	return failure("closedir", d.name, d.file.Close())
}
