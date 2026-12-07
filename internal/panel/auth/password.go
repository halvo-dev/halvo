package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Password limits (SPEC-0001 § Limits, NIST SP 800-63B-4).
const (
	PasswordMinRunes = 15
	PasswordMaxRunes = 256
	PasswordMaxBytes = 1024
)

// Argon2id parameters: at least m = 19 MiB, t = 2, p = 1 (SPEC-0001 § Limits).
const (
	argonMemoryKiB = 19 * 1024
	argonTime      = 2
	argonThreads   = 1
	argonSaltLen   = 16
	argonKeyLen    = 32
)

// Bounds for stored parameters, so a damaged row cannot make verification
// arbitrarily expensive.
const (
	maxMemoryKiB = 256 * 1024
	maxTime      = 16
	maxThreads   = 16
)

// ErrPasswordPolicy is returned for a password outside the limits.
var ErrPasswordPolicy = fmt.Errorf("auth: the password must have %d–%d characters and at most %d bytes", PasswordMinRunes, PasswordMaxRunes, PasswordMaxBytes)

// ValidatePassword checks the password limits; there are no composition
// rules.
func ValidatePassword(p secret.Secret) error {
	b := p.RevealBytes()
	if len(b) > PasswordMaxBytes || !utf8.Valid(b) {
		return ErrPasswordPolicy
	}
	n := utf8.RuneCount(b)
	if n < PasswordMinRunes || n > PasswordMaxRunes {
		return ErrPasswordPolicy
	}
	return nil
}

// Hasher hashes and verifies passwords. Tests wrap Argon2id to count
// verifications (AC-10).
type Hasher interface {
	Hash(password secret.Secret) (string, error)
	Verify(password secret.Secret, phc string) (bool, error)
}

// Argon2id is the production Hasher; hashes are PHC strings with the
// parameters stored per hash.
type Argon2id struct{}

// Hash returns the PHC string of a new Argon2id hash with a random salt.
func (Argon2id) Hash(password secret.Secret) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: random: %w", err)
	}
	key := argon2.IDKey(password.RevealBytes(), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonTime, argonThreads, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Verify checks password against a PHC string in constant time.
func (Argon2id) Verify(password secret.Secret, phc string) (bool, error) {
	p, err := parsePHC(phc)
	if err != nil {
		return false, err
	}
	key := argon2.IDKey(password.RevealBytes(), p.salt, p.time, p.memory, p.threads, uint32(len(p.key))) //nolint:gosec // len bounded by parsePHC
	return subtle.ConstantTimeCompare(key, p.key) == 1, nil
}

type phcParams struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

func parsePHC(s string) (phcParams, error) {
	bad := errors.New("auth: malformed password hash")
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return phcParams{}, bad
	}
	var p phcParams
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return phcParams{}, bad
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return phcParams{}, bad
		}
		switch k {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			if n > maxThreads {
				return phcParams{}, bad
			}
			p.threads = uint8(n)
		default:
			return phcParams{}, bad
		}
	}
	if p.memory < 8*uint32(p.threads) || p.memory > maxMemoryKiB || p.time < 1 || p.time > maxTime || p.threads < 1 {
		return phcParams{}, bad
	}
	var err error
	if p.salt, err = base64.RawStdEncoding.Strict().DecodeString(parts[4]); err != nil || len(p.salt) < 8 || len(p.salt) > 64 {
		return phcParams{}, bad
	}
	if p.key, err = base64.RawStdEncoding.Strict().DecodeString(parts[5]); err != nil || len(p.key) < 16 || len(p.key) > 64 {
		return phcParams{}, bad
	}
	return p, nil
}
