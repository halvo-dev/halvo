package tokens

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type failingStore struct{ err error }

func (f failingStore) Record(context.Context, string, time.Time) error { return f.err }

type recordingStore struct {
	jti   string
	until time.Time
}

func (r *recordingStore) Record(_ context.Context, jti string, until time.Time) error {
	r.jti, r.until = jti, until
	return nil
}

// SPEC-0003 D49/D51: a single-use endpoint accepts a token once; the second
// use fails with ErrReplay; the record is kept until exp + leeway (bounded by
// the token lifetime); a failing store fails closed.
func TestVerifySingleUse(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	must(t, err)
	req := f.request()
	req.Scope, req.Perms, req.Lifetime = ScopeFilesRead, []string{PermFilesReadContent}, 60*time.Second
	tok, issued, err := s.Sign(req, t0)
	must(t, err)
	if issued.ExpiresAt.Sub(issued.IssuedAt) != 60*time.Second {
		t.Fatalf("lifetime %v", issued.ExpiresAt.Sub(issued.IssuedAt))
	}
	now := t0
	store, err := NewMemorySingleUseStore(16, func() time.Time { return now })
	must(t, err)
	v := f.dataVerifier(t, t0)
	ctx := context.Background()
	c, err := v.VerifySingleUse(ctx, tok.Reveal(), ScopeFilesRead, f.serverID, 60*time.Second, store)
	if err != nil || c.ID != issued.ID {
		t.Fatalf("first use: %v", err)
	}
	_, err = v.VerifySingleUse(ctx, tok.Reveal(), ScopeFilesRead, f.serverID, 60*time.Second, store)
	if !errors.Is(err, ErrReplay) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("second use: %v", err)
	}
	// The plain verifier is unaffected (the console and other endpoints).
	if _, err := v.Verify(tok.Reveal(), ScopeFilesRead, f.serverID); err != nil {
		t.Fatal(err)
	}
	// Retained until exp + leeway, then pruned when room is needed.
	rec := &recordingStore{}
	tok2, issued2, err := s.Sign(req, t0)
	must(t, err)
	_, err = v.VerifySingleUse(ctx, tok2.Reveal(), ScopeFilesRead, f.serverID, 0, rec)
	must(t, err)
	if rec.jti != issued2.ID || !rec.until.Equal(issued2.ExpiresAt.Add(DataPathLeeway)) {
		t.Fatalf("recorded %q until %v", rec.jti, rec.until)
	}
	// A longer-lived token is refused where 60 s is the maximum.
	long := f.request()
	long.Scope, long.Perms = ScopeFilesRead, []string{PermFilesReadContent}
	tok3, _, err := s.Sign(long, t0)
	must(t, err)
	if _, err := v.VerifySingleUse(ctx, tok3.Reveal(), ScopeFilesRead, f.serverID, 60*time.Second, store); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrReplay) {
		t.Fatalf("10 min token on a 60 s endpoint: %v", err)
	}
	// Fail closed: a store error, a nil store, a bad maximum.
	tok4, _, err := s.Sign(req, t0)
	must(t, err)
	if _, err := v.VerifySingleUse(ctx, tok4.Reveal(), ScopeFilesRead, f.serverID, 0, failingStore{errors.New("down")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("store error: %v", err)
	}
	if _, err := v.VerifySingleUse(ctx, tok4.Reveal(), ScopeFilesRead, f.serverID, 0, nil); err == nil {
		t.Fatal("nil store accepted")
	}
	if _, err := v.VerifySingleUse(ctx, tok4.Reveal(), ScopeFilesRead, f.serverID, time.Hour, store); err == nil {
		t.Fatal("maxLifetime above DataPathLifetime accepted")
	}
	// An invalid token never reaches the store.
	counted := &recordingStore{}
	if _, err := v.VerifySingleUse(ctx, tok.Reveal(), ScopeFilesWrite, f.serverID, 0, counted); err == nil || counted.jti != "" {
		t.Fatalf("wrong scope: %v, recorded %q", err, counted.jti)
	}
}

// Concurrent uses of one token: exactly one succeeds.
func TestVerifySingleUseConcurrent(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	must(t, err)
	req := f.request()
	req.Scope, req.Perms = ScopeFilesRead, nil
	tok, _, err := s.Sign(req, t0)
	must(t, err)
	store, err := NewMemorySingleUseStore(16, func() time.Time { return t0 })
	must(t, err)
	v := f.dataVerifier(t, t0)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.VerifySingleUse(context.Background(), tok.Reveal(), ScopeFilesRead, f.serverID, 0, store); err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d uses accepted", ok.Load())
	}
}

// The memory store is bounded: it never evicts a live entry (fail closed at
// the cap) and prunes expired ones when room is needed.
func TestMemorySingleUseStoreBounded(t *testing.T) {
	now := t0
	s, err := NewMemorySingleUseStore(2, func() time.Time { return now })
	must(t, err)
	ctx := context.Background()
	must(t, s.Record(ctx, "a", t0.Add(time.Minute)))
	must(t, s.Record(ctx, "b", t0.Add(2*time.Minute)))
	if err := s.Record(ctx, "c", t0.Add(time.Minute)); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("full store: %v", err)
	}
	if err := s.Record(ctx, "a", t0.Add(time.Minute)); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	now = t0.Add(time.Minute) // a expired
	must(t, s.Record(ctx, "c", t0.Add(3*time.Minute)))
	if s.Len() != 2 {
		t.Fatalf("len %d", s.Len())
	}
	if _, err := NewMemorySingleUseStore(0, nil); err == nil {
		t.Fatal("empty store accepted")
	}
}

// Lifetime is validated by the signer.
func TestSignLifetime(t *testing.T) {
	f := newFixture(t)
	s, err := NewDataPathSigner(f.kid, f.panelKey)
	must(t, err)
	for _, bad := range []time.Duration{-time.Second, 500 * time.Millisecond, 1500 * time.Millisecond, DataPathLifetime + time.Second} {
		req := f.request()
		req.Lifetime = bad
		if _, _, err := s.Sign(req, t0); err == nil {
			t.Errorf("lifetime %v accepted", bad)
		}
	}
	req := f.request()
	req.Lifetime = time.Second
	tok, _, err := s.Sign(req, t0)
	must(t, err)
	if _, err := f.dataVerifier(t, t0).Verify(tok.Reveal(), ScopeConsole, f.serverID); err != nil {
		t.Fatal(err)
	}
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
