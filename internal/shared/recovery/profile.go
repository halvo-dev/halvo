package recovery

import (
	"crypto/hpke"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// Panel profile envelope, SPEC-0006 D116. The suite is D10's; info and AAD
// differ from the recovery file's, so neither ever opens as the other.
const (
	ProfileFormat        = "halvo.panel-profile/v1"
	ProfileContentFormat = "halvo.panel-profile-content/v1"
	// ProfileVersion is the plaintext major version this build writes and
	// the highest it reads (D117 migration rule).
	ProfileVersion = 1
	// MaxProfilePlaintext bounds the compact plaintext (D117).
	MaxProfilePlaintext = 8 << 20
	// MaxProfileFileBytes bounds the serialized envelope (D116).
	MaxProfileFileBytes = 12 << 20
	// ProfileDir is the directory below a target root (D118).
	ProfileDir = ".halvo-profile"

	profileInfo       = "halvo panel profile v1"
	profileTimeLayout = "2006-01-02T15:04:05Z"
	profileNameLayout = "20060102T150405Z"
)

var (
	instancePattern    = regexp.MustCompile(`^ins_[0-9a-z]{26}$`)
	profileNamePattern = regexp.MustCompile(`^(ins_[0-9a-z]{26})\.([0-9]{8}T[0-9]{6}Z)\.json$`)
	halvoVersionRegexp = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)

	// ErrProfileTooLarge refuses a plaintext above MaxProfilePlaintext
	// before anything is encrypted (D117).
	ErrProfileTooLarge = errors.New("recovery: panel profile plaintext exceeds its size limit")
	errProfile         = errors.New("recovery: invalid panel profile file")
)

// NewerProfileError refuses a profile whose plaintext major version is above
// ProfileVersion (D117). It is returned before any decryption.
type NewerProfileError struct{ Version int64 }

func (e NewerProfileError) Error() string {
	return fmt.Sprintf("recovery: panel profile version %d needs a newer Halvo (this build reads versions 1 to %d)", e.Version, ProfileVersion)
}

// ProfileFile uses the generated wire fields of panel-profile.v1.schema.json.
type ProfileFile backup.PanelProfile

// ValidInstanceID reports whether id is a panel instance ID (D116).
func ValidInstanceID(id string) bool { return instancePattern.MatchString(id) }

// ProfileTime renders t as D116's created_at: UTC with whole seconds.
func ProfileTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(profileTimeLayout) }

// ProfileName returns D118's file name for an instance and created_at.
func ProfileName(instanceID, createdAt string) (string, error) {
	t, err := time.Parse(profileTimeLayout, createdAt)
	if err != nil || !instancePattern.MatchString(instanceID) || t.Format(profileTimeLayout) != createdAt {
		return "", errProfile
	}
	return instanceID + "." + t.Format(profileNameLayout) + ".json", nil
}

// ParseProfileName returns the instance ID and created_at a D118 file name
// encodes. The grammar admits no separator, no dot segment and no other
// suffix, so a valid name is always one entry directly below ProfileDir.
func ParseProfileName(name string) (instanceID, createdAt string, ok bool) {
	m := profileNamePattern.FindStringSubmatch(name)
	if m == nil {
		return "", "", false
	}
	t, err := time.Parse(profileNameLayout, m[2])
	if err != nil || t.Format(profileNameLayout) != m[2] {
		return "", "", false
	}
	return m[1], t.Format(profileTimeLayout), true
}

func profileAAD(instanceID, createdAt string) []byte {
	return []byte(instanceID + "\n" + createdAt)
}

// SealProfile encrypts a panel-profile plaintext to pub (D116). The plaintext
// must already satisfy CheckProfileContent; a larger one is refused with
// ErrProfileTooLarge before any encryption.
func SealProfile(pub PublicKey, instanceID string, createdAt time.Time, halvoVersion string, plaintext []byte) (ProfileFile, error) {
	if len(plaintext) > MaxProfilePlaintext {
		return ProfileFile{}, ErrProfileTooLarge
	}
	created := ProfileTime(createdAt)
	if !instancePattern.MatchString(instanceID) || !halvoVersionRegexp.MatchString(halvoVersion) || len(plaintext) == 0 {
		return ProfileFile{}, errProfile
	}
	pk, err := recoveryKEM().NewPublicKey(pub)
	if err != nil {
		return ProfileFile{}, errors.New("recovery: invalid public key")
	}
	enc, sender, err := hpke.NewSender(pk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte(profileInfo))
	if err != nil {
		return ProfileFile{}, errors.New("recovery: encryption failed")
	}
	ciphertext, err := sender.Seal(profileAAD(instanceID, created), plaintext)
	if err != nil {
		return ProfileFile{}, errors.New("recovery: encryption failed")
	}
	f := ProfileFile{
		Format: ProfileFormat, InstanceId: instanceID, ProfileVersion: ProfileVersion, HalvoVersion: halvoVersion,
		CreatedAt: created, RecipientFingerprint: pub.Fingerprint(),
		Enc: base64url.EncodeToString(enc), Ciphertext: base64url.EncodeToString(ciphertext),
	}
	f.Suite.Kem = "DHKEM(X25519, HKDF-SHA256)"
	f.Suite.Kdf = "HKDF-SHA256"
	f.Suite.Aead = "ChaCha20Poly1305"
	return f, nil
}

// OpenProfile decrypts f with the offline private key. A newer major version
// is refused with NewerProfileError before decryption; a foreign recipient,
// another instance or created_at (AAD), a truncated or tampered ciphertext
// and a recovery file's info all fail without returning plaintext.
func OpenProfile(priv hpke.PrivateKey, f ProfileFile) ([]byte, error) {
	if f.ProfileVersion > ProfileVersion && f.ProfileVersion <= 9999 {
		return nil, NewerProfileError{Version: f.ProfileVersion}
	}
	if _, err := f.encode(); err != nil {
		return nil, err
	}
	if priv == nil || priv.KEM().ID() != recoveryKEM().ID() || PublicKey(priv.PublicKey().Bytes()).Fingerprint() != f.RecipientFingerprint {
		return nil, errors.New("recovery: recipient mismatch")
	}
	enc, _ := base64url.DecodeString(f.Enc) // encode checked canonical encoding.
	ciphertext, _ := base64url.DecodeString(f.Ciphertext)
	recipient, err := hpke.NewRecipient(enc, priv, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), []byte(profileInfo))
	if err != nil {
		return nil, errors.New("recovery: decryption failed")
	}
	plaintext, err := recipient.Open(profileAAD(f.InstanceId, f.CreatedAt), ciphertext)
	if err != nil {
		return nil, errors.New("recovery: decryption failed")
	}
	return plaintext, nil
}

// Name is the D118 file name of f.
func (f ProfileFile) Name() (string, error) { return ProfileName(f.InstanceId, f.CreatedAt) }

// encode serializes f and validates it against the closed schema, including
// the canonical base64url of enc and ciphertext and the 12 MiB bound.
func (f ProfileFile) encode() ([]byte, error) {
	b, err := json.Marshal(backup.PanelProfile(f))
	if err != nil {
		return nil, errProfile
	}
	if err := profileSchema.check(backup.PanelProfileSchema, b, MaxProfileFileBytes, 2); err != nil {
		return nil, errProfile
	}
	if _, err := ProfileName(f.InstanceId, f.CreatedAt); err != nil {
		return nil, errProfile
	}
	enc, err := base64url.DecodeString(f.Enc)
	if err != nil || len(enc) != 32 {
		return nil, errProfile
	}
	ciphertext, err := base64url.DecodeString(f.Ciphertext)
	if err != nil || len(ciphertext) < 16 || len(ciphertext) > MaxProfilePlaintext+16 {
		return nil, errProfile
	}
	return b, nil
}

// MarshalJSON emits a schema-valid D116 file of at most 12 MiB, or fails closed.
func (f ProfileFile) MarshalJSON() ([]byte, error) { return f.encode() }

// UnmarshalJSON parses only the closed D116 schema: at most 12 MiB of UTF-8
// JSON, two object levels, no unknown, duplicate, case-folded, null or
// missing member. A newer profile_version still parses so that OpenProfile
// can name it. Errors never include attacker-controlled input.
func (f *ProfileFile) UnmarshalJSON(data []byte) error {
	*f = ProfileFile{}
	if err := profileSchema.check(backup.PanelProfileSchema, data, MaxProfileFileBytes, 2); err != nil {
		return errProfile
	}
	var next backup.PanelProfile
	if err := strictjson.UnmarshalKnown(data, &next, strictjson.Limits{MaxBytes: MaxProfileFileBytes, MaxDepth: 2}); err != nil {
		return errProfile
	}
	if _, err := ProfileFile(next).encode(); err != nil {
		return errProfile
	}
	*f = ProfileFile(next)
	return nil
}

// OpenProfileContent is OpenProfile for an offline reader (D121): it also
// validates the plaintext against the v1 content schema and checks that the
// plaintext's instance_id, created_at and profile_version are the envelope's.
func OpenProfileContent(priv hpke.PrivateKey, f ProfileFile) ([]byte, error) {
	plaintext, err := OpenProfile(priv, f)
	if err != nil {
		return nil, err
	}
	if err := CheckProfileContent(plaintext); err != nil {
		return nil, errProfile
	}
	var head struct {
		ProfileVersion int64  `json:"profile_version"`
		InstanceID     string `json:"instance_id"`
		CreatedAt      string `json:"created_at"`
	}
	if err := strictjson.Unmarshal(plaintext, &head, strictjson.Limits{MaxBytes: MaxProfilePlaintext, MaxDepth: 8}); err != nil ||
		head.ProfileVersion != f.ProfileVersion || head.InstanceID != f.InstanceId || head.CreatedAt != f.CreatedAt {
		return nil, errors.New("recovery: panel profile plaintext does not match its envelope")
	}
	return plaintext, nil
}
