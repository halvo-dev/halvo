// Package page implements the list conventions of the API: ?limit=1..100
// (default 25) and an opaque cursor of at most 512 bytes (SPEC-0001
// § Contract delta, § Limits).
package page

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Limits of list parameters.
const (
	DefaultLimit   = 25
	MaxLimit       = 100
	MaxCursorBytes = 512
)

// Params parses limit and cursor. The cursor must be one this API issued
// for the same resource kind (an ID with the given prefix).
func Params(limit *int, cursor *string, prefix ids.Prefix) (after string, n int, err error) {
	n = DefaultLimit
	var fields []problem.FieldError
	if limit != nil {
		if *limit < 1 || *limit > MaxLimit {
			fields = append(fields, problem.Field("/limit", apierrors.ValidationFailed))
		}
		n = *limit
	}
	if cursor != nil {
		id, ok := decode(*cursor, prefix)
		if !ok {
			fields = append(fields, problem.Field("/cursor", apierrors.ValidationFailed))
		}
		after = id
	}
	if len(fields) > 0 {
		return "", 0, problem.Validation(fields...)
	}
	return after, n, nil
}

func decode(c string, prefix ids.Prefix) (string, bool) {
	if c == "" || len(c) > MaxCursorBytes {
		return "", false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(c)
	if err != nil || !ids.Valid(prefix, string(b)) {
		return "", false
	}
	return string(b), true
}

// Cursor returns the opaque cursor after id.
func Cursor(id string) *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(id))
	return &c
}

// keysetVersion prefixes every keyset cursor so a cursor of another codec
// or a later version is rejected instead of misread.
const keysetVersion = "k1"

// Keyset is the position of a (time, ID) keyset list: the row after which
// the next page starts. It is the one cursor codec for such lists (GA-13).
type Keyset struct {
	At time.Time
	ID string
}

// Encode returns the opaque wire form: unpadded base64url of
// "k1:<unix microseconds>:<id>".
func (k Keyset) Encode() *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(keysetVersion + ":" + strconv.FormatInt(k.At.UnixMicro(), 10) + ":" + k.ID))
	return &c
}

// DecodeKeyset reads a cursor Encode issued: at most MaxCursorBytes,
// canonical base64url, the current version, a decimal time and a non-empty
// ID without control characters. Anything else is not ok.
func DecodeKeyset(c string) (Keyset, bool) {
	if c == "" || len(c) > MaxCursorBytes {
		return Keyset{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(c)
	if err != nil || !utf8.Valid(raw) {
		return Keyset{}, false
	}
	version, rest, ok1 := strings.Cut(string(raw), ":")
	micro, id, ok2 := strings.Cut(rest, ":")
	if !ok1 || !ok2 || version != keysetVersion || id == "" {
		return Keyset{}, false
	}
	if strings.ContainsFunc(id, unicode.IsControl) {
		return Keyset{}, false
	}
	n, err := strconv.ParseInt(micro, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != micro {
		return Keyset{}, false
	}
	return Keyset{At: time.UnixMicro(n).UTC(), ID: id}, true
}
