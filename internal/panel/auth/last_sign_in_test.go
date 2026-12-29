package auth_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

// lastSignIn is the stored time of the user's last sign-in, zero without one.
func lastSignIn(t *testing.T, p *paneltest.Panel, userID string) time.Time {
	t.Helper()
	var at *time.Time
	if err := p.Pool.QueryRow(context.Background(), "SELECT last_sign_in_at FROM auth.users WHERE id = $1", userID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at == nil {
		return time.Time{}
	}
	return *at
}

// The last sign-in is the moment a sign-in is complete: after the second
// factor, not after the password alone, and never for a session that only gets
// a new ID. Others see a user's picture by it (SPEC-0009 D104).
//
// Task: TASK-0548 AC-02
func TestLastSignIn(t *testing.T) {
	ctx := context.Background()
	w := newMfaWorld(t)
	svc := w.p.App.Auth
	u := w.p.CreateUser("signin-anna", false)
	check := func(what string, want time.Time) {
		t.Helper()
		if got := lastSignIn(t, w.p, u.ID); !got.Equal(want) {
			t.Fatalf("%s: last sign-in %v, want %v", what, got, want)
		}
	}
	check("a new user", time.Time{})
	if _, err := svc.Login(ctx, auth.LoginInput{Identifier: u.Username, Password: secret.New("wrong password"), ClientIP: testClient.IP}); err == nil {
		t.Fatal("a wrong password signs in")
	}
	check("a wrong password", time.Time{})

	first := w.p.Clock.Now()
	s, _ := w.session(u)
	check("the password alone, without a second factor", first)

	// New session IDs: sudo, a changed password, the other sessions ended.
	w.p.Clock.Advance(time.Minute)
	g := enterSudo(t, w.p, s, u.Password)
	s = mustAuthenticate(t, w.p, g.Token)
	next := "another long password"
	res, err := svc.ChangePassword(ctx, auth.ChangePasswordInput{Session: s, Current: secret.New(u.Password), HasCurrent: true, New: secret.New(next), ClientIP: testClient.IP})
	if err != nil {
		t.Fatal(err)
	}
	u.Password = next
	if _, _, err = svc.RevokeOtherSessions(ctx, mustAuthenticate(t, w.p, res.Token), testClient); err != nil {
		t.Fatal(err)
	}
	check("sessions with a new ID", first)

	// The second factor. enrollTotp signs in once more, before the user has one.
	raw, codes := w.enrollTotp(u)
	before := lastSignIn(t, w.p, u.ID)
	pending, _ := w.session(u)
	if pending.State != auth.StateMfaPending {
		t.Fatalf("state %s", pending.State)
	}
	check("the password before the second factor", before)
	if _, err = svc.VerifyMfaTotp(ctx, pending, secret.New("000000"), testClient); err == nil {
		t.Fatal("a wrong code signs in")
	}
	check("a wrong code", before)
	w.p.Clock.Advance(time.Minute)
	if _, err = svc.VerifyMfaTotp(ctx, pending, w.code(raw), testClient); err != nil {
		t.Fatal(err)
	}
	check("the second factor", w.p.Clock.Now())
	w.p.Clock.Advance(time.Minute)
	pending, _ = w.session(u)
	if _, err = svc.VerifyMfaRecoveryCode(ctx, pending, codes[0], testClient); err != nil {
		t.Fatal(err)
	}
	check("a recovery code", w.p.Clock.Now())

	// Every first factor goes through the one function that creates sessions.
	for _, tc := range []struct {
		method    string
		satisfied auth.FactorSet
		complete  bool
	}{
		{auth.MethodPasskey, auth.FactorSet{auth.SatisfiedPasskeyUV}, true},
		{auth.MethodOIDC, auth.FactorSet{auth.SatisfiedIdentity}, false},
		{auth.MethodRecovery, auth.FactorSet{auth.SatisfiedPassword}, false},
	} {
		before := lastSignIn(t, w.p, u.ID)
		w.p.Clock.Advance(time.Minute)
		if err := inTx(t, w.p, func(tx pgx.Tx) error {
			_, err := svc.EstablishSession(ctx, tx, auth.EstablishInput{User: auth.User{ID: u.ID}, Method: tc.method, Satisfied: tc.satisfied, Client: testClient})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		want := before
		if tc.complete {
			want = w.p.Clock.Now()
		}
		check(tc.method, want)
	}
}

// A user who must set up a second factor first has not signed in before they
// did, and one whose session falls back to that state did not sign in again.
//
// Task: TASK-0548 AC-02
func TestLastSignInWithRequiredFactor(t *testing.T) {
	ctx := context.Background()
	w := newMfaWorld(t)
	svc := w.p.App.Auth
	u := w.p.CreateUser("signin-berta", false)
	first := w.p.Clock.Now()
	_, old := w.session(u)
	w.policy(auth.MfaRequiredAll)
	bump(t, w.p)
	w.p.Clock.Advance(time.Minute)
	if s, rotated, err := svc.Authenticate(ctx, old); err != nil || rotated.IsZero() || s.State != auth.StateMfaSetupRequired {
		t.Fatalf("%+v, %v", s, err)
	}
	setup, _ := w.session(u)
	if setup.State != auth.StateMfaSetupRequired {
		t.Fatalf("state %s", setup.State)
	}
	if got := lastSignIn(t, w.p, u.ID); !got.Equal(first) {
		t.Fatalf("before the setup: %v, want %v", got, first)
	}
	begin, err := svc.BeginSetupTotp(ctx, setup)
	if err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(time.Minute)
	if _, err := svc.ConfirmSetupTotp(ctx, setup, w.code(secretOf(t, begin)), testClient); err != nil {
		t.Fatal(err)
	}
	if got := lastSignIn(t, w.p, u.ID); !got.Equal(w.p.Clock.Now()) {
		t.Fatalf("after the setup: %v, want %v", got, w.p.Clock.Now())
	}
}

// Two sign-ins of one user at the same moment both succeed. Each writes the
// user row; with the lock of other credentials (FOR SHARE) both would hold it
// and wait for each other. The counters stop them after they locked the row.
//
// Task: TASK-0548 AC-02
func TestAttackSignInsAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, counters string
		prepare        func(w *mfaWorld, u paneltest.User) func(i int) error
	}{
		{"password", "auth.login_counters", func(w *mfaWorld, u paneltest.User) func(int) error {
			in := auth.LoginInput{Identifier: u.Username, Password: secret.New("wrong password"), ClientIP: testClient.IP}
			if _, err := w.p.App.Auth.Login(ctx, in); err == nil {
				t.Fatal("a wrong password signs in")
			}
			in.Password = secret.New(u.Password)
			return func(int) error { _, err := w.p.App.Auth.Login(ctx, in); return err }
		}},
		{"second factor", "auth.mfa_counters", func(w *mfaWorld, u paneltest.User) func(int) error {
			_, codes := w.enrollTotp(u)
			var pending [2]auth.Session
			for i := range pending {
				pending[i], _ = w.session(u)
			}
			if _, err := w.p.App.Auth.VerifyMfaTotp(ctx, pending[0], secret.New("000000"), testClient); err == nil {
				t.Fatal("a wrong code signs in")
			}
			return func(i int) error {
				_, err := w.p.App.Auth.VerifyMfaRecoveryCode(ctx, pending[i], codes[i], testClient)
				return err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newMfaWorld(t)
			u := w.p.CreateUser("signin-clara", false)
			signIn := tc.prepare(w, u)
			gate, err := w.p.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = gate.Rollback(context.Background()) }()
			if tag, err := gate.Exec(ctx, "SELECT 1 FROM "+tc.counters+" FOR UPDATE"); err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("no counter to wait for: %v, %v", tag, err)
			}
			done := make(chan error, 2)
			// One after the other: two password checks of one account at the same
			// time are refused before they come this far.
			for i := range 2 {
				go func() { done <- signIn(i) }()
				paneltest.Eventually(t, 10*time.Second, "a sign-in waiting", func() bool {
					var n int
					if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n == i+1
				})
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// A function that signs a user in, and what it calls itself, never takes the
// user row FOR SHARE: the update of last_sign_in_at would have to upgrade the
// lock, and two sign-ins at the same moment would wait for each other.
//
// Task: TASK-0548 AC-02
func TestSignInsTakeTheLockOfTheirUpdate(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := call.Fun.(type) {
				case *ast.SelectorExpr:
					calls[fn.Name.Name] = append(calls[fn.Name.Name], f.Sel.Name)
				case *ast.Ident:
					calls[fn.Name.Name] = append(calls[fn.Name.Name], f.Name)
				}
				return true
			})
		}
	}
	signIns := []string{"EstablishSession", "CompleteFactor"}
	for name, called := range calls {
		if slices.Contains(called, "EstablishSession") || slices.Contains(called, "CompleteFactor") {
			signIns = append(signIns, name)
		}
	}
	if len(signIns) < 8 {
		t.Fatalf("only %v sign in", signIns)
	}
	for _, name := range signIns {
		for _, called := range append([]string{name}, calls[name]...) {
			if slices.Contains(calls[called], "LockUserForShare") {
				t.Errorf("%s signs a user in and %s takes the user row FOR SHARE, want LockUserForSignIn", name, called)
			}
		}
	}
}
