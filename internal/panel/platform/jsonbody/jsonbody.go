// Package jsonbody decodes request bodies strictly (S-07, SPEC-0001
// § Error cases): the content type must be application/json, the body must
// fit the route limit and be exactly one JSON value without duplicate
// member names or trailing data, nested at most MaxDepth deep. Unknown
// members, wrong types and range violations become validation_failed with a
// JSON Pointer per field; everything else is bad_request.
package jsonbody

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// MaxDepth bounds the nesting of objects and arrays in a request body.
const MaxDepth = 8

// Object is a decoded JSON object.
type Object map[string]any

// Read checks the content type and reads the whole body of r (the route's
// MaxBytesReader bounds it) and parses it as one JSON object.
func Read(r *http.Request) (Object, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return nil, problem.New(apierrors.BadRequest, "Content-Type must be application/json.")
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			return nil, problem.New(apierrors.BadRequest, "The request body is too large.")
		}
		return nil, problem.New(apierrors.BadRequest, "The request body could not be read.")
	}
	return Parse(data)
}

// Parse parses data as exactly one JSON object.
func Parse(data []byte) (Object, error) {
	dec, err := strictjson.NewDecoder(data, strictjson.Limits{MaxDepth: MaxDepth})
	if err != nil {
		return nil, malformed()
	}
	v, err := value(dec)
	if err == nil {
		err = dec.End()
	}
	switch {
	case err == nil:
	case errors.Is(err, strictjson.ErrTooDeep):
		return nil, problem.New(apierrors.BadRequest, "The request body is nested too deeply.")
	case errors.Is(err, strictjson.ErrDuplicate):
		return nil, problem.New(apierrors.BadRequest, "The request body has a duplicate member.")
	default:
		return nil, malformed()
	}
	obj, ok := v.(Object)
	if !ok {
		return nil, problem.Validation(problem.Field("", apierrors.ValidationFailed))
	}
	return obj, nil
}

func malformed() error {
	return problem.New(apierrors.BadRequest, "The request body is not valid JSON.")
}

// value reads one value; strictjson enforces the depth, duplicate names
// and the encoding.
func value(dec *strictjson.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := Object{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := value(dec)
			if err != nil {
				return nil, err
			}
			key, _ := kt.(string) // a member name is always a string
			obj[key] = v
		}
		_, err := dec.Token()
		return obj, err
	case json.Delim('['):
		arr := []any{}
		for dec.More() {
			v, err := value(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token()
		return arr, err
	}
	return tok, nil // string, json.Number, bool or nil
}

// Fields collects field errors while a handler reads an object.
type Fields struct {
	errs []problem.FieldError
}

// Add records a field error.
func (f *Fields) Add(pointer string, code apierrors.Code) {
	f.errs = append(f.errs, problem.Field(pointer, code))
}

// Err returns validation_failed with every recorded field, or nil.
func (f *Fields) Err() error {
	if len(f.errs) == 0 {
		return nil
	}
	return problem.Validation(f.errs...)
}

// Pointer joins a JSON Pointer prefix and a member name (RFC 6901).
func Pointer(prefix, name string) string {
	name = strings.ReplaceAll(name, "~", "~0")
	name = strings.ReplaceAll(name, "/", "~1")
	return prefix + "/" + name
}

// Only reports every member of obj that is not in allowed as unknown.
func (f *Fields) Only(prefix string, obj Object, allowed ...string) {
	for k := range obj {
		if !slices.Contains(allowed, k) {
			f.Add(Pointer(prefix, k), apierrors.ValidationFailed)
		}
	}
}

// String reads a required (or optional) string member.
func (f *Fields) String(prefix string, obj Object, name string, required bool) (string, bool) {
	v, ok := obj[name]
	if !ok {
		if required {
			f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		}
		return "", false
	}
	s, isString := v.(string)
	if !isString {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return "", false
	}
	return s, true
}

// Int reads a required integer member within [lo, hi].
func (f *Fields) Int(prefix string, obj Object, name string, lo, hi int64) (int64, bool) {
	v, ok := obj[name]
	if !ok {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return 0, false
	}
	n, isNumber := v.(json.Number)
	if !isNumber {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || i < lo || i > hi {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return 0, false
	}
	return i, true
}

// Object reads a required object member.
func (f *Fields) Object(prefix string, obj Object, name string) (Object, bool) {
	v, ok := obj[name]
	if !ok {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return nil, false
	}
	o, isObject := v.(Object)
	if !isObject {
		f.Add(Pointer(prefix, name), apierrors.ValidationFailed)
		return nil, false
	}
	return o, true
}

// Write encodes v as a JSON response with status.
func Write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
