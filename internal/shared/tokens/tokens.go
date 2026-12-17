// Package tokens is the one place where Halvo signs and verifies tokens
// (AGENTS.md §6 "Tokens only via internal/shared/tokens", S-02, S-04).
//
// It provides:
//
//   - data-path tokens (panel → browser → daemon, typ "halvo-data+jwt",
//     signed with the panel key, SPEC-0001 § Data-path token),
//   - node assertions (daemon → panel, typ "halvo-node+jwt", signed with
//     the node key, SPEC-0001 § Node assertion),
//   - opaque one-time tokens "halvo_<kind>_<random>_<checksum>" that are
//     stored only as SHA-256,
//   - the ReplayStore contract for node assertion jti values,
//   - the single-use hook for data-path tokens (SingleUseStore,
//     VerifySingleUse, MemorySingleUseStore; SPEC-0003 D49, D51),
//   - NegativeCases, the signed negative test corpus for S-02.
//
// Both JWT types are parsed and verified with github.com/golang-jwt/jwt/v5,
// restricted to EdDSA (D11). Before the library sees a token, this package
// bounds its size (4 KiB) and checks that header and claims are single JSON
// objects with only the expected members, no duplicate names, the expected
// JSON types and no trailing data (S-07). After the library accepted the
// signature and the registered time claims, this package checks typ, kid,
// nbf = iat, the maximum lifetime, the jti format, the single-string aud,
// the scope enum, srv, perms and the optional dlb claim (literal true, only
// on files.read and files.write, SPEC-0014 D36).
//
// Every credential this package returns is a secret.Secret (S-13).
package tokens

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Limits and tolerances from SPEC-0001 § Limits and D22.
const (
	// MaxTokenBytes bounds every token this package parses.
	MaxTokenBytes = 4 << 10

	// DataPathLifetime is the exact lifetime of an issued data-path token and
	// the maximum lifetime the verifier accepts.
	DataPathLifetime = 10 * time.Minute
	// DataPathLeeway is the clock tolerance on nbf, iat and exp of data-path
	// tokens (D22).
	DataPathLeeway = 5 * time.Second

	// NodeAssertionLifetime is the lifetime of an issued node assertion and
	// the maximum exp - iat the verifier accepts.
	NodeAssertionLifetime = 60 * time.Second
	// NodeAssertionSkew is the clock skew accepted on iat, nbf and exp of
	// node assertions (D22).
	NodeAssertionSkew = 30 * time.Second

	// PanelIssuer is iss of data-path tokens and aud of node assertions.
	PanelIssuer = "halvo-panel"

	// TypeDataPath and TypeNodeAssertion are the JOSE typ header values.
	TypeDataPath      = "halvo-data+jwt"
	TypeNodeAssertion = "halvo-node+jwt"

	// jtiBytes is the number of random bytes in a jti (22 base64url chars).
	jtiBytes = 16
	jtiLen   = 22

	algEdDSA = "EdDSA"
)

// Scope is the scope claim of a data-path token. Every daemon endpoint
// requires exactly one scope (S-02).
type Scope string

// The scope enum (SPEC-0003 D2). The M1 scopes file.upload and file.download
// are gone without aliases; a token carrying them is rejected as unknown.
const (
	ScopeConsole        Scope = "console"
	ScopeFilesRead      Scope = "files.read"
	ScopeFilesWrite     Scope = "files.write"
	ScopeBackupDownload Scope = "backup.download"
	ScopeTransfer       Scope = "transfer"
	// ScopeInstallRead reads the full install log and the install output
	// stream (SPEC-0014 D19, D60); it carries no permissions.
	ScopeInstallRead Scope = "install.read"
	// ScopeConsoleRead is restricted to the HTTP console tail and carries no permissions.
	ScopeConsoleRead Scope = "console.read"
)

// Scopes returns every scope of the enum.
func Scopes() []Scope {
	return []Scope{ScopeConsole, ScopeFilesRead, ScopeFilesWrite, ScopeBackupDownload, ScopeTransfer, ScopeInstallRead, ScopeConsoleRead}
}

// Valid reports whether s is in the scope enum.
func (s Scope) Valid() bool {
	for _, k := range Scopes() {
		if s == k {
			return true
		}
	}
	return false
}

// The data-path permissions. perms is a subset of AllowedPerms(scope).
const (
	PermConsoleCommand   = "console.command"
	PermFilesReadContent = "files.read_content"
	PermFilesCreate      = "files.create"
	PermFilesUpdate      = "files.update"
	PermFilesDelete      = "files.delete"
	PermFilesArchive     = "files.archive"
)

// Perms returns every permission a data-path token may carry in some scope.
func Perms() []string {
	return []string{PermConsoleCommand, PermFilesReadContent, PermFilesCreate, PermFilesUpdate, PermFilesDelete, PermFilesArchive}
}

// AllowedPerms returns the permissions a token of scope may carry (SPEC-0003
// D25): console → console.command; files.read → files.read_content;
// files.write → files.create, files.update, files.delete, files.archive,
// files.read_content; every other scope (backup.download, transfer,
// install.read, console.read) → none. Signer and verifier reject a
// perm outside this list. The result is a fresh slice.
func AllowedPerms(scope Scope) []string {
	switch scope {
	case ScopeConsole:
		return []string{PermConsoleCommand}
	case ScopeFilesRead:
		return []string{PermFilesReadContent}
	case ScopeFilesWrite:
		return []string{PermFilesCreate, PermFilesUpdate, PermFilesDelete, PermFilesArchive, PermFilesReadContent}
	default:
		return []string{}
	}
}

func validPerm(p string) bool {
	for _, k := range Perms() {
		if p == k {
			return true
		}
	}
	return false
}

// MaxVersion is the largest auth_version or grant_generation a token may
// carry (av, gg): the largest integer every JSON implementation represents
// exactly (2^53 − 1, SPEC-0003 § Data-path token).
const MaxVersion = 1<<53 - 1

var (
	// ErrInvalid matches every rejected token.
	ErrInvalid = errors.New("tokens: invalid token")
	// ErrExpired matches a data-path token or node assertion whose only
	// failed check is exp (beyond the leeway). It also matches ErrInvalid.
	ErrExpired = errors.New("tokens: token expired")
	// ErrReplay matches a node assertion whose jti was already recorded. It
	// also matches ErrInvalid.
	ErrReplay = errors.New("tokens: token replayed")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// KeySet maps a key ID (kid) to an Ed25519 public key. The verifier takes one
// key set; there is no rotation logic in M1 (D5).
type KeySet map[string]ed25519.PublicKey

func (ks KeySet) validate() error {
	if len(ks) == 0 {
		return errors.New("tokens: empty key set")
	}
	for kid, k := range ks {
		if kid == "" {
			return errors.New("tokens: empty kid in key set")
		}
		if len(k) != ed25519.PublicKeySize {
			return fmt.Errorf("tokens: key %q is not an Ed25519 public key", kid)
		}
	}
	return nil
}

// privateKey turns a secret holding a 64-byte Ed25519 private key or a
// 32-byte seed into a signing key. The caller must not keep the result.
func privateKey(s secret.Secret) (ed25519.PrivateKey, error) {
	switch s.Len() {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(s.RevealBytes()), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(s.RevealBytes()), nil
	default:
		return nil, errors.New("tokens: signing key is not an Ed25519 private key or seed")
	}
}

func newJTI() string {
	var b [jtiBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func validJTI(s string) bool {
	if len(s) != jtiLen {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == jtiBytes
}

// seconds truncates t to whole seconds, the NumericDate precision.
func seconds(t time.Time) time.Time { return time.Unix(t.Unix(), 0).UTC() }
