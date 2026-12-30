package strictjson

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
)

const (
	// nameCost is what a member name of an open object needs beside its
	// text, about.
	nameCost = 64
	// maxEmptyReads is how often in a row a source may give nothing.
	maxEmptyReads = 100
)

// NewReader starts reading a JSON value from a source that is too large to
// hold. The Decoder is as strict as that of NewDecoder and gives the same
// verdict, but it learns of a mistake only when it gets there: what was read
// before counts only once End returned nil.
//
// maxValue bounds the memory whatever the source sends. ErrTooLarge ends the
// document when a token, or a value read with Value, needs more bytes than
// that with the white space before it, and when the names of the open objects,
// which are kept to find duplicates, need more together.
//
// The size of the whole stream is bounded only by l.MaxBytes. Without it the
// caller has to limit the source (S-07), as its time in any case.
//
// An error of the source other than io.EOF comes back as it is, not as one of
// the classes of this package.
func NewReader(source io.Reader, maxValue int, l Limits) (*Decoder, error) {
	if l.MaxDepth < 1 || maxValue < 1 {
		return nil, errors.New("strictjson: MaxDepth and maxValue must be at least 1")
	}
	in := &stream{from: source, maxValue: maxValue, maxBytes: l.MaxBytes}
	return &Decoder{dec: jsontext.NewDecoder(in), maxDepth: l.MaxDepth, maxValues: l.MaxValues, in: in}, nil
}

// stream gives a jsontext.Decoder no more than the next token or value may
// need. Its methods do nothing for the nil stream of NewDecoder.
type stream struct {
	from     io.Reader
	maxValue int
	maxBytes int
	left     int // may still be read for the token or value
	total    int
	err      error

	names []int // by open object or array, what its names need
	held  int   // their sum
}

// sourceError marks an error of the source. It does not unwrap, so that an
// error around io.EOF never looks like the end.
type sourceError struct{ err error }

func (e *sourceError) Error() string { return e.err.Error() }

func (s *stream) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if s.left <= 0 {
		return 0, tooLarge("more than %d bytes for one value", s.maxValue)
	}
	for range maxEmptyReads {
		n, err := s.from.Read(p[:min(len(p), s.left)])
		if err != nil && err != io.EOF { // only io.EOF itself is an end
			err = &sourceError{err}
		}
		s.err = err
		s.left -= n
		s.total += n
		if s.maxBytes > 0 && s.total > s.maxBytes {
			s.err = tooLarge("more than %d bytes", s.maxBytes)
			return 0, s.err
		}
		if n > 0 || err != nil {
			return n, err
		}
	}
	s.err = &sourceError{io.ErrNoProgress}
	return 0, s.err
}

func tooLarge(format string, limit int) error {
	return reject(ErrTooLarge, fmt.Sprintf(format, limit))
}

// mark is where a token or value begins.
type mark struct {
	offset int64
	name   bool // a string here is the name of a member
}

// begin allows what the next token or value may need. One byte more shows
// where a number or the document ends.
func (s *stream) begin(d *jsontext.Decoder) mark {
	if s == nil {
		return mark{}
	}
	s.left = s.maxValue + 1 - len(d.UnreadBuffer())
	kind, n := d.StackIndex(d.StackDepth())
	return mark{offset: d.InputOffset(), name: kind == '{' && n%2 == 0}
}

// token counts a token that was read.
func (s *stream) token(d *jsontext.Decoder, at mark, t jsontext.Token) error {
	if s == nil {
		return nil
	}
	switch t.Kind() {
	case '{', '[':
		s.names = append(s.names, 0)
	case '}', ']':
		last := len(s.names) - 1
		s.held -= s.names[last]
		s.names = s.names[:last]
	case '"':
		if at.name {
			return s.name(d, at, len(t.String()))
		}
	}
	return s.size(d, at)
}

// value counts a value that was read.
func (s *stream) value(d *jsontext.Decoder, at mark, v jsontext.Value) error {
	if s == nil {
		return nil
	}
	if at.name {
		return s.name(d, at, len(v))
	}
	return s.size(d, at)
}

func (s *stream) name(d *jsontext.Decoder, at mark, length int) error {
	need := length + nameCost
	s.names[len(s.names)-1] += need
	if s.held += need; s.held > s.maxValue {
		return tooLarge("more than %d bytes for the names of the open objects", s.maxValue)
	}
	return s.size(d, at)
}

func (s *stream) size(d *jsontext.Decoder, at mark) error {
	if d.InputOffset()-at.offset > int64(s.maxValue) {
		return tooLarge("more than %d bytes for one value", s.maxValue)
	}
	return nil
}

// own returns the error of the source or of a limit of the stream in err.
func (s *stream) own(err error) error {
	if e, ok := errors.AsType[*sourceError](err); ok {
		return e.err
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return nil
}

func (s *stream) classify(err error) error {
	if own := s.own(err); own != nil {
		return own
	}
	return classify(err)
}
