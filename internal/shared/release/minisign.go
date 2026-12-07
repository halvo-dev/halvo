package release

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// minisign wire format (https://jedisct1.github.io/minisign/):
//
//	public key: base64("Ed" || key_id[8] || ed25519_pk[32])
//	signature:  base64(alg[2] || key_id[8] || ed25519_sig[64])
//	global:     base64(ed25519_sig(signature[64] || trusted_comment))
//
// alg "ED" signs BLAKE2b-512(file) (prehashed); the legacy "Ed" signs the
// file itself and is refused (SPEC-0012 D3).
const (
	algPrehashed = "ED"
	algLegacy    = "Ed"

	publicKeyLen = 2 + 8 + ed25519.PublicKeySize
	sigBlobLen   = 2 + 8 + ed25519.SignatureSize

	untrustedPrefix = "untrusted comment: "
	trustedPrefix   = "trusted comment: "

	// MaxCommentBytes bounds a trusted or untrusted comment (minisign's own
	// limit is 1024 bytes).
	MaxCommentBytes = 1024
	// MaxMinisigBytes bounds a .minisig file.
	MaxMinisigBytes  = 4 << 10
	maxPublicKeyFile = 2 << 10
)

// KeyID is a minisign key ID: eight random bytes, printed by minisign as a
// 16-digit uppercase hex number of their little-endian value.
type KeyID [8]byte

// String returns the key ID as minisign prints it.
func (id KeyID) String() string {
	return fmt.Sprintf("%016X", binary.LittleEndian.Uint64(id[:]))
}

// ParseKeyID parses the 16-digit hex form returned by KeyID.String (case
// insensitive).
func ParseKeyID(s string) (KeyID, error) {
	var id KeyID
	if len(s) != 16 {
		return id, malformed("key ID must have 16 hex digits")
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return id, malformed("key ID is not hex")
	}
	binary.LittleEndian.PutUint64(id[:], binary.BigEndian.Uint64(b))
	return id, nil
}

// PublicKey is a minisign Ed25519 public key. The zero value is an empty key
// slot.
type PublicKey struct {
	set bool
	id  KeyID
	key [ed25519.PublicKeySize]byte
}

// IsZero reports whether the key is an empty slot.
func (k PublicKey) IsZero() bool { return !k.set }

// KeyID returns the key's minisign key ID.
func (k PublicKey) KeyID() KeyID { return k.id }

// String returns the minisign public key line (base64), or "" for an empty
// slot.
func (k PublicKey) String() string {
	if !k.set {
		return ""
	}
	b := make([]byte, 0, publicKeyLen)
	b = append(b, algLegacy...) // public keys always carry "Ed"
	b = append(b, k.id[:]...)
	b = append(b, k.key[:]...)
	return base64.StdEncoding.EncodeToString(b)
}

// ParsePublicKey parses a minisign public key: either the bare base64 line
// or the two-line file minisign writes ("untrusted comment: …" + key line).
func ParsePublicKey(s string) (PublicKey, error) {
	var k PublicKey
	if len(s) > maxPublicKeyFile {
		return k, tooLarge("public key exceeds %d bytes", maxPublicKeyFile)
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	switch len(lines) {
	case 1:
	case 2:
		if err := checkComment(lines[0], untrustedPrefix); err != nil {
			return k, err
		}
		lines = lines[1:]
	default:
		return k, malformed("public key must have one or two lines")
	}
	raw, err := decodeBase64(lines[0])
	if err != nil {
		return k, err
	}
	if len(raw) != publicKeyLen {
		return k, malformed("public key must decode to %d bytes", publicKeyLen)
	}
	if string(raw[:2]) != algLegacy {
		return k, malformed("public key algorithm must be Ed")
	}
	k.set = true
	copy(k.id[:], raw[2:10])
	copy(k.key[:], raw[10:])
	return k, nil
}

// mustParsePublicKey is for the key literals in keys.go and test builds.
func mustParsePublicKey(s string) PublicKey {
	k, err := ParsePublicKey(s)
	if err != nil {
		panic(fmt.Sprintf("release: invalid built-in public key: %v", err))
	}
	return k
}

// Signature is one parsed minisign signature.
type Signature struct {
	// Algorithm is "ED" (prehashed) or "Ed" (legacy, refused on verify).
	Algorithm      string
	KeyID          KeyID
	Sig            [ed25519.SignatureSize]byte
	TrustedComment string
	GlobalSig      [ed25519.SignatureSize]byte
}

// ParseMinisig parses a minisign signature file (.minisig): untrusted
// comment, signature, trusted comment and global signature, one per line,
// with an optional final newline.
func ParseMinisig(data []byte) (Signature, error) {
	var sig Signature
	if len(data) > MaxMinisigBytes {
		return sig, tooLarge("signature file exceeds %d bytes", MaxMinisigBytes)
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	lines := strings.Split(string(data), "\n")
	if len(lines) != 4 {
		return sig, malformed("signature file must have four lines")
	}
	if err := checkComment(lines[0], untrustedPrefix); err != nil {
		return sig, err
	}
	if err := checkComment(lines[2], trustedPrefix); err != nil {
		return sig, err
	}
	return parseSignatureParts(lines[1], strings.TrimPrefix(lines[2], trustedPrefix), lines[3])
}

// parseSignatureParts decodes the signature line, the trusted comment text
// and the global signature line.
func parseSignatureParts(sigLine, trusted, globalLine string) (Signature, error) {
	var sig Signature
	if err := checkCommentText(trusted); err != nil {
		return sig, err
	}
	raw, err := decodeBase64(sigLine)
	if err != nil {
		return sig, err
	}
	if len(raw) != sigBlobLen {
		return sig, malformed("signature must decode to %d bytes", sigBlobLen)
	}
	switch alg := string(raw[:2]); alg {
	case algPrehashed, algLegacy:
		sig.Algorithm = alg
	default:
		return sig, malformed("unknown signature algorithm")
	}
	copy(sig.KeyID[:], raw[2:10])
	copy(sig.Sig[:], raw[10:])
	global, err := decodeBase64(globalLine)
	if err != nil {
		return sig, err
	}
	if len(global) != ed25519.SignatureSize {
		return sig, malformed("global signature must decode to %d bytes", ed25519.SignatureSize)
	}
	copy(sig.GlobalSig[:], global)
	sig.TrustedComment = trusted
	return sig, nil
}

// verify checks sig over msg with key: algorithm, key ID, the prehashed
// signature and the global signature.
func verify(key PublicKey, msg []byte, sig Signature) error {
	switch sig.Algorithm {
	case algPrehashed:
	case algLegacy:
		return ErrLegacyAlgorithm
	default:
		return malformed("unknown signature algorithm")
	}
	if !key.set || sig.KeyID != key.id {
		return ErrUnknownKeyID
	}
	pub := ed25519.PublicKey(key.key[:])
	digest := blake2b.Sum512(msg)
	if !ed25519.Verify(pub, digest[:], sig.Sig[:]) {
		return ErrBadSignature
	}
	global := make([]byte, 0, len(sig.Sig)+len(sig.TrustedComment))
	global = append(global, sig.Sig[:]...)
	global = append(global, sig.TrustedComment...)
	if !ed25519.Verify(pub, global, sig.GlobalSig[:]) {
		return ErrBadGlobalSignature
	}
	return nil
}

// verifyAny returns the key ID of the first signature that verifies with one
// of keys. Signatures from unknown keys are skipped; if none verifies, the
// error wraps ErrSignatureInvalid and every per-signature reason.
func verifyAny(keys []PublicKey, msg []byte, sigs []Signature) (KeyID, error) {
	errs := make([]error, 0, len(sigs))
	for i, sig := range sigs {
		key, ok := findKey(keys, sig.KeyID)
		if !ok {
			if sig.Algorithm == algLegacy {
				errs = append(errs, fmt.Errorf("signature %d: %w", i, ErrLegacyAlgorithm))
			} else {
				errs = append(errs, fmt.Errorf("signature %d (key %s): %w", i, sig.KeyID, ErrUnknownKeyID))
			}
			continue
		}
		if err := verify(key, msg, sig); err != nil {
			errs = append(errs, fmt.Errorf("signature %d (key %s): %w", i, sig.KeyID, err))
			continue
		}
		return sig.KeyID, nil
	}
	if len(errs) == 0 {
		return KeyID{}, fmt.Errorf("%w: no minisign signature", ErrSignatureInvalid)
	}
	return KeyID{}, fmt.Errorf("%w: %w", ErrSignatureInvalid, errors.Join(errs...))
}

func findKey(keys []PublicKey, id KeyID) (PublicKey, bool) {
	for _, k := range keys {
		if k.set && k.id == id {
			return k, true
		}
	}
	return PublicKey{}, false
}

func checkComment(line, prefix string) error {
	if !strings.HasPrefix(line, prefix) {
		return malformed("expected %q line", strings.TrimSpace(prefix))
	}
	return checkCommentText(strings.TrimPrefix(line, prefix))
}

func checkCommentText(s string) error {
	if len(s) > MaxCommentBytes {
		return tooLarge("comment exceeds %d bytes", MaxCommentBytes)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\n' || c == '\r' || c == 0 {
			return malformed("comment contains a control character")
		}
	}
	return nil
}

// decodeBase64 decodes standard padded base64 strictly. encoding/base64
// ignores CR and LF even in strict mode, so the alphabet is checked first.
func decodeBase64(s string) ([]byte, error) {
	if len(s) == 0 || len(s) > 256 {
		return nil, malformed("base64 value has a bad length")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !alnum(c) && c != '+' && c != '/' && c != '=' {
			return nil, malformed("base64 value contains byte %d outside the alphabet", i)
		}
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, malformed("invalid base64")
	}
	return b, nil
}
