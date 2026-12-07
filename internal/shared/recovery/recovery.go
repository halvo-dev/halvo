// Package recovery implements Halvo's offline recovery words and HPKE files.
// Words and private keys are returned only through the explicit recovery APIs;
// callers must never log them or persist them in the panel database.
package recovery

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hpke"
	cryptorand "crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

//go:embed english.txt
var english string

var wordList = strings.Split(strings.TrimSuffix(english, "\n"), "\n")

// Secret holds exactly 256 bits of entropy. Its zero value is invalid.
// Formatting and serialization redact it, including inside unexported fields.
type Secret struct{ entropy secret.Secret }

// PublicKey is the serialized 32-byte X25519 public key (SPEC-0006 D90).
type PublicKey []byte

// Fingerprint returns the lowercase hex of the first 16 bytes of SHA-256(p),
// or an empty string when p has the wrong length.
func (p PublicKey) Fingerprint() string {
	if len(p) != 32 {
		return ""
	}
	h := sha256.Sum256(p)
	return hex.EncodeToString(h[:16])
}

// NewSecret reads exactly 32 bytes from rand. A nil reader uses crypto/rand.
// Custom readers are intended for tests; production callers should pass nil.
func NewSecret(rand io.Reader) (Secret, error) {
	if rand == nil {
		rand = cryptorand.Reader
	}
	var entropy [32]byte
	defer clear(entropy[:])
	if _, err := io.ReadFull(rand, entropy[:]); err != nil {
		// A reader's error can contain input bytes. Never forward it (S-13).
		return Secret{}, errors.New("recovery: entropy source failed")
	}
	return Secret{entropy: secret.FromBytes(entropy[:])}, nil
}

// Words returns a fresh slice of 24 BIP-39 English words including the 8-bit
// checksum. It returns nil for an invalid Secret. This deliberately reveals
// the recovery secret to the caller for offline safekeeping.
func (s Secret) Words() []string {
	if s.entropy.Len() != 32 {
		return nil
	}
	b := s.entropy.RevealBytes()
	defer clear(b)
	h := sha256.Sum256(b)
	b = append(b, h[0])
	// append may allocate; clear both the original and extended buffers.
	defer clear(b)
	words := make([]string, 24)
	for i := range words {
		index := 0
		for j := range 11 {
			bit := i*11 + j
			index = index<<1 | int((b[bit/8]>>uint(7-bit%8))&1)
		}
		words[i] = wordList[index]
	}
	return words
}

// ParseWords accepts exactly 24 complete lowercase English words and verifies
// their checksum. Splitting or trimming a user's sentence is the caller's job.
// Every word is checked before reporting invalid input; lookup is not constant-time.
func ParseWords(words []string) (Secret, error) {
	if len(words) != 24 {
		return Secret{}, errors.New("recovery: expected 24 words")
	}
	var b [33]byte
	defer clear(b[:])
	invalid := false
	for i, word := range words {
		index := 0
		if len(word) < 3 || len(word) > 8 {
			invalid = true
		} else {
			found := sort.SearchStrings(wordList, word)
			if found == len(wordList) || wordList[found] != word {
				invalid = true
			} else {
				index = found
			}
		}
		for j := range 11 {
			bit := i*11 + j
			b[bit/8] |= byte((index>>uint(10-j))&1) << uint(7-bit%8)
		}
	}
	if invalid {
		return Secret{}, errors.New("recovery: invalid word")
	}
	h := sha256.Sum256(b[:32])
	if b[32] != h[0] {
		return Secret{}, errors.New("recovery: invalid checksum")
	}
	return Secret{entropy: secret.FromBytes(b[:32])}, nil
}

func (s Secret) ikm() ([]byte, error) {
	if s.entropy.Len() != 32 {
		return nil, errors.New("recovery: invalid secret")
	}
	entropy := s.entropy.RevealBytes()
	defer clear(entropy)
	return hkdf.Key(sha256.New, entropy, []byte("halvo-recovery-v1"), "x25519", 32)
}

func recoveryKEM() hpke.KEM { return hpke.DHKEM(ecdh.X25519()) }

// KeyPair implements D9/D73: HKDF-SHA256 (32 bytes) followed by the RFC 9180
// DeriveKeyPair of DHKEM(X25519, HKDF-SHA256). The private key is for offline
// use only; only the returned public key belongs in the panel database.
func (s Secret) KeyPair() (hpke.PrivateKey, PublicKey, error) {
	ikm, err := s.ikm()
	if err != nil {
		return nil, nil, err
	}
	defer clear(ikm)
	priv, err := recoveryKEM().DeriveKeyPair(ikm)
	if err != nil {
		return nil, nil, errors.New("recovery: key derivation failed")
	}
	return priv, PublicKey(priv.PublicKey().Bytes()), nil
}

func (Secret) String() string                 { return secret.Redacted }
func (Secret) GoString() string               { return secret.Redacted }
func (Secret) LogValue() slog.Value           { return slog.StringValue(secret.Redacted) }
func (s Secret) Format(f fmt.State, r rune)   { s.entropy.Format(f, r) }
func (s Secret) MarshalJSON() ([]byte, error) { return s.entropy.MarshalJSON() }
func (s Secret) MarshalText() ([]byte, error) { return s.entropy.MarshalText() }
