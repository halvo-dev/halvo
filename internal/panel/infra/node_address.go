package infra

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"

	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// AddressResult is what answers at an address (checkNodeAddress).
type AddressResult string

// The results of CheckNodeAddress.
const (
	// AddressNode: the node itself, by the key of its certificate, whatever it
	// answers.
	AddressNode AddressResult = "node"
	// AddressOtherCertificate: something else answers TLS there, or a proxy
	// with a certificate of its own.
	AddressOtherCertificate AddressResult = "other_certificate"
	AddressUnreachable      AddressResult = "unreachable"
	// AddressBlocked: safehttp does not connect to it.
	AddressBlocked AddressResult = "blocked"
	// AddressUnknownKey: the node has not reported a certificate, so there is
	// nothing to compare with and nothing is asked.
	AddressUnknownKey AddressResult = "unknown_key"
)

const (
	// AddressCheckLimit is the number of checks per account and minute.
	AddressCheckLimit = 10
	// addressCheckTimeout bounds a check from the DNS lookup to the answer.
	addressCheckTimeout = 5 * time.Second
	// addressCheckPath is an endpoint every node answers without a token.
	addressCheckPath = "/health/live"
)

// AddressCheck is the answer of CheckNodeAddress.
type AddressCheck struct {
	Result AddressResult
	// Certificate is set only with AddressNode.
	Certificate *AddressCertificate
}

// AddressCertificate is what an admin has to know about the certificate before
// browsers go to the address.
type AddressCertificate struct {
	NamesHost  bool
	SelfSigned bool
	// Trusted: an authority the panel's system knows has signed it.
	Trusted   bool
	ValidFrom time.Time
	ExpiresAt time.Time
}

// NodePeer sends requests to one key-pinned node (safehttp.Peer).
type NodePeer interface {
	Do(*http.Request) (*http.Response, error)
	CloseIdleConnections()
}

// CheckNodeAddress asks whether the node answers at publicURL. It saves
// nothing, and UpdateNodeIdentity does not depend on it: browsers have to reach
// the address, and the panel can be in another network.
//
// The panel must not become a port scanner with it, so the caller admits only a
// root admin in sudo mode, safehttp.PinnedPeer decides which addresses are
// dialed, the answer names no cause, neither the address nor an error is logged,
// and an account has AddressCheckLimit checks per minute.
func (s *Service) CheckNodeAddress(ctx context.Context, userID, nodeID, publicURL string) (AddressCheck, error) {
	address, err := NormalizePublicURL(publicURL, s.cfg.Dev)
	if err != nil {
		return AddressCheck{}, problem.Validation(problem.Field("/public_url", apierrors.ValidationFailed))
	}
	if !ids.Valid(ids.Node, nodeID) {
		return AddressCheck{}, ErrNodeNotFound
	}
	limiter, err := ratelimit.New(s.pool, s.clock, "infra.address_check", AddressCheckLimit, time.Minute)
	if err != nil {
		return AddressCheck{}, err
	}
	allowed, retry, err := limiter.Allow(ctx, userID)
	if err != nil {
		return AddressCheck{}, err
	}
	if !allowed {
		return AddressCheck{}, problem.RateLimited(retry)
	}
	spki, err := s.DataTLSSPKI(ctx, nil, nodeID)
	if err != nil {
		return AddressCheck{}, err
	}
	if len(spki) == 0 {
		return AddressCheck{Result: AddressUnknownKey}, nil
	}
	return s.askAddress(ctx, address, spki)
}

func (s *Service) askAddress(ctx context.Context, address string, spki []byte) (AddressCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, addressCheckTimeout)
	defer cancel()
	peer, err := s.cfg.NodePeer(ctx, address, spki)
	if err != nil {
		return AddressCheck{Result: addressFailure(err)}, nil
	}
	defer peer.CloseIdleConnections()
	// A handshake ends without an error only with the key of the node. What the
	// node answers after it does not matter: an error, a redirect or nothing.
	var passed atomic.Pointer[tls.ConnectionState]
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{TLSHandshakeDone: func(cs tls.ConnectionState, err error) {
		if err == nil {
			passed.Store(&cs)
		}
	}})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+addressCheckPath, nil)
	if err != nil {
		return AddressCheck{}, fmt.Errorf("infra: check address: %w", err)
	}
	resp, err := peer.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if cs := passed.Load(); cs != nil {
		return AddressCheck{Result: AddressNode, Certificate: s.addressCertificate(cs.PeerCertificates, req.URL.Hostname())}, nil
	}
	return AddressCheck{Result: addressFailure(err)}, nil
}

func addressFailure(err error) AddressResult {
	switch {
	case errors.Is(err, safehttp.ErrPeerKeyMismatch):
		return AddressOtherCertificate
	case errors.Is(err, safehttp.ErrBlockedAddress), errors.Is(err, safehttp.ErrInvalidPeer):
		return AddressBlocked
	}
	return AddressUnreachable
}

func (s *Service) addressCertificate(chain []*x509.Certificate, host string) *AddressCertificate {
	if len(chain) == 0 {
		return nil
	}
	leaf := chain[0]
	return &AddressCertificate{
		NamesHost:  leaf.VerifyHostname(host) == nil,
		SelfSigned: leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil,
		Trusted:    s.knowsAuthority(chain),
		ValidFrom:  leaf.NotBefore,
		ExpiresAt:  leaf.NotAfter,
	}
}

// knowsAuthority reports whether the roots of the system vouch for the chain. It
// asks for a time at which the leaf is valid, since its dates and its host are
// reported on their own.
func (s *Service) knowsAuthority(chain []*x509.Certificate) bool {
	leaf, others := chain[0], x509.NewCertPool()
	for _, c := range chain[1:] {
		others.AddCert(c)
	}
	at := s.clock.Now()
	if at.Before(leaf.NotBefore) {
		at = leaf.NotBefore
	} else if at.After(leaf.NotAfter) {
		at = leaf.NotAfter
	}
	_, err := leaf.Verify(x509.VerifyOptions{Roots: s.cfg.AddressRoots, Intermediates: others, CurrentTime: at})
	return err == nil
}

func pinnedPeer(ctx context.Context, rawURL string, spki []byte) (NodePeer, error) {
	return safehttp.PinnedPeer(ctx, rawURL, spki)
}
