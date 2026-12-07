// Package setup implements the setup code and the browser setup wizard of
// SPEC-0012 (P-BASE-03; D19, D20, D33, D35, D45, D49(3); TASK-0116).
//
// The operator runs `halvo setup code` on the terminal (IssueCode); the code
// is printed there only and stored as its SHA-256. The browser trades it for
// a setup session (CreateSession: cookie __Host-halvo_setup, 2 h, bound to
// the code generation) under the D35 limits: five failures per client bucket
// (an IPv4 address or an IPv6 /64) per 15 minutes, and beyond 20 failures in
// 15 minutes from all buckets together every further attempt waits 2 s,
// serialized by a PostgreSQL advisory lock (a delay, never a lockout, S-09).
//
// The steps (UpdateStep) are resumable, ordered and one-shot: a done or
// skipped step answers setup_step_done and changes nothing. Every step
// update holds one session-level advisory lock, so the admin step, whose
// account the auth service creates in its own transaction (the service
// behind `halvo user create --root-admin`, D45(8)), runs at most once.
// Complete marks setup completed and revokes the code, every setup session
// and every handover token in one transaction; afterwards every setup
// operation answers ErrCompleted (404 setup_completed).
//
// Nothing here logs the code, a token or a password (T-I03, S-13): they are
// secret.Secret values and only their hashes reach the database.
package setup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Limits (SPEC-0012 D19, D35).
const (
	CodeLength        = 12
	CodeValidity      = 24 * time.Hour
	SessionValidity   = 2 * time.Hour
	HandoverValidity  = 60 * time.Second
	FailureWindow     = 15 * time.Minute
	FailuresPerBucket = 5
	GlobalFailures    = 20
	GlobalDelay       = 2 * time.Second
	// MaxDelayWaiters bounds the attempts queued for the global delay;
	// beyond it an attempt is 429 at once (F1: no queue holds the pool).
	MaxDelayWaiters = 5
	// StepTimeout bounds one step update after the step lock is taken,
	// detached from the request (an ACME order of the instance step, the
	// admin creation and the step transaction never split on a client
	// disconnect); the route deadline of updateSetupStep is above it.
	StepTimeout = 4 * time.Minute
	// ACMETimeout bounds the instance step's certificate order.
	ACMETimeout = 3 * time.Minute
	// CookieName is the setup session cookie; the panel session middleware
	// ignores it.
	CookieName = "__Host-halvo_setup"
)

// Token kinds of the setup session cookie and the handover token.
const (
	sessionKind  tokens.OpaqueKind = "setup"
	handoverKind tokens.OpaqueKind = "handover"
)

// stepLockKey is the advisory lock of the step updates, completion and
// code issuance ("halvo" + task).
const stepLockKey int64 = 0x68616c766f_0116

// codeAlphabet is RFC 4648 base32 (A–Z, 2–7): 12 characters are 60 bits.
const codeAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

// Step is one wizard step after the setup code (contract SetupStep).
type Step string

// The steps in their order (D20, D33).
const (
	StepLanguage     Step = "language"
	StepInstance     Step = "instance"
	StepAdmin        Step = "admin"
	StepMail         Step = "mail"
	StepRecovery     Step = "recovery"
	StepMasterKey    Step = "master_key"
	StepBackupTarget Step = "backup_target"
	StepNode         Step = "node"
	StepEggs         Step = "eggs"
)

// Steps is the wizard order.
var Steps = []Step{StepLanguage, StepInstance, StepAdmin, StepMail, StepRecovery, StepMasterKey, StepBackupTarget, StepNode, StepEggs}

// Required reports whether s cannot be skipped.
func (s Step) Required() bool { return s == StepLanguage || s == StepInstance || s == StepAdmin }

func (s Step) index() int {
	for i, x := range Steps {
		if x == s {
			return i
		}
	}
	return -1
}

// ParseStep returns the step named name.
func ParseStep(name string) (Step, bool) {
	s := Step(name)
	return s, s.index() >= 0
}

// Step states.
const (
	StatePending = "pending"
	StateDone    = "done"
	StateSkipped = "skipped"
)

// Errors with contract codes.
var (
	ErrCompleted      = problem.New(apierrors.SetupCompleted, "Setup is complete.")
	ErrNotInitialized = problem.New(apierrors.SetupNotInitialized, "Run `halvo setup code` on the server first.")
	ErrCodeInvalid    = problem.New(apierrors.SetupCodeInvalid, "The setup code is wrong or expired.")
	ErrSession        = problem.New(apierrors.TokenInvalid, "The setup session is missing or expired.")
	ErrStepDone       = problem.New(apierrors.SetupStepDone, "This step is already done.")
)

// UserCreator is the account service behind `halvo user create
// --root-admin` (auth.Service.CreateUser, D45(8)).
type UserCreator interface {
	CreateUser(ctx context.Context, username, email string, password secret.Secret, rootAdmin bool) (auth.User, error)
}

// CertObtainer obtains the ACME certificate of the instance step's domain
// (D21); a nil CertObtainer stores the domain without ACME (certificate
// files or no automatic TLS).
type CertObtainer interface {
	Obtain(ctx context.Context, domain string) error
}

// Deps are the service's collaborators.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Settings *settings.Service
	Users    UserCreator
	// Hasher verifies the password when a retried admin step adopts the
	// account an interrupted attempt created (nil: Argon2id).
	Hasher   auth.Hasher
	Recorder genactivity.Recorder
	ACME     CertObtainer
	// Wait waits d (the global failure delay); nil uses a timer. Tests
	// inject one, so nothing sleeps.
	Wait func(ctx context.Context, d time.Duration) error
}

// Service is the setup module.
type Service struct {
	Deps
	// inflight holds the buckets with an attempt in flight (at most one
	// per bucket, D35); delay serializes the global 2 s delay in process,
	// waiters counts the attempts queued for it. None of them holds a
	// database connection while waiting.
	mu       sync.Mutex
	inflight map[string]bool
	delay    chan struct{}
	waiters  atomic.Int32
}

// New returns the setup service.
func New(d Deps) (*Service, error) {
	if d.Pool == nil || d.Clock == nil {
		return nil, errors.New("setup: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Wait == nil {
		d.Wait = func(ctx context.Context, dur time.Duration) error {
			t := time.NewTimer(dur)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if d.Hasher == nil {
		d.Hasher = auth.Argon2id{}
	}
	return &Service{Deps: d, inflight: map[string]bool{}, delay: make(chan struct{}, 1)}, nil
}

// SetACME wires the panel's ACME manager (serve).
func (s *Service) SetACME(o CertObtainer) { s.ACME = o }

// row is setup.state.
type row struct {
	codeHash      []byte
	generation    int64
	codeExpires   *time.Time
	steps         map[Step]string
	domain        *string
	adminUserID   *string
	masterKeyDone *time.Time
	completedAt   *time.Time
}

func load(ctx context.Context, q db.DBTX, forUpdate bool) (row, error) {
	sql := `SELECT code_hash, code_generation, code_expires_at, steps, domain, admin_user_id, master_key_exported_at, completed_at FROM setup.state`
	if forUpdate {
		sql += ` FOR UPDATE`
	}
	var r row
	var steps []byte
	if err := q.QueryRow(ctx, sql).Scan(&r.codeHash, &r.generation, &r.codeExpires, &steps, &r.domain, &r.adminUserID, &r.masterKeyDone, &r.completedAt); err != nil {
		return row{}, fmt.Errorf("setup: state: %w", err)
	}
	raw := map[string]string{}
	if err := json.Unmarshal(steps, &raw); err != nil {
		return row{}, fmt.Errorf("setup: steps: %w", err)
	}
	r.steps = map[Step]string{}
	for k, v := range raw {
		if st, ok := ParseStep(k); ok && (v == StateDone || v == StateSkipped) {
			r.steps[st] = v
		}
	}
	return r, nil
}

func (r row) state(s Step) string {
	if v, ok := r.steps[s]; ok {
		return v
	}
	return StatePending
}

func (r row) initialized() bool { return len(r.codeHash) == sha256.Size }

// Completed reports whether setup is completed (every setup route 404).
func (s *Service) Completed(ctx context.Context) (bool, error) {
	r, err := load(ctx, s.Pool, false)
	if err != nil {
		return false, err
	}
	return r.completedAt != nil, nil
}

// Domain returns the domain stored by the instance step ("" without one):
// serve starts ACME for it (D21).
func (s *Service) Domain(ctx context.Context) (string, error) {
	r, err := load(ctx, s.Pool, false)
	if err != nil || r.domain == nil {
		return "", err
	}
	return *r.domain, nil
}

// NormalizeCode removes spaces and hyphens and upper-cases the code; ok is
// false unless 12 base32 characters remain.
func NormalizeCode(code string) (string, bool) {
	var b strings.Builder
	for _, c := range code {
		switch {
		case c == ' ' || c == '-':
			continue
		case c >= 'a' && c <= 'z':
			c -= 'a' - 'A'
		}
		if !strings.ContainsRune(codeAlphabet, c) {
			return "", false
		}
		b.WriteRune(c)
		if b.Len() > CodeLength {
			return "", false
		}
	}
	return b.String(), b.Len() == CodeLength
}

func hashCode(normalized string) []byte {
	h := sha256.Sum256([]byte("halvo/setup-code/v1/" + normalized))
	return h[:]
}

func newCode() secret.Secret {
	var raw [CodeLength]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never returns an error
	out := make([]byte, 0, CodeLength+2)
	for i, b := range raw {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[b&31])
	}
	return secret.FromBytes(out)
}

// ErrCodeExists refuses `halvo setup code` while a valid code exists.
var ErrCodeExists = errors.New("setup: a setup code is still valid; use --regenerate to issue a new one")

// ErrSetupCompleted refuses `halvo setup code` after completion.
var ErrSetupCompleted = errors.New("setup: setup is already complete")

// IssueCode issues the setup code (`halvo setup code`, D19): it refuses
// while a code is valid unless regenerate, which revokes the old code, its
// sessions and handover tokens. The returned code goes to the terminal only.
func (s *Service) IssueCode(ctx context.Context, regenerate bool) (code secret.Secret, expires time.Time, err error) {
	// The step lock waits for a step in flight, so no step finishes on a
	// session of the revoked code (F9). The CLI may wait here.
	unlock, err := s.stepLock(ctx, true)
	if err != nil {
		return secret.Secret{}, time.Time{}, err
	}
	defer unlock()
	now := s.Clock.Now()
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := load(ctx, tx, true)
		if err != nil {
			return err
		}
		if r.completedAt != nil {
			return ErrSetupCompleted
		}
		if r.initialized() && r.codeExpires != nil && now.Before(*r.codeExpires) && !regenerate {
			return ErrCodeExists
		}
		code = newCode()
		norm, _ := NormalizeCode(code.Reveal())
		expires = now.Add(CodeValidity)
		if _, err := tx.Exec(ctx, `DELETE FROM setup.sessions`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup.failures`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE setup.state SET code_hash = $1, code_generation = code_generation + 1, code_expires_at = $2, updated_at = $3`,
			hashCode(norm), expires, now)
		return err
	})
	return code, expires, err
}

// Bucket is the D35 limit key of a client address: an IPv4 address, or the
// /64 of an IPv6 address.
func Bucket(ip netip.Addr) string {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return "unknown"
	}
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64)
	return p.String()
}

// Session is a valid setup session.
type Session struct {
	hash      tokens.OpaqueHash
	ExpiresAt time.Time
}

// State is the wizard state of a request (contract SetupState).
type State struct {
	Initialized bool
	Session     *Session
	Steps       []StepState
	Current     *Step
}

// StepState is one step's state.
type StepState struct {
	Step     Step
	State    string
	Required bool
}

func (r row) view(sess *Session) State {
	st := State{Initialized: r.initialized(), Session: sess}
	if sess == nil {
		return st
	}
	for _, step := range Steps {
		v := r.state(step)
		st.Steps = append(st.Steps, StepState{Step: step, State: v, Required: step.Required()})
		if v == StatePending && st.Current == nil {
			c := step
			st.Current = &c
		}
	}
	return st
}

// sessionHash is the stored hash of a well-formed setup session token.
func sessionHash(token string) (tokens.OpaqueHash, bool) {
	parsed, err := tokens.ParseOpaque(sessionKind, token)
	if err != nil {
		return tokens.OpaqueHash{}, false
	}
	return tokens.HashOpaque(parsed), true
}

// Lookup returns the valid session of the cookie value token, or nil.
func (s *Service) lookup(ctx context.Context, q db.DBTX, r row, token string) (*Session, error) {
	if token == "" || r.completedAt != nil {
		return nil, nil
	}
	h, ok := sessionHash(token)
	if !ok {
		return nil, nil
	}
	var gen int64
	var exp time.Time
	err := q.QueryRow(ctx, `SELECT code_generation, expires_at FROM setup.sessions WHERE token_hash = $1`, h[:]).Scan(&gen, &exp)
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("setup: session: %w", err)
	}
	if gen != r.generation || !s.Clock.Now().Before(exp) {
		return nil, nil
	}
	return &Session{hash: h, ExpiresAt: exp}, nil
}

// GetState returns the state for the cookie value token ("" without one).
func (s *Service) GetState(ctx context.Context, token string) (State, error) {
	r, err := load(ctx, s.Pool, false)
	if err != nil {
		return State{}, err
	}
	if r.completedAt != nil {
		return State{}, ErrCompleted
	}
	sess, err := s.lookup(ctx, s.Pool, r, token)
	if err != nil {
		return State{}, err
	}
	return r.view(sess), nil
}

func (s *Service) newSession(ctx context.Context, tx pgx.Tx, generation int64) (secret.Secret, *Session, error) {
	tok, err := tokens.GenerateOpaque(sessionKind)
	if err != nil {
		return secret.Secret{}, nil, err
	}
	now := s.Clock.Now()
	sess := &Session{hash: tokens.HashOpaque(tok), ExpiresAt: now.Add(SessionValidity)}
	if _, err := tx.Exec(ctx, `INSERT INTO setup.sessions (token_hash, code_generation, expires_at, created_at) VALUES ($1, $2, $3, $4)`,
		sess.hash[:], generation, sess.ExpiresAt, now); err != nil {
		return secret.Secret{}, nil, err
	}
	return tok, sess, nil
}

// CreateSession trades the setup code for a setup session (D19, D20(1),
// D35). It returns the new cookie value and the state.
//
// The limits are atomic (F1): at most one attempt per bucket is in flight in
// this process, and every attempt first commits its failure row, so
// concurrent attempts of a bucket (also across processes) count each other;
// a successful attempt removes its row again. Beyond 20 failures in the
// window every attempt waits 2 s, one at a time, in process and without a
// database connection; more than MaxDelayWaiters queued attempts are 429.
func (s *Service) CreateSession(ctx context.Context, code secret.Secret, client netip.Addr) (secret.Secret, State, error) {
	r, err := load(ctx, s.Pool, false)
	if err != nil {
		return secret.Secret{}, State{}, err
	}
	if r.completedAt != nil {
		return secret.Secret{}, State{}, ErrCompleted
	}
	if !r.initialized() {
		return secret.Secret{}, State{}, ErrNotInitialized
	}
	bucket := Bucket(client)
	if !s.claim(bucket) {
		return secret.Secret{}, State{}, problem.RateLimited(time.Second)
	}
	defer s.release(bucket)
	now := s.Clock.Now()
	since := now.Add(-FailureWindow)
	var id int64
	if err := s.Pool.QueryRow(ctx, `WITH pruned AS (DELETE FROM setup.failures WHERE failed_at <= $1)
		INSERT INTO setup.failures (bucket, failed_at) VALUES ($2, $3) RETURNING id`, since, bucket, now).Scan(&id); err != nil {
		return secret.Secret{}, State{}, fmt.Errorf("setup: failures: %w", err)
	}
	drop := func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = s.Pool.Exec(dctx, `DELETE FROM setup.failures WHERE id = $1`, id)
	}
	var perBucket, global int
	var oldest *time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE bucket = $2), count(*), min(failed_at) FILTER (WHERE bucket = $2)
		FROM setup.failures WHERE failed_at > $1`, since, bucket).Scan(&perBucket, &global, &oldest); err != nil {
		drop()
		return secret.Secret{}, State{}, fmt.Errorf("setup: failures: %w", err)
	}
	if perBucket > FailuresPerBucket { // the own row is counted
		drop()
		retry := FailureWindow
		if oldest != nil {
			retry = oldest.Add(FailureWindow).Sub(now)
		}
		return secret.Secret{}, State{}, problem.RateLimited(retry)
	}
	if global-1 >= GlobalFailures {
		// D35: a delay, never a lock: one attempt at a time waits 2 s.
		if s.waiters.Add(1) > MaxDelayWaiters {
			s.waiters.Add(-1)
			drop()
			return secret.Secret{}, State{}, problem.RateLimited(GlobalDelay * MaxDelayWaiters)
		}
		select {
		case s.delay <- struct{}{}:
		case <-ctx.Done():
			s.waiters.Add(-1)
			return secret.Secret{}, State{}, ctx.Err()
		}
		s.waiters.Add(-1)
		defer func() { <-s.delay }()
		if err := s.Wait(ctx, GlobalDelay); err != nil {
			return secret.Secret{}, State{}, err
		}
	}
	var tok secret.Secret
	var st State
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := load(ctx, tx, false)
		if err != nil {
			return err
		}
		if r.completedAt != nil {
			return ErrCompleted
		}
		norm, ok := NormalizeCode(code.Reveal())
		valid := ok && r.initialized() && subtle.ConstantTimeCompare(hashCode(norm), r.codeHash) == 1 &&
			r.codeExpires != nil && now.Before(*r.codeExpires)
		if !valid {
			return errFailedAttempt // the committed failure row stays
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup.failures WHERE id = $1`, id); err != nil {
			return err
		}
		var sess *Session
		if tok, sess, err = s.newSession(ctx, tx, r.generation); err != nil {
			return err
		}
		st = r.view(sess)
		return nil
	})
	if errors.Is(err, errFailedAttempt) {
		return secret.Secret{}, State{}, ErrCodeInvalid
	}
	if err != nil {
		return secret.Secret{}, State{}, err
	}
	return tok, st, nil
}

// claim marks bucket as having an attempt in flight; false if it has one.
func (s *Service) claim(bucket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[bucket] {
		return false
	}
	s.inflight[bucket] = true
	return true
}

func (s *Service) release(bucket string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, bucket)
}

// errStepBusy refuses a step while another one holds the step lock.
var errStepBusy = problem.New(apierrors.Conflict, "Another setup step is running; try again in a moment.")

// stepLock takes the session-level step lock on a dedicated connection.
// With wait it blocks until the lock is free (the CLI); without, a held
// lock is 409 at once, so concurrent requests never queue on the pool.
func (s *Service) stepLock(ctx context.Context, wait bool) (func(), error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if wait {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, stepLockKey); err != nil {
			conn.Release()
			return nil, fmt.Errorf("setup: lock: %w", err)
		}
	} else {
		var ok bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, stepLockKey).Scan(&ok); err != nil {
			conn.Release()
			return nil, fmt.Errorf("setup: lock: %w", err)
		}
		if !ok {
			conn.Release()
			return nil, errStepBusy
		}
	}
	return func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock($1)`, stepLockKey); err != nil {
			// A failed unlock must not leave the lock with the pooled
			// connection: close it, which ends the session and the lock.
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, nil
}

var errFailedAttempt = errors.New("setup: failed attempt")

// Handover moves the setup session to the domain origin (D35, D45(7)): the
// one-time token (60 s, single use) must name a valid session, which is
// revoked; the returned cookie value is a new session for this origin.
func (s *Service) Handover(ctx context.Context, token secret.Secret) (secret.Secret, State, error) {
	var tok secret.Secret
	var st State
	stale := false
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := load(ctx, tx, false)
		if err != nil {
			return err
		}
		if r.completedAt != nil {
			return ErrCompleted
		}
		parsed, err := tokens.ParseOpaque(handoverKind, token.Reveal())
		if err != nil {
			return ErrSession
		}
		h := tokens.HashOpaque(parsed)
		var sessHash []byte
		var exp time.Time
		err = tx.QueryRow(ctx, `DELETE FROM setup.handover_tokens WHERE token_hash = $1 RETURNING session_hash, expires_at`, h[:]).Scan(&sessHash, &exp)
		if db.IsNoRows(err) {
			return ErrSession
		}
		if err != nil {
			return err
		}
		// The token is consumed in every case below (single use); the
		// session it names ends here too.
		var gen int64
		var sessExp time.Time
		err = tx.QueryRow(ctx, `DELETE FROM setup.sessions WHERE token_hash = $1 RETURNING code_generation, expires_at`, sessHash).Scan(&gen, &sessExp)
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		now := s.Clock.Now()
		if db.IsNoRows(err) || !now.Before(exp) || gen != r.generation || !now.Before(sessExp) {
			stale = true
			return nil
		}
		var sess *Session
		if tok, sess, err = s.newSession(ctx, tx, r.generation); err != nil {
			return err
		}
		st = r.view(sess)
		return nil
	})
	if err == nil && stale {
		err = ErrSession
	}
	return tok, st, err
}

// StepInput is the body of a step update (contract SetupStepUpdate).
type StepInput struct {
	Skip     bool
	Language string
	Name     string
	Domain   string
	Username string
	Email    string
	Password secret.Secret
}

// Result is the state after a step and, for the instance step with a
// domain, the handover URL (a secret: never logged).
type Result struct {
	State    State
	Handover secret.Secret
}

func conflict(detail string) error { return problem.New(apierrors.Conflict, detail) }

// UpdateStep completes or skips step for the session of token (D20, D33,
// D45, D49(3)).
func (s *Service) UpdateStep(ctx context.Context, token string, step Step, in StepInput) (Result, error) {
	unlock, err := s.stepLock(ctx, false)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	// From here the step runs to its end, detached from the request but
	// bounded, so the admin creation and the step commit never split on a
	// client disconnect (F3) and an ACME order gets its own budget (F2).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StepTimeout)
	defer cancel()

	r, err := load(ctx, s.Pool, false)
	if err != nil {
		return Result{}, err
	}
	if r.completedAt != nil {
		return Result{}, ErrCompleted
	}
	sess, err := s.lookup(ctx, s.Pool, r, token)
	if err != nil {
		return Result{}, err
	}
	if sess == nil {
		return Result{}, ErrSession
	}
	if r.state(step) != StatePending {
		return Result{}, ErrStepDone
	}
	for _, prev := range Steps[:step.index()] {
		if r.state(prev) == StatePending {
			return Result{}, conflict("Complete the earlier steps first.")
		}
	}
	if in.Skip && step.Required() {
		return Result{}, conflict("This step cannot be skipped.")
	}
	next := StateDone
	if in.Skip {
		next = StateSkipped
	}
	var res Result
	var changedKeys []string
	var adminID *string
	var domain *string
	if !in.Skip {
		switch step {
		case StepAdmin:
			id, err := s.createAdmin(ctx, in)
			if err != nil {
				return Result{}, err
			}
			adminID = &id
		case StepRecovery:
			var ok bool
			if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM backups.recovery_config)`).Scan(&ok); err != nil {
				return Result{}, err
			}
			if !ok {
				return Result{}, conflict("Run `sudo halvo recovery init` on the server first.")
			}
		case StepNode:
			// D20(8), audit J-05: done means a node has connected, not that
			// the operator ticked a box.
			var ok bool
			if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM infra.nodes WHERE enrolled_at IS NOT NULL)`).Scan(&ok); err != nil {
				return Result{}, err
			}
			if !ok {
				return Result{}, conflict("No node has connected yet. Run the node command on the server first, or skip this step.")
			}
		case StepMasterKey:
			if r.masterKeyDone == nil {
				return Result{}, conflict("Run `sudo halvo master-key export --out FILE` on the server first.")
			}
		case StepInstance:
			if in.Domain != "" {
				d := strings.ToLower(in.Domain)
				if s.Settings != nil {
					if err := s.Settings.Validate(map[string]settings.Change{string(gensettings.AppPublicUrl): {Value: "https://" + d}}); err != nil {
						return Result{}, err
					}
				}
				if s.ACME != nil {
					actx, cancel := context.WithTimeout(ctx, ACMETimeout)
					err := s.ACME.Obtain(actx, d)
					cancel()
					if err != nil {
						s.Logger.WarnContext(ctx, "ACME certificate for the setup domain failed", "error", err.Error())
						// The /domain pointer is what the wizard shows as the
						// certificate failure (TASK-0118, F10).
						return Result{}, &problem.Error{Code: apierrors.ValidationFailed,
							Detail: "No certificate could be obtained for the domain; check its DNS record and that ports 80 and 443 reach this server, or continue without a domain.",
							Fields: []problem.FieldError{problem.Field("/domain", apierrors.ValidationFailed)}}
					}
				}
				domain = &d
			}
		}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := load(ctx, tx, true)
		if err != nil {
			return err
		}
		if cur.completedAt != nil {
			return ErrCompleted
		}
		if cur.state(step) != StatePending {
			return ErrStepDone
		}
		// The session is checked again inside the transaction (F9).
		if again, err := s.lookup(ctx, tx, cur, token); err != nil {
			return err
		} else if again == nil {
			return ErrSession
		}
		if !in.Skip {
			changes := map[string]settings.Change{}
			switch step {
			case StepLanguage:
				changes[string(gensettings.AppDefaultLocale)] = settings.Change{Value: in.Language}
			case StepInstance:
				changes[string(gensettings.AppName)] = settings.Change{Value: in.Name}
				if domain != nil {
					changes[string(gensettings.AppPublicUrl)] = settings.Change{Value: "https://" + *domain}
				}
			}
			if len(changes) > 0 && s.Settings != nil {
				if changedKeys, err = s.Settings.ApplyInTx(ctx, tx, changes); err != nil {
					return err
				}
			}
		}
		cur.steps[step] = next
		raw := map[string]string{}
		for k, v := range cur.steps {
			raw[string(k)] = v
		}
		stepsJSON, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE setup.state SET steps = $1, admin_user_id = COALESCE($2, admin_user_id), domain = COALESCE($3, domain), updated_at = $4`,
			stepsJSON, adminID, domain, s.Clock.Now()); err != nil {
			return err
		}
		if domain != nil {
			h, err := tokens.GenerateOpaque(handoverKind)
			if err != nil {
				return err
			}
			hh := tokens.HashOpaque(h)
			if _, err := tx.Exec(ctx, `INSERT INTO setup.handover_tokens (token_hash, session_hash, expires_at) VALUES ($1, $2, $3)`,
				hh[:], sess.hash[:], s.Clock.Now().Add(HandoverValidity)); err != nil {
				return err
			}
			base := "https://" + *domain
			if s.Settings != nil {
				u, err := s.Settings.PublicURL(ctx, tx, nil, false)
				if err != nil {
					return err
				}
				base = u.String()
			}
			res.Handover = secret.New(base + "/setup#token=" + h.Reveal())
		}
		res.State = cur.view(sess)
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if s.Settings != nil {
		s.Settings.Committed(changedKeys)
	}
	return res, nil
}

// createAdmin creates the one root admin of the admin step (D45(8),
// D49(3)). The step lock is held, so no second creation runs. Setup creates
// only the first account (F3): if an interrupted earlier attempt committed
// its account but not the step, a retry with the same username, email and
// password adopts that account; any other existing account refuses the
// step, so a split can never yield a second root admin.
func (s *Service) createAdmin(ctx context.Context, in StepInput) (string, error) {
	username := auth.NormalizeIdentifier(in.Username)
	email := auth.NormalizeIdentifier(in.Email)
	var fields []problem.FieldError
	if auth.ValidateUsername(username) != nil {
		fields = append(fields, problem.Field("/username", apierrors.ValidationFailed))
	}
	if auth.ValidateEmail(email) != nil || len(email) < 3 {
		fields = append(fields, problem.Field("/email", apierrors.ValidationFailed))
	}
	if auth.ValidatePassword(in.Password) != nil {
		fields = append(fields, problem.Field("/password", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return "", problem.Validation(fields...)
	}
	if s.Users == nil {
		return "", errors.New("setup: no account service")
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, username, email, password_hash, root_admin FROM auth.users ORDER BY id LIMIT 2`)
	if err != nil {
		return "", err
	}
	type account struct {
		id, username, email string
		hash                *string
		root                bool
	}
	var existing []account
	for rows.Next() {
		var a account
		if err := rows.Scan(&a.id, &a.username, &a.email, &a.hash, &a.root); err != nil {
			rows.Close()
			return "", err
		}
		existing = append(existing, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	errExists := conflict("An account already exists. Setup creates only the first account; sign in with the existing one.")
	switch {
	case len(existing) == 1:
		a := existing[0]
		if !a.root || a.username != username || a.email != email || a.hash == nil {
			return "", errExists
		}
		ok, err := auth.VerifyPassword(ctx, s.Hasher, in.Password, *a.hash)
		if err != nil || !ok {
			return "", errExists
		}
		s.Logger.InfoContext(ctx, "setup admin step adopted the account of an interrupted attempt", "user_id", a.id)
		return a.id, nil
	case len(existing) > 1:
		return "", errExists
	}
	u, err := s.Users.CreateUser(ctx, username, email, in.Password, true)
	if err != nil {
		return "", fmt.Errorf("setup: create the root admin: %w", err)
	}
	return u.ID, nil
}

// Complete closes setup (D19, D20(10), D49(3)): every required step done,
// then the code, every session and every handover token are revoked and
// admin:setup.complete is recorded with the step's root admin as actor.
func (s *Service) Complete(ctx context.Context, token string, ip netip.Addr, userAgent string) error {
	unlock, err := s.stepLock(ctx, false)
	if err != nil {
		return err
	}
	defer unlock()
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := load(ctx, tx, true)
		if err != nil {
			return err
		}
		if r.completedAt != nil {
			return ErrCompleted
		}
		sess, err := s.lookup(ctx, tx, r, token)
		if err != nil {
			return err
		}
		if sess == nil {
			return ErrSession
		}
		for _, step := range Steps {
			if step.Required() && r.state(step) != StateDone {
				return conflict("Complete the language, instance and admin steps first.")
			}
		}
		now := s.Clock.Now()
		for _, stmt := range []string{`DELETE FROM setup.handover_tokens`, `DELETE FROM setup.sessions`, `DELETE FROM setup.failures`} {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE setup.state SET completed_at = $1, code_hash = NULL, code_expires_at = NULL, updated_at = $1`, now); err != nil {
			return err
		}
		if s.Recorder == nil {
			return nil
		}
		ev := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}, IP: ip, UserAgent: activity.UserAgent(userAgent)}
		if r.adminUserID != nil {
			ev.Actor = genactivity.Actor{Kind: genactivity.UserActor, ID: *r.adminUserID, IsAdmin: true}
		}
		return s.Recorder.Record(ctx, tx, activity.With(ev, genactivity.AdminSetupComplete, nil))
	})
}

// MarkMasterKeyExported records that `halvo master-key export` wrote the
// key on the terminal (D33); the wizard's master_key step waits for it.
func (s *Service) MarkMasterKeyExported(ctx context.Context) error {
	now := s.Clock.Now()
	_, err := s.Pool.Exec(ctx, `UPDATE setup.state SET master_key_exported_at = $1, updated_at = $1`, now)
	return err
}
