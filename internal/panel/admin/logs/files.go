// Package logs writes, lists, reads and deletes the panel's daily log
// files (SPEC-0010 D12, D13, D34, D50; P-BASE-06).
//
// The panel's structured log (already redacted by secret.Secret and by the
// Redactor of this package, S-13) is also appended to the files of
// <dir>/panel-YYYY-MM-DD.*, by the UTC date of the record's write. A day's
// parts are numbered in write order: panel-YYYY-MM-DD.jsonl is part 0, and
// when a part reaches PartBytes (1 GiB) writing continues in the next new
// part .1 … .9. No file is ever renamed, so a part number and a byte offset
// keep naming the same record across rotations, and a reader's cursor stays
// valid. With part 9 full, further records of that day are dropped from the
// files (standard error still gets them). A directory this package creates
// is 0700; an existing one is left as it is and only checked (Unsafe).
// Part files are 0600.
//
// File names are only ever built from a validated civil date and a part
// number 0–9 (S-12); no request value becomes a path.
package logs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// Bounds of D12, D24 and D34.
const (
	// PartBytes is the size at which a part is rotated (1 GiB).
	PartBytes int64 = 1 << 30
	// MaxParts is the number of numbered rotations per day (.1 … .9).
	MaxParts = 9
	// MaxLineBytes is the longest record written; longer records are
	// replaced by a truncated one (D34).
	MaxLineBytes = 64 << 10
	// MaxDays bounds a listing (logs.retention_days ≤ 90, plus today).
	MaxDays = 91
	// DirMode and FileMode are the modes of D34.
	DirMode  fs.FileMode = 0o700
	FileMode fs.FileMode = 0o600
	// DateLayout is the date of the file names (UTC).
	DateLayout = "2006-01-02"
)

// ErrNotFound is a day without files (404 logs_not_found).
var ErrNotFound = errors.New("logs: no files for this day")

// ErrInvalidDate is a malformed or impossible date (422, S-12).
var ErrInvalidDate = errors.New("logs: invalid date")

var partName = regexp.MustCompile(`^panel-([0-9]{4}-[0-9]{2}-[0-9]{2})\.jsonl(?:\.([1-9]))?$`)

// Date is a validated UTC civil date: the only input of a file name.
type Date struct{ t time.Time }

// ParseDate validates s as YYYY-MM-DD (a real calendar day).
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(DateLayout, s)
	if err != nil || t.Format(DateLayout) != s {
		return Date{}, ErrInvalidDate
	}
	return Date{t: t}, nil
}

// DateOf is the UTC date of t.
func DateOf(t time.Time) Date {
	y, m, d := t.UTC().Date()
	return Date{t: time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}
}

// String is the YYYY-MM-DD form.
func (d Date) String() string { return d.t.Format(DateLayout) }

// Time is midnight UTC of d.
func (d Date) Time() time.Time { return d.t }

// IsZero reports the zero Date.
func (d Date) IsZero() bool { return d.t.IsZero() }

// fileName is the name of part (0: the current file, 1–9: rotations).
func fileName(d Date, part int) string {
	if part < 0 || part > MaxParts {
		panic("logs: part out of range")
	}
	name := "panel-" + d.String() + ".jsonl"
	if part > 0 {
		name += "." + strconv.Itoa(part)
	}
	return name
}

// Files is the log directory. Its methods are safe for concurrent use.
type Files struct {
	dir   string
	clock clock.Clock
	// partBytes is PartBytes; tests lower it.
	partBytes int64

	// unsafe is why an existing directory is not private (Unsafe).
	unsafe error

	mu      sync.Mutex
	cur     *os.File
	curDate Date
	curPart int
	curSize int64
	full    bool // the day's last part is full
	dropped int64
}

// Open returns the log directory, creating it 0700 when it does not exist.
// An existing directory is never changed: when it is not owned by the
// process's user or is accessible to group or others, Unsafe says so and
// the caller decides (serve refuses an explicit --log-dir, warns for the
// default). A nil clock uses the wall clock.
func Open(dir string, clk clock.Clock) (*Files, error) {
	if dir == "" {
		return nil, errors.New("logs: directory required")
	}
	if clk == nil {
		clk = clock.System{}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("logs: %w", err)
	}
	f := &Files{dir: abs, clock: clk, partBytes: PartBytes}
	switch err := os.Mkdir(abs, DirMode); {
	case err == nil:
		// Mkdir applies the umask; the new directory is ours to set.
		if err := os.Chmod(abs, DirMode); err != nil {
			return nil, fmt.Errorf("logs: directory mode: %w", err)
		}
	case errors.Is(err, fs.ErrExist):
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("logs: %w", err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("logs: %s is not a directory", abs)
		}
		f.unsafe = checkPrivate(abs, info)
	default:
		// A missing parent is created like the directory itself.
		if err := os.MkdirAll(filepath.Dir(abs), DirMode); err != nil {
			return nil, fmt.Errorf("logs: create directory: %w", err)
		}
		if err := os.Mkdir(abs, DirMode); err != nil {
			return nil, fmt.Errorf("logs: create directory: %w", err)
		}
		if err := os.Chmod(abs, DirMode); err != nil {
			return nil, fmt.Errorf("logs: directory mode: %w", err)
		}
	}
	return f, nil
}

// Unsafe reports why an existing directory is not private to the panel
// user (D34: 0700, owned by the panel user); nil when it is or Open
// created it.
func (f *Files) Unsafe() error { return f.unsafe }

func checkPrivate(dir string, info fs.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("logs: %s is accessible to group or others (mode %v)", dir, info.Mode().Perm())
	}
	if !ownedBySelf(info) {
		return fmt.Errorf("logs: %s is not owned by the panel user", dir)
	}
	return nil
}

// SetPartBytes lowers the rotation size (tests of D34).
func (f *Files) SetPartBytes(n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n > 0 {
		f.partBytes = n
	}
}

// Dir is the absolute log directory.
func (f *Files) Dir() string { return f.dir }

// Today is the UTC date of the clock.
func (f *Files) Today() Date { return DateOf(f.clock.Now()) }

// Dropped is the number of records dropped because a day was full.
func (f *Files) Dropped() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dropped
}

// Write appends one record (one complete JSON line) to today's file,
// rotating first when the line would make the part exceed PartBytes. It
// implements io.Writer for the record handler; a record is never split.
func (f *Files) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	today := DateOf(f.clock.Now())
	if f.cur == nil || today != f.curDate {
		if err := f.openLocked(today); err != nil {
			return 0, err
		}
	}
	if f.curSize > 0 && f.curSize+int64(len(p)) > f.partBytes {
		if err := f.rotateLocked(); err != nil {
			return 0, err
		}
	}
	if f.full {
		f.dropped++
		return len(p), nil
	}
	n, err := f.cur.Write(p)
	f.curSize += int64(n)
	return n, err
}

// openLocked opens the newest part of d for appending (part 0 when the
// day has none yet).
func (f *Files) openLocked(d Date) error {
	part := 0
	for n := MaxParts; n > 0; n-- {
		if _, err := os.Lstat(filepath.Join(f.dir, fileName(d, n))); err == nil {
			part = n
			break
		}
	}
	return f.openPartLocked(d, part)
}

func (f *Files) openPartLocked(d Date, part int) error {
	if f.cur != nil {
		_ = f.cur.Close()
		f.cur = nil
	}
	path := filepath.Join(f.dir, fileName(d, part))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, FileMode) //nolint:gosec // name built from a date (S-12)
	if err != nil {
		return fmt.Errorf("logs: open: %w", err)
	}
	st, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("logs: stat: %w", err)
	}
	if st.Mode().Perm() != FileMode {
		// A part left by an older release or another umask.
		if err := file.Chmod(FileMode); err != nil {
			_ = file.Close()
			return fmt.Errorf("logs: file mode: %w", err)
		}
	}
	f.cur, f.curDate, f.curPart, f.curSize, f.full = file, d, part, st.Size(), false
	return nil
}

// rotateLocked continues in the next part; after part MaxParts the day is
// full and later records are dropped. No file is renamed.
func (f *Files) rotateLocked() error {
	if f.curPart >= MaxParts {
		f.full = true
		return nil
	}
	return f.openPartLocked(f.curDate, f.curPart+1)
}

// Close closes the current file.
func (f *Files) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur == nil {
		return nil
	}
	err := f.cur.Close()
	f.cur = nil
	return err
}

// Part is one file of a day.
type Part struct {
	Number int // 0: the current file, 1–9: rotations
	Size   int64
}

// Day is a day's files.
type Day struct {
	Date  Date
	Size  int64
	Parts []Part // in write order: 0, 1, … 9
}

// scan reads the directory's part files (regular files only).
func (f *Files) scan() (map[Date]*Day, error) {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return nil, fmt.Errorf("logs: read directory: %w", err)
	}
	days := map[Date]*Day{}
	for _, e := range entries {
		m := partName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		d, err := ParseDate(m[1])
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		n := 0
		if m[2] != "" {
			n = int(m[2][0] - '0')
		}
		day := days[d]
		if day == nil {
			day = &Day{Date: d}
			days[d] = day
		}
		day.Size += info.Size()
		day.Parts = append(day.Parts, Part{Number: n, Size: info.Size()})
	}
	for _, day := range days {
		sortParts(day.Parts)
	}
	return days, nil
}

// sortParts orders parts by write order.
func sortParts(parts []Part) {
	sort.Slice(parts, func(i, j int) bool { return parts[i].Number < parts[j].Number })
}

// Days lists the days within retentionDays (today and the retentionDays
// before it), newest first, at most MaxDays.
func (f *Files) Days(retentionDays int) ([]Day, error) {
	days, err := f.scan()
	if err != nil {
		return nil, err
	}
	oldest := f.Today().Time().AddDate(0, 0, -retentionDays)
	out := make([]Day, 0, len(days))
	for _, d := range days {
		if d.Date.Time().Before(oldest) {
			continue
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date.Time().After(out[j].Date.Time()) })
	if len(out) > MaxDays {
		out = out[:MaxDays]
	}
	return out, nil
}

// Day returns one day's files; ErrNotFound without any.
func (f *Files) Day(d Date) (Day, error) {
	days, err := f.scan()
	if err != nil {
		return Day{}, err
	}
	day, ok := days[d]
	if !ok {
		return Day{}, ErrNotFound
	}
	return *day, nil
}

// path is the file of part n of d.
func (f *Files) path(d Date, n int) string { return filepath.Join(f.dir, fileName(d, n)) }

// Delete removes every file of d; ErrNotFound without any.
func (f *Files) Delete(d Date) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	day, err := f.Day(d)
	if err != nil {
		return err
	}
	if f.cur != nil && f.curDate == d {
		_ = f.cur.Close()
		f.cur = nil
	}
	var errs []error
	for _, p := range day.Parts {
		if err := os.Remove(f.path(d, p.Number)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Prune deletes the days older than retentionDays (D12) and returns how
// many it removed; today is never removed.
func (f *Files) Prune(retentionDays int) (int, error) {
	days, err := f.scan()
	if err != nil {
		return 0, err
	}
	today := f.Today()
	oldest := today.Time().AddDate(0, 0, -retentionDays)
	n := 0
	var errs []error
	for d := range days {
		if d == today || !d.Time().Before(oldest) {
			continue
		}
		if err := f.Delete(d); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
