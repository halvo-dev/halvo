package auth

import "github.com/halvo/halvo/internal/shared/secret"

// NewCompatKey draws a fresh key in the format of another panel (TASK-0614
// format tests).
func NewCompatKey(kind KeyKind, format KeyFormat) (secret.Secret, ParsedKey) {
	return newCompatKey(kind, format)
}

// SetCompatKeySource is SetKeySource for the keys of other panels.
func SetCompatKeySource(s *Service, fn func(KeyKind, KeyFormat) (secret.Secret, ParsedKey)) {
	if fn == nil {
		fn = newCompatKey
	}
	s.compatKeySource = fn
}
