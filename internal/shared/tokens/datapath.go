package tokens

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

var (
	dataPathHeader = map[string]jsonKind{"alg": kindString, "typ": kindString, "kid": kindString}
	dataPathClaims = map[string]jsonKind{
		"iss": kindString, "aud": kindString, "sub": kindString, "srv": kindString,
		"scope": kindString, "perms": kindStringArray, "av": kindVersion, "gg": kindVersion,
		"iat": kindInteger, "nbf": kindInteger, "exp": kindInteger, "jti": kindString,
	}
	// dataPathOptionalClaims may appear in a data-path token: dlb only as the
	// literal true (SPEC-0014 D36), so a token without it carries the same
	// claim set as the tokens this package issued before the claim existed.
	dataPathOptionalClaims = map[string]jsonKind{"dlb": kindTrue}
)

// DenylistBypassAllowed reports whether a data-path token of scope may carry
// the dlb claim (SPEC-0014 D36): only files.read and files.write. Signer and
// verifier reject dlb on every other scope.
func DenylistBypassAllowed(scope Scope) bool {
	return scope == ScopeFilesRead || scope == ScopeFilesWrite
}

// DataPathRequest is what the panel puts into a data-path token.
type DataPathRequest struct {
	NodeID   string // aud
	UserID   string // sub
	ServerID string // srv
	Scope    Scope
	Perms    []string // subset of AllowedPerms(Scope); nil means none
	// AuthVersion (av) is the user's auth_version and GrantGeneration (gg)
	// the server's grant_generation at issue (SPEC-0003 D28, D47). Both are
	// required, 1 … MaxVersion.
	AuthVersion     uint64
	GrantGeneration uint64
	// Lifetime is exp - iat in whole seconds, 1 s … DataPathLifetime; 0
	// means DataPathLifetime (D49: download tokens live 60 s).
	Lifetime time.Duration
	// DenylistBypass sets the signed claim dlb: true (SPEC-0014 D36): the
	// daemon's File API then skips the egg file denylist for this token
	// (never SFTP). Only allowed on files.read and files.write; false (the
	// default) leaves the claim out. Deciding who gets it (a human session
	// holding admin.servers.files on the server's node, never an API key,
	// D66) is the caller's job.
	DenylistBypass bool
}

// DataPathClaims are the verified claims of a data-path token.
type DataPathClaims struct {
	KeyID    string
	Issuer   string
	NodeID   string // aud
	UserID   string // sub
	ServerID string // srv
	Scope    Scope
	Perms    []string
	// AuthVersion (av) and GrantGeneration (gg) are compared with the
	// daemon's revocation watermark (D47).
	AuthVersion     uint64
	GrantGeneration uint64
	// DenylistBypass is the verified dlb claim (SPEC-0014 D36); true only
	// on files.read and files.write tokens.
	DenylistBypass bool
	IssuedAt       time.Time
	NotBefore      time.Time
	ExpiresAt      time.Time
	ID             string // jti
}

// HasPerm reports whether the token grants perm.
func (c DataPathClaims) HasPerm(perm string) bool { return slices.Contains(c.Perms, perm) }

// DataPathSigner signs data-path tokens with the panel's current key.
type DataPathSigner struct {
	kid string
	key secret.Secret
}

// NewDataPathSigner returns a signer for the key with ID kid. signingKey
// holds a 64-byte Ed25519 private key or its 32-byte seed.
func NewDataPathSigner(kid string, signingKey secret.Secret) (*DataPathSigner, error) {
	if kid == "" {
		return nil, errors.New("tokens: empty kid")
	}
	if _, err := privateKey(signingKey); err != nil {
		return nil, err
	}
	return &DataPathSigner{kid: kid, key: signingKey}, nil
}

// Sign issues a data-path token valid from now (truncated to seconds) for
// DataPathLifetime.
func (s *DataPathSigner) Sign(req DataPathRequest, now time.Time) (secret.Secret, DataPathClaims, error) {
	if err := checkRequest(req); err != nil {
		return secret.Secret{}, DataPathClaims{}, err
	}
	perms := append([]string{}, req.Perms...)
	av, gg := req.AuthVersion, req.GrantGeneration
	lifetime := req.Lifetime
	if lifetime == 0 {
		lifetime = DataPathLifetime
	}
	iat := seconds(now)
	c := &claims{
		Issuer:          PanelIssuer,
		Audience:        req.NodeID,
		Subject:         req.UserID,
		Server:          req.ServerID,
		Scope:           string(req.Scope),
		Perms:           &perms,
		AuthVersion:     &av,
		GrantGeneration: &gg,
		DenylistBypass:  req.DenylistBypass,
		IssuedAt:        jwt.NewNumericDate(iat),
		NotBefore:       jwt.NewNumericDate(iat),
		ExpiresAt:       jwt.NewNumericDate(iat.Add(lifetime)),
		ID:              newJTI(),
	}
	key, err := privateKey(s.key)
	if err != nil {
		return secret.Secret{}, DataPathClaims{}, err
	}
	token, err := sign(TypeDataPath, s.kid, c, key)
	if err != nil {
		return secret.Secret{}, DataPathClaims{}, fmt.Errorf("tokens: sign data-path token: %w", err)
	}
	return secret.New(token), dataPathResult(s.kid, c), nil
}

func checkRequest(req DataPathRequest) error {
	switch {
	case !ids.Valid(ids.Node, req.NodeID):
		return errors.New("tokens: NodeID is not a node ID")
	case !ids.Valid(ids.User, req.UserID):
		return errors.New("tokens: UserID is not a user ID")
	case !ids.Valid(ids.Server, req.ServerID):
		return errors.New("tokens: ServerID is not a server ID")
	case !req.Scope.Valid():
		return fmt.Errorf("tokens: unknown scope %q", req.Scope)
	case !validVersion(req.AuthVersion):
		return errors.New("tokens: AuthVersion must be in [1, 2^53-1]")
	case !validVersion(req.GrantGeneration):
		return errors.New("tokens: GrantGeneration must be in [1, 2^53-1]")
	case req.Lifetime < 0 || req.Lifetime > DataPathLifetime || req.Lifetime%time.Second != 0:
		return fmt.Errorf("tokens: Lifetime must be whole seconds in [1 s, %s]", DataPathLifetime)
	case req.DenylistBypass && !DenylistBypassAllowed(req.Scope):
		return fmt.Errorf("tokens: DenylistBypass is not allowed for scope %q", req.Scope)
	}
	return checkPerms(req.Scope, req.Perms)
}

func validVersion(v uint64) bool { return v >= 1 && v <= MaxVersion }

// checkPerms rejects unknown and duplicate permissions and every permission
// that scope does not allow (D25).
func checkPerms(scope Scope, perms []string) error {
	allowed := AllowedPerms(scope)
	for i, p := range perms {
		if !validPerm(p) {
			return fmt.Errorf("tokens: unknown permission %q", p)
		}
		if !slices.Contains(allowed, p) {
			return fmt.Errorf("tokens: permission %q is not allowed for scope %q", p, scope)
		}
		if slices.Contains(perms[:i], p) {
			return fmt.Errorf("tokens: duplicate permission %q", p)
		}
	}
	return nil
}

// DataPathVerifier verifies data-path tokens on a daemon (fail closed).
type DataPathVerifier struct {
	nodeID string
	keys   KeySet
	now    func() time.Time
}

// NewDataPathVerifier returns a verifier for the daemon with ID nodeID that
// trusts the panel keys in keys. A nil now uses time.Now.
func NewDataPathVerifier(nodeID string, keys KeySet, now func() time.Time) (*DataPathVerifier, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return nil, errors.New("tokens: nodeID is not a node ID")
	}
	if err := keys.validate(); err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	cp := make(KeySet, len(keys))
	for kid, k := range keys {
		cp[kid] = append(ed25519.PublicKey(nil), k...)
	}
	return &DataPathVerifier{nodeID: nodeID, keys: cp, now: now}, nil
}

// Verify checks token for an endpoint that requires exactly scope on the
// server serverID. Every failure matches ErrInvalid; an otherwise valid but
// expired token also matches ErrExpired.
func (v *DataPathVerifier) Verify(token string, scope Scope, serverID string) (DataPathClaims, error) {
	if !scope.Valid() {
		return DataPathClaims{}, fmt.Errorf("tokens: endpoint scope %q is not in the enum", scope)
	}
	p := profile{
		typ:            TypeDataPath,
		header:         dataPathHeader,
		claims:         dataPathClaims,
		optionalClaims: dataPathOptionalClaims,
		issuer:         PanelIssuer,
		audience:       v.nodeID,
		leeway:         DataPathLeeway,
		lifetime:       DataPathLifetime,
		key: func(header, _ object) (ed25519.PublicKey, error) {
			k, ok := v.keys[header.str("kid")]
			if !ok {
				return nil, invalid("unknown kid")
			}
			return k, nil
		},
		check: func(c *claims) error { return v.checkClaims(c, scope, serverID) },
	}
	c, header, err := verify(p, token, v.now())
	if err != nil {
		return DataPathClaims{}, err
	}
	return dataPathResult(header.str("kid"), c), nil
}

func (v *DataPathVerifier) checkClaims(c *claims, scope Scope, serverID string) error {
	switch {
	case c.Issuer != PanelIssuer:
		return invalid("wrong iss")
	case c.Audience != v.nodeID:
		return invalid("wrong aud")
	case !ids.Valid(ids.User, c.Subject):
		return invalid("sub is not a user ID")
	case !ids.Valid(ids.Server, c.Server):
		return invalid("srv is not a server ID")
	case c.Server != serverID:
		return invalid("srv does not match the requested server")
	case !Scope(c.Scope).Valid():
		return invalid("scope is not in the enum")
	case Scope(c.Scope) != scope:
		return invalid("scope %q is not the endpoint scope", c.Scope)
	case c.Perms == nil:
		return invalid("perms missing")
	case c.AuthVersion == nil || !validVersion(*c.AuthVersion):
		return invalid("av missing or out of range")
	case c.GrantGeneration == nil || !validVersion(*c.GrantGeneration):
		return invalid("gg missing or out of range")
	case c.DenylistBypass && !DenylistBypassAllowed(Scope(c.Scope)):
		return invalid("dlb is not allowed for scope %q", c.Scope)
	}
	if err := checkPerms(Scope(c.Scope), *c.Perms); err != nil {
		return invalid("%v", err)
	}
	return nil
}

func dataPathResult(kid string, c *claims) DataPathClaims {
	var perms []string
	if c.Perms != nil {
		perms = append([]string{}, *c.Perms...)
	}
	var av, gg uint64
	if c.AuthVersion != nil {
		av = *c.AuthVersion
	}
	if c.GrantGeneration != nil {
		gg = *c.GrantGeneration
	}
	return DataPathClaims{
		KeyID:           kid,
		Issuer:          c.Issuer,
		NodeID:          c.Audience,
		UserID:          c.Subject,
		ServerID:        c.Server,
		Scope:           Scope(c.Scope),
		Perms:           perms,
		AuthVersion:     av,
		GrantGeneration: gg,
		DenylistBypass:  c.DenylistBypass,
		IssuedAt:        c.IssuedAt.UTC(),
		NotBefore:       c.NotBefore.UTC(),
		ExpiresAt:       c.ExpiresAt.UTC(),
		ID:              c.ID,
	}
}
