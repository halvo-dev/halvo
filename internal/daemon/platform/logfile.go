package platform

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/shared/logredact"
)

// Log file rotation of --log-file (SPEC-0014 D6): 50 MiB per file and five
// files in all (the active file and four rotated ones, <path>.1 … <path>.4).
const (
	LogFileMaxBytes = 50 << 20
	LogFileCount    = 5
)

// RotatingFile is the own size rotator of --log-file for hosts without
// journald. Every Write is one slog record; a record that would take the
// active file past MaxBytes first rotates it, so no record is split across
// files. Files are created 0600 and never through a symlink.
type RotatingFile struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	count    int
	file     *os.File
	size     int64
	closed   bool
	// failedAt is the last failed open; Write retries at most once per
	// reopenInterval (review m2), so one failure never silences the log
	// for good.
	failedAt time.Time
	// rotateFailedAt is the last failed rotation; the next one waits
	// rotateRetry, so a stuck rename never drops one old file per write.
	rotateFailedAt time.Time
	now            func() time.Time
}

// reopenInterval bounds the retries of a log file that could not be
// opened; rotateRetry those of a failed rotation.
const (
	reopenInterval = time.Second
	rotateRetry    = time.Minute
)

// OpenRotatingFile opens (appends to) path with the D6 bounds.
func OpenRotatingFile(path string) (*RotatingFile, error) {
	return openRotatingFile(path, LogFileMaxBytes, LogFileCount)
}

func openRotatingFile(path string, maxBytes int64, count int) (*RotatingFile, error) {
	if maxBytes < 1 || count < 1 {
		return nil, errors.New("log file: invalid rotation bounds")
	}
	r := &RotatingFile{path: path, maxBytes: maxBytes, count: count, now: time.Now}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *RotatingFile) open() error {
	// O_NONBLOCK: a planted FIFO must not block the open (review n1).
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return fmt.Errorf("log file: %w", err)
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return errors.New("log file: not a regular file")
	}
	// A pre-created file keeps no wider mode than 0600 (review n1).
	if info.Mode().Perm() != 0600 {
		if err = f.Chmod(0600); err != nil {
			_ = f.Close()
			return fmt.Errorf("log file: %w", err)
		}
	}
	r.file, r.size = f, info.Size()
	return nil
}

// reopen retries a file that is not open, at most once per reopenInterval.
func (r *RotatingFile) reopen() error {
	if !r.failedAt.IsZero() && r.now().Sub(r.failedAt) < reopenInterval {
		return errors.New("log file: not open")
	}
	if err := r.open(); err != nil {
		r.failedAt = r.now()
		return err
	}
	r.failedAt = time.Time{}
	return nil
}

// Write appends one record, rotating first when it would not fit.
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, os.ErrClosed
	}
	if r.file == nil {
		if err := r.reopen(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxBytes && (r.rotateFailedAt.IsZero() || r.now().Sub(r.rotateFailedAt) >= rotateRetry) {
		r.rotateFailedAt = time.Time{}
		if err := r.rotate(); err != nil {
			r.rotateFailedAt = r.now()
			// The record still goes to the active file, now past the
			// bound, rather than being lost; the next write tries again.
			if r.file == nil {
				if err = r.reopen(); err != nil {
					return 0, err
				}
			}
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate shifts <path>.i to <path>.i+1 (dropping the oldest) and starts a
// new active file.
func (r *RotatingFile) rotate() error {
	err := r.shift()
	if r.file == nil {
		if e := r.open(); e != nil {
			r.failedAt = r.now()
			return errors.Join(err, e)
		}
	}
	return err
}

// shift renames the files; it leaves r.file nil after a successful
// rename of the active file, and the active file open (appending) when the
// first renames fail.
func (r *RotatingFile) shift() error {
	if err := r.file.Close(); err != nil {
		return err
	}
	r.file = nil
	if r.count == 1 {
		if err := os.Remove(r.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	oldest := r.path + "." + strconv.Itoa(r.count-1)
	if err := os.Remove(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := r.count - 2; i >= 1; i-- {
		from := r.path + "." + strconv.Itoa(i)
		if err := os.Rename(from, r.path+"."+strconv.Itoa(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Rename(r.path, r.path+".1")
}

// Close closes the active file.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// ConfigureLogger is the process logger of D6: JSON records at level to
// standard error (journald collects and rotates them) or, with path set, to
// the rotating file. The returned closer closes the file (a no-op for
// standard error).
func ConfigureLogger(stderr io.Writer, path string, level slog.Level) (*slog.Logger, io.Closer, error) {
	if path == "" {
		processLevel.Set(level)
		return newLevelLogger(stderr, &processLevel), io.NopCloser(nil), nil
	}
	f, err := OpenRotatingFile(path)
	if err != nil {
		return nil, nil, err
	}
	processLevel.Set(level)
	return newLevelLogger(f, &processLevel), f, nil
}

// processLevel is the level of the process logger: --log-level or the value of
// the panel (SPEC-0017 D9).
var processLevel slog.LevelVar

// newLevelLogger is a JSON logger at level whose attributes pass the shared
// credential redaction, as on the panel (S-13, GA-16). The daemon has no
// known-secret values to pin: its own secrets are secret.Secret typed; the
// patterns catch credentials inside untyped foreign errors.
func newLevelLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(logredact.NewJSONHandler(w, level, logredact.New()))
}
