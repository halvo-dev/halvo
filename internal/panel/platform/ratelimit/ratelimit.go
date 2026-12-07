// Package ratelimit counts requests per key in fixed windows (Limiter) and
// keeps token buckets per key (Bucket) in PostgreSQL (ADR-0026: rate-limit
// state lives in the database). A key always names a
// subject (an IP, an identifier); there is no global key (S-09).
package ratelimit

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/store"
)

// Limiter allows Limit hits per Window and key.
type Limiter struct {
	q      *store.Queries
	clock  clock.Clock
	class  string
	limit  int32
	window time.Duration
}

// New returns a limiter for a route class (part of every key).
func New(dbtx db.DBTX, clk clock.Clock, class string, limit int, window time.Duration) (*Limiter, error) {
	if class == "" || limit <= 0 || limit > 1<<30 || window <= 0 {
		return nil, errors.New("ratelimit: invalid limiter configuration")
	}
	return &Limiter{q: store.New(dbtx), clock: clk, class: class, limit: int32(limit), window: window}, nil
}

// Allow counts one hit for subject and reports whether it is within the
// limit. When it is not, retry is the time until the window ends.
func (l *Limiter) Allow(ctx context.Context, subject string) (ok bool, retry time.Duration, err error) {
	if subject == "" {
		return false, 0, errors.New("ratelimit: empty subject")
	}
	now := l.clock.Now()
	start := now.Truncate(l.window)
	key := sha256.Sum256([]byte(l.class + "\x00" + subject))
	n, err := l.q.HitRateCounter(ctx, store.HitRateCounterParams{Key: key[:], WindowStart: start})
	if err != nil {
		return false, 0, fmt.Errorf("ratelimit: %w", err)
	}
	if n > l.limit {
		return false, start.Add(l.window).Sub(now), nil
	}
	return true, 0, nil
}

// Bucket is a token bucket per key in PostgreSQL (ADR-0026): Rate tokens
// per second up to Burst; every Take locks the key's row, refills it by the
// elapsed time on the injected clock and takes one token, in one
// transaction, so concurrent callers and panel instances share it and a
// restart does not refill it.
type Bucket struct {
	pool  *pgxpool.Pool
	clock clock.Clock
	class string
	rate  float64
	burst float64
}

// NewBucket returns a bucket limiter for a class (part of every key).
func NewBucket(pool *pgxpool.Pool, clk clock.Clock, class string, rate, burst float64) (*Bucket, error) {
	if pool == nil || clk == nil || class == "" || rate <= 0 || burst < 1 || burst > 1<<30 {
		return nil, errors.New("ratelimit: invalid bucket configuration")
	}
	return &Bucket{pool: pool, clock: clk, class: class, rate: rate, burst: burst}, nil
}

// Take takes one token for subject and reports whether there was one.
func (b *Bucket) Take(ctx context.Context, subject string) (bool, error) {
	if subject == "" {
		return false, errors.New("ratelimit: empty subject")
	}
	key := sha256.Sum256([]byte(b.class + "\x00" + subject))
	now := b.clock.Now()
	ok := false
	err := db.InTx(ctx, b.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.EnsureRateBucket(ctx, store.EnsureRateBucketParams{Key: key[:], Burst: b.burst, Now: now}); err != nil {
			return err
		}
		row, err := q.LockRateBucket(ctx, key[:])
		if err != nil {
			return err
		}
		tokens, at := row.Tokens, row.RefilledAt
		if el := now.Sub(at); el > 0 {
			tokens = min(b.burst, tokens+el.Seconds()*b.rate)
			at = now
		}
		if tokens >= 1 {
			tokens--
			ok = true
		}
		return q.SetRateBucket(ctx, store.SetRateBucketParams{Key: key[:], Tokens: tokens, RefilledAt: at})
	})
	if err != nil {
		return false, fmt.Errorf("ratelimit: bucket: %w", err)
	}
	return ok, nil
}

// PruneBuckets deletes buckets untouched since before.
func PruneBuckets(ctx context.Context, dbtx db.DBTX, before time.Time) error {
	_, err := store.New(dbtx).PruneRateBuckets(ctx, before)
	return err
}
