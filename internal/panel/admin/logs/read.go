package logs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Bounds of one page request (D12, D24, D34).
const (
	// MaxPageLines is the most lines of one page.
	MaxPageLines = 1000
	// DefaultPageLines is the page size without a limit.
	DefaultPageLines = 200
	// MaxPageBytes is the most line bytes of one page (1 MiB).
	MaxPageBytes = 1 << 20
	// MaxScanBytes is the most bytes one request reads (16 MiB).
	MaxScanBytes = 16 << 20
)

// ErrInvalidCursor is a cursor that does not name a part 0–9 and an
// offset within that part (422, S-12).
var ErrInvalidCursor = errors.New("logs: invalid cursor")

// Level is a minimum record level of a page.
type Level int

// The levels of PanelLogLevel, ordered.
const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

// ParseLevel maps a PanelLogLevel to a Level.
func ParseLevel(s string) (Level, bool) {
	switch s {
	case "debug":
		return LevelDebug, true
	case "info":
		return LevelInfo, true
	case "warn":
		return LevelWarn, true
	case "error":
		return LevelError, true
	}
	return 0, false
}

// recordLevel reads the slog level of a JSON record ("DEBUG", "INFO",
// "WARN", "ERROR", optionally with an offset such as "WARN+2"); a line
// without a readable level counts as info.
func recordLevel(line []byte) Level {
	var rec struct {
		Level string `json:"level"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return LevelInfo
	}
	base := rec.Level
	if i := strings.IndexAny(base, "+-"); i > 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "DEBUG":
		return LevelDebug
	case "WARN", "WARNING":
		return LevelWarn
	case "ERROR":
		return LevelError
	}
	return LevelInfo
}

// Cursor is a position in a day: a part and a byte offset in it.
type Cursor struct {
	Part   int
	Offset int64
}

// String is the opaque wire form ("<part>_<offset>").
func (c Cursor) String() string { return strconv.Itoa(c.Part) + "_" + strconv.FormatInt(c.Offset, 10) }

// parseCursor reads the wire form; the bounds against the part's size are
// checked by Page before any file is opened.
func parseCursor(s string) (Cursor, error) {
	part, off, ok := strings.Cut(s, "_")
	if !ok || len(part) != 1 || part[0] < '0' || part[0] > '9' || off == "" || len(off) > 19 {
		return Cursor{}, ErrInvalidCursor
	}
	for _, c := range off {
		if c < '0' || c > '9' {
			return Cursor{}, ErrInvalidCursor
		}
	}
	n, err := strconv.ParseInt(off, 10, 64)
	if err != nil || n < 0 {
		return Cursor{}, ErrInvalidCursor
	}
	return Cursor{Part: int(part[0] - '0'), Offset: n}, nil
}

// Page is one page of a day.
type Page struct {
	Lines []string
	// Next is the position to continue at; nil at the end of the day.
	Next *Cursor
}

// PageRequest selects a page.
type PageRequest struct {
	Date Date
	// Cursor is the wire cursor of the previous page ("" starts at the
	// day's oldest part).
	Cursor string
	Level  Level
	Limit  int
}

// Page reads one page of a day (D12, D34): at most Limit lines (≤ 1000) of
// Level and above and MaxPageBytes, scanning at most MaxScanBytes. The
// cursor's part is checked to exist and its offset to be at most the
// part's size before a file is opened; an offset inside a line is
// re-aligned to the next line start. A line still being written (no
// newline yet) is left for the next page.
func (f *Files) Page(req PageRequest) (Page, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultPageLines
	}
	limit = min(limit, MaxPageLines)
	day, err := f.Day(req.Date)
	if err != nil {
		return Page{}, err
	}
	idx, start := 0, int64(0)
	if req.Cursor != "" {
		c, err := parseCursor(req.Cursor)
		if err != nil {
			return Page{}, err
		}
		idx = -1
		for i, p := range day.Parts {
			if p.Number == c.Part {
				idx = i
				if c.Offset > p.Size {
					return Page{}, ErrInvalidCursor
				}
			}
		}
		if idx < 0 {
			return Page{}, ErrInvalidCursor
		}
		start = c.Offset
	}
	out := Page{Lines: []string{}}
	budget := int64(MaxScanBytes)
	pageBytes := 0
	for ; idx < len(day.Parts); idx, start = idx+1, 0 {
		part := day.Parts[idx]
		// Only today's newest part grows (parts are never renamed).
		growing := idx == len(day.Parts)-1 && req.Date == f.Today()
		next, done, err := f.readPart(req.Date, part, growing, start, req.Level, limit, &budget, &pageBytes, &out)
		if err != nil {
			return Page{}, err
		}
		if done {
			if next != nil {
				out.Next = next
			}
			return out, nil
		}
	}
	return out, nil
}

// readPart reads from offset of one part into out. done is set when the
// page is complete (a bound reached); next is then where it continues.
// At the part's end without a bound, done is false and the caller goes on
// with the next part.
func (f *Files) readPart(d Date, part Part, growing bool, offset int64, level Level, limit int, budget *int64, pageBytes *int, out *Page) (next *Cursor, done bool, err error) {
	file, err := os.Open(f.path(d, part.Number))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil // deleted or rotated meanwhile
		}
		return nil, false, fmt.Errorf("logs: open: %w", err)
	}
	defer func() { _ = file.Close() }()
	// The part's size when listed bounds the read: a growing current file
	// is read up to that point.
	end := part.Size
	pos := offset
	if offset > 0 {
		// Re-align to the next line start unless offset is one.
		var prev [1]byte
		if _, err := file.ReadAt(prev[:], offset-1); err != nil {
			return nil, false, fmt.Errorf("logs: read: %w", err)
		}
		if prev[0] != '\n' {
			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				return nil, false, fmt.Errorf("logs: seek: %w", err)
			}
			r := bufio.NewReaderSize(io.LimitReader(file, max(end-offset, 0)), 64<<10)
			skipped, err := skipLine(r)
			*budget -= skipped
			if errors.Is(err, io.EOF) {
				if growing {
					return &Cursor{Part: part.Number, Offset: offset}, true, nil
				}
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			pos += skipped
		}
	}
	if _, err := file.Seek(pos, io.SeekStart); err != nil {
		return nil, false, fmt.Errorf("logs: seek: %w", err)
	}
	r := bufio.NewReaderSize(io.LimitReader(file, max(min(end-pos, *budget), 0)), 64<<10)
	for {
		if len(out.Lines) >= limit || *budget <= 0 {
			return &Cursor{Part: part.Number, Offset: pos}, true, nil
		}
		line, n, err := readLine(r)
		if errors.Is(err, io.EOF) {
			*budget -= n
			switch {
			case pos+n < end:
				// The scan budget ended inside the part.
				return &Cursor{Part: part.Number, Offset: pos}, true, nil
			case n > 0 && growing:
				// A line still being written: the next page reads it.
				return &Cursor{Part: part.Number, Offset: pos}, true, nil
			}
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		*budget -= n
		if line != nil && recordLevel(line) >= level {
			if *pageBytes+len(line) > MaxPageBytes {
				return &Cursor{Part: part.Number, Offset: pos}, true, nil
			}
			*pageBytes += len(line)
			out.Lines = append(out.Lines, string(line))
		}
		pos += n
	}
}

// readLine returns the next complete line without its newline and the
// bytes it consumed. A line longer than MaxLineBytes (not written by this
// package) is consumed and skipped (nil line). At the end without a
// newline it returns io.EOF and the bytes of the partial line.
func readLine(r *bufio.Reader) ([]byte, int64, error) {
	var buf bytes.Buffer
	var n int64
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		n += int64(len(chunk))
		if !tooLong {
			if buf.Len()+len(chunk) > MaxLineBytes+1 {
				tooLong = true
				buf.Reset()
			} else {
				buf.Write(chunk)
			}
		}
		switch {
		case err == nil:
			if tooLong {
				return nil, n, nil
			}
			return bytes.TrimRight(buf.Bytes(), "\r\n"), n, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, n, io.EOF
		default:
			return nil, n, fmt.Errorf("logs: read: %w", err)
		}
	}
}

// skipLine consumes the rest of the current line and returns its bytes.
func skipLine(r *bufio.Reader) (int64, error) {
	var n int64
	for {
		chunk, err := r.ReadSlice('\n')
		n += int64(len(chunk))
		switch {
		case err == nil:
			return n, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return n, err
		}
	}
}

// Download writes every file of d to w in write order (D12, D13): each part
// up to its size when listed, so a growing current file ends at a record
// boundary written before the request.
func (f *Files) Download(d Date, w io.Writer) error {
	day, err := f.Day(d)
	if err != nil {
		return err
	}
	for _, p := range day.Parts {
		file, err := os.Open(f.path(d, p.Number))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("logs: open: %w", err)
		}
		_, err = io.Copy(w, io.LimitReader(file, p.Size))
		_ = file.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// tailChunk is the size of one read of Tail.
const tailChunk = 64 << 10

// Tail returns the last lines of a day in write order (SPEC-0010 D57): at most
// limit (≤ MaxPageLines) of level and above, together at most MaxPageBytes with
// their newlines. It reads from the end and at most MaxScanBytes, also when few
// lines match or one line is very long; older lines are then left out. As for
// Page, a line still being written, an empty one and one longer than
// MaxLineBytes are skipped.
func (f *Files) Tail(d Date, level Level, limit int) ([]string, error) {
	day, err := f.Day(d)
	if err != nil {
		return nil, err
	}
	t := tail{level: level, limit: min(limit, MaxPageLines), scan: MaxScanBytes, bytes: MaxPageBytes, lines: []string{}}
	for _, part := range slices.Backward(day.Parts) {
		if t.full() || t.scan == 0 {
			break
		}
		file, err := os.Open(f.path(d, part.Number))
		if errors.Is(err, os.ErrNotExist) {
			continue // deleted meanwhile
		}
		if err != nil {
			return nil, fmt.Errorf("logs: open: %w", err)
		}
		err = t.read(file, part.Size)
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	}
	slices.Reverse(t.lines)
	return t.lines, nil
}

// tail collects the lines of Tail, the newest first.
type tail struct {
	level Level
	limit int
	scan  int64 // bytes left to read
	bytes int   // line bytes left
	lines []string
}

func (t *tail) full() bool { return len(t.lines) >= t.limit || t.bytes <= 0 }

// read collects the lines of one part, whose size when listed is its end.
func (t *tail) read(file io.ReaderAt, end int64) error {
	// line is the line whose start is not read yet. What follows the last
	// newline of a part is no complete line.
	var line []byte
	skip := true
	buf := make([]byte, tailChunk)
	for pos := end; pos > 0 && t.scan > 0 && !t.full(); {
		n := min(pos, t.scan, tailChunk)
		if _, err := io.ReadFull(io.NewSectionReader(file, pos-n, n), buf[:n]); err != nil {
			return fmt.Errorf("logs: read: %w", err)
		}
		pos -= n
		t.scan -= n
		chunk := buf[:n]
		for i := bytes.LastIndexByte(chunk, '\n'); i >= 0 && !t.full(); i = bytes.LastIndexByte(chunk, '\n') {
			if !skip {
				t.add(append(chunk[i+1:len(chunk):len(chunk)], line...))
			}
			chunk, line, skip = chunk[:i], nil, false
		}
		if skip = skip || len(line)+len(chunk) > MaxLineBytes+1; skip {
			line = nil
			continue
		}
		line = append(chunk[:len(chunk):len(chunk)], line...)
		if pos == 0 && !t.full() {
			t.add(line)
		}
	}
	return nil
}

// add keeps a complete line of the level; the first one that does not fit any
// more ends the tail, so that no line is missing in between.
func (t *tail) add(line []byte) {
	line = bytes.TrimRight(line, "\r\n")
	if len(line) == 0 || len(line) > MaxLineBytes || recordLevel(line) < t.level {
		return
	}
	if t.bytes -= len(line) + 1; t.bytes >= 0 {
		t.lines = append(t.lines, string(line))
	}
}
