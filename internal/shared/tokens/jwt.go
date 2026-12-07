package tokens

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// claims is the wire form of both JWT types. Data-path tokens use every
// field; node assertions leave sub, srv, scope and perms out. golang-jwt
// decodes the payload into it and validates the registered claims through
// the jwt.Claims methods.
type claims struct {
	Issuer   string    `json:"iss"`
	Audience string    `json:"aud"`
	Subject  string    `json:"sub,omitempty"`
	Server   string    `json:"srv,omitempty"`
	Scope    string    `json:"scope,omitempty"`
	Perms    *[]string `json:"perms,omitempty"`
	// AuthVersion and GrantGeneration are av and gg of data-path tokens
	// (SPEC-0003 D28, D47); node assertions leave them out.
	AuthVersion     *uint64 `json:"av,omitempty"`
	GrantGeneration *uint64 `json:"gg,omitempty"`
	// DenylistBypass is the optional data-path claim dlb (SPEC-0014 D36):
	// on the wire only as true, absent otherwise; node assertions never
	// carry it.
	DenylistBypass bool             `json:"dlb,omitempty"`
	IssuedAt       *jwt.NumericDate `json:"iat"`
	NotBefore      *jwt.NumericDate `json:"nbf"`
	ExpiresAt      *jwt.NumericDate `json:"exp"`
	ID             string           `json:"jti"`
}

var _ jwt.Claims = (*claims)(nil)

func (c *claims) GetExpirationTime() (*jwt.NumericDate, error) { return c.ExpiresAt, nil }
func (c *claims) GetIssuedAt() (*jwt.NumericDate, error)       { return c.IssuedAt, nil }
func (c *claims) GetNotBefore() (*jwt.NumericDate, error)      { return c.NotBefore, nil }
func (c *claims) GetIssuer() (string, error)                   { return c.Issuer, nil }
func (c *claims) GetSubject() (string, error)                  { return c.Subject, nil }

// GetAudience returns the single aud string. The strict pre-check already
// rejected an aud array, so aud is never a list here.
func (c *claims) GetAudience() (jwt.ClaimStrings, error) {
	if c.Audience == "" {
		return nil, nil
	}
	return jwt.ClaimStrings{c.Audience}, nil
}

// profile describes one token type for verify.
type profile struct {
	typ    string
	header map[string]jsonKind
	claims map[string]jsonKind
	// optionalClaims may appear in addition to claims (data-path dlb).
	optionalClaims map[string]jsonKind
	issuer         string // expected iss
	// issuerIsKeyOwner sets the expected iss to the iss claim itself. The
	// binding is then the key lookup: key returns the key of exactly that
	// issuer (node assertions, where iss is the node ID).
	issuerIsKeyOwner bool
	audience         string
	leeway           time.Duration
	lifetime         time.Duration // maximum exp - iat
	// key returns the verification key for a token whose header and claims
	// passed the strict pre-check.
	key func(header, claims object) (ed25519.PublicKey, error)
	// check runs the type-specific claim checks (scope, srv, perms, ...).
	check func(c *claims) error
}

// verify runs the bounded pre-check, golang-jwt and the shared own checks.
// The caller performs the type-specific checks on the returned claims.
func verify(p profile, token string, now time.Time) (*claims, object, error) {
	rawHeader, rawClaims, err := splitCompact(token)
	if err != nil {
		return nil, nil, err
	}
	header, err := decodeStrict("header", rawHeader, p.header, nil)
	if err != nil {
		return nil, nil, err
	}
	claimObj, err := decodeStrict("claims", rawClaims, p.claims, p.optionalClaims)
	if err != nil {
		return nil, nil, err
	}
	if header.str("alg") != algEdDSA {
		return nil, nil, invalid("alg must be %s", algEdDSA)
	}
	if header.str("typ") != p.typ {
		return nil, nil, invalid("typ must be %s", p.typ)
	}
	// Content checks run on the decoded claims before golang-jwt, so a token
	// that is wrong in any other way is never reported as merely expired.
	var pre claims
	if err := json.Unmarshal(rawClaims, &pre); err != nil {
		return nil, nil, invalid("claims: %v", err)
	}
	if err := checkCommon(p, &pre); err != nil {
		return nil, nil, err
	}
	if err := p.check(&pre); err != nil {
		return nil, nil, err
	}
	key, err := p.key(header, claimObj)
	if err != nil {
		return nil, nil, err
	}
	issuer := p.issuer
	if p.issuerIsKeyOwner {
		issuer = pre.Issuer
	}
	if issuer == "" {
		return nil, nil, invalid("no expected issuer")
	}

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{algEdDSA}),
		jwt.WithExpirationRequired(),
		jwt.WithNotBeforeRequired(),
		jwt.WithIssuedAt(),
		jwt.WithIssuer(issuer),
		jwt.WithAudience(p.audience),
		jwt.WithLeeway(p.leeway),
		jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithStrictDecoding(),
	)
	var c claims
	_, err = parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return key, nil })
	if err != nil {
		if expiredOnly(err) {
			return nil, nil, errors.Join(ErrInvalid, ErrExpired)
		}
		return nil, nil, invalid("%v", err)
	}

	// The signed claims are the bytes checked above; check them again on the
	// value golang-jwt produced, so no check depends on a second decode
	// agreeing with the first.
	if err := checkCommon(p, &c); err != nil {
		return nil, nil, err
	}
	if err := p.check(&c); err != nil {
		return nil, nil, err
	}
	return &c, header, nil
}

// checkCommon runs the own checks shared by both token types.
func checkCommon(p profile, c *claims) error {
	if c.IssuedAt == nil || c.NotBefore == nil || c.ExpiresAt == nil {
		return invalid("iat, nbf and exp are required")
	}
	iat, nbf, exp := c.IssuedAt.Time, c.NotBefore.Time, c.ExpiresAt.Time
	if !nbf.Equal(iat) {
		return invalid("nbf must equal iat")
	}
	if !exp.After(iat) || exp.Sub(iat) > p.lifetime {
		return invalid("exp - iat must be in (0, %s]", p.lifetime)
	}
	if !validJTI(c.ID) {
		return invalid("jti must be %d random bytes in base64url", jtiBytes)
	}
	return nil
}

// expiredOnly reports whether the expiry is the only reason golang-jwt
// rejected an otherwise validly signed token. Signature errors stop
// golang-jwt before the claims are validated.
func expiredOnly(err error) bool {
	if !errors.Is(err, jwt.ErrTokenExpired) {
		return false
	}
	for _, other := range []error{
		jwt.ErrTokenSignatureInvalid, jwt.ErrTokenUnverifiable, jwt.ErrTokenMalformed,
		jwt.ErrTokenNotValidYet, jwt.ErrTokenUsedBeforeIssued, jwt.ErrTokenInvalidAudience,
		jwt.ErrTokenInvalidIssuer, jwt.ErrTokenRequiredClaimMissing, jwt.ErrTokenInvalidSubject,
	} {
		if errors.Is(err, other) {
			return false
		}
	}
	return true
}

// sign serializes c with the given header parameters and signs it with key.
func sign(typ, kid string, c *claims, key ed25519.PrivateKey) (string, error) {
	t := jwt.NewWithClaims(jwt.SigningMethodEdDSA, c)
	t.Header["typ"] = typ
	if kid != "" {
		t.Header["kid"] = kid
	}
	return t.SignedString(key)
}
