//go:build linux || darwin

package fs

import (
	"context"
	iofs "io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ContextReader lets an upload source honor the sandbox's idle deadline while
// blocked. Plain io.Reader implementations must enforce their own I/O deadline.
type ContextReader interface {
	ReadContext(context.Context, []byte) (int, error)
}

// writeContent is the syscall seam for deterministic EDQUOT fault tests.
var writeContent = func(f *os.File, p []byte) (int, error) { return f.Write(p) }

// statContent is the publication metadata seam for physical-allocation tests.
var statContent = unix.Fstat

// writeChunk writes buf, whose last byte is at end, under the reservation. A
// hold beyond end is the size the file will get (FinalSizer): quota and disk
// space up to there are reserved before the first byte of buf is written.
func (t *reservation) writeChunk(ctx context.Context, f *os.File, buf []byte, end, hold, limit, chunk, block int64, unknown bool) error {
	leave, err := t.root.enterRepair(ctx)
	if err != nil {
		return err
	}
	defer leave()
	if unknown {
		limit, err = t.growQuota(max(end, hold), chunk, block)
		if err != nil {
			return err
		}
	}
	consumed, err := t.prepareContent(ctx, int(t.root.dir.Fd()), end, hold, limit, chunk, block)
	if err != nil {
		return err
	}
	if _, err = writeContent(f, buf); err != nil {
		return err
	}
	t.consumeContent(consumed)
	return nil
}

func streamError(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	return context.Cause(ctx)
}

// Only lack of progress expires this context; successful transfers have no
// total wall-time cap. Caller cancellation/deadlines always retain precedence.
func progressContext(parent context.Context, idle time.Duration) (context.Context, func(), context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	timer := time.AfterFunc(idle, func() { cancel(context.DeadlineExceeded) })
	progress := func() { timer.Reset(idle) }
	stop := func() { timer.Stop(); cancel(context.Canceled) }
	return ctx, progress, stop
}

// FinalSizer lets the source of a write of unknown size (SizeUnknown) name the
// size the file will get as soon as it knows it; 0 while it does not. fs asks
// after every read, an empty one included, and then reserves quota and disk
// space for all of it at once, so the rest does not fail half-way because
// another write took the space. The source may still end before or beyond that
// size.
type FinalSizer interface {
	FinalSize() int64
}

// PublishModer lets a Create/WriteFile source choose the permission bits at
// publication time instead of at the call (SFTP fsetstat during an upload,
// SPEC-0003 D46): fs applies the mode to the private temporary file through
// its descriptor, before the rename, so the published name never has
// another mode and no path is chmod'ed afterwards. ok = false keeps the
// call's mode.
type PublishModer interface {
	PublishMode() (mode iofs.FileMode, ok bool)
}

// PublishTimer is PublishModer for the access and modification time (SFTP
// setstat of a path that is being written, SPEC-0003 D46, D57): fs sets
// them on the private temporary file after the last byte and before the
// rename, so a file that appears at the path meanwhile never gets them.
// ok = false keeps the times of the write.
type PublishTimer interface {
	PublishTimes() (atime, mtime time.Time, ok bool)
}
