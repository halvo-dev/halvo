// Package keys bootstraps and loads the panel's key material (SPEC-0001
// § Behavior 1, § Secret storage, D5, D8; 06 §2):
//
//   - the master key, 32 random bytes in a file outside the database
//     (mode 0600), created exclusively and fsynced, never generated while
//     encrypted data exists (fail closed);
//   - the panel signing key (Ed25519), stored envelope-encrypted: the private
//     key is sealed with a data key (AES-256-GCM), the data key is sealed
//     with the master key. Only the current slot exists in M1; there is no
//     rotation code (D5).
package keys

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/store"
	"github.com/halvo/halvo/internal/shared/envfile"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// MasterKeySize is the size of the master key file.
const MasterKeySize = 32

const (
	// SlotCurrent is the only signing-key slot used in M1 (D5).
	SlotCurrent = "current"

	classSigningKey = "signing_key"
)

var (
	// ErrMasterKeyMissing means the master key file is missing or unreadable
	// while the database holds encrypted data. Never generate a new key then.
	ErrMasterKeyMissing = errors.New("keys: the master key file is missing or unreadable, but the database holds encrypted data; restore the master key (a new key would make the data unreadable)")
	// ErrNoSigningKey means migrate has not bootstrapped a signing key yet.
	ErrNoSigningKey = errors.New("keys: no current signing key; run `halvo migrate` first")
	// ErrMasterKeyMismatch means the master key cannot open the stored data.
	ErrMasterKeyMismatch = errors.New("keys: the master key does not match the encrypted data in the database")
)

// SigningKey is the decrypted current panel signing key.
type SigningKey struct {
	KID     string
	Public  ed25519.PublicKey
	Private secret.Secret // 32-byte Ed25519 seed
}

// EnvCredentialsDirectory is systemd's credentials directory
// (LoadCredential=, SPEC-0012 D42): the packaged unit hands the master key
// over as the credential master.key there (HALVO_MASTER_KEY_FILE=%d/master.key).
const EnvCredentialsDirectory = "CREDENTIALS_DIRECTORY"

// LoadMasterKey reads the master key file of exactly MasterKeySize bytes
// through envfile.ReadSecret, the one secret-file reader (SPEC-0014 D5,
// D43, D69; TASK-0135 review H1): a direct child of the process's
// $CREDENTIALS_DIRECTORY is read as credential:<name> (systemd creates it
// root 0440 with an ACL for a non-root unit), any other path with the
// secret-file rule (owner root or the service user, 0600 or 0400, or 0440
// of the service user's group; no ACL, no symlink, safe directories). A
// missing file returns an error matching fs.ErrNotExist.
func LoadMasterKey(path string) (secret.Secret, error) {
	if path == "" {
		return secret.Secret{}, errors.New("keys: no master key file configured")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("keys: master key path: %w", err)
	}
	ref, credentialsDir := abs, ""
	if dir := os.Getenv(EnvCredentialsDirectory); dir != "" && filepath.IsAbs(dir) && filepath.Dir(abs) == filepath.Clean(dir) {
		ref, credentialsDir = envfile.CredentialPrefix+filepath.Base(abs), filepath.Clean(dir)
	}
	key, err := envfile.ReadSecret(ref, credentialsDir, MasterKeySize+1)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("keys: master key: %w", err)
	}
	if key.Len() != MasterKeySize {
		return secret.Secret{}, fmt.Errorf("keys: master key file must hold exactly %d bytes", MasterKeySize)
	}
	return key, nil
}

// createMasterKey creates the master key file exclusively: the random key
// goes into a temporary file opened with O_CREAT|O_EXCL and mode 0600, which
// is fsynced and then hard-linked to path. The link fails if path exists, so
// two concurrent bootstraps never overwrite each other and nobody reads a
// partially written key. The directory is fsynced afterwards.
func createMasterKey(path string) (secret.Secret, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return secret.Secret{}, fmt.Errorf("keys: create master key directory: %w", err)
	}
	key := make([]byte, MasterKeySize)
	if _, err := rand.Read(key); err != nil {
		return secret.Secret{}, fmt.Errorf("keys: random: %w", err)
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%s.tmp", filepath.Base(path), ids.New(ids.Key)))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // path derived from the operator's
	if err != nil {
		return secret.Secret{}, fmt.Errorf("keys: create master key: %w", err)
	}
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		return secret.Secret{}, fmt.Errorf("keys: write master key: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return secret.Secret{}, fmt.Errorf("keys: fsync master key: %w", err)
	}
	if err := f.Close(); err != nil {
		return secret.Secret{}, fmt.Errorf("keys: close master key: %w", err)
	}
	if err := os.Link(tmp, path); err != nil {
		return secret.Secret{}, fmt.Errorf("keys: install master key: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return secret.Secret{}, err
	}
	return secret.FromBytes(key), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // directory of the configured key path
	if err != nil {
		return fmt.Errorf("keys: open key directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("keys: fsync key directory: %w", err)
	}
	return nil
}

// Bootstrap ensures the master key file and the current signing key exist
// (`halvo migrate`). Both steps are atomic and safe to run concurrently.
func Bootstrap(ctx context.Context, pool *pgxpool.Pool, masterKeyPath string, clk clock.Clock, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	q := store.New(pool)
	mk, err := LoadMasterKey(masterKeyPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		n, cerr := q.CountEncryptedRecords(ctx)
		if cerr != nil {
			return fmt.Errorf("keys: count encrypted records: %w", cerr)
		}
		if n > 0 {
			return ErrMasterKeyMissing
		}
		mk, err = createMasterKey(masterKeyPath)
		if errors.Is(err, fs.ErrExist) {
			// A concurrent bootstrap installed it first.
			mk, err = LoadMasterKey(masterKeyPath)
		}
		if err != nil {
			return err
		}
		logger.Info("master key created", "path", masterKeyPath)
	case err != nil:
		if n, cerr := q.CountEncryptedRecords(ctx); cerr == nil && n > 0 {
			return errors.Join(ErrMasterKeyMissing, err)
		}
		return err
	}

	if _, err := loadSigningKey(ctx, q, mk); err == nil {
		return nil
	} else if !errors.Is(err, ErrNoSigningKey) {
		return err
	}
	created, err := createSigningKey(ctx, pool, mk, clk.Now())
	if err != nil {
		return err
	}
	if created != "" {
		logger.Info("signing key created", "kid", created)
	}
	// Whoever won, the stored key must open with this master key.
	_, err = loadSigningKey(ctx, q, mk)
	return err
}

// createSigningKey inserts a new current signing key with its data key in
// one transaction. The unique slot index lets exactly one of several
// concurrent bootstraps win; the others roll back and return "".
func createSigningKey(ctx context.Context, pool *pgxpool.Pool, mk secret.Secret, now time.Time) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("keys: generate signing key: %w", err)
	}
	seed := secret.FromBytes(priv.Seed())
	dataKey := make([]byte, 32)
	if _, err := rand.Read(dataKey); err != nil {
		return "", fmt.Errorf("keys: random: %w", err)
	}
	dataKeyID := ids.New(ids.Key)
	kid := ids.New(ids.Key)
	wrapped, err := seal(mk.RevealBytes(), dataKey, dataKeyAAD(dataKeyID, classSigningKey))
	if err != nil {
		return "", err
	}
	ciphertext, err := seal(dataKey, seed.RevealBytes(), signingKeyAAD(kid))
	if err != nil {
		return "", err
	}
	won := false
	errLost := errors.New("lost bootstrap race")
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.InsertDataKey(ctx, store.InsertDataKeyParams{ID: dataKeyID, Class: classSigningKey, Wrapped: wrapped, CreatedAt: now}); err != nil {
			return fmt.Errorf("keys: insert data key: %w", err)
		}
		n, err := q.InsertSigningKey(ctx, store.InsertSigningKeyParams{
			Kid: kid, Slot: SlotCurrent, PublicKey: pub, PrivateKeyCiphertext: ciphertext,
			DataKeyID: dataKeyID, CreatedAt: now,
		})
		if err != nil {
			return fmt.Errorf("keys: insert signing key: %w", err)
		}
		if n == 0 {
			return errLost // roll back the unused data key
		}
		won = true
		return nil
	})
	if errors.Is(err, errLost) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !won {
		return "", nil
	}
	return kid, nil
}

// LoadSigning loads and decrypts the current signing key (`halvo serve`).
// It fails closed: a missing master key with encrypted data present returns
// ErrMasterKeyMissing, and nothing is ever generated here.
func LoadSigning(ctx context.Context, pool *pgxpool.Pool, masterKeyPath string) (*SigningKey, error) {
	q := store.New(pool)
	mk, err := LoadMasterKey(masterKeyPath)
	if err != nil {
		n, cerr := q.CountEncryptedRecords(ctx)
		if cerr != nil {
			return nil, fmt.Errorf("keys: count encrypted records: %w", cerr)
		}
		if n > 0 {
			return nil, errors.Join(ErrMasterKeyMissing, err)
		}
		return nil, errors.Join(ErrNoSigningKey, err)
	}
	return loadSigningKey(ctx, q, mk)
}

func loadSigningKey(ctx context.Context, q *store.Queries, mk secret.Secret) (*SigningKey, error) {
	row, err := q.GetSigningKey(ctx, SlotCurrent)
	if db.IsNoRows(err) {
		return nil, ErrNoSigningKey
	}
	if err != nil {
		return nil, fmt.Errorf("keys: read signing key: %w", err)
	}
	dataKey, err := open(mk.RevealBytes(), row.Wrapped, dataKeyAAD(row.DataKeyID, classSigningKey))
	if err != nil {
		return nil, ErrMasterKeyMismatch
	}
	seed, err := open(dataKey, row.PrivateKeyCiphertext, signingKeyAAD(row.Kid))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, ErrMasterKeyMismatch
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey) //nolint:forcetypeassert // ed25519 API contract
	if !pub.Equal(ed25519.PublicKey(row.PublicKey)) {
		return nil, errors.New("keys: stored public key does not match the private key")
	}
	return &SigningKey{KID: row.Kid, Public: pub, Private: secret.FromBytes(seed)}, nil
}

func dataKeyAAD(id, class string) []byte { return []byte("halvo/data-key/v1/" + class + "/" + id) }
func signingKeyAAD(kid string) []byte    { return []byte("halvo/signing-key/v1/" + kid) }

// seal encrypts plaintext with AES-256-GCM under key; the output is
// nonce || ciphertext.
func seal(key, plaintext, aad []byte) ([]byte, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("keys: random: %w", err)
	}
	return aead.Seal(nonce, nonce, plaintext, aad), nil
}

func open(key, sealed, aad []byte) ([]byte, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("keys: ciphertext too short")
	}
	return aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], aad)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("keys: AES-256 needs a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("keys: aes: %w", err)
	}
	return cipher.NewGCM(block)
}
