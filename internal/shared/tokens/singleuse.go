package tokens

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// SingleUseStore records the jti of every data-path token accepted on a
// single-use endpoint (SPEC-0003 D49, D51: downloadFile).
//
// Contract: Record inserts jti atomically. If it is already recorded it
// returns an error matching ErrReplay and inserts nothing; of two concurrent
// calls with the same jti exactly one succeeds. The entry must be kept at
// least until retainUntil (the token's exp plus DataPathLeeway), so the
// store is bounded by the token lifetime: after retainUntil the token no
// longer verifies anyway. Any other error makes the verifier reject the
// token (fail closed).
type SingleUseStore interface {
	Record(ctx context.Context, jti string, retainUntil time.Time) error
}

// ErrStoreFull matches a MemorySingleUseStore that holds its maximum of
// unexpired entries; the token is rejected (fail closed).
var ErrStoreFull = errors.New("tokens: single-use store full")

// VerifySingleUse verifies token like Verify and then records its jti in
// store, so a second use of the same token fails with an error matching
// ErrInvalid and ErrReplay. maxLifetime > 0 additionally rejects tokens
// issued for longer (D49: download tokens live 60 s); 0 keeps
// DataPathLifetime.
func (v *DataPathVerifier) VerifySingleUse(ctx context.Context, token string, scope Scope, serverID string, maxLifetime time.Duration, store SingleUseStore) (DataPathClaims, error) {
	if store == nil {
		return DataPathClaims{}, errors.New("tokens: nil single-use store")
	}
	if maxLifetime < 0 || maxLifetime > DataPathLifetime {
		return DataPathClaims{}, fmt.Errorf("tokens: maxLifetime must be in [0, %s]", DataPathLifetime)
	}
	c, err := v.Verify(token, scope, serverID)
	if err != nil {
		return DataPathClaims{}, err
	}
	if maxLifetime > 0 && c.ExpiresAt.Sub(c.IssuedAt) > maxLifetime {
		return DataPathClaims{}, invalid("token lifetime above %s for a single-use endpoint", maxLifetime)
	}
	if err := store.Record(ctx, c.ID, c.ExpiresAt.Add(DataPathLeeway)); err != nil {
		if errors.Is(err, ErrReplay) {
			return DataPathClaims{}, errors.Join(ErrInvalid, ErrReplay)
		}
		return DataPathClaims{}, invalid("single-use store: %v", err)
	}
	return c, nil
}

// MemorySingleUseStore is a SingleUseStore in memory, for one daemon
// process: it keeps each jti until its retainUntil and at most max
// unexpired entries (ErrStoreFull beyond, never evicting a live one).
type MemorySingleUseStore struct {
	mu   sync.Mutex
	max  int
	now  func() time.Time
	seen map[string]time.Time
}

// NewMemorySingleUseStore returns a store with room for max unexpired
// entries. A nil now uses time.Now.
func NewMemorySingleUseStore(max int, now func() time.Time) (*MemorySingleUseStore, error) {
	if max < 1 {
		return nil, errors.New("tokens: single-use store needs room for at least one entry")
	}
	if now == nil {
		now = time.Now
	}
	return &MemorySingleUseStore{max: max, now: now, seen: make(map[string]time.Time)}, nil
}

// Record implements SingleUseStore.
func (s *MemorySingleUseStore) Record(_ context.Context, jti string, retainUntil time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if until, ok := s.seen[jti]; ok && now.Before(until) {
		return ErrReplay
	}
	if len(s.seen) >= s.max {
		for k, until := range s.seen {
			if !now.Before(until) {
				delete(s.seen, k)
			}
		}
		if len(s.seen) >= s.max {
			return ErrStoreFull
		}
	}
	s.seen[jti] = retainUntil
	return nil
}

// Len returns the number of entries held (expired ones until the next
// pruning included).
func (s *MemorySingleUseStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}
