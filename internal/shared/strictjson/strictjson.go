// Package strictjson is the one strict JSON reader (S-07, GA-02): every
// input that must mean the same thing to every reader goes through it. It
// is built on encoding/json/jsontext with its defaults, so a document is
// rejected when it
//
//   - is larger than Limits.MaxBytes,
//   - is not valid UTF-8 or contains a lone surrogate escape ("\ud800"),
//   - has a duplicate object member name (anywhere),
//   - nests objects and arrays deeper than Limits.MaxDepth,
//   - has more values than Limits.MaxValues,
//   - is not exactly one JSON value (trailing data).
//
// Decoder hands out the tokens of encoding/json's Decoder (json.Delim,
// string, json.Number, bool, nil) for callers that build their own tree;
// Check and Unmarshal cover callers that decode into Go values.
package strictjson

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

// The classes of rejection; every error of this package matches exactly
// one of them (ErrSchema included) with errors.Is. Only the error of the
// source of a NewReader comes back as it is.
var (
	ErrTooLarge  = errors.New("strictjson: document too large")
	ErrTooDeep   = errors.New("strictjson: nested too deeply")
	ErrTooMany   = errors.New("strictjson: too many values")
	ErrDuplicate = errors.New("strictjson: duplicate object member name")
	ErrSyntax    = errors.New("strictjson: invalid JSON")
	ErrTrailing  = errors.New("strictjson: data after the JSON value")
	// ErrSchema is a well-formed document that does not decode into the
	// caller's Go value (Unmarshal, UnmarshalKnown).
	ErrSchema = errors.New("strictjson: document does not match the schema")
)

// Error is a rejection. errors.Is matches its class (ErrTooLarge, …).
type Error struct {
	Class error
	// Pointer locates the rejected member or value when it is known
	// (RFC 6901); for ErrDuplicate its last token is the duplicate name.
	Pointer jsontext.Pointer
	detail  string
}

func (e *Error) Error() string {
	switch {
	case errors.Is(e.Class, ErrDuplicate):
		return fmt.Sprintf("%v %q", e.Class, e.Member())
	case e.detail != "":
		return e.Class.Error() + ": " + e.detail
	}
	return e.Class.Error()
}

func (e *Error) Unwrap() error { return e.Class }

// Member is the name of the rejected member: for ErrDuplicate the
// duplicate name ("" when the position is unknown).
func (e *Error) Member() string {
	return e.Pointer.LastToken()
}

func reject(class error, detail string) error { return &Error{Class: class, detail: detail} }

// Limits bound a document.
type Limits struct {
	// MaxBytes bounds the document; 0 is no bound beyond the caller's own.
	MaxBytes int
	// MaxDepth bounds the nesting of objects and arrays: a top-level
	// object is depth 1, an array inside it depth 2. It must be ≥ 1.
	MaxDepth int
	// MaxValues bounds the values, because a tree of tiny ones needs many
	// times the size of the document: 0 is no bound. A value counts as one, a
	// member name as nameValues and an object as objectValues, so that each
	// stands for about 40 bytes of a map[string]any or []any beside the text.
	MaxValues int
}

const (
	nameValues   = 2
	objectValues = 8
)

// Decoder reads exactly one JSON value token by token.
type Decoder struct {
	dec       *jsontext.Decoder
	maxDepth  int
	maxValues int
	values    int // read so far, only with maxValues
	err       error
	in        *stream // nil for NewDecoder
}

// NewDecoder starts reading data.
func NewDecoder(data []byte, l Limits) (*Decoder, error) {
	if l.MaxDepth < 1 {
		return nil, errors.New("strictjson: MaxDepth must be at least 1")
	}
	if l.MaxBytes > 0 && len(data) > l.MaxBytes {
		return nil, reject(ErrTooLarge, fmt.Sprintf("more than %d bytes", l.MaxBytes))
	}
	return &Decoder{dec: jsontext.NewDecoder(bytes.NewReader(data)), maxDepth: l.MaxDepth, maxValues: l.MaxValues}, nil
}

func (d *Decoder) fail(err error) error {
	if d.err == nil {
		d.err = err
	}
	return d.err
}

// classify maps a jsontext error to this package's classes.
func classify(err error) error {
	e := &Error{Class: ErrSyntax, detail: err.Error()}
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		e.Pointer = se.JSONPointer
	}
	if errors.Is(err, jsontext.ErrDuplicateName) {
		e.Class, e.detail = ErrDuplicate, ""
	}
	return e
}

// Token returns the next token as encoding/json's Decoder.Token with
// UseNumber does: json.Delim, string, json.Number, bool or nil. After an
// error every call returns that error.
func (d *Decoder) Token() (any, error) {
	if d.err != nil {
		return nil, d.err
	}
	at := d.in.begin(d.dec)
	name := d.atName()
	tok, err := d.dec.ReadToken()
	if err != nil {
		return nil, d.fail(d.in.classify(err))
	}
	if err := d.in.token(d.dec, at, tok); err != nil {
		return nil, d.fail(err)
	}
	if err := d.count(tok.Kind(), name); err != nil {
		return nil, d.fail(err)
	}
	switch k := tok.Kind(); k {
	case '{', '[':
		if d.dec.StackDepth() > d.maxDepth {
			return nil, d.fail(&Error{Class: ErrTooDeep, Pointer: d.dec.StackPointer(), detail: fmt.Sprintf("more than %d levels", d.maxDepth)})
		}
		return json.Delim(k), nil
	case '}', ']':
		return json.Delim(k), nil
	case '"':
		return tok.String(), nil
	case '0':
		return json.Number(tok.String()), nil
	case 't', 'f':
		return tok.Bool(), nil
	case 'n':
		return nil, nil
	default:
		return nil, d.fail(reject(ErrSyntax, "unexpected token"))
	}
}

// atName reports whether a string here is the name of a member.
func (d *Decoder) atName() bool {
	kind, n := d.dec.StackIndex(d.dec.StackDepth())
	return kind == '{' && n%2 == 0
}

// count counts a token that was read against MaxValues.
func (d *Decoder) count(k jsontext.Kind, name bool) error {
	if d.maxValues == 0 {
		return nil
	}
	switch {
	case k == '}' || k == ']':
	case k == '{':
		d.values += objectValues
	case name:
		d.values += nameValues
	default:
		d.values++
	}
	if d.values > d.maxValues {
		return &Error{Class: ErrTooMany, Pointer: d.dec.StackPointer(), detail: fmt.Sprintf("more than %d", d.maxValues)}
	}
	return nil
}

// More reports whether the current object or array has another member or
// element. It is false after an error; the next Token returns it.
func (d *Decoder) More() bool {
	if d.err != nil {
		return false
	}
	d.in.begin(d.dec)
	k := d.dec.PeekKind()
	return k != 0 && k != '}' && k != ']'
}

// Value reads the next whole value and returns its raw text; its nesting
// counts against MaxDepth from the current depth, and its values against
// MaxValues.
func (d *Decoder) Value() (json.RawMessage, error) {
	if d.err != nil {
		return nil, d.err
	}
	depth, name := d.dec.StackDepth(), d.atName()
	at := d.in.begin(d.dec)
	v, err := d.dec.ReadValue()
	if err != nil {
		return nil, d.fail(d.in.classify(err))
	}
	if err := d.in.value(d.dec, at, v); err != nil {
		return nil, d.fail(err)
	}
	if k := v.Kind(); k == '{' || k == '[' {
		sub := &Decoder{dec: jsontext.NewDecoder(bytes.NewReader(v)), maxDepth: d.maxDepth - depth, maxValues: d.maxValues, values: d.values}
		if err := sub.skip(); err != nil {
			return nil, d.fail(err)
		}
		d.values = sub.values
	} else if err := d.count(k, name); err != nil {
		return nil, d.fail(err)
	}
	return bytes.Clone(v), nil
}

// skip reads one whole value through Token, so its depth is enforced.
func (d *Decoder) skip() error {
	depth := 0
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			default:
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

// End checks that nothing but whitespace follows the value.
func (d *Decoder) End() error {
	if d.err != nil {
		return d.err
	}
	if d.dec.StackDepth() != 0 {
		return d.fail(reject(ErrSyntax, "unterminated value"))
	}
	d.in.begin(d.dec)
	if _, err := d.dec.ReadToken(); !errors.Is(err, io.EOF) {
		if own := d.in.own(err); own != nil {
			return d.fail(own)
		}
		return d.fail(reject(ErrTrailing, ""))
	}
	return nil
}

// Check accepts data if it is exactly one JSON value within l.
func Check(data []byte, l Limits) error {
	d, err := NewDecoder(data, l)
	if err != nil {
		return err
	}
	if err := d.skip(); err != nil {
		return err
	}
	return d.End()
}

// CheckObject is Check for a document that must be a JSON object.
func CheckObject(data []byte, l Limits) error {
	if err := Check(data, l); err != nil {
		return err
	}
	if bytes.TrimLeft(data, " \t\r\n")[0] != '{' {
		return reject(ErrSyntax, "not a JSON object")
	}
	return nil
}

// Unmarshal checks data with CheckObject and decodes it into v with
// encoding/json/v2: member names match exactly (no case folding); members
// v has no field for are ignored.
func Unmarshal(data []byte, v any, l Limits) error {
	return unmarshal(data, v, l, jsonv2.RejectUnknownMembers(false))
}

// UnmarshalKnown is Unmarshal that rejects members v has no field for.
func UnmarshalKnown(data []byte, v any, l Limits) error {
	return unmarshal(data, v, l, jsonv2.RejectUnknownMembers(true))
}

func unmarshal(data []byte, v any, l Limits, opts jsonv2.Options) error {
	if err := CheckObject(data, l); err != nil {
		return err
	}
	if err := jsonv2.Unmarshal(data, v, opts); err != nil {
		return reject(ErrSchema, err.Error())
	}
	return nil
}
