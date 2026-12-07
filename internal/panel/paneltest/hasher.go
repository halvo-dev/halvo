package paneltest

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"

	"golang.org/x/crypto/argon2"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Fast Argon2id parameters: the minimum the auth verifier accepts for a
// stored hash (m ≥ 8 KiB per thread, t ≥ 1, p ≥ 1). Test-only; production
// hashes use auth.Argon2id (m = 19 MiB, t = 2, p = 1, SPEC-0001 § Limits).
const (
	fastMemoryKiB = 8
	fastTime      = 1
	fastThreads   = 1
	fastSaltLen   = 16
	fastKeyLen    = 32
)

// FastHasher is the default Hasher of a test panel. Under -race one
// production Argon2id hash takes seconds, and every CreateUser, Login and
// password change hashes once. FastHasher writes the same PHC encoding as
// auth.Argon2id with the minimum parameters; Verify is auth.Argon2id's, which
// reads the parameters stored per hash, so both kinds of hashes verify.
// Tests that assert production hashing pass Options.Hasher = auth.Argon2id{}.
type FastHasher struct{}

var _ auth.Hasher = FastHasher{}

// Hash returns the PHC string of a minimum-cost Argon2id hash.
func (FastHasher) Hash(password secret.Secret) (string, error) {
	salt := make([]byte, fastSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("paneltest: random: %w", err)
	}
	key := argon2.IDKey(password.RevealBytes(), salt, fastTime, fastMemoryKiB, fastThreads, fastKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, fastMemoryKiB, fastTime, fastThreads, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Verify checks password against a PHC string with auth.Argon2id.
func (FastHasher) Verify(password secret.Secret, phc string) (bool, error) {
	ok, err := auth.Argon2id{}.Verify(password, phc)
	if err != nil {
		return false, fmt.Errorf("paneltest: verify: %w", err)
	}
	return ok, nil
}
