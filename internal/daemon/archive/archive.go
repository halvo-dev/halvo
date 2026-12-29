//go:build linux || darwin

// Package archive extracts and creates server-file archives (SPEC-0003 D9,
// D10, D58–D60, § archive package, S-07, S-12). It reads and writes only
// through *fs.Root: archive names never become host paths, nothing is written
// around fs.Create / fs.StagingCreate, and no link is ever created or
// followed (D3). Besides the standard library it uses the xz reader and
// writer of github.com/ulikunitz/xz, the zstd reader of
// github.com/klauspost/compress and the bzip2 writer of
// github.com/dsnet/compress. 7z and rar are decoded by a Helper in another
// process.
//
// Extraction builds the tree in a staging directory of the root's recovery
// area. Extract publishes it with one no-replace rename; Merge publishes it
// entry by entry into an existing directory. Compression streams into
// fs.Create. For zip and tar.gz the reservation is the exact worst-case size
// of the archive, so quota is admitted before any byte is written; tar.bz2
// and tar.xz have no such bound and reserve in windows (fs.SizeUnknown).
package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Format is an archive format.
type Format string

// The formats of D9 and D59. Extract detects all of them by magic bytes;
// Compress writes zip, tar.gz, tar.bz2 and tar.xz. A compressed stream
// that holds no tar is detected as its tar format too: the difference shows
// only in the decoded data.
const (
	FormatZip      Format = "zip"
	FormatTar      Format = "tar"
	FormatTarGzip  Format = "tar.gz"
	FormatTarBzip2 Format = "tar.bz2"
	FormatTarXz    Format = "tar.xz"
	FormatTarZstd  Format = "tar.zst"
	Format7z       Format = "7z"  // NeedsHelper
	FormatRar      Format = "rar" // NeedsHelper; rar 4 and rar 5
)

// The magic bytes of the formats that a Helper decodes.
var (
	Magic7z  = []byte("7z\xbc\xaf\x27\x1c")
	MagicRar = []byte("Rar!\x1a\x07") // 00 follows for rar 4, 01 00 for rar 5
)

var (
	// ErrInvalid matches an unsupported, corrupt, truncated or inconsistent
	// archive, name collisions and invalid Compress inputs (archive_invalid).
	ErrInvalid = errors.New("archive invalid")
	// ErrLimit matches an exceeded count, size, ratio, name length, depth or
	// bound (archive_limit_exceeded).
	ErrLimit = errors.New("archive limit exceeded")
	// ErrUnsafeEntry matches an absolute, traversing, backslash, NUL, drive
	// letter or otherwise invalid entry name (archive_entry_unsafe).
	ErrUnsafeEntry = errors.New("archive entry unsafe")
	// ErrDestination matches a destination that exists or is not allowed.
	ErrDestination = errors.New("archive destination not allowed")
)

func errorf(kind error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", kind, fmt.Sprintf(format, args...))
}

// Limits bound one extraction or compression (S-07, § Limits).
type Limits struct {
	// MaxEntries bounds archive entries (extract, every header including
	// skipped ones and implied directories) and members (compress). Tar
	// metadata headers (PAX, GNU long names) produce no entry; their bytes
	// are bounded per entry instead (tarHeaderWindow, DAEMON-02).
	MaxEntries int
	// MaxTotalBytes bounds the extracted bytes; the root's quota bounds them
	// independently.
	MaxTotalBytes int64
	// Extracted bytes must stay ≤ MaxRatio × compressed bytes consumed +
	// RatioGraceBytes, checked while streaming.
	MaxRatio, RatioGraceBytes int64
	// MaxDuration bounds the whole operation, IdleTimeout the time without
	// progress.
	MaxDuration, IdleTimeout time.Duration
	// Helper decodes 7z and rar. Without one, Extract and Merge refuse them.
	Helper Helper
}

// DefaultLimits are the limits of § Limits: 100 000 entries, 64 GiB, ratio
// 250 with 16 MiB grace, 60 min, 60 s without progress.
func DefaultLimits() Limits {
	return Limits{
		MaxEntries:      100_000,
		MaxTotalBytes:   64 << 30,
		MaxRatio:        250,
		RatioGraceBytes: 16 << 20,
		MaxDuration:     60 * time.Minute,
		IdleTimeout:     60 * time.Second,
	}
}

func (l Limits) normalized() Limits {
	d := DefaultLimits()
	if l.MaxEntries <= 0 {
		l.MaxEntries = d.MaxEntries
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = d.MaxTotalBytes
	}
	if l.MaxRatio <= 0 {
		l.MaxRatio = d.MaxRatio
	}
	if l.RatioGraceBytes < 0 {
		l.RatioGraceBytes = d.RatioGraceBytes
	}
	if l.MaxDuration <= 0 {
		l.MaxDuration = d.MaxDuration
	}
	if l.IdleTimeout <= 0 {
		l.IdleTimeout = d.IdleTimeout
	}
	return l
}

// Progress is reported while an operation runs.
type Progress struct {
	Entries                     int
	ProcessedBytes              int64
	TotalBytes                  int64 // -1 if unknown
	SkippedAbsoluteSymlinks     int
	SkippedAbsoluteSymlinkNames []string // bounded, sanitized restore-only sample
	SkippedBy                   Skips    // Extract and Merge
	Published                   int64    // Merge: publications so far
}

// Result is the outcome of a finished operation.
type Result struct {
	Entries, Skipped            int
	Bytes                       int64
	SkippedAbsoluteSymlinks     int
	SkippedAbsoluteSymlinkNames []string // at most 16 names, each at most 256 UTF-8 bytes
	SkippedBy                   Skips    // Extract and Merge; Skipped is its total
	// Published counts what Merge published: a file, a new directory, or a
	// new directory with its whole subtree. Extract publishes all or nothing.
	Published int64
}

// Skips counts the archive entries an extraction left out (D58).
type Skips struct {
	Links    int // symbolic and hard links
	Specials int // devices, FIFOs, sockets and unknown types
	// Conflicts and Denied: targets Merge did not touch.
	Conflicts, Denied int
}

func (s Skips) total() int { return s.Links + s.Specials + s.Conflicts + s.Denied }

// Structural bounds of § archive package and § Limits.
const (
	maxNameBytes      = 4096
	maxDepth          = 64
	maxComponentBytes = 255
	maxCentralDir     = 64 << 20
	maxInputs         = 100
	// maxMemberNameBytes bounds the names Compress keeps in memory.
	maxMemberNameBytes = 64 << 20
)

// Detect reads the magic bytes of name: zip (local file header or an empty
// archive's end record), gzip, bzip2, xz, zstd, 7z, rar, or a POSIX/GNU tar header
// ("ustar" at offset 257). Anything else is ErrInvalid.
func Detect(ctx context.Context, root *fs.Root, name string) (Format, error) {
	info, err := root.Lstat(ctx, name)
	if err != nil {
		return "", err
	}
	// Bounded by the file and the quota, not by fs's default read cap.
	f, err := root.Open(ctx, name, max(info.Size, root.QuotaBytes(), 1))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return detect(f)
}

func detect(r io.ReaderAt) (Format, error) {
	var head [512]byte
	n, err := r.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	b := head[:n]
	switch {
	case bytes.HasPrefix(b, []byte("PK\x03\x04")), bytes.HasPrefix(b, []byte("PK\x05\x06")):
		return FormatZip, nil
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		return FormatTarGzip, nil
	case bytes.HasPrefix(b, []byte("BZh")):
		return FormatTarBzip2, nil
	case bytes.HasPrefix(b, xzMagic):
		return FormatTarXz, nil
	case bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return FormatTarZstd, nil
	case bytes.HasPrefix(b, Magic7z):
		return Format7z, nil
	case bytes.HasPrefix(b, MagicRar):
		return FormatRar, nil
	case len(b) >= 262 && bytes.Equal(b[257:262], []byte("ustar")):
		return FormatTar, nil
	}
	return "", errorf(ErrInvalid, "unsupported archive format")
}

// stepTimeout is the context of one cleanup step (D29); tests shorten it.
var stepTimeout = 30 * time.Second

// Cleanup runs one bounded, identity-checked removal step of the staging
// directory under its own context (never the canceled work context; D29,
// D44). done is true only when the recorded entry is verified gone. An
// unproven identity returns an error matching fs.ErrIdentityUnproven and
// deletes nothing.
func Cleanup(ctx context.Context, root *fs.Root, staging fs.TempRecord) (bool, error) {
	step, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
	defer cancel()
	return root.RemoveRecovery(step, staging)
}

// guard bounds an operation by its duration and by the time without
// progress; touch records progress.
type guard struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	idle   time.Duration
}

var errIdle = errors.New("archive: no progress within the idle timeout")

func newGuard(parent context.Context, lim Limits) (*guard, func()) {
	ctx, stopDuration := context.WithTimeout(parent, lim.MaxDuration)
	ctx, cancel := context.WithCancelCause(ctx)
	g := &guard{ctx: ctx, cancel: cancel, idle: lim.IdleTimeout}
	g.timer = time.AfterFunc(lim.IdleTimeout, func() { cancel(errIdle) })
	return g, func() { g.timer.Stop(); cancel(context.Canceled); stopDuration() }
}

func (g *guard) touch() { g.timer.Reset(g.idle) }

// err returns the guard's cause once its context ended.
func (g *guard) err() error {
	if g.ctx.Err() == nil {
		return nil
	}
	return context.Cause(g.ctx)
}

// checkedAdd adds non-negative values and reports overflow.
func checkedAdd(a, b uint64) (uint64, bool) {
	s := a + b
	return s, s >= a
}

func checkedMul(a, b uint64) (uint64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	p := a * b
	return p, p/b == a
}
