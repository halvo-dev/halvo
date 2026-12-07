package restic

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const (
	MaxLineBytes  = 64 << 10
	MaxLines      = 1_000_000
	MaxElements   = 100_000
	MaxTotalBytes = 64 << 20
	MaxDepth      = 64
)

var (
	ErrBounds = errors.New("restic output exceeds limits")
	ErrJSON   = errors.New("invalid restic JSON")
)

// NDJSONLimits may lower, but never raise, the hard bounds. Context must also
// cancel the source reader (Runner does this by terminating its subprocess).
type NDJSONLimits struct {
	LineBytes, Lines int
	TotalBytes       int64
	Context          context.Context
	Timeout          time.Duration
}

// ArrayLimits bounds allocation before decoding each array element.
type ArrayLimits struct {
	ObjectBytes, Elements int
	TotalBytes            int64
	Context               context.Context
	Timeout               time.Duration
}

type boundedReader struct {
	r       *bufio.Reader
	ctx     context.Context
	until   time.Time
	left    int64
	checked bool
}

func lower(n, max int) int {
	if n <= 0 || n > max {
		return max
	}
	return n
}
func newReader(r io.Reader, ctx context.Context, total int64, timeout time.Duration) *boundedReader {
	if ctx == nil {
		ctx = context.Background()
	}
	if total <= 0 || total > MaxTotalBytes {
		total = MaxTotalBytes
	}
	if timeout <= 0 || timeout > 48*time.Hour {
		timeout = 48 * time.Hour
	}
	return &boundedReader{r: bufio.NewReaderSize(io.LimitReader(r, total+1), 4096), ctx: ctx, until: time.Now().Add(timeout), left: total}
}
func (r *boundedReader) read() (byte, error) {
	if !r.checked || r.r.Buffered() == 0 {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		if time.Now().After(r.until) {
			return 0, context.DeadlineExceeded
		}
		r.checked = true
	}
	b, err := r.r.ReadByte()
	if err != nil {
		return 0, err
	}
	if r.left == 0 {
		return 0, ErrBounds
	}
	r.left--
	return b, nil
}
func (r *boundedReader) nonspace() (byte, error) {
	for {
		b, e := r.read()
		if e != nil {
			return 0, e
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return b, nil
		}
	}
}
func safeJSON(data []byte, out interface{}) error {
	depth := 0
	quoted, escape := false, false
	for _, b := range data {
		if quoted {
			if escape {
				escape = false
			} else if b == '\\' {
				escape = true
			} else if b == '"' {
				quoted = false
			}
			continue
		}
		switch b {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > MaxDepth {
				return ErrBounds
			}
		case '}', ']':
			depth--
		}
	}
	if json.Unmarshal(data, out) != nil {
		return ErrJSON
	}
	return nil
}

// NDJSONDecoder reads one bounded JSON value per line.
type NDJSONDecoder struct {
	r                  *boundedReader
	line, lines, count int
}

func NewNDJSONDecoder(r io.Reader, lim NDJSONLimits) *NDJSONDecoder {
	return &NDJSONDecoder{r: newReader(r, lim.Context, lim.TotalBytes, lim.Timeout), line: lower(lim.LineBytes, MaxLineBytes), lines: lower(lim.Lines, MaxLines)}
}
func (d *NDJSONDecoder) Decode(out interface{}) error {
	data := make([]byte, 0, 256)
	for {
		b, e := d.r.read()
		if errors.Is(e, io.EOF) && len(data) > 0 {
			break
		}
		if e != nil {
			return e
		}
		if b == '\n' {
			break
		}
		if len(data) >= d.line {
			return ErrBounds
		}
		data = append(data, b)
	}
	d.count++
	if d.count > d.lines {
		return ErrBounds
	}
	return safeJSON(data, out)
}

// ArrayDecoder tokenizes framing itself so a hostile oversized element cannot
// make encoding/json allocate it before its size is checked.
type ArrayDecoder struct {
	r                       *boundedReader
	object, elements, count int
	started, done, enclosed bool
	skipLarge, skipped      bool
	frameBytes              int
}

func NewArrayDecoder(r io.Reader, lim ArrayLimits) *ArrayDecoder {
	return &ArrayDecoder{r: newReader(r, lim.Context, lim.TotalBytes, lim.Timeout), object: lower(lim.ObjectBytes, MaxLineBytes), elements: lower(lim.Elements, MaxElements)}
}
func (d *ArrayDecoder) Decode(out interface{}) error {
	d.skipped = false
	d.frameBytes = 0
	if d.done {
		return io.EOF
	}
	b, e := d.r.nonspace()
	if e != nil {
		return jsonReadError(e)
	}
	if !d.started {
		if b != '[' {
			return ErrJSON
		}
		d.started = true
		b, e = d.r.nonspace()
		if e != nil {
			return jsonReadError(e)
		}
	} else {
		if b != ',' {
			return ErrJSON
		}
		b, e = d.r.nonspace()
		if e != nil {
			return jsonReadError(e)
		}
		if b == ']' {
			return ErrJSON
		}
	}
	if b == ']' {
		return d.finish()
	}
	d.count++
	if d.count > d.elements {
		return ErrBounds
	}
	data := []byte{b}
	d.frameBytes = 1
	depth := 0
	quoted, escape := false, false
	for {
		if quoted {
			if escape {
				escape = false
			} else if b == '\\' {
				escape = true
			} else if b == '"' {
				quoted = false
			}
		} else {
			switch b {
			case '"':
				quoted = true
			case '{', '[':
				depth++
				if depth > MaxDepth {
					return ErrBounds
				}
			case '}', ']':
				depth--
			}
		}
		if !quoted && depth == 0 {
			break
		}
		if depth < 0 {
			return ErrJSON
		}
		b, e = d.r.read()
		if e != nil {
			return jsonReadError(e)
		}
		d.frameBytes++
		if len(data) >= d.object {
			if !d.skipLarge {
				return ErrBounds
			}
			d.skipped = true
		} else {
			data = append(data, b)
		}
	}
	if data[0] != '{' {
		return ErrJSON
	}
	if !d.skipped {
		if e = safeJSON(data, out); e != nil {
			return e
		}
	}
	// Consume closing bracket now, retaining a comma for the next call.
	b, e = d.r.nonspace()
	if e != nil {
		return jsonReadError(e)
	}
	if b == ']' {
		if e = d.finish(); !errors.Is(e, io.EOF) {
			return e
		}
		return nil
	}
	if b != ',' {
		return ErrJSON
	}
	if e = d.r.r.UnreadByte(); e != nil {
		return ErrJSON
	}
	d.r.left++
	return nil
}
func (d *ArrayDecoder) finish() error {
	d.done = true
	if d.enclosed {
		return io.EOF
	}
	_, e := d.r.nonspace()
	if errors.Is(e, io.EOF) {
		return io.EOF
	}
	if e != nil {
		return e
	}
	return ErrJSON
}

// An incomplete JSON frame is malformed; bounds and cancellation remain distinct.
func jsonReadError(e error) error {
	if errors.Is(e, io.EOF) {
		return ErrJSON
	}
	return e
}
