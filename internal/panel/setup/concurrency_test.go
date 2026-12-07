package setup_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/secret"
)

func newService(t *testing.T, p *paneltest.Panel, d setup.Deps) *setup.Service {
	t.Helper()
	d.Pool, d.Clock, d.Settings = p.Pool, p.Clock, p.App.Settings
	if d.Users == nil {
		d.Users = p.App.Auth
	}
	if d.Hasher == nil {
		d.Hasher = paneltest.FastHasher{}
	}
	svc, err := setup.New(d)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func codes(t *testing.T, errs []error) map[apierrors.Code]int {
	t.Helper()
	out := map[apierrors.Code]int{}
	for _, err := range errs {
		out[code(t, err)]++
	}
	return out
}

// SPEC-0012 D35, review F1: 40 parallel wrong attempts of one bucket, split
// over two panel processes, count at most five failures; the rest is 429.
func TestSetupCodeParallelAttemptsPerBucket(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	a, b := newService(t, p, setup.Deps{}), newService(t, p, setup.Deps{})
	right, _, err := a.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	wrong := secret.New("AAAA-AAAA-AAAA")
	if right.Reveal() == wrong.Reveal() {
		wrong = secret.New("BBBB-BBBB-BBBB")
	}
	ip := netip.MustParseAddr("192.0.2.7")
	errs := make([]error, 40)
	var wg sync.WaitGroup
	for i := range errs {
		svc := a
		if i%2 == 1 {
			svc = b
		}
		wg.Go(func() { _, _, errs[i] = svc.CreateSession(ctx, wrong, ip) })
	}
	wg.Wait()
	got := codes(t, errs)
	if got[apierrors.SetupCodeInvalid] > setup.FailuresPerBucket || got[apierrors.SetupCodeInvalid]+got[apierrors.RateLimited] != 40 {
		t.Fatalf("parallel attempts: %v", got)
	}
	var rows int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM setup.failures WHERE bucket = '192.0.2.7'`).Scan(&rows); err != nil || rows > setup.FailuresPerBucket {
		t.Fatalf("%d failure rows, %v", rows, err)
	}
}

// SPEC-0012 D35, review F1: beyond the global threshold one attempt waits
// at a time, at most MaxDelayWaiters queue, the rest is 429 at once, and no
// waiting attempt holds a database connection.
func TestSetupGlobalDelayQueueIsBounded(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	entered, released := make(chan struct{}, 32), make(chan struct{})
	svc := newService(t, p, setup.Deps{Wait: func(ctx context.Context, d time.Duration) error {
		if d != setup.GlobalDelay {
			t.Errorf("delay %v", d)
		}
		entered <- struct{}{}
		select {
		case <-released:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	if _, _, err := svc.IssueCode(ctx, false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < setup.GlobalFailures; i++ {
		if _, err := p.Pool.Exec(ctx, `INSERT INTO setup.failures (bucket, failed_at) VALUES ($1, $2)`, fmt.Sprintf("198.51.100.%d", i), p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	const n = 10
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		ip := netip.AddrFrom4([4]byte{203, 0, 113, byte(i)})
		go func() {
			_, _, err := svc.CreateSession(ctx, secret.New("AAAA-AAAA-AAAA"), ip)
			results <- err
		}()
	}
	timeout := time.After(time.Minute)
	select {
	case <-entered:
	case <-timeout:
		t.Fatal("no attempt reached the delay")
	}
	var early []error
	for len(early) < n-1-setup.MaxDelayWaiters {
		select {
		case err := <-results:
			early = append(early, err)
		case <-timeout:
			t.Fatalf("only %d attempts answered while one waits", len(early))
		}
	}
	if got := codes(t, early); got[apierrors.RateLimited] != n-1-setup.MaxDelayWaiters {
		t.Fatalf("answers while the queue is full: %v", got)
	}
	if acquired := p.Pool.Stat().AcquiredConns(); acquired > 1 {
		t.Fatalf("%d pool connections held while attempts wait", acquired)
	}
	// The pool stays usable.
	var one int
	if err := p.Pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatal(err)
	}
	close(released)
	for i := 0; i < 1+setup.MaxDelayWaiters; i++ {
		select {
		case err := <-results:
			if c := code(t, err); c != apierrors.SetupCodeInvalid {
				t.Fatalf("queued attempt: %v", err)
			}
		case <-timeout:
			t.Fatal("a queued attempt never finished")
		}
	}
}

// splitUsers commits the account and then fails, as a crash between the
// account commit and the step commit would (review F3).
type splitUsers struct {
	auth  *auth.Service
	fail  bool
	block chan struct{}
	in    chan struct{}
}

func (u *splitUsers) CreateUser(ctx context.Context, username, email string, password secret.Secret, root bool) (auth.User, error) {
	if u.in != nil {
		u.in <- struct{}{}
		<-u.block
	}
	usr, err := u.auth.CreateUser(ctx, username, email, password, root)
	if err == nil && u.fail {
		u.fail = false
		return auth.User{}, errors.New("connection lost after the account commit")
	}
	return usr, err
}

func session(t *testing.T, svc *setup.Service, setupCode secret.Secret) string {
	t.Helper()
	tok, _, err := svc.CreateSession(context.Background(), setupCode, netip.MustParseAddr("192.0.2.40"))
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

func doneUntilAdmin(t *testing.T, svc *setup.Service, tok string) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.UpdateStep(ctx, tok, setup.StepLanguage, setup.StepInput{Language: "en"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepInstance, setup.StepInput{Name: "Halvo"}); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0012 D49(3), review F3: an admin step whose account committed but
// whose step did not never yields a second root admin; the retry with the
// same account adopts it.
func TestSetupAdminStepSplitNeverCreatesASecondRoot(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	users := &splitUsers{auth: p.App.Auth, fail: true}
	svc := newService(t, p, setup.Deps{Users: users})
	issued, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := session(t, svc, issued)
	doneUntilAdmin(t, svc, tok)
	first := setup.StepInput{Username: "boss", Email: "boss@example.com", Password: secret.New("correct horse battery staple")}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, first); err == nil {
		t.Fatal("the injected failure did not fail the step")
	}
	other := setup.StepInput{Username: "boss2", Email: "boss2@example.com", Password: secret.New("another long password here")}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, other); code(t, err) != apierrors.Conflict {
		t.Fatalf("a different account after the split: %v", err)
	}
	wrongPassword := first
	wrongPassword.Password = secret.New("not the password of the account")
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, wrongPassword); code(t, err) != apierrors.Conflict {
		t.Fatalf("adopting with a wrong password: %v", err)
	}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, first); err != nil {
		t.Fatalf("retry with the same account: %v", err)
	}
	var users1, roots int
	var adopted bool
	if err := p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth.users), (SELECT count(*) FROM auth.users WHERE root_admin),
		(SELECT admin_user_id = (SELECT id FROM auth.users WHERE username = 'boss') FROM setup.state)`).Scan(&users1, &roots, &adopted); err != nil {
		t.Fatal(err)
	}
	if users1 != 1 || roots != 1 || !adopted {
		t.Fatalf("users %d, roots %d, adopted %v", users1, roots, adopted)
	}
}

// Review F9, F12: a step in flight holds the step lock, so a concurrent
// step is 409 at once and `halvo setup code --regenerate` waits; afterwards
// the old session is invalid. A handover token posted twice at once
// succeeds once.
func TestSetupStepLockAndRegenerate(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	users := &splitUsers{auth: p.App.Auth, in: make(chan struct{}), block: make(chan struct{})}
	svc := newService(t, p, setup.Deps{Users: users})
	issued, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := session(t, svc, issued)
	doneUntilAdmin(t, svc, tok)
	stepDone := make(chan error, 1)
	go func() {
		_, err := svc.UpdateStep(ctx, tok, setup.StepAdmin, setup.StepInput{Username: "boss", Email: "boss@example.com",
			Password: secret.New("correct horse battery staple")})
		stepDone <- err
	}()
	<-users.in // the admin step holds the lock
	if _, err := svc.UpdateStep(ctx, tok, setup.StepMail, setup.StepInput{Skip: true}); code(t, err) != apierrors.Conflict {
		t.Fatalf("a concurrent step: %v", err)
	}
	regenerated := make(chan error, 1)
	go func() {
		_, _, err := svc.IssueCode(ctx, true)
		regenerated <- err
	}()
	select {
	case err := <-regenerated:
		t.Fatalf("regenerate did not wait for the step: %v", err)
	default:
	}
	close(users.block)
	if err := <-stepDone; err != nil {
		t.Fatalf("admin step: %v", err)
	}
	if err := <-regenerated; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStep(ctx, tok, setup.StepMail, setup.StepInput{Skip: true}); code(t, err) != apierrors.TokenInvalid {
		t.Fatalf("the old session after regenerate: %v", err)
	}
}

// Review F12: a handover token posted twice at once succeeds exactly once.
func TestSetupHandoverTokenIsSingleUseUnderConcurrency(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	svc := newService(t, p, setup.Deps{})
	issued, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	tok := session(t, svc, issued)
	if _, err := svc.UpdateStep(ctx, tok, setup.StepLanguage, setup.StepInput{Language: "en"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.UpdateStep(ctx, tok, setup.StepInstance, setup.StepInput{Name: "Halvo", Domain: "panel.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "https://panel.example.com/setup#token="
	url := res.Handover.Reveal()
	if len(url) <= len(prefix) || url[:len(prefix)] != prefix {
		t.Fatalf("handover %q", url)
	}
	token := secret.New(url[len(prefix):])
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, _, errs[i] = svc.Handover(ctx, token) })
	}
	wg.Wait()
	if got := codes(t, errs); got[""] != 1 || got[apierrors.TokenInvalid] != 1 {
		t.Fatalf("two concurrent handovers: %v", got)
	}
}
