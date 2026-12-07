package tokens

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"regexp"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

// OpaqueKind is the <kind> part of an opaque token, for example "enroll".
type OpaqueKind string

// KindEnroll is the kind of node enrollment tokens (SPEC-0001 § 3).
const KindEnroll OpaqueKind = "enroll"

const (
	opaquePrefix      = "halvo_"
	opaqueRandomBytes = 32
	opaqueRandomLen   = 52 // ceil(256 / 5)
	opaqueChecksumLen = 7  // ceil(32 / 5)
	// MaxOpaqueBytes bounds the input of ParseOpaque.
	MaxOpaqueBytes = 128
)

var (
	kindPattern = regexp.MustCompile(`^[a-z]{2,16}$`)
	// opaqueEncoding is lowercase Crockford base32: no '_' (the separator),
	// no padding, no ambiguous letters.
	opaqueEncoding = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)
)

// ErrOpaqueInvalid matches every rejected opaque token.
var ErrOpaqueInvalid = errors.New("tokens: invalid opaque token")

func (k OpaqueKind) valid() bool { return kindPattern.MatchString(string(k)) }

// GenerateOpaque returns a new opaque token halvo_<kind>_<random>_<checksum>
// with 32 random bytes. Store only HashOpaque of it.
func GenerateOpaque(kind OpaqueKind) (secret.Secret, error) {
	if !kind.valid() {
		return secret.Secret{}, fmt.Errorf("tokens: invalid opaque kind %q", kind)
	}
	var b [opaqueRandomBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	body := opaquePrefix + string(kind) + "_" + opaqueEncoding.EncodeToString(b[:])
	return secret.New(body + "_" + opaqueChecksum(body)), nil
}

// ParseOpaque checks that token is a well-formed opaque token of kind: exact
// prefix and kind, canonical base32 random part of the right length and a
// matching checksum. The checksum only catches typos and helps secret
// scanners; authenticity comes from comparing HashOpaque with the stored
// hash.
func ParseOpaque(kind OpaqueKind, token string) (secret.Secret, error) {
	if !kind.valid() {
		return secret.Secret{}, fmt.Errorf("tokens: invalid opaque kind %q", kind)
	}
	if len(token) > MaxOpaqueBytes {
		return secret.Secret{}, fmt.Errorf("%w: too long", ErrOpaqueInvalid)
	}
	rest, ok := strings.CutPrefix(token, opaquePrefix+string(kind)+"_")
	if !ok {
		return secret.Secret{}, fmt.Errorf("%w: wrong prefix or kind", ErrOpaqueInvalid)
	}
	random, sum, ok := strings.Cut(rest, "_")
	if !ok || len(random) != opaqueRandomLen || len(sum) != opaqueChecksumLen {
		return secret.Secret{}, fmt.Errorf("%w: wrong layout", ErrOpaqueInvalid)
	}
	raw, err := opaqueEncoding.DecodeString(random)
	if err != nil || len(raw) != opaqueRandomBytes || opaqueEncoding.EncodeToString(raw) != random {
		return secret.Secret{}, fmt.Errorf("%w: random part is not canonical base32", ErrOpaqueInvalid)
	}
	body := token[:len(token)-opaqueChecksumLen-1]
	if subtle.ConstantTimeCompare([]byte(opaqueChecksum(body)), []byte(sum)) != 1 {
		return secret.Secret{}, fmt.Errorf("%w: checksum mismatch", ErrOpaqueInvalid)
	}
	return secret.New(token), nil
}

// opaqueChecksum is CRC-32 (IEEE) of body in 7 base32 characters.
func opaqueChecksum(body string) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], crc32.ChecksumIEEE([]byte(body)))
	return opaqueEncoding.EncodeToString(b[:])
}

// OpaqueHash is the SHA-256 of an opaque token, the only form stored at rest.
type OpaqueHash [sha256.Size]byte

// HashOpaque returns the SHA-256 of the complete token string.
func HashOpaque(token secret.Secret) OpaqueHash {
	return sha256.Sum256(token.RevealBytes())
}

// Equal compares two hashes in constant time.
func (h OpaqueHash) Equal(other OpaqueHash) bool {
	return subtle.ConstantTimeCompare(h[:], other[:]) == 1
}
