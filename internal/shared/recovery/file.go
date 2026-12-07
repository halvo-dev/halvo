package recovery

import (
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	fileFormat   = "halvo.recovery/v1"
	hpkeInfo     = "halvo restic recovery v1"
	maxFileBytes = 4096
)

var (
	repositoryPattern  = regexp.MustCompile(`^brp_[0-9a-z]{26}$`)
	serverPattern      = regexp.MustCompile(`^srv_[0-9a-z]{26}$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// time.Parse also accepts commas, one-digit hours and out-of-range zone
	// offsets; the file contract requires RFC 3339's stricter lexical form.
	timestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
	base64url        = base64.RawURLEncoding.Strict()
	errFile          = errors.New("recovery: invalid v1 file")
)

// File uses the frozen generated wire fields of recovery-file.v1.schema.json.
// Wrap fills its cryptographic fields; the caller must set OriginServerId and
// CreatedAt (RFC 3339) from repository metadata before serialization. Those two
// informational fields are not authenticated by v1; only RepositoryId is AAD.
type File backup.RecoveryFile

// Wrap encrypts a recovery password to pub using fresh HPKE base-mode entropy.
// No secret is retained in File. Metadata is supplied by the caller (see File).
func Wrap(pub PublicKey, repositoryID string, password secret.Secret) (File, error) {
	if !repositoryPattern.MatchString(repositoryID) || password.Len() > 1520 {
		return File{}, errFile
	}
	pk, err := recoveryKEM().NewPublicKey(pub)
	if err != nil {
		return File{}, errors.New("recovery: invalid public key")
	}
	enc, sender, err := hpke.NewSender(pk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte(hpkeInfo))
	if err != nil {
		return File{}, errors.New("recovery: encryption failed")
	}
	plaintext := password.RevealBytes()
	defer clear(plaintext)
	ciphertext, err := sender.Seal([]byte(repositoryID), plaintext)
	if err != nil {
		return File{}, errors.New("recovery: encryption failed")
	}
	f := File{
		Format: fileFormat, RepositoryId: repositoryID,
		RecipientFingerprint: pub.Fingerprint(),
		Enc:                  base64url.EncodeToString(enc), Ciphertext: base64url.EncodeToString(ciphertext),
	}
	f.Suite.Kem = "DHKEM(X25519, HKDF-SHA256)"
	f.Suite.Kdf = "HKDF-SHA256"
	f.Suite.Aead = "ChaCha20Poly1305"
	return f, nil
}

// Unwrap decrypts a File with the offline private key. Wrong recipients, AAD,
// encapsulations, ciphertexts or suites fail without returning plaintext.
// In-memory results from Wrap may omit metadata; serialized files may not.
func Unwrap(priv hpke.PrivateKey, f File) (secret.Secret, error) {
	if err := f.validate(false); err != nil {
		return secret.Secret{}, err
	}
	if priv == nil || priv.KEM().ID() != recoveryKEM().ID() || PublicKey(priv.PublicKey().Bytes()).Fingerprint() != f.RecipientFingerprint {
		return secret.Secret{}, errors.New("recovery: recipient mismatch")
	}
	enc, _ := base64url.DecodeString(f.Enc) // validate checked canonical encoding.
	ciphertext, _ := base64url.DecodeString(f.Ciphertext)
	recipient, err := hpke.NewRecipient(enc, priv, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte(hpkeInfo))
	if err != nil {
		return secret.Secret{}, errors.New("recovery: decryption failed")
	}
	plaintext, err := recipient.Open([]byte(f.RepositoryId), ciphertext)
	defer clear(plaintext)
	if err != nil {
		return secret.Secret{}, errors.New("recovery: decryption failed")
	}
	return secret.FromBytes(plaintext), nil
}

func (f File) validate(metadataRequired bool) error {
	if f.Format != fileFormat || !repositoryPattern.MatchString(f.RepositoryId) ||
		!fingerprintPattern.MatchString(f.RecipientFingerprint) ||
		f.Suite.Kem != "DHKEM(X25519, HKDF-SHA256)" || f.Suite.Kdf != "HKDF-SHA256" || f.Suite.Aead != "ChaCha20Poly1305" {
		return errFile
	}
	if (metadataRequired || f.OriginServerId != "") && !serverPattern.MatchString(f.OriginServerId) {
		return errFile
	}
	if metadataRequired || f.CreatedAt != "" {
		if !timestampPattern.MatchString(f.CreatedAt) {
			return errFile
		}
		if _, err := time.Parse(time.RFC3339Nano, f.CreatedAt); err != nil {
			return errFile
		}
	}
	if len(f.Enc) != 43 || len(f.Ciphertext) < 22 || len(f.Ciphertext) > 2048 {
		return errFile
	}
	enc, err := base64url.DecodeString(f.Enc)
	if err != nil || len(enc) != 32 || base64url.EncodeToString(enc) != f.Enc {
		return errFile
	}
	ciphertext, err := base64url.DecodeString(f.Ciphertext)
	if err != nil || len(ciphertext) < 16 || base64url.EncodeToString(ciphertext) != f.Ciphertext {
		return errFile
	}
	return nil
}

// MarshalJSON emits a schema-valid v1 file of at most 4 KiB, or fails closed.
func (f File) MarshalJSON() ([]byte, error) {
	if err := f.validate(true); err != nil {
		return nil, err
	}
	b, err := json.Marshal(backup.RecoveryFile(f))
	if err != nil || len(b) > maxFileBytes {
		return nil, errFile
	}
	return b, nil
}

// UnmarshalJSON parses only the closed v1 schema, with at most 4 KiB of UTF-8
// JSON and two object levels. Unknown, duplicate, case-folded, null and missing
// fields are rejected. Errors never include attacker-controlled input.
func (f *File) UnmarshalJSON(data []byte) error {
	*f = File{}
	if len(data) > maxFileBytes || !utf8.Valid(data) {
		return errFile
	}
	var next File
	d, err := strictjson.NewDecoder(data, strictjson.Limits{MaxBytes: maxFileBytes, MaxDepth: 2})
	if err != nil {
		return errFile
	}
	fields := map[string]*string{
		"format": &next.Format, "repository_id": &next.RepositoryId,
		"origin_server_id": &next.OriginServerId, "created_at": &next.CreatedAt,
		"recipient_fingerprint": &next.RecipientFingerprint, "enc": &next.Enc, "ciphertext": &next.Ciphertext,
	}
	if err := decodeObject(d, fields, &next); err != nil {
		return errFile
	}
	if err := d.End(); err != nil {
		return errFile
	}
	if err := next.validate(true); err != nil {
		return err
	}
	*f = next
	return nil
}

// decodeObject has no recursive grammar: suite is the only nested object and
// contains three strings. Every other value must be a string token.
func decodeObject(d *strictjson.Decoder, fields map[string]*string, file *File) error {
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return errFile
	}
	seenSuite := false
	for d.More() {
		t, err = d.Token()
		if err != nil {
			return errFile
		}
		name, ok := t.(string)
		if !ok {
			return errFile
		}
		if name == "suite" && file != nil && !seenSuite {
			seenSuite = true
			if err := decodeObject(d, map[string]*string{"kem": &file.Suite.Kem, "kdf": &file.Suite.Kdf, "aead": &file.Suite.Aead}, nil); err != nil {
				return err
			}
			continue
		}
		value, ok := fields[name]
		if !ok {
			return errFile
		}
		t, err = d.Token()
		if err != nil {
			return errFile
		}
		s, ok := t.(string)
		if !ok {
			return errFile
		}
		*value = s
		delete(fields, name)
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') || len(fields) != 0 || (file != nil && !seenSuite) {
		return errFile
	}
	return nil
}
