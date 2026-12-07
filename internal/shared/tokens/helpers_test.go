package tokens

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// memReplay is an in-memory ReplayStore for tests.
type memReplay struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	failErr error
}

func newMemReplay() *memReplay { return &memReplay{seen: map[string]time.Time{}} }

func (m *memReplay) Record(_ context.Context, nodeID, jti string, retainUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failErr != nil {
		return m.failErr
	}
	k := nodeID + "/" + jti
	if _, ok := m.seen[k]; ok {
		return ErrReplay
	}
	m.seen[k] = retainUntil
	return nil
}

type fixture struct {
	now      time.Time
	kid      string
	panelPub ed25519.PublicKey
	panelKey secret.Secret
	nodeID   string
	nodePub  ed25519.PublicKey
	nodeKey  secret.Secret
	userID   string
	serverID string
}

var t0 = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

func newFixture(t testing.TB) fixture {
	t.Helper()
	pp, pk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	np, nk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{
		now: t0, kid: ids.New(ids.Key),
		panelPub: pp, panelKey: secret.FromBytes(pk),
		nodeID: ids.New(ids.Node), nodePub: np, nodeKey: secret.FromBytes(nk),
		userID: ids.New(ids.User), serverID: ids.New(ids.Server),
	}
}

func (f fixture) request() DataPathRequest {
	return DataPathRequest{NodeID: f.nodeID, UserID: f.userID, ServerID: f.serverID, Scope: ScopeConsole, Perms: []string{PermConsoleCommand}, AuthVersion: 7, GrantGeneration: 3}
}

func (f fixture) signData(t testing.TB, at time.Time) string {
	t.Helper()
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.Sign(f.request(), at)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

func (f fixture) dataVerifier(t testing.TB, now time.Time) *DataPathVerifier {
	t.Helper()
	v, err := NewDataPathVerifier(f.nodeID, KeySet{f.kid: f.panelPub}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f fixture) signNode(t testing.TB, at time.Time) string {
	t.Helper()
	s, err := NewNodeAssertionSigner(f.nodeID, f.nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.Sign(at)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

func (f fixture) nodeVerifier(t testing.TB, now func() time.Time, store ReplayStore) *NodeAssertionVerifier {
	t.Helper()
	lookup := func(_ context.Context, nodeID string) (ed25519.PublicKey, error) {
		if nodeID != f.nodeID {
			return nil, errors.New("unknown node")
		}
		return f.nodePub, nil
	}
	v, err := NewNodeAssertionVerifier(lookup, store, now)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func at(t time.Time) func() time.Time { return func() time.Time { return t } }
