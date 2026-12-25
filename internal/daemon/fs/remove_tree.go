//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
)

// RemoveTree removes a file, or a directory tree in repeated bounded steps
// of at most DefaultLimits().RemoveEntries visits until it is gone or ctx
// ends, counting every entry removed. step, if not nil, runs between steps.
func (r *Root) RemoveTree(ctx context.Context, p string, step func()) (int64, error) {
	e, err := r.lstatRetry(ctx, p)
	if err != nil {
		return 0, err
	}
	if !e.IsDir() {
		if err = r.Remove(ctx, p); err != nil {
			return 0, err
		}
		return 1, nil
	}
	var deleted int64
	for {
		budget := DefaultLimits().RemoveEntries
		gone, err := r.removeTreeStep(ctx, p, &budget, &deleted)
		if err != nil {
			return deleted, err
		}
		if gone {
			return deleted, nil
		}
		if step != nil {
			step()
		}
		if err = ctx.Err(); err != nil {
			return deleted, err
		}
	}
}

// removeTreeStep is one bounded step below dir: it removes entries page by
// page (re-reading the directory, since removals move the cursor) and dir
// itself once empty. Names the path policy rejects are removed through
// their parent with RemoveAll (one bounded fs step each).
func (r *Root) removeTreeStep(ctx context.Context, dir string, budget *int, deleted *int64) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		d, err := r.OpenDir(ctx, dir)
		if err != nil {
			return false, err
		}
		page, err := d.Next(ctx, 256)
		_ = d.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if len(page) == 0 {
			if err = r.Remove(ctx, dir); err != nil {
				return false, err
			}
			*deleted++
			return true, nil
		}
		for _, e := range page {
			if *budget <= 0 {
				return false, nil
			}
			*budget--
			if !e.Addressable {
				// One bounded fs step removes the rest of dir; its entries
				// cannot be named individually.
				if err = r.RemoveAll(ctx, dir); err != nil && !errors.Is(err, ErrLimitExceeded) {
					return false, err
				}
				*deleted++
				if _, e := r.Lstat(ctx, dir); errors.Is(e, ErrNotFound) {
					return true, nil
				}
				return false, nil
			}
			child := dir + "/" + e.Name
			if e.IsDir() {
				gone, err := r.removeTreeStep(ctx, child, budget, deleted)
				if err != nil || !gone {
					return false, err
				}
				continue
			}
			if err = r.Remove(ctx, child); err != nil && !errors.Is(err, ErrNotFound) {
				return false, err
			}
			*deleted++
		}
	}
}

// lstatRetry is Lstat, repeated once after an error that may be transient.
func (r *Root) lstatRetry(ctx context.Context, name string) (Entry, error) {
	e, err := r.Lstat(ctx, name)
	if err != nil && (errors.Is(err, ErrIO) || errors.Is(err, ErrUnsupported) || errors.Is(err, ErrPermission) || errors.Is(err, ErrClosed)) {
		e, err = r.Lstat(ctx, name)
	}
	return e, err
}
