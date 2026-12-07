package auth_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/secret"
)

type admissionHasher struct {
	paneltest.FastHasher
	verifies    atomic.Int32
	running     atomic.Int32
	peak        atomic.Int32
	blockHashes atomic.Bool
	started     chan struct{}
	finish      chan struct{}
	finishOnce  sync.Once
}

func (h *admissionHasher) finishWork() { h.finishOnce.Do(func() { close(h.finish) }) }

func awaitPasswordWork(t *testing.T, h *admissionHasher, results <-chan error) {
	t.Helper()
	select {
	case <-h.started:
	case err := <-results:
		t.Fatalf("request finished before reaching the hasher: %v", err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func (h *admissionHasher) Verify(p secret.Secret, phc string) (bool, error) {
	h.verifies.Add(1)
	h.block()
	defer h.running.Add(-1)
	return h.FastHasher.Verify(p, phc)
}

func (h *admissionHasher) Hash(p secret.Secret) (string, error) {
	if h.blockHashes.Load() {
		h.block()
		defer h.running.Add(-1)
	}
	return h.FastHasher.Hash(p)
}

func (h *admissionHasher) block() {
	n := h.running.Add(1)
	for old := h.peak.Load(); n > old; old = h.peak.Load() {
		if h.peak.CompareAndSwap(old, n) {
			break
		}
	}
	h.started <- struct{}{}
	<-h.finish
}

// TASK-0185 AC-01, AC-03: measure real hasher entries from a mixed burst
// of password writers and logins on independent identifiers and IPs.
func TestPasswordWorkSharedByWritersAndLogin(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 16), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	h.blockHashes.Store(true)
	results := make(chan error, 12)
	for i := range 12 {
		go func() {
			name := fmt.Sprintf("mixed%d", i)
			if i < 10 {
				_, err := p.App.Auth.CreateUser(t.Context(), name, name+"@example.test", secret.New("a sufficiently long password"), false)
				results <- err
			} else {
				_, err := p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: name, Password: secret.New("wrong"), ClientIP: netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))})
				if errors.Is(err, auth.ErrInvalidCredentials) {
					err = nil
				}
				results <- err
			}
		}()
	}
	for range 4 {
		awaitPasswordWork(t, h, results)
	}
	if h.running.Load() != 4 {
		t.Fatalf("running=%d", h.running.Load())
	}
	h.finishWork()
	for range 12 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if h.peak.Load() != 4 {
		t.Fatalf("peak=%d, want 4", h.peak.Load())
	}
}

// TASK-0185 AC-02, AC-03: concurrent failures cannot all pass an unlocked
// counter before the first hash finishes, including across service instances.
func TestAttackPasswordAttemptParallelLockout(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprintf("known=%v", known), func(t *testing.T) {
			h := &admissionHasher{started: make(chan struct{}, 16), finish: make(chan struct{})}
			p := paneltest.New(t, paneltest.Options{Hasher: h})
			t.Cleanup(h.finishWork)
			if known {
				p.CreateUser("burstuser", false)
			}
			// The second panel has a different database default. Admission
			// must still read counters committed while it awaited the lock.
			cfg := p.Pool.Config()
			cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
			otherPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { h.finishWork(); otherPool.Close() })
			other, err := auth.NewService(otherPool, p.Clock, h, nil)
			if err != nil {
				t.Fatal(err)
			}
			services := []*auth.Service{p.App.Auth, other}
			const count = 12
			start := make(chan struct{})
			results := make(chan error, count)
			var wg sync.WaitGroup
			for i := range count {
				wg.Go(func() {
					<-start
					_, err := services[i%len(services)].Login(t.Context(), auth.LoginInput{
						Identifier: " BURSTUSER ", Password: secret.New("wrong password"), ClientIP: netip.MustParseAddr("192.0.2.185"),
					})
					results <- err
				})
			}
			close(start)
			// A busy refusal may arrive before the admitted hash starts.
			<-h.started
			h.finishWork()
			wg.Wait()
			close(results)
			invalid, limited := 0, 0
			for err := range results {
				var pe *problem.Error
				switch {
				case errors.Is(err, auth.ErrInvalidCredentials):
					invalid++
				case errors.As(err, &pe) && pe.Code == apierrors.RateLimited:
					limited++
				default:
					t.Errorf("unexpected result: %v", err)
				}
			}
			if invalid < 1 || invalid > auth.IdentifierThreshold || limited != count-invalid || h.verifies.Load() != int32(invalid) {
				t.Fatalf("invalid=%d limited=%d verifications=%d", invalid, limited, h.verifies.Load())
			}
			// Busy attempts evaluate no guess. Every admitted failure counts;
			// retry the remaining budget through both panel instances.
			for i := invalid; i < auth.IdentifierThreshold; i++ {
				_, err := services[i%len(services)].Login(t.Context(), auth.LoginInput{
					Identifier: " BURSTUSER ", Password: secret.New("wrong password"), ClientIP: netip.MustParseAddr("192.0.2.185"),
				})
				if !errors.Is(err, auth.ErrInvalidCredentials) {
					t.Fatalf("remaining guess %d: %v", i, err)
				}
			}
			_, err = other.Login(t.Context(), auth.LoginInput{Identifier: "burstuser", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.185")})
			requirePasswordLimited(t, err)
			if h.verifies.Load() != auth.IdentifierThreshold {
				t.Fatalf("threshold verifications=%d", h.verifies.Load())
			}
			for _, subject := range []string{"identifier\x00burstuser", "ip\x00192.0.2.185"} {
				key := sha256.Sum256([]byte(subject))
				var failures int
				if err := p.Pool.QueryRow(t.Context(), "SELECT failures FROM auth.login_counters WHERE key=$1", key[:]).Scan(&failures); err != nil || failures != auth.IdentifierThreshold {
					t.Fatalf("counter %q: failures=%d err=%v", subject, failures, err)
				}
			}
		})
	}
}

// TASK-0185 AC-02: rotating identifiers cannot bypass the shared IP budget.
func TestAttackPasswordAttemptParallelIPLockout(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 16), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	ip := netip.MustParseAddr("192.0.2.186")
	key := sha256.Sum256([]byte("ip\x00" + ip.String()))
	_, err := p.Pool.Exec(t.Context(), "INSERT INTO auth.login_counters(key,kind,failures,last_failure_at) VALUES($1,'ip',$2,$3)", key[:], auth.IPThreshold-3, p.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 12)
	for i := range 12 {
		go func() {
			_, err := p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: fmt.Sprintf("invented%d", i), Password: secret.New("wrong"), ClientIP: ip})
			results <- err
		}()
	}
	<-h.started
	h.finishWork()
	invalid := 0
	for range 12 {
		err := <-results
		var pe *problem.Error
		if errors.Is(err, auth.ErrInvalidCredentials) {
			invalid++
		} else if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited {
			t.Errorf("unexpected result: %v", err)
		}
	}
	if invalid < 1 || invalid > 3 || h.verifies.Load() != int32(invalid) {
		t.Fatalf("invalid=%d verifications=%d", invalid, h.verifies.Load())
	}
	for i := invalid; i < 3; i++ {
		_, err := p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: fmt.Sprintf("remaining%d", i), Password: secret.New("wrong"), ClientIP: ip})
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("remaining IP guess %d: %v", i, err)
		}
	}
	_, err = p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: "afterthreshold", Password: secret.New("wrong"), ClientIP: ip})
	requirePasswordLimited(t, err)
	if h.verifies.Load() != 3 {
		t.Fatalf("IP threshold verifications=%d", h.verifies.Load())
	}
	var failures int
	if err := p.Pool.QueryRow(t.Context(), "SELECT failures FROM auth.login_counters WHERE key=$1", key[:]).Scan(&failures); err != nil || failures != auth.IPThreshold {
		t.Fatalf("IP counter: %d, %v", failures, err)
	}
}

// TASK-0185 AC-03: aborting IDKey's caller still counts the failed guess.
func TestAttackPasswordAttemptCanceledHashCountsFailure(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 1), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.App.Auth.Login(ctx, auth.LoginInput{Identifier: "canceled", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.187")})
		done <- err
	}()
	awaitPasswordWork(t, h, done)
	cancel()
	h.finishWork()
	// Activity recording may return context.Canceled after accounting.
	if err := <-done; !errors.Is(err, context.Canceled) && !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("canceled guess result: %v", err)
	}
	var failures int
	if err := p.Pool.QueryRow(t.Context(), "SELECT sum(failures) FROM auth.login_counters").Scan(&failures); err != nil || failures != 2 {
		t.Fatalf("canceled guess: %d, %v", failures, err)
	}
}

// TASK-0185 AC-01: setup adoption uses the same reservation as every
// account password path, without adding login failures to the setup flow.
func TestPasswordWorkSetupAdoption(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 1), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	u := p.CreateUser("setupadmin", true)
	svc, err := setup.New(setup.Deps{Pool: p.Pool, Clock: p.Clock, Users: p.App.Auth, Settings: p.App.Settings, Hasher: h})
	if err != nil {
		t.Fatal(err)
	}
	issued, _, err := svc.IssueCode(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := svc.CreateSession(t.Context(), issued, netip.MustParseAddr("192.0.2.188"))
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		step  setup.Step
		input setup.StepInput
	}{
		{setup.StepLanguage, setup.StepInput{Language: "en"}},
		{setup.StepInstance, setup.StepInput{Name: "Halvo"}},
	} {
		if _, err := svc.UpdateStep(t.Context(), token.Reveal(), step.step, step.input); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := svc.UpdateStep(t.Context(), token.Reveal(), setup.StepAdmin, setup.StepInput{Username: u.Username, Email: u.Email, Password: secret.New(u.Password)})
		done <- err
	}()
	awaitPasswordWork(t, h, done)
	inUse := auth.PasswordWorkInUse()
	h.finishWork()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if inUse != 1 {
		t.Fatalf("setup work reservations = %d, want 1", inUse)
	}
	var counters int
	if err := p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM auth.login_counters").Scan(&counters); err != nil || counters != 0 {
		t.Fatalf("setup changed login counters: %d, %v", counters, err)
	}
}

func requirePasswordLimited(t *testing.T, err error) {
	t.Helper()
	var pe *problem.Error
	if !errors.As(err, &pe) || pe.Code != apierrors.RateLimited || pe.RetryAfter <= 0 {
		t.Fatalf("want rate_limited with retry, got %v", err)
	}
}

// TASK-0185 AC-01, AC-03 (review F1): a hot source cannot occupy the
// shared queue or connection pool, even while its first hash is blocked.
func TestAttackPasswordAttemptSourceFairness(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 4), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hotIP := netip.MustParseAddr("192.0.2.200")
	first := make(chan error, 1)
	go func() {
		_, err := p.App.Auth.Login(ctx, auth.LoginInput{Identifier: "hotfirst", Password: secret.New("wrong"), ClientIP: hotIP})
		first <- err
	}()
	awaitPasswordWork(t, h, first)
	busy := make(chan error, 35)
	for i := range 35 {
		go func() {
			_, err := p.App.Auth.Login(ctx, auth.LoginInput{Identifier: fmt.Sprintf("hot%d", i), Password: secret.New("wrong"), ClientIP: hotIP})
			busy <- err
		}()
	}
	for range 35 {
		requirePasswordLimited(t, <-busy)
	}
	if acquired := p.Pool.Stat().AcquiredConns(); acquired != 1 {
		t.Fatalf("one hot source holds %d connections, want 1", acquired)
	}
	var one int
	if err := p.Pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("unrelated query starved: %d, %v", one, err)
	}
	other := make(chan error, 1)
	go func() {
		_, err := p.App.Auth.Login(ctx, auth.LoginInput{Identifier: "otherip", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("198.51.100.200")})
		other <- err
	}()
	awaitPasswordWork(t, h, other)
	if acquired := p.Pool.Stat().AcquiredConns(); acquired != 2 || h.running.Load() != 2 {
		t.Fatalf("connections=%d running=%d, want two independent attempts", acquired, h.running.Load())
	}
	// With both database-phase slots occupied, a locked third source
	// must be refused by the unlocked pre-check, without entering a queue.
	lockedIP := netip.MustParseAddr("192.0.2.204")
	key := sha256.Sum256([]byte("ip\x00" + lockedIP.String()))
	if _, err := p.Pool.Exec(ctx, "INSERT INTO auth.login_counters(key,kind,failures,last_failure_at,locked_until) VALUES($1,'ip',$2,$3,$4)", key[:], auth.IPThreshold, p.Clock.Now(), p.Clock.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i := range 36 {
		_, err := p.App.Auth.Login(ctx, auth.LoginInput{Identifier: fmt.Sprintf("locked%d", i), Password: secret.New("wrong"), ClientIP: lockedIP})
		requirePasswordLimited(t, err)
	}
	if h.verifies.Load() != 2 || p.Pool.Stat().AcquiredConns() != 2 {
		t.Fatalf("locked source consumed work: verifications=%d acquired=%d", h.verifies.Load(), p.Pool.Stat().AcquiredConns())
	}
	h.finishWork()
	for _, result := range []<-chan error{first, other} {
		if err := <-result; !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("admitted attempt: %v", err)
		}
	}
	if p.Pool.Stat().AcquiredConns() != 0 {
		t.Fatal("completed attempts retained a connection")
	}
}

// TASK-0185 AC-02, AC-03 (review F2, F6): another process's advisory
// lock is never awaited. No queued backend or uncounted hash survives.
func TestAttackPasswordAttemptBusyAdvisoryLock(t *testing.T) {
	for _, subject := range []string{"ip\x00192.0.2.201", "identifier\x00busylock"} {
		t.Run(subject, func(t *testing.T) {
			h := &admissionHasher{started: make(chan struct{}, 1), finish: make(chan struct{})}
			p := paneltest.New(t, paneltest.Options{Hasher: h})
			t.Cleanup(h.finishWork)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			tx, err := p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			key := sha256.Sum256([]byte(subject))
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(encode($1::bytea, 'hex'), 185))", key[:]); err != nil {
				t.Fatal(err)
			}
			_, err = p.App.Auth.Login(ctx, auth.LoginInput{Identifier: "busylock", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.201")})
			requirePasswordLimited(t, err)
			var queued, counters int
			if err := p.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())").Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if err := p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.login_counters").Scan(&counters); err != nil {
				t.Fatal(err)
			}
			if queued != 0 || counters != 0 || h.verifies.Load() != 0 || p.Pool.Stat().AcquiredConns() != 1 {
				t.Fatalf("queued=%d counters=%d verifications=%d acquired=%d", queued, counters, h.verifies.Load(), p.Pool.Stat().AcquiredConns())
			}
		})
	}
}

// acquireBarrier pauses immediately before BeginTx acquires a connection.
// The first two acquisitions are SFTP's lookup and unlocked lockout check.
type acquireBarrier struct {
	calls   atomic.Int32
	entered chan struct{}
	proceed chan struct{}
}

func (b *acquireBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (*acquireBarrier) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (b *acquireBarrier) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if b.calls.Add(1) == 3 {
		close(b.entered)
		<-b.proceed
	}
	return ctx
}
func (*acquireBarrier) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

// TASK-0185 AC-03 (review F6): cancel the actual BeginTx pool acquisition,
// then retry the same source to prove that its request reservation was freed.
func TestPasswordAttemptCanceledPoolAcquisition(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 1), finish: make(chan struct{})}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	t.Cleanup(h.finishWork)
	barrier := &acquireBarrier{entered: make(chan struct{}), proceed: make(chan struct{})}
	cfg := p.Pool.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = barrier
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.finishWork(); pool.Close() })
	svc, err := auth.NewService(pool, p.Clock, h, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetWait(p.Waits.Wait)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := auth.SftpInput{Username: "poolcancel", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.202")}
	done := make(chan error, 1)
	go func() { _, err := svc.AuthenticateSftp(ctx, in, nil); done <- err }()
	<-barrier.entered
	// The unlocked read has returned its connection. Occupy it before
	// the attempt enters BeginTx; cancellation must release both gates.
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	close(barrier.proceed)
	cancel()
	err = <-done
	conn.Release()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pool cancellation: %v", err)
	}
	var counters int
	if err := p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM auth.login_counters").Scan(&counters); err != nil {
		t.Fatal(err)
	}
	if counters != 0 || h.verifies.Load() != 0 || pool.Stat().AcquiredConns() != 0 {
		t.Fatalf("counters=%d verifies=%d acquired=%d", counters, h.verifies.Load(), pool.Stat().AcquiredConns())
	}
	go func() { _, err := svc.AuthenticateSftp(t.Context(), in, nil); done <- err }()
	awaitPasswordWork(t, h, done)
	h.finishWork()
	if err := <-done; !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("retry after cancellation: %v", err)
	}
}

// Review F5: damaged stored hashes remain attributable without exposing
// the hash, presented password or verifier error to the log or caller.
type unreadablePasswordHasher struct{ paneltest.FastHasher }

func (unreadablePasswordHasher) Verify(secret.Secret, string) (bool, error) {
	return false, errors.New("unreadable verifier detail")
}
func TestPasswordAttemptUnreadableHashIdentifiesAccount(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Hasher: unreadablePasswordHasher{}})
	u := p.CreateUser("unreadable", false)
	_, err := p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: u.Username, Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.203")})
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("unreadable hash response: %v", err)
	}
	logs := p.Logs.String()
	if !strings.Contains(logs, "password hash unreadable") || !strings.Contains(logs, `"user_id":"`+u.ID+`"`) || strings.Contains(logs, "unreadable verifier detail") {
		t.Fatalf("missing account diagnostic or exposed verifier error")
	}
}

// Two independent panels must not share source ownership. Their real
// authentication paths still use the same global password-work admission.
func TestPasswordWorkIndependentPanelSources(t *testing.T) {
	h := &admissionHasher{started: make(chan struct{}, 2), finish: make(chan struct{})}
	panels := []*paneltest.Panel{paneltest.New(t, paneltest.Options{Hasher: h}), paneltest.New(t, paneltest.Options{Hasher: h})}
	t.Cleanup(h.finishWork)
	done := make(chan error, 2)
	for _, p := range panels {
		go func() {
			_, err := p.App.Auth.Login(t.Context(), auth.LoginInput{Identifier: "sameuser", Password: secret.New("wrong"), ClientIP: netip.MustParseAddr("192.0.2.205")})
			done <- err
		}()
	}
	for range 2 {
		awaitPasswordWork(t, h, done)
	}
	if h.running.Load() != 2 || auth.PasswordWorkInUse() != 2 {
		t.Fatalf("running=%d work=%d", h.running.Load(), auth.PasswordWorkInUse())
	}
	h.finishWork()
	for range 2 {
		if err := <-done; !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatal(err)
		}
	}
}
