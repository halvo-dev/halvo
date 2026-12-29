package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"hash/crc32"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

// The API key format (SPEC-0009 D16, D17, D56; S-13, T-B10).
//
//	halvo_k_<32 base32>_<7 base32>   account key (client API)
//	halvo_a_<32 base32>_<7 base32>   application key (application API)
//
// The random part is 20 bytes from crypto/rand (160 bits) in lowercase
// RFC 4648 base32 without padding; its first 8 characters are the public
// prefix (40 bits, unique). The checksum is CRC-32 (IEEE) of the ASCII
// text before the last "_", written as 7 lowercase base32 characters
// (35 bits, the top 3 zero): secret scanners recognize the key and a
// mistyped one is refused without a database read. Only the SHA-256 of the
// full key is stored; the key itself exists once, in the creation
// response. Keys in the format of another panel: apikey_compat.go.

// KeyKind is the kind of an API key.
type KeyKind string

// The key kinds (ApiKey.kind).
const (
	KeyAccount     KeyKind = "account"
	KeyApplication KeyKind = "application"
)

// Format constants of D56.
const (
	keyRandomBytes = 20
	keyRandomChars = 32
	keyCheckChars  = 7
	// KeyPrefixChars is the public prefix length.
	KeyPrefixChars = 8
	// KeyLen is the length of every well-formed key.
	KeyLen = len("halvo_k_") + keyRandomChars + 1 + keyCheckChars
)

var keyEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

const keyAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// keyTag returns the kind's text tag ("k" or "a").
func keyTag(kind KeyKind) (string, bool) {
	switch kind {
	case KeyAccount:
		return "k", true
	case KeyApplication:
		return "a", true
	}
	return "", false
}

// keyChecksum is the D56 checksum of body (the text before the last "_").
func keyChecksum(body string) string {
	c := crc32.ChecksumIEEE([]byte(body))
	var out [keyCheckChars]byte
	for i := range keyCheckChars {
		shift := uint(5 * (keyCheckChars - 1 - i))
		out[i] = keyAlphabet[(uint64(c)>>shift)&31]
	}
	return string(out[:])
}

// ParsedKey is a well-formed presented key: its kind and format, its public
// parts and the SHA-256 of the full text (the stored form). It never holds
// the key.
type ParsedKey struct {
	Kind   KeyKind
	Format KeyFormat
	// Identifier is the first KeyIdentifierChars characters of the key, its
	// end is Prefix in the native format.
	Identifier string
	Prefix     string
	Hash       [32]byte
}

// nativeIdentifier is the identifier of a native key, which the database
// does not store: it follows from the kind and the prefix.
func nativeIdentifier(kind KeyKind, prefix string) string {
	tag, _ := keyTag(kind)
	return "halvo_" + tag + "_" + prefix
}

// newKey draws a key of kind: the key (shown once) and its parsed form.
func newKey(kind KeyKind) (secret.Secret, ParsedKey) {
	tag, ok := keyTag(kind)
	if !ok {
		panic("auth: unknown key kind")
	}
	var b [keyRandomBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	random := keyEncoding.EncodeToString(b[:])
	body := "halvo_" + tag + "_" + random
	full := body + "_" + keyChecksum(body)
	return secret.New(full), nativeKey(kind, random[:KeyPrefixChars], full)
}

// ParseKey checks a presented key's format and checksum (constant bounded
// work: one length check, one pass over 48 bytes, one CRC-32 and one
// SHA-256) and returns its parsed form. Every refusal is the same false:
// the caller answers token_invalid and never echoes the input (S-13).
func ParseKey(presented secret.Secret) (ParsedKey, bool) {
	if presented.Len() != KeyLen {
		return ParsedKey{}, false
	}
	raw := presented.Reveal()
	var kind KeyKind
	switch {
	case strings.HasPrefix(raw, "halvo_k_"):
		kind = KeyAccount
	case strings.HasPrefix(raw, "halvo_a_"):
		kind = KeyApplication
	default:
		return ParsedKey{}, false
	}
	random := raw[8 : 8+keyRandomChars]
	sep := raw[8+keyRandomChars]
	check := raw[8+keyRandomChars+1:]
	if sep != '_' || !isKeyChars(random) || !isKeyChars(check) {
		return ParsedKey{}, false
	}
	// The random part must be the canonical encoding of 20 bytes (the last
	// character carries no unused bits; 160 = 32 × 5, so every string of
	// the alphabet is canonical) and the checksum's top 3 bits are zero.
	if strings.IndexByte(keyAlphabet[:4], check[0]) < 0 {
		return ParsedKey{}, false
	}
	body := raw[:8+keyRandomChars]
	if keyChecksum(body) != check {
		return ParsedKey{}, false
	}
	return nativeKey(kind, random[:KeyPrefixChars], raw), true
}

func nativeKey(kind KeyKind, prefix, full string) ParsedKey {
	return ParsedKey{
		Kind: kind, Format: FormatHalvo, Identifier: nativeIdentifier(kind, prefix), Prefix: prefix,
		Hash: sha256.Sum256([]byte(full)),
	}
}

func isKeyChars(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}
