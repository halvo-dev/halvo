// Package configfile patches egg config files before every start (SPEC-0002
// § Behavior 8, D9, D10, D53, S-07, T-C04).
//
// The parsers here are pure functions over bytes; all file I/O goes through
// internal/daemon/fs (plan.go). Every parser has size, depth, node and time
// limits. Edit conditions are evaluated against the file as read, never
// against the result of earlier edits. File names may hold placeholders
// (path.go).
//
// when_current_equals compares the current value literally. With
// when_current_matches every match of the pattern in the current value is
// replaced by the edit value, which may name groups as $1 or ${name} and
// writes a dollar sign as $$. Only the text of the egg names groups, never the
// value of a placeholder. A result equal to the current text leaves the value
// as it is. In a file of the parser file the current value is the first line
// that starts with the key.
//
// A json or yaml key is a dot path. `name[n]` is element n of an array and
// `name[]` every element of an existing array; like `*`, `name[]` never
// creates or appends anything, so that a start does not grow the file.
// `name[0]` creates a missing array with one element, and any other index
// outside the array fails with config_patch_failed. The type of an edit
// applies to the whole result of a pattern: auto knows integers and booleans,
// so a changed decimal number (1.5 to 2.5) is written as the string "2.5".
//
// In toml `name[n]` works the same way for the n-th `[[name]]` table and for
// array values; `name[]` and `*` do not exist there (toml.go). In xml a path
// names elements, and missing ones are created (xml.go).
package configfile

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"unicode/utf8"
)

// Parser is a config file format of D9.
type Parser int

const (
	Properties Parser = iota + 1
	File
	JSON
	YAML
	// INI, XML and TOML are the bounded editors of SPEC-0014 D17 and D46
	// (NodeLink ConfigParser 5–7, D58).
	INI
	XML
	TOML
)

// ValueType is the type of an edit value (json and yaml only).
type ValueType int

const (
	TypeString ValueType = iota + 1
	TypeInteger
	TypeBoolean
	TypeAuto
)

// Edit is one rendered edit: Value is already the output of the template
// renderer; it is inserted raw and escaped by the parser.
type Edit struct {
	Key   string
	Value string
	Type  ValueType
	// When is when_current_equals and Matches when_current_matches; without
	// both the edit is unconditional.
	When    *string
	Matches *string
	// Replacement is the rendered replacement of an edit with Matches
	// (RenderReplacement); every other edit writes Value.
	Replacement []ReplacementPart
}

func (e Edit) conditional() bool { return e.When != nil || e.Matches != nil }

// Limits of § Behavior 8 and § Limits.
const (
	MaxFileBytes = 8 << 20
	MaxDepth     = 64
	MaxNodes     = 100000
)

// Codes of contracts/errors.yaml.
const (
	CodeFailed  = "config_patch_failed"
	CodeTimeout = "config_patch_timeout"
)

var (
	// ErrPatch is any failure that makes the start fail with
	// config_patch_failed. Messages never contain file content.
	ErrPatch = errors.New("config patch failed")
	// ErrInvalidKey is an edit key that is invalid for its parser.
	ErrInvalidKey = errors.New("config edit key invalid")
)

type patchError struct{ reason string }

func (e *patchError) Error() string        { return "config patch failed: " + e.reason }
func (e *patchError) Is(target error) bool { return target == ErrPatch }

func fail(reason string) error { return &patchError{reason: reason} }

// KeyError is a refused edit of one key (SPEC-0014 D46): the start log names
// the key path from the egg, never file content. It matches ErrPatch.
type KeyError struct {
	Key string
	Err error
}

func (e *KeyError) Error() string {
	return "config edit " + strconv.Quote(e.Key) + ": " + e.Err.Error()
}
func (e *KeyError) Unwrap() error { return e.Err }

// keyFail wraps a refusal with its edit key; deadline and cancel errors stay
// unwrapped so that they keep mapping to config_patch_timeout.
func keyFail(key string, err error) error {
	if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	var ke *KeyError
	if errors.As(err, &ke) {
		return err
	}
	if !errors.Is(err, ErrPatch) {
		err = fail("parser error")
	}
	return &KeyError{Key: key, Err: err}
}

// Lenient reports whether a refusal of parser leaves the file unchanged with
// the start warning config_patch_failed instead of failing the start
// (SPEC-0014 D46, D75: every refusal of these editors, NodeLink
// ConfigParser 5–7).
func Lenient(parser Parser) bool { return parser == INI || parser == XML || parser == TOML }

// Apply patches content with edits in order and returns the result. A missing
// file is passed as nil content. ctx bounds the work (2 s per file).
func Apply(ctx context.Context, parser Parser, content []byte, edits []Edit) ([]byte, error) {
	if len(content) > MaxFileBytes {
		return nil, fail("file too large")
	}
	for _, e := range edits {
		if !utf8.ValidString(e.Key) || !utf8.ValidString(e.Value) || (e.When != nil && !utf8.ValidString(*e.When)) ||
			(e.Matches != nil && !utf8.ValidString(*e.Matches)) {
			return nil, fail("edit is not UTF-8")
		}
		if e.When != nil && e.Matches != nil {
			return nil, keyFail(e.Key, fail("edit has two conditions"))
		}
		for _, p := range e.Replacement {
			if !utf8.ValidString(p.Text) {
				return nil, fail("edit is not UTF-8")
			}
		}
	}
	var (
		out []byte
		err error
	)
	switch parser {
	case Properties:
		out, err = applyProperties(ctx, content, edits)
	case File:
		out, err = applyFile(ctx, content, edits)
	case JSON:
		out, err = applyJSON(ctx, content, edits)
	case YAML:
		out, err = applyYAML(ctx, content, edits)
	case INI:
		out, err = applyINI(ctx, content, edits)
	case XML:
		out, err = applyXML(ctx, content, edits)
	case TOML:
		out, err = applyTOML(ctx, content, edits)
	default:
		return nil, fail("unknown parser")
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, err
		}
		if !errors.Is(err, ErrPatch) {
			err = fail("parser error")
		}
		return nil, err
	}
	if len(out) > MaxFileBytes {
		return nil, fail("result too large")
	}
	return out, nil
}

// winners selects, per key, the first edit whose condition matches the value
// in the snapshot (the file as read). current reports the snapshot value of a
// key; a missing key never matches a condition, an unconditional edit always
// matches. The result keeps edit order, has the values to write and leaves out
// a pattern that changes nothing.
func winners(ctx context.Context, edits []Edit, key func(Edit) string, current func(string) (string, bool)) ([]Edit, error) {
	decided := map[string]bool{}
	var out []Edit
	for _, e := range edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pattern, err := compileRegexEdit(e)
		if err != nil {
			return nil, keyFail(e.Key, err)
		}
		k := key(e)
		if decided[k] {
			continue
		}
		if e.conditional() {
			v, ok := current(k)
			if !ok {
				continue
			}
			value, applies, err := e.evaluate(pattern, v)
			if err != nil {
				return nil, keyFail(e.Key, err)
			}
			if !applies {
				continue
			}
			if e.Matches != nil && value == v {
				decided[k] = true
				continue
			}
			e.Value = value
		}
		decided[k] = true
		out = append(out, e)
	}
	return out, nil
}

// evaluate checks the condition of e against the current value and returns the
// value to write. pattern is compileRegexEdit of e.
func (e Edit) evaluate(pattern *regexEdit, current string) (value string, applies bool, err error) {
	if pattern != nil {
		return pattern.replace(current)
	}
	return e.Value, e.When == nil || *e.When == current, nil
}

var (
	integerValue = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})$`)
	booleanValue = regexp.MustCompile(`^(true|false)$`)
)

// scalarKind resolves a rendered value against an edit type: "string",
// "integer" or "boolean". A value that does not fit its type fails.
func scalarKind(e Edit) (string, error) {
	switch e.Type {
	case TypeString:
		return "string", nil
	case TypeInteger:
		if !integerValue.MatchString(e.Value) {
			return "", fail("value is not an integer")
		}
		return "integer", nil
	case TypeBoolean:
		if !booleanValue.MatchString(e.Value) {
			return "", fail("value is not a boolean")
		}
		return "boolean", nil
	case TypeAuto:
		switch {
		case integerValue.MatchString(e.Value):
			return "integer", nil
		case booleanValue.MatchString(e.Value):
			return "boolean", nil
		}
		return "string", nil
	}
	return "", fail("unknown value type")
}

// ValidKey reports whether key is valid for parser (egg validation rule 4).
func ValidKey(parser Parser, key string) bool {
	if key == "" || len(key) > 255 {
		return false
	}
	switch parser {
	case Properties, File:
		return true
	case JSON:
		_, err := splitTreePath(key)
		return err == nil
	case YAML:
		return validYAMLKey(key) == nil
	case INI:
		return validINIKey(key) == nil
	case XML:
		_, err := splitXMLPath(key)
		return err == nil
	case TOML:
		return validTOMLKey(key) == nil
	}
	return false
}

// validYAMLKey rejects a key that cannot be written to YAML and read again:
// a segment "<<" would become a merge key, which decodeYAML refuses.
func validYAMLKey(key string) error {
	segments, err := splitTreePath(key)
	if err != nil {
		return err
	}
	for _, s := range segments {
		if s.text == "<<" {
			return ErrInvalidKey
		}
	}
	return nil
}
