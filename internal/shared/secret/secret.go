// Package secret provides Secret, the one Go type for credentials and keys
// in Halvo (S-13, SPEC-0001 § Secret storage).
//
// A Secret renders as "[redacted]" through every formatting path the
// standard library offers: fmt verbs, %#v, log/slog, encoding/json and
// encoding (text). Reading the value needs an explicit call to Reveal or
// RevealBytes, which is easy to find in review and in the repocheck secrets
// check.
package secret

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
)

// Redacted is the text every Secret renders as.
const Redacted = "[redacted]"

// Secret holds a credential or key. The zero value is an empty secret.
// Secret is immutable: constructors and RevealBytes copy.
//
// The value lives in a closure, not in a field. fmt calls String, Format and
// the other methods only on values it can reach through exported fields; for
// a Secret inside an unexported field it prints the raw fields instead, and
// with a wrong verb on a pointer it even dereferences them. A func field is
// printed as an address on every path, and reflection cannot read the
// variables a closure captured (TASK-0012 security review, B1).
type Secret struct {
	value func() []byte
}

func wrap(b []byte) Secret {
	return Secret{value: func() []byte { return b }}
}

// raw returns the internal slice; callers must not modify or keep it.
func (s Secret) raw() []byte {
	if s.value == nil {
		return nil
	}
	return s.value()
}

// New returns a Secret holding s.
func New(s string) Secret {
	return wrap([]byte(s))
}

// FromBytes returns a Secret holding a copy of b.
func FromBytes(b []byte) Secret {
	return wrap(append([]byte(nil), b...))
}

// Reveal returns the secret value as a string. Call it only where the value
// leaves the process on purpose (a response body, a signature, a hash).
func (s Secret) Reveal() string {
	return string(s.raw())
}

// RevealBytes returns a copy of the secret value.
func (s Secret) RevealBytes() []byte {
	return append([]byte(nil), s.raw()...)
}

// Len returns the length of the secret value in bytes.
func (s Secret) Len() int {
	return len(s.raw())
}

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool {
	return len(s.raw()) == 0
}

// Equal reports whether both secrets hold the same value, in constant time
// for values of equal length.
func (s Secret) Equal(other Secret) bool {
	return subtle.ConstantTimeCompare(s.raw(), other.raw()) == 1
}

// String implements fmt.Stringer.
func (Secret) String() string { return Redacted }

// GoString implements fmt.GoStringer (%#v).
func (Secret) GoString() string { return Redacted }

// Format implements fmt.Formatter, so every verb and flag (%x, %q, %+v, ...)
// renders the placeholder instead of the value.
func (Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, Redacted)
}

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(Redacted) }

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }

// MarshalText implements encoding.TextMarshaler.
func (Secret) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// UnmarshalJSON implements json.Unmarshaler for a JSON string, so request
// bodies can decode a credential straight into a Secret.
func (s *Secret) UnmarshalJSON(data []byte) error {
	var v string
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("secret: expected a JSON string")
	}
	*s = wrap([]byte(v))
	return nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Secret) UnmarshalText(text []byte) error {
	*s = FromBytes(text)
	return nil
}
