package keys

import (
	"crypto/rand"
	"encoding/json"
	"errors"

	"github.com/halvo/halvo/internal/shared/secret"
)

type envelope struct {
	Version int    `json:"version"`
	Wrapped []byte `json:"wrapped"`
	Sealed  []byte `json:"sealed"`
}

// Seal encrypts a record with a fresh data key, itself wrapped by the master
// key. The caller supplies an immutable record identity and secret class as AAD.
func Seal(master secret.Secret, identity string, value secret.Secret) ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	aad := []byte("halvo/envelope/v1/" + identity)
	wrapped, err := seal(master.RevealBytes(), key, aad)
	if err != nil {
		return nil, err
	}
	sealed, err := seal(key, value.RevealBytes(), aad)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{Version: 1, Wrapped: wrapped, Sealed: sealed})
}

// Open authenticates both the envelope and the record identity. Neither its
// errors nor the envelope's serialization contain plaintext secret material.
func Open(master secret.Secret, identity string, data []byte) (secret.Secret, error) {
	var e envelope
	if len(data) > 64<<10 || json.Unmarshal(data, &e) != nil || e.Version != 1 {
		return secret.Secret{}, errors.New("keys: invalid envelope")
	}
	aad := []byte("halvo/envelope/v1/" + identity)
	key, err := open(master.RevealBytes(), e.Wrapped, aad)
	if err != nil {
		return secret.Secret{}, ErrMasterKeyMismatch
	}
	plain, err := open(key, e.Sealed, aad)
	if err != nil {
		return secret.Secret{}, ErrMasterKeyMismatch
	}
	return secret.FromBytes(plain), nil
}
