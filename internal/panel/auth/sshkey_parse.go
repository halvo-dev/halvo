package auth

import (
	"crypto/rsa"
	"encoding/base64"
	"math/big"
	"strings"

	"golang.org/x/crypto/ssh"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SSH public key parsing (SPEC-0009 D21, D22, D67; TASK-0151; S-07, S-12,
// T-A03).
//
// A key is one authorized_keys line of at most MaxSSHKeyLineBytes bytes:
// the type, the base64 wire blob and an optional comment. x/crypto/ssh
// parses it (it also checks that the declared type matches the blob's,
// bounds the RSA modulus to 16384 bits and validates curve points and key
// lengths); Halvo then refuses options, every type outside D21 (DSA,
// certificates, other curves) and RSA keys below MinRSABits. Only the wire
// blob, its type and its SHA-256 fingerprint are kept; the options and the
// comment are never stored or echoed. A refusal is 422 ssh_key_invalid
// whose detail is one fixed reason code (SSHKeyReason), never key material
// or the raw comment (TASK-0153 shows it).

// Bounds of D21 and SPEC-0009 § Limits.
const (
	MaxSSHKeyLineBytes = 16 << 10
	MaxSSHKeyName      = 64
	SSHKeysPerUser     = 50
	MinRSABits         = 2048
	MaxRSABits         = 16384
)

// The accepted key types of D21 (ssh.PublicKey.Type()).
var sshKeyTypes = map[string]bool{
	ssh.KeyAlgoED25519:    true,
	ssh.KeyAlgoECDSA256:   true,
	ssh.KeyAlgoECDSA384:   true,
	ssh.KeyAlgoECDSA521:   true,
	ssh.KeyAlgoRSA:        true,
	ssh.KeyAlgoSKED25519:  true,
	ssh.KeyAlgoSKECDSA256: true,
}

// SSHKeyTypes returns the accepted key types of D21.
func SSHKeyTypes() []string {
	return []string{
		ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSA, ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256,
	}
}

// SSHKeyReason is the fixed, closed set of refusal reasons of a key; it is
// the whole detail of the ssh_key_invalid problem.
type SSHKeyReason string

// The refusal reasons.
const (
	// SSHKeyTooLong: the line is longer than MaxSSHKeyLineBytes bytes.
	SSHKeyTooLong SSHKeyReason = "too_long"
	// SSHKeyMalformed: no parseable key (bad base64, bad blob, a type
	// that does not match the blob, a line break or NUL in the line).
	SSHKeyMalformed SSHKeyReason = "malformed"
	// SSHKeyOptions: the line starts with authorized_keys options.
	SSHKeyOptions SSHKeyReason = "options_not_allowed"
	// SSHKeyUnsupportedType: a parseable key of a type outside D21.
	SSHKeyUnsupportedType SSHKeyReason = "unsupported_type"
	// SSHKeyWeakRSA: an RSA key below MinRSABits bits.
	SSHKeyWeakRSA SSHKeyReason = "weak_rsa"
)

// SSHKeyInvalid returns the ssh_key_invalid problem of reason.
func SSHKeyInvalid(reason SSHKeyReason) *problem.Error {
	return problem.New(apierrors.SshKeyInvalid, string(reason))
}

// ParsedSSHKey is an accepted public key.
type ParsedSSHKey struct {
	// Type is one of SSHKeyTypes.
	Type string
	// Blob is the SSH wire encoding of the key (no options, no comment).
	Blob []byte
	// Fingerprint is "SHA256:" and the unpadded base64 of the SHA-256 of
	// Blob (43 characters).
	Fingerprint string
}

// ParseSSHKey parses one authorized_keys line (D21). The error is an
// SSHKeyInvalid problem.
func ParseSSHKey(line string) (ParsedSSHKey, error) {
	if len(line) > MaxSSHKeyLineBytes {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyTooLong)
	}
	// One line only: ParseAuthorizedKey would skip blank and comment
	// lines and read the first key of several.
	if strings.ContainsAny(line, "\r\n\x00") {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
	}
	pub, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil || len(rest) != 0 {
		return ParsedSSHKey{}, SSHKeyInvalid(legacyDSAReason(line))
	}
	if len(options) > 0 {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyOptions)
	}
	// An options field that parses to no options (",", ",,, ") is still
	// an options field (rv0151 F3): the first blank-delimited field must
	// be exactly the key's type.
	fields := strings.TrimLeft(line, " \t")
	if i := strings.IndexAny(fields, " \t"); i < 0 || fields[:i] != pub.Type() {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyOptions)
	}
	return acceptSSHKey(pub)
}

// ParseSSHKeyWire parses a key as the daemon reports it for an SFTP key
// login (AuthenticateSftpKey key_type and key_blob, D22): the wire blob of
// at most MaxSSHKeyLineBytes bytes whose type is keyType, under the same
// type and RSA rules as ParseSSHKey.
func ParseSSHKeyWire(keyType string, blob []byte) (ParsedSSHKey, error) {
	if len(blob) == 0 || len(blob) > MaxSSHKeyLineBytes || len(keyType) > 64 {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
	}
	pub, err := ssh.ParsePublicKey(blob)
	if err != nil {
		if keyType == "ssh-dss" && legacyDSAKey(blob) {
			return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyUnsupportedType)
		}
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
	}
	if pub.Type() != keyType {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
	}
	return acceptSSHKey(pub)
}

// legacyDSAReason preserves the refusal detail after x/crypto v0.59 removed
// DSA parsing. It runs only after the normal parser failed, on a bounded
// single line. It never accepts a key or exposes the upstream parse error.
func legacyDSAReason(line string) SSHKeyReason {
	line = strings.TrimLeft(line, " \t")
	if len(line) == 0 || line[0] == '#' {
		return SSHKeyMalformed
	}
	// Locate the first field, including an options field with quoted spaces.
	end, quoted := 0, false
	for end < len(line) {
		c := line[end]
		if !quoted && (c == ' ' || c == '\t') {
			break
		}
		if c == '"' && (end == 0 || line[end-1] != '\\') {
			quoted = !quoted
		}
		end++
	}
	if quoted || end == len(line) {
		return SSHKeyMalformed
	}
	isDSA := func(data string) bool {
		if i := strings.IndexAny(data, " \t"); i >= 0 {
			data = data[:i]
		}
		blob, err := base64.StdEncoding.DecodeString(data)
		return err == nil && legacyDSAKey(blob)
	}
	data := strings.TrimLeft(line[end:], " \t")
	if line[:end] == "ssh-dss" && isDSA(data) {
		return SSHKeyUnsupportedType
	}
	// Like ParseAuthorizedKey, also try the first field as options after a
	// failed plain-key parse, even when that field itself says ssh-dss.
	if i := strings.IndexAny(data, " \t"); i >= 0 && data[:i] == "ssh-dss" && isDSA(strings.TrimLeft(data[i:], " \t")) {
		return SSHKeyOptions
	}
	return SSHKeyMalformed
}

// legacyDSAKey recognizes only the formerly parseable wire form, so invalid
// DSA data still returns malformed. SSH's maintained wire decoder bounds the
// fields to the input; no DSA key object or verification is restored.
func legacyDSAKey(blob []byte) bool {
	if len(blob) == 0 || len(blob) > MaxSSHKeyLineBytes {
		return false
	}
	var key struct {
		Type       string
		P, Q, G, Y *big.Int
	}
	if err := ssh.Unmarshal(blob, &key); err != nil || key.Type != "ssh-dss" {
		return false
	}
	return key.P.BitLen() == 1024 && key.Q.BitLen() == 160 &&
		key.G.Sign() > 0 && key.G.Cmp(key.P) < 0 &&
		key.Y.Sign() > 0 && key.Y.Cmp(key.P) < 0
}

// acceptSSHKey applies the D21 type list and RSA bounds to a parsed key.
func acceptSSHKey(pub ssh.PublicKey) (ParsedSSHKey, error) {
	t := pub.Type()
	if !sshKeyTypes[t] {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyUnsupportedType)
	}
	if t == ssh.KeyAlgoRSA {
		ck, ok := pub.(ssh.CryptoPublicKey)
		if !ok {
			return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
		}
		rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey)
		if !ok {
			return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
		}
		// x/crypto already refuses moduli above 16384 bits; the upper
		// bound is repeated so it never depends on the library version.
		switch bits := rk.N.BitLen(); {
		case bits < MinRSABits:
			return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyWeakRSA)
		case bits > MaxRSABits:
			return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyMalformed)
		}
	}
	blob := pub.Marshal()
	if len(blob) > MaxSSHKeyLineBytes {
		return ParsedSSHKey{}, SSHKeyInvalid(SSHKeyTooLong)
	}
	return ParsedSSHKey{Type: t, Blob: blob, Fingerprint: ssh.FingerprintSHA256(pub)}, nil
}
