package tokens

import (
	"errors"
	"net/url"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

// KindLink is the kind of link tokens (SPEC-0016 D27): the only tokens that
// travel in a URL. Each opens one operation of gen/datapath.LinkEndpoints once.
const KindLink OpaqueKind = "link"

const (
	// LinkQuery is the query parameter that carries the token.
	LinkQuery = "token"
	// LinkLifetime is the longest life of a link token.
	LinkLifetime = 15 * time.Minute
	// LinkClockSkew is the clock difference between panel and node that an
	// expiry may show on top of LinkLifetime.
	LinkClockSkew = 5 * time.Second
	// LinksPerNode is how many link tokens a node holds, used ones included
	// until they expire. The panel gives each owner a share of them.
	LinksPerNode = 16384
	// MaxLinkQueryBytes bounds the raw query of a link request: a directory of
	// 4096 bytes, percent-encoded, the token and the names.
	MaxLinkQueryBytes = 3*4096 + 512
)

// ErrLinkQuery matches every query that carries no well-formed link token. It
// never quotes the query.
var ErrLinkQuery = errors.New("tokens: invalid link query")

// GenerateLink returns a new link token and the hash to store.
func GenerateLink() (secret.Secret, OpaqueHash, error) {
	token, err := GenerateOpaque(KindLink)
	if err != nil {
		return secret.Secret{}, OpaqueHash{}, err
	}
	return token, HashOpaque(token), nil
}

// ParseLinkQuery reads the raw query of a link request: exactly one well-formed
// link token, before anything is looked up. It returns the hash of the token
// and the other parameters, which no longer hold it.
func ParseLinkQuery(raw string) (OpaqueHash, url.Values, error) {
	if len(raw) > MaxLinkQueryBytes {
		return OpaqueHash{}, nil, ErrLinkQuery
	}
	query, err := url.ParseQuery(raw)
	if err != nil || len(query[LinkQuery]) != 1 {
		return OpaqueHash{}, nil, ErrLinkQuery
	}
	token, err := ParseOpaque(KindLink, query.Get(LinkQuery))
	if err != nil {
		return OpaqueHash{}, nil, ErrLinkQuery
	}
	delete(query, LinkQuery)
	return HashOpaque(token), query, nil
}
