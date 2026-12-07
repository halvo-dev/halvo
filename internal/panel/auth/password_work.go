package auth

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// This process-wide resource bound is not a login-lockout key (S-09).
// Four default Argon2 jobs use 76 MiB of working memory. At most 36
// hash calls are admitted in total (32 waiters when all four slots are
// occupied). Panel-local attempt queues wait separately without a connection.
// Every service instance and password writer uses the same admission.
var passwordWork = newPasswordWork(4, 32)

type passwordWorkAdmission struct {
	active   chan struct{}
	requests chan struct{}
}

// Attempt queues belong to a panel instance, like its connection pool.
// Only the CPU/memory admission above is shared by independent panels.
type passwordAttemptAdmission struct {
	requests chan struct{}
	// Two held connections leave room in the default pool (minimum four).
	database chan struct{}
	sourceMu sync.Mutex
	sources  map[string]struct{}
}

func newPasswordWork(slots, queue int) *passwordWorkAdmission {
	return &passwordWorkAdmission{active: make(chan struct{}, slots), requests: make(chan struct{}, slots+queue)}
}

func newPasswordAttempts() *passwordAttemptAdmission {
	return &passwordAttemptAdmission{requests: make(chan struct{}, 36), database: make(chan struct{}, 2), sources: make(map[string]struct{})}
}

func (w *passwordWorkAdmission) acquire(ctx context.Context) (func(), error) {
	releaseRequest, err := w.reserve(ctx)
	if err != nil {
		return nil, err
	}
	releaseWork, err := w.activate(ctx)
	if err != nil {
		releaseRequest()
		return nil, err
	}
	return func() { releaseWork(); releaseRequest() }, nil
}

func (w *passwordWorkAdmission) reserve(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case w.requests <- struct{}{}:
	default:
		return nil, problem.RateLimited(LockoutBaseDelay)
	}
	return func() { <-w.requests }, nil
}

// reserveAttempt admits at most one pending attempt per IP (IPv6 /64).
// The map tracks resource ownership only; lockout state stays in PostgreSQL.
// Entries are removed on every exit and their count is bounded by requests.
func (w *passwordAttemptAdmission) reserveAttempt(ctx context.Context, ipKey []byte) (func(), error) {
	w.sourceMu.Lock()
	defer w.sourceMu.Unlock()
	key := string(ipKey)
	if _, busy := w.sources[key]; busy {
		return nil, problem.RateLimited(LockoutBaseDelay)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case w.requests <- struct{}{}:
	default:
		return nil, problem.RateLimited(LockoutBaseDelay)
	}
	w.sources[key] = struct{}{}
	return func() {
		w.sourceMu.Lock()
		delete(w.sources, key)
		<-w.requests
		w.sourceMu.Unlock()
	}, nil
}

// Database admission waits without owning a pool connection or hash slot.
func (w *passwordAttemptAdmission) activateDatabase(ctx context.Context) (func(), error) {
	select {
	case w.database <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-w.database
			return nil, err
		}
		return func() { <-w.database }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *passwordWorkAdmission) activate(ctx context.Context) (func(), error) {
	select {
	case w.active <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-w.active
			return nil, err
		}
		return func() { <-w.active }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *passwordWorkAdmission) hash(ctx context.Context, h Hasher, password secret.Secret) (string, error) {
	release, err := w.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	// IDKey cannot be interrupted: never run it in a detached goroutine or
	// release its reservation just because the caller canceled the request.
	return h.Hash(password)
}

// Startup must wait for bounded hash work, even when the request queue
// is full. It creates no client attempt and consumes no request capacity.
func (w *passwordWorkAdmission) startupHash(ctx context.Context, h Hasher, password secret.Secret) (string, error) {
	release, err := w.activate(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return h.Hash(password)
}

func (s *Service) hashPassword(ctx context.Context, password secret.Secret) (string, error) {
	return passwordWork.hash(ctx, s.hasher, password)
}

// VerifyPassword admits password verification outside the login flows,
// such as adopting the account of an interrupted setup. It shares the
// process-wide work bound but does not change login-lockout counters.
func VerifyPassword(ctx context.Context, h Hasher, password secret.Secret, phc string) (bool, error) {
	release, err := passwordWork.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	return h.Verify(password, phc)
}

// verifyPasswordAttempt reserves the IP and identifier in PostgreSQL
// before checking the lockout and hashing. The reservation takes advisory
// locks, never account/session/server row locks; the transaction ends before
// credential issuance or its race-test hooks. Failed counters and their
// delays commit atomically before the next attempt can pass admission.
// Thus no in-memory domain state or schema change is needed, successful
// attempts spend no failure budget, and multiple panel processes agree.
func (s *Service) verifyPasswordAttempt(ctx context.Context, password secret.Secret, hash string, valid bool, identKey, ipKey []byte, userID string) (bool, error) {
	// Locked sources spend neither request capacity nor a transaction.
	// Re-check under the locks below to close races with completed guesses.
	if err := s.checkLockout(ctx, store.New(s.pool), identKey, ipKey); err != nil {
		return false, err
	}
	release, err := s.passwordAttempts.reserveAttempt(ctx, ipKey)
	if err != nil {
		return false, err
	}
	defer release()
	releaseDatabase, err := s.passwordAttempts.activateDatabase(ctx)
	if err != nil {
		return false, err
	}
	defer releaseDatabase()
	// Always see newly committed failures, regardless of database defaults.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("auth: begin password attempt: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	// Fixed lock order: IP, then identifier. Namespaced counter keys keep
	// these domains distinct; hash collisions only serialize extra work.
	for _, key := range [][]byte{ipKey, identKey} {
		var locked bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(encode($1::bytea, 'hex'), 185))", key).Scan(&locked); err != nil {
			return false, fmt.Errorf("auth: reserve password attempt: %w", err)
		}
		if !locked {
			return false, problem.RateLimited(LockoutBaseDelay)
		}
	}
	q := store.New(tx)
	if err := s.checkLockout(ctx, q, identKey, ipKey); err != nil {
		return false, err
	}
	// Take the hash slot after the connection to avoid inversion with
	// password writers that already own a connection. At most two attempts
	// hold connections, at most one per source; counter locks never wait.
	releaseWork, err := passwordWork.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer releaseWork()
	ok, err := s.hasher.Verify(password, hash)
	if err != nil {
		s.logger.ErrorContext(ctx, "password hash unreadable", "user_id", userID)
		ok = false
	}
	ok = ok && valid
	// A client canceling during IDKey must not erase a failed guess. The
	// work reservation and advisory locks survive through this bounded
	// accounting phase, even when the request context has been canceled.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if !ok {
		now := s.clock.Now()
		if err := s.recordFailure(finish, q, identKey, "identifier", IdentifierThreshold, now); err != nil {
			return false, err
		}
		if err := s.recordFailure(finish, q, ipKey, "ip", IPThreshold, now); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(finish); err != nil {
		return false, fmt.Errorf("auth: finish password attempt: %w", err)
	}
	return ok, nil
}
