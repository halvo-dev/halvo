package tokens

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

var (
	nodeHeader = map[string]jsonKind{"alg": kindString, "typ": kindString}
	nodeClaims = map[string]jsonKind{
		"iss": kindString, "aud": kindString,
		"iat": kindInteger, "nbf": kindInteger, "exp": kindInteger, "jti": kindString,
	}
)

// NodeAssertionClaims are the verified claims of a node assertion.
type NodeAssertionClaims struct {
	NodeID    string // iss
	Audience  string
	IssuedAt  time.Time
	NotBefore time.Time
	ExpiresAt time.Time
	ID        string // jti
}

// NodeAssertionSigner signs node assertions with the node key on a daemon.
type NodeAssertionSigner struct {
	nodeID string
	key    secret.Secret
}

// NewNodeAssertionSigner returns a signer for the node nodeID. signingKey
// holds a 64-byte Ed25519 private key or its 32-byte seed.
func NewNodeAssertionSigner(nodeID string, signingKey secret.Secret) (*NodeAssertionSigner, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return nil, errors.New("tokens: nodeID is not a node ID")
	}
	if _, err := privateKey(signingKey); err != nil {
		return nil, err
	}
	return &NodeAssertionSigner{nodeID: nodeID, key: signingKey}, nil
}

// Sign issues a fresh node assertion valid from now (truncated to seconds)
// for NodeAssertionLifetime, with a new jti.
func (s *NodeAssertionSigner) Sign(now time.Time) (secret.Secret, NodeAssertionClaims, error) {
	iat := seconds(now)
	c := &claims{
		Issuer:    s.nodeID,
		Audience:  PanelIssuer,
		IssuedAt:  jwt.NewNumericDate(iat),
		NotBefore: jwt.NewNumericDate(iat),
		ExpiresAt: jwt.NewNumericDate(iat.Add(NodeAssertionLifetime)),
		ID:        newJTI(),
	}
	key, err := privateKey(s.key)
	if err != nil {
		return secret.Secret{}, NodeAssertionClaims{}, err
	}
	token, err := sign(TypeNodeAssertion, "", c, key)
	if err != nil {
		return secret.Secret{}, NodeAssertionClaims{}, fmt.Errorf("tokens: sign node assertion: %w", err)
	}
	return secret.New(token), nodeResult(c), nil
}

// NodeKeyLookup returns the enrolled public key of a node. It returns an
// error for an unknown node or one without a current key; the verifier
// treats every error as an invalid assertion.
type NodeKeyLookup func(ctx context.Context, nodeID string) (ed25519.PublicKey, error)

// ReplayStore records the jti of every accepted node assertion.
//
// Contract: Record inserts (nodeID, jti) atomically, for example with a
// unique constraint on (node_id, jti). If the pair already exists it returns
// an error matching ErrReplay and inserts nothing; of two concurrent calls
// with the same pair exactly one succeeds. The entry must be retained at
// least until retainUntil, which the verifier sets to exp + NodeAssertionSkew,
// so a replay after exp but within the skew is still detected. Any other
// error makes the verifier reject the assertion (fail closed).
type ReplayStore interface {
	Record(ctx context.Context, nodeID, jti string, retainUntil time.Time) error
}

// NodeAssertionVerifier verifies node assertions on the panel.
type NodeAssertionVerifier struct {
	keys   NodeKeyLookup
	replay ReplayStore
	now    func() time.Time
}

// NewNodeAssertionVerifier returns a verifier that looks up node keys with
// keys and records jti values in replay. Both are required. A nil now uses
// time.Now.
func NewNodeAssertionVerifier(keys NodeKeyLookup, replay ReplayStore, now func() time.Time) (*NodeAssertionVerifier, error) {
	if keys == nil || replay == nil {
		return nil, errors.New("tokens: node key lookup and replay store are required")
	}
	if now == nil {
		now = time.Now
	}
	return &NodeAssertionVerifier{keys: keys, replay: replay, now: now}, nil
}

// Verify checks a node assertion and records its jti. Every failure matches
// ErrInvalid; an expired assertion also matches ErrExpired and a replayed one
// ErrReplay.
func (v *NodeAssertionVerifier) Verify(ctx context.Context, token string) (NodeAssertionClaims, error) {
	p := profile{
		typ:      TypeNodeAssertion,
		header:   nodeHeader,
		claims:   nodeClaims,
		audience: PanelIssuer,
		// iss is bound through the key lookup: key returns the key of
		// exactly the node named in iss.
		issuerIsKeyOwner: true,
		leeway:           NodeAssertionSkew,
		lifetime:         NodeAssertionLifetime,
		key: func(_, c object) (ed25519.PublicKey, error) {
			nodeID := c.str("iss")
			if !ids.Valid(ids.Node, nodeID) {
				return nil, invalid("iss is not a node ID")
			}
			k, err := v.keys(ctx, nodeID)
			if err != nil {
				return nil, invalid("node key lookup failed")
			}
			if len(k) != ed25519.PublicKeySize {
				return nil, invalid("node key is not an Ed25519 public key")
			}
			return k, nil
		},
		check: func(c *claims) error {
			if !ids.Valid(ids.Node, c.Issuer) {
				return invalid("iss is not a node ID")
			}
			if c.Audience != PanelIssuer {
				return invalid("wrong aud")
			}
			return nil
		},
	}
	c, _, err := verify(p, token, v.now())
	if err != nil {
		return NodeAssertionClaims{}, err
	}
	if err := v.replay.Record(ctx, c.Issuer, c.ID, c.ExpiresAt.Add(NodeAssertionSkew)); err != nil {
		if errors.Is(err, ErrReplay) {
			return NodeAssertionClaims{}, errors.Join(ErrInvalid, ErrReplay)
		}
		return NodeAssertionClaims{}, invalid("replay store: %v", err)
	}
	return nodeResult(c), nil
}

func nodeResult(c *claims) NodeAssertionClaims {
	return NodeAssertionClaims{
		NodeID:    c.Issuer,
		Audience:  c.Audience,
		IssuedAt:  c.IssuedAt.UTC(),
		NotBefore: c.NotBefore.UTC(),
		ExpiresAt: c.ExpiresAt.UTC(),
		ID:        c.ID,
	}
}
