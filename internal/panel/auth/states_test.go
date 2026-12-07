package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// states is the per-test MFA world: the users with a factor and the
// enforcement value, wired into the panel's auth service.
type states struct {
	mu       sync.Mutex
	factors  map[string][]auth.FactorKind
	mfa      string
	password bool
}

func installStates(p *paneltest.Panel) *states {
	st := &states{factors: map[string][]auth.FactorKind{}, mfa: auth.MfaRequiredNone, password: true}
	p.App.Auth.SetFactors(func(_ context.Context, _ db.DBTX, userID string) ([]auth.FactorKind, error) {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.factors[userID], nil
	})
	p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		st.mu.Lock()
		defer st.mu.Unlock()
		return auth.Policy{MfaRequired: st.mfa, PasswordLogin: st.password}, nil
	})
	return st
}

// setCookie returns the session cookie a response sets, with the
// __Host- attributes checked.
func setCookie(t *testing.T, res paneltest.Response) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
				t.Fatalf("cookie attributes %+v", c)
			}
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

// statesPanel is a flow panel with the MFA world installed.
func statesPanel(t *testing.T) (*paneltest.Panel, *authfake.Recorder, *states) {
	t.Helper()
	p, rec, _ := flowPanel(t)
	return p, rec, installStates(p)
}

func (st *states) give(userID string, kinds ...auth.FactorKind) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.factors[userID] = kinds
}

func (st *states) require(v string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.mfa = v
}

// bump is what the settings update does for auth.mfa_required (D84).
func bump(t *testing.T, p *paneltest.Panel) {
	t.Helper()
	if err := inTx(t, p, func(tx pgx.Tx) error {
		_, err := p.App.Auth.BumpPolicy(context.Background(), tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func loginAs(t *testing.T, p *paneltest.Panel, u paneltest.User, remember bool) *auth.LoginResult {
	t.Helper()
	res, err := p.App.Auth.Login(context.Background(), auth.LoginInput{
		Identifier: u.Username, Password: secret.New(u.Password), ClientIP: testClient.IP, UserAgent: testClient.UserAgent, Remember: remember,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func authenticate(t *testing.T, p *paneltest.Panel, token secret.Secret) (auth.Session, error) {
	t.Helper()
	s, rotated, err := p.App.Auth.Authenticate(context.Background(), token)
	if !rotated.IsZero() {
		t.Fatal("unexpected rotation")
	}
	return s, err
}

func mustAuthenticate(t *testing.T, p *paneltest.Panel, token secret.Secret) auth.Session {
	t.Helper()
	s, err := authenticate(t, p, token)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func completeFactor(t *testing.T, p *paneltest.Panel, sess auth.Session, factor string) *auth.LoginResult {
	t.Helper()
	var res *auth.LoginResult
	if err := inTx(t, p, func(tx pgx.Tx) error {
		var err error
		res, err = p.App.Auth.CompleteFactor(context.Background(), tx, sess, factor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return res
}

func enterSudo(t *testing.T, p *paneltest.Panel, sess auth.Session, password string) *auth.SudoGrant {
	t.Helper()
	g, err := p.App.Auth.EnterSudoPassword(context.Background(), sess, secret.New(password), testClient)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func sessionCount(t *testing.T, p *paneltest.Panel, userID string) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions WHERE user_id = $1", userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SPEC-0009 AC-03 (D1, D38, D39, D62): the state of a password login is
// mfa_pending with a factor, mfa_setup_required when auth.mfa_required
// covers the user without one, else authenticated — for every enforcement
// value; a pending session lives 10 min absolute and is then gone; every
// state transition rotates the session ID and the cookie.
// AC: SPEC-0009 AC-03
func TestLoginStateMachine(t *testing.T) {
	p, _, st := statesPanel(t)
	root := p.CreateUser("rootish", true)
	plain := p.CreateUser("plainish", false)
	factored := p.CreateUser("factored", false)
	st.give(factored.ID, auth.FactorTOTP, auth.FactorPasskey)

	for _, c := range []struct {
		mfa                   string
		root, plain, factored string
	}{
		{auth.MfaRequiredNone, auth.StateAuthenticated, auth.StateAuthenticated, auth.StateMfaPending},
		{auth.MfaRequiredAdmins, auth.StateMfaSetupRequired, auth.StateAuthenticated, auth.StateMfaPending},
		{auth.MfaRequiredAll, auth.StateMfaSetupRequired, auth.StateMfaSetupRequired, auth.StateMfaPending},
	} {
		st.require(c.mfa)
		for u, want := range map[*paneltest.User]string{&root: c.root, &plain: c.plain, &factored: c.factored} {
			res := loginAs(t, p, *u, false)
			if res.Session.State != want {
				t.Errorf("%s under %s: %s, want %s", u.Username, c.mfa, res.Session.State, want)
			}
			s := mustAuthenticate(t, p, res.Token)
			if s.State != want || s.PublicID == "" || s.Method != auth.MethodPassword {
				t.Errorf("%s under %s: authenticated as %+v", u.Username, c.mfa, s)
			}
			now := p.Clock.Now()
			if want != auth.StateAuthenticated && (!s.ExpiresAt.Equal(now.Add(auth.PendingLifetime)) || s.IdleExpiresAt.After(s.ExpiresAt)) {
				t.Errorf("%s pending lifetime %v / %v", u.Username, s.IdleExpiresAt, s.ExpiresAt)
			}
			if want == auth.StateAuthenticated && !s.ExpiresAt.Equal(now.Add(auth.SessionAbsolute)) {
				t.Errorf("%s lifetime %v", u.Username, s.ExpiresAt)
			}
		}
	}

	// The pending → authenticated transition rotates (new row ID, new
	// cookie, same public ID) and yields the normal lifetimes; the old
	// cookie is dead.
	st.require(auth.MfaRequiredNone)
	pending := loginAs(t, p, factored, true)
	ps := mustAuthenticate(t, p, pending.Token)
	p.Clock.Advance(time.Minute)
	done := completeFactor(t, p, ps, auth.SatisfiedTOTP)
	if done.Session.State != auth.StateAuthenticated || done.Session.ID == ps.ID || done.Token.Reveal() == pending.Token.Reveal() ||
		done.Session.PublicID != ps.PublicID || !done.Session.ExpiresAt.Equal(p.Clock.Now().Add(auth.RememberAbsolute)) {
		t.Fatalf("transition: %+v (from %+v)", done.Session, ps)
	}
	if strings.Join(done.Session.Factors, ",") != "password,totp" {
		t.Fatalf("factors %v", done.Session.Factors)
	}
	if _, err := authenticate(t, p, pending.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("old pending cookie: %v", err)
	}
	// An authenticated session is no transition source.
	if err := inTx(t, p, func(tx pgx.Tx) error {
		_, err := p.App.Auth.CompleteFactor(context.Background(), tx, mustAuthenticate(t, p, done.Token), auth.SatisfiedTOTP)
		return err
	}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("CompleteFactor on an authenticated session: %v", err)
	}

	// A user-verified passkey satisfies both factors (D1).
	if err := inTx(t, p, func(tx pgx.Tx) error {
		res, err := p.App.Auth.EstablishSession(context.Background(), tx, auth.EstablishInput{
			User: auth.User{ID: factored.ID}, Method: auth.MethodPasskey, Satisfied: auth.FactorSet{auth.SatisfiedPasskeyUV}, Client: testClient,
		})
		if err == nil && res.Session.State != auth.StateAuthenticated {
			t.Errorf("UV passkey: %s", res.Session.State)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// An IdP callback is a first factor only (D39): the IdP's amr is not
	// trusted, so a user with a factor is pending.
	if err := inTx(t, p, func(tx pgx.Tx) error {
		res, err := p.App.Auth.EstablishSession(context.Background(), tx, auth.EstablishInput{
			User: auth.User{ID: factored.ID}, Method: auth.MethodOIDC, Satisfied: auth.FactorSet{auth.SatisfiedIdentity}, Client: testClient,
		})
		if err == nil && res.Session.State != auth.StateMfaPending {
			t.Errorf("OIDC login of an MFA user: %s", res.Session.State)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A pending session ends after 10 min and is pruned.
	gone := loginAs(t, p, factored, true)
	p.Clock.Advance(auth.PendingLifetime)
	if _, err := authenticate(t, p, gone.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("pending after 10 min: %v", err)
	}
	if err := p.App.Auth.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.sessions WHERE state <> 'authenticated'").Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d pending sessions after the prune (%v)", left, err)
	}
}

// SPEC-0009 AC-07 (D10, D55): remember me gives idle 30 days and absolute
// 90 days, also when the idle expiry is extended; without it 24 h / 14 days.
// AC: SPEC-0009 AC-07
func TestRememberMe(t *testing.T) {
	p, _, _ := flowPanel(t)
	u := p.CreateUser("remembered", false)
	res := loginAs(t, p, u, true)
	now := p.Clock.Now()
	if !res.Session.Remember || !res.Session.IdleExpiresAt.Equal(now.Add(auth.RememberIdle)) || !res.Session.ExpiresAt.Equal(now.Add(auth.RememberAbsolute)) {
		t.Fatalf("remember lifetimes %+v", res.Session)
	}
	p.Clock.Advance(25 * time.Hour) // past the default idle expiry
	s := mustAuthenticate(t, p, res.Token)
	if !s.IdleExpiresAt.Equal(p.Clock.Now().Add(auth.RememberIdle)) {
		t.Fatalf("extended idle %v", s.IdleExpiresAt)
	}
	plain := loginAs(t, p, u, false)
	if plain.Session.Remember || !plain.Session.IdleExpiresAt.Equal(p.Clock.Now().Add(auth.SessionIdle)) {
		t.Fatalf("default lifetimes %+v", plain.Session)
	}
	p.Clock.Advance(auth.SessionIdle)
	if _, err := authenticate(t, p, plain.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("default session after its idle expiry: %v", err)
	}
	// Over HTTP: remember is a login member and the overview shows it.
	cookie := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]any{"identifier": u.Username, "password": u.Password, "remember": true}})
	if cookie.Status != http.StatusOK {
		t.Fatalf("login with remember: %d %s", cookie.Status, cookie.Body)
	}
	// D91: the remember cookie persists for the server lifetime (Max-Age),
	// also after a rotation (sudo keeps the absolute expiry, so the
	// remaining lifetime); a plain login's cookie is a browser-session
	// cookie. Every cookie keeps the __Host- attributes.
	c := setCookie(t, cookie)
	if c.MaxAge != int(auth.RememberAbsolute/time.Second) {
		t.Fatalf("remember cookie Max-Age %d, want %d", c.MaxAge, int(auth.RememberAbsolute/time.Second))
	}
	p.Clock.Advance(time.Hour)
	sudoRes := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: c.Value,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if sc := setCookie(t, sudoRes); sudoRes.Status != http.StatusOK || sc.MaxAge != int((auth.RememberAbsolute-time.Hour)/time.Second) {
		t.Fatalf("rotated remember cookie: %d Max-Age %d", sudoRes.Status, sc.MaxAge)
	} else {
		cookie = sudoRes
	}
	plainHTTP := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]any{"identifier": u.Username, "password": u.Password}})
	if pc := setCookie(t, plainHTTP); pc.MaxAge != 0 || !pc.Expires.IsZero() {
		t.Fatalf("plain cookie persists: Max-Age %d Expires %v", pc.MaxAge, pc.Expires)
	}
	if bad := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]any{"identifier": u.Username, "password": u.Password, "remember": "yes"}}); bad.Status != http.StatusUnprocessableEntity {
		t.Fatalf("remember as a string: %d", bad.Status)
	}
	var list struct {
		Data []struct {
			Remember bool `json:"remember"`
			Current  bool `json:"current"`
		} `json:"data"`
	}
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/sessions", Cookie: sessionCookieOf(t, cookie)}).JSON(t, &list)
	found := false
	for _, s := range list.Data {
		found = found || (s.Current && s.Remember)
	}
	if !found {
		t.Fatalf("overview %+v", list)
	}
}

// SPEC-0009 AC-07 (D9, D62): sudo with the password rotates the session
// ID (the old cookie is dead) and gives a 15-min ticket; a wrong password
// is invalid_credentials and counts on the login counters; a pending
// session cannot enter sudo; after 15 min the ticket is gone; an MFA user's
// password change keeps state, factors and the ticket on a rotated ID.
// AC: SPEC-0009 AC-07
func TestSudoAndPasswordChangeKeepsState(t *testing.T) {
	p, rec, st := statesPanel(t)
	u := p.CreateUser("sudoer", false)
	sess := mustAuthenticate(t, p, loginAs(t, p, u, false).Token)
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), sess, secret.New("not the password at all"), testClient); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong sudo password: %v", err)
	}
	var failures int
	if err := p.Pool.QueryRow(context.Background(), "SELECT coalesce(max(failures), 0) FROM auth.login_counters WHERE kind = 'identifier'").Scan(&failures); err != nil || failures != 1 {
		t.Fatalf("failure not counted: %d %v", failures, err)
	}
	g := enterSudo(t, p, sess, u.Password)
	if g.Session.ID == sess.ID || !g.SudoUntil.Equal(p.Clock.Now().Add(auth.SudoLifetime)) || g.Session.PublicID != sess.PublicID {
		t.Fatalf("sudo grant %+v", g)
	}
	if ev := rec.Events(t, activity.AuthSudo); len(ev) != 1 || ev[0].Properties["method"] != "password" || ev[0].Subject("user") != u.ID {
		t.Fatalf("auth:sudo %+v", ev)
	}
	s2 := mustAuthenticate(t, p, g.Token)
	if !s2.Sudo(p.Clock.Now()) {
		t.Fatal("no sudo after entering it")
	}
	p.Clock.Advance(auth.SudoLifetime)
	if mustAuthenticate(t, p, g.Token).Sudo(p.Clock.Now()) {
		t.Fatal("sudo outlived 15 min")
	}

	// A pending session cannot enter sudo.
	mfa := p.CreateUser("mfasudo", false)
	st.give(mfa.ID, auth.FactorTOTP)
	pendingSess := mustAuthenticate(t, p, loginAs(t, p, mfa, false).Token)
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), pendingSess, secret.New(mfa.Password), testClient); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("sudo from mfa_pending: %v", err)
	}

	// D62: the MFA user's password change keeps authenticated, the factors
	// and the sudo ticket on a rotated ID; the other session ends.
	done := completeFactor(t, p, pendingSess, auth.SatisfiedTOTP)
	other := loginAs(t, p, mfa, false)
	grant := enterSudo(t, p, mustAuthenticate(t, p, done.Token), mfa.Password)
	acting := mustAuthenticate(t, p, grant.Token)
	res, err := p.App.Auth.ChangePassword(context.Background(), auth.ChangePasswordInput{
		Session: acting, Current: secret.New(mfa.Password), HasCurrent: true, New: secret.New("the new password of the mfa user"),
		ClientIP: testClient.IP,
	})
	if err != nil {
		t.Fatal(err)
	}
	after := mustAuthenticate(t, p, res.Token)
	if after.State != auth.StateAuthenticated || strings.Join(after.Factors, ",") != "password,totp" || after.ID == acting.ID ||
		!after.SudoUntil.Equal(grant.SudoUntil) || after.AuthVersion != acting.AuthVersion+1 || after.PublicID != acting.PublicID ||
		!after.ExpiresAt.Equal(acting.ExpiresAt) {
		t.Fatalf("after the change %+v, before %+v", after, acting)
	}
	if _, err := authenticate(t, p, other.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("other session after the change: %v", err)
	}
	if n := sessionCount(t, p, mfa.ID); n != 1 {
		t.Fatalf("%d sessions after the change", n)
	}
	// Without sudo the service refuses the change itself (the access
	// matrix refuses it before).
	p.Clock.Advance(auth.SudoLifetime)
	if _, err := p.App.Auth.ChangePassword(context.Background(), auth.ChangePasswordInput{
		Session: after, Current: secret.New("the new password of the mfa user"), HasCurrent: true, New: secret.New("yet another password of the user"),
	}); !errors.Is(err, auth.ErrSudoRequired) {
		t.Fatalf("change without sudo: %v", err)
	}
}

// SPEC-0009 AC-20 (D40, D82): auth.mfa_required none → all and none →
// admins with logged-in users: on the next request an authenticated session
// of a covered user without a factor drops to mfa_setup_required on a
// rotated ID (sudo cleared, pending lifetime), a compliant one is
// re-stamped, credential issuance (LockForIssue) and SFTP grants refuse the
// non-compliant user even before the stamp is checked. (Live API keys are
// TASK-0084's, role grants TASK-0091's.)
// AC: SPEC-0009 AC-20
func TestPolicyComplianceAtEveryUse(t *testing.T) {
	p, _, st := statesPanel(t)
	root := p.CreateUser("policyroot", true)
	plain := p.CreateUser("policyplain", false)
	factored := p.CreateUser("policyfactored", false)
	st.give(factored.ID, auth.FactorEmail)

	rootToken := enterSudo(t, p, mustAuthenticate(t, p, loginAs(t, p, root, false).Token), root.Password).Token
	rootSess := mustAuthenticate(t, p, rootToken)
	plainRes := loginAs(t, p, plain, false)
	factoredToken := completeFactor(t, p, mustAuthenticate(t, p, loginAs(t, p, factored, false).Token), auth.SatisfiedEmail).Token
	if rootSess.PolicyVersion != 1 || !rootSess.Sudo(p.Clock.Now()) {
		t.Fatalf("root before: %+v", rootSess)
	}

	issue := func(s auth.Session) error {
		return inTx(t, p, func(tx pgx.Tx) error {
			_, err := p.App.Auth.LockForIssue(context.Background(), tx, s)
			return err
		})
	}

	// none → admins: the setting changes; until the policy bump the stamp
	// still matches, but issuance already refuses the root admin.
	st.require(auth.MfaRequiredAdmins)
	if err := issue(rootSess); !errors.Is(err, auth.ErrMfaRequired) {
		t.Fatalf("issuance for a non-compliant root: %v", err)
	}
	bump(t, p)
	// The root admin's session drops on its next request.
	dropped, newToken, err := p.App.Auth.Authenticate(context.Background(), rootToken)
	if err != nil {
		t.Fatal(err)
	}
	if newToken.IsZero() || dropped.State != auth.StateMfaSetupRequired || dropped.ID == rootSess.ID || !dropped.SudoUntil.IsZero() ||
		dropped.PolicyVersion != 2 || !dropped.ExpiresAt.Equal(p.Clock.Now().Add(auth.PendingLifetime)) {
		t.Fatalf("root after none → admins: %+v (rotated %v)", dropped, !newToken.IsZero())
	}
	if _, err := authenticate(t, p, rootToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("the replaced cookie: %v", err)
	}
	var sudoRows int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.tickets WHERE purpose = 'sudo' AND user_id = $1", root.ID).Scan(&sudoRows); err != nil || sudoRows != 0 {
		t.Fatalf("%d sudo tickets of the dropped session (%v)", sudoRows, err)
	}
	// The plain user is not covered by admins: re-stamped, no rotation.
	ps := mustAuthenticate(t, p, plainRes.Token)
	if ps.State != auth.StateAuthenticated || ps.PolicyVersion != 2 {
		t.Fatalf("plain after none → admins: %+v", ps)
	}

	// none → all: the plain user drops too; the user with a factor stays.
	st.require(auth.MfaRequiredAll)
	bump(t, p)
	plainDropped, plainToken, err := p.App.Auth.Authenticate(context.Background(), plainRes.Token)
	if err != nil || plainToken.IsZero() || plainDropped.State != auth.StateMfaSetupRequired {
		t.Fatalf("plain after admins → all: %+v %v", plainDropped, err)
	}
	if err := issue(plainDropped); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("issuance on a setup session: %v", err)
	}
	fs, ftoken, err := p.App.Auth.Authenticate(context.Background(), factoredToken)
	if err != nil || !ftoken.IsZero() || fs.State != auth.StateAuthenticated || fs.PolicyVersion != 3 {
		t.Fatalf("compliant user: %+v %v", fs, err)
	}
	if err := issue(fs); err != nil {
		t.Fatalf("issuance for a compliant user: %v", err)
	}

	// SFTP grants refuse a non-compliant user (D40) like a wrong password.
	if _, err := p.App.Auth.AuthenticateSftp(context.Background(), auth.SftpInput{Username: plain.Username, Password: secret.New(plain.Password), ClientIP: testClient.IP},
		func(context.Context, pgx.Tx, auth.SftpUser) error { return nil }); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("SFTP for a non-compliant user: %v", err)
	}
	// A dropped session cannot enter sudo (no sudo on a non-compliant
	// session).
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), plainDropped, secret.New(plain.Password), testClient); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("sudo on a dropped session: %v", err)
	}
}

// SPEC-0009 D40 (review L2): compliance is checked live at every
// authentication, so an authenticated session also drops to
// mfa_setup_required without a policy bump (the setting changed before
// TASK-0086 wires BumpPolicy) and when a covered user loses the last factor.
func TestComplianceWithoutPolicyBump(t *testing.T) {
	p, _, st := statesPanel(t)
	u := p.CreateUser("nobumpuser", false)
	tok := loginAs(t, p, u, false).Token
	st.require(auth.MfaRequiredAll) // no BumpPolicy
	dropped, rotated, err := p.App.Auth.Authenticate(context.Background(), tok)
	if err != nil || rotated.IsZero() || dropped.State != auth.StateMfaSetupRequired || dropped.PolicyVersion != 1 {
		t.Fatalf("after the setting changed without a bump: %+v rotated %v %v", dropped, !rotated.IsZero(), err)
	}
	if _, err := authenticate(t, p, tok); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("the replaced cookie: %v", err)
	}

	// The last factor of a covered user goes (TASK-0150 refuses this with
	// mfa_last_factor, D90; the session check holds regardless).
	f := p.CreateUser("lastfactor", false)
	st.give(f.ID, auth.FactorTOTP)
	ftok := completeFactor(t, p, mustAuthenticate(t, p, loginAs(t, p, f, false).Token), auth.SatisfiedTOTP).Token
	if s := mustAuthenticate(t, p, ftok); s.State != auth.StateAuthenticated {
		t.Fatalf("with a factor: %+v", s)
	}
	st.give(f.ID)
	fs, frotated, err := p.App.Auth.Authenticate(context.Background(), ftok)
	if err != nil || frotated.IsZero() || fs.State != auth.StateMfaSetupRequired {
		t.Fatalf("after the last factor went: %+v %v", fs, err)
	}
	// A compliant authenticated session is not rotated.
	st.require(auth.MfaRequiredNone)
	ok := loginAs(t, p, p.CreateUser("stillfine", false), false)
	if s := mustAuthenticate(t, p, ok.Token); s.State != auth.StateAuthenticated {
		t.Fatalf("compliant: %+v", s)
	}
}

// SPEC-0009 AC-21 (D41, D72, S-03): deleting a session and revoke-others
// bump auth_version, write the RevokeUser entry and re-stamp the kept
// session on a rotated ID in one transaction (a rollback leaves nothing);
// every other session and every credential of the old version ends.
// AC: SPEC-0009 AC-21
func TestSessionRevocationRevokesLiveTokens(t *testing.T) {
	p, rec, _ := flowPanel(t)
	u := p.CreateUser("revoker", false)
	ctx := context.Background()
	acting := mustAuthenticate(t, p, enterSudo(t, p, mustAuthenticate(t, p, loginAs(t, p, u, false).Token), u.Password).Token)
	victim := mustAuthenticate(t, p, loginAs(t, p, u, false).Token)
	bystander := loginAs(t, p, u, false)
	before := stateOf(t, p, u.ID)

	// Rollback: canceled after everything was written, before commit.
	cctx, cancel := context.WithCancel(ctx)
	p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == auth.HookSessionsRevoked {
			cancel()
		}
	})
	if _, err := p.App.Auth.RevokeSession(cctx, acting, victim.PublicID, testClient); err == nil {
		t.Fatal("the canceled revocation committed")
	}
	p.App.Auth.Hooks.Set(nil)
	if after := stateOf(t, p, u.ID); after != before {
		t.Fatalf("rolled-back revocation left state: %+v → %+v", before, after)
	}

	// The acting session itself is logout's job; an unknown one is 404.
	if _, err := p.App.Auth.RevokeSession(ctx, acting, acting.PublicID, testClient); !errors.Is(err, auth.ErrCurrentSession) {
		t.Fatalf("deleting the current session: %v", err)
	}
	if _, err := p.App.Auth.RevokeSession(ctx, acting, "ses_01m834d12we2e8b2v8d8353hcz", testClient); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Fatalf("unknown session: %v", err)
	}

	res, err := p.App.Auth.RevokeSession(ctx, acting, victim.PublicID, testClient)
	if err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, p, u.ID)
	if after.authVersion != before.authVersion+1 || after.revocations != before.revocations+1 || after.sessions != 1 {
		t.Fatalf("after the deletion %+v (before %+v)", after, before)
	}
	var logAV int64
	if err := p.Pool.QueryRow(ctx, "SELECT max(auth_version) FROM authz.revocation_log WHERE user_id = $1 AND kind = 'user'", u.ID).Scan(&logAV); err != nil || logAV != after.authVersion {
		t.Fatalf("revocation entry av %d (%v), want %d", logAV, err, after.authVersion)
	}
	kept := mustAuthenticate(t, p, res.Token)
	if kept.ID == acting.ID || kept.AuthVersion != after.authVersion || !kept.SudoUntil.Equal(acting.SudoUntil) || kept.PublicID != acting.PublicID {
		t.Fatalf("kept session %+v (acting %+v)", kept, acting)
	}
	for name, tok := range map[string]secret.Secret{"bystander": bystander.Token} {
		if _, err := authenticate(t, p, tok); !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("%s session after the revocation: %v", name, err)
		}
	}
	// A credential of the deleted session (av of the old version) is
	// refused at its next check: no session of the old version can issue.
	if err := inTx(t, p, func(tx pgx.Tx) error {
		_, err := p.App.Auth.LockForIssue(ctx, tx, victim)
		return err
	}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("issuance on the deleted session: %v", err)
	}
	if ev := rec.Events(t, activity.AccountSessionRevoke); len(ev) != 1 || ev[0].Subject("session") != victim.PublicID || ev[0].Properties["count"] != float64(1) {
		t.Fatalf("account:session.revoke %+v", ev)
	}

	// revoke-others: two more sessions.
	loginAs(t, p, u, false)
	loginAs(t, p, u, true)
	res2, n, err := p.App.Auth.RevokeOtherSessions(ctx, kept, testClient)
	if err != nil || n != 2 {
		t.Fatalf("revoke-others: %d %v", n, err)
	}
	final := stateOf(t, p, u.ID)
	if final.authVersion != after.authVersion+1 || final.revocations != after.revocations+1 || final.sessions != 1 {
		t.Fatalf("after revoke-others %+v", final)
	}
	if s := mustAuthenticate(t, p, res2.Token); s.AuthVersion != final.authVersion || !s.Sudo(p.Clock.Now()) {
		t.Fatalf("kept after revoke-others %+v", s)
	}
	if ev := rec.Events(t, activity.AccountSessionRevoke); len(ev) != 2 || ev[1].Properties["count"] != float64(2) {
		t.Fatalf("account:session.revoke %+v", ev)
	}
	// Without sudo both are refused.
	p.Clock.Advance(auth.SudoLifetime)
	if _, _, err := p.App.Auth.RevokeOtherSessions(ctx, mustAuthenticate(t, p, res2.Token), testClient); !errors.Is(err, auth.ErrSudoRequired) {
		t.Fatalf("revoke-others without sudo: %v", err)
	}
}

// SPEC-0009 AC-07 (D11): the overview lists the user's live sessions with
// the current marker, the device label from the user agent and the IP.
// AC: SPEC-0009 AC-07
func TestSessionOverview(t *testing.T) {
	p, _, _ := flowPanel(t)
	u := p.CreateUser("overview", false)
	other := p.CreateUser("someoneelse", false)
	loginAs(t, p, other, false)
	a := loginAs(t, p, u, false)
	res, err := p.App.Auth.Login(context.Background(), auth.LoginInput{Identifier: u.Username, Password: secret.New(u.Password), ClientIP: testClient.IP,
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := p.App.Auth.ListSessions(context.Background(), mustAuthenticate(t, p, res.Token), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("%d sessions listed", len(list))
	}
	var current int
	for _, s := range list {
		if s.Current {
			current++
			if s.DeviceLabel != "Safari on macOS" || s.IP != testClient.IP.String() || s.State != auth.StateAuthenticated {
				t.Fatalf("current %+v", s)
			}
		} else if s.PublicID != mustAuthenticate(t, p, a.Token).PublicID {
			t.Fatalf("other %+v", s)
		}
	}
	if current != 1 {
		t.Fatalf("%d current markers", current)
	}
	for ua, want := range map[string]string{
		"": "Unknown device",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36": "Chrome on Linux",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:131.0) Gecko/20100101 Firefox/131.0":                  "Firefox on Windows",
		"curl/8.5.0":             "curl/8.5.0",
		strings.Repeat("x", 300): strings.Repeat("x", auth.MaxDeviceLabel),
	} {
		if got := auth.DeviceLabel(ua); got != want {
			t.Errorf("DeviceLabel(%.20q) = %q, want %q", ua, got, want)
		}
	}
}

// SPEC-0009 AC-07 (D12): with auth.password_login = disabled only root
// admins with a second factor log in with a password; everyone else gets
// invalid_credentials.
// AC: SPEC-0009 AC-07
func TestPasswordLoginSwitch(t *testing.T) {
	p, _, st := statesPanel(t)
	st.mu.Lock()
	st.password = false
	st.mu.Unlock()
	plain := p.CreateUser("nopasswordlogin", false)
	rootNoFactor := p.CreateUser("bareroot", true)
	breakGlass := p.CreateUser("breakglass", true)
	st.give(breakGlass.ID, auth.FactorTOTP)
	for _, u := range []paneltest.User{plain, rootNoFactor} {
		if st := loginStatus(p, u.Username, u.Password); st != http.StatusUnauthorized {
			t.Fatalf("%s with password login off: %d", u.Username, st)
		}
	}
	res := loginAs(t, p, breakGlass, false)
	if res.Session.State != auth.StateMfaPending {
		t.Fatalf("break-glass root: %s", res.Session.State)
	}
	// Disabled password login counts nothing against the right password.
	var failures int
	if err := p.Pool.QueryRow(context.Background(), "SELECT coalesce(max(failures), 0) FROM auth.login_counters").Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("lockout failures %d (%v)", failures, err)
	}

	// D92: with password login off, a password is no sudo method — not even
	// for the break-glass root — and nothing is verified or counted; the
	// answer says to use or enroll another method.
	acting := completeFactor(t, p, mustAuthenticate(t, p, res.Token), auth.SatisfiedTOTP)
	sess := mustAuthenticate(t, p, acting.Token)
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), sess, secret.New(breakGlass.Password), testClient); !errors.Is(err, auth.ErrSudoPasswordDisabled) {
		t.Fatalf("password sudo with password login off: %v", err)
	}
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), sess, secret.New("a wrong password, not counted"), testClient); !errors.Is(err, auth.ErrSudoPasswordDisabled) {
		t.Fatalf("wrong password sudo with password login off: %v", err)
	}
	httpRes := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: acting.Token.Reveal(),
		Body: map[string]string{"method": "password", "password": breakGlass.Password}})
	if httpRes.Status != http.StatusForbidden || httpRes.Code() != string(apierrors.MfaRequired) || !strings.Contains(string(httpRes.Body), "enroll a factor") {
		t.Fatalf("password sudo over HTTP: %d %s", httpRes.Status, httpRes.Body)
	}
	if err := p.Pool.QueryRow(context.Background(), "SELECT coalesce(max(failures), 0) FROM auth.login_counters").Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("lockout failures after refused sudo %d (%v)", failures, err)
	}
	if mustAuthenticate(t, p, acting.Token).Sudo(p.Clock.Now()) {
		t.Fatal("sudo granted")
	}
	// Password login back on: password sudo works again.
	st.mu.Lock()
	st.password = true
	st.mu.Unlock()
	if _, err := p.App.Auth.EnterSudoPassword(context.Background(), mustAuthenticate(t, p, acting.Token), secret.New(breakGlass.Password), testClient); err != nil {
		t.Fatalf("password sudo with password login on: %v", err)
	}
}

// SPEC-0009 AC-07 (D45, D80): the recovery CLI's ticket removes factors,
// revokes and is redeemed once into a session through EstablishSession
// (mfa_setup_required under enforcement), also with password login
// disabled; a used, expired, stale or query-string ticket is refused;
// the per-IP limit is charged only for open tickets.
// AC: SPEC-0009 AC-07
func TestRecoveryTicket(t *testing.T) {
	p, rec, st := statesPanel(t)
	ctx := context.Background()
	u := p.CreateUser("lostroot", true)
	st.give(u.ID, auth.FactorTOTP)
	removed := ""
	p.App.Auth.SetFactorReset(func(_ context.Context, _ pgx.Tx, userID string) error {
		removed = userID
		st.give(userID)
		return nil
	})
	old := loginAs(t, p, u, false)
	before := stateOf(t, p, u.ID)
	if _, err := p.App.Auth.Recover(ctx, "nobody-here", "root"); !errors.Is(err, auth.ErrNoSuchAccount) {
		t.Fatalf("unknown account: %v", err)
	}
	ticket, err := p.App.Auth.Recover(ctx, "  LostRoot ", "root")
	if err != nil {
		t.Fatal(err)
	}
	if removed != u.ID || ticket.Len() != auth.TicketTokenLen {
		t.Fatalf("recover: removed %q, ticket length %d", removed, ticket.Len())
	}
	if s := stateOf(t, p, u.ID); s.authVersion != before.authVersion+1 || s.sessions != 0 || s.revocations != before.revocations+1 {
		t.Fatalf("after recover %+v", s)
	}
	if _, err := authenticate(t, p, old.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("old session after recover: %v", err)
	}
	if ev := rec.Events(t, activity.AdminUserRecovered); len(ev) != 1 || ev[0].Actor.Kind != "system" || ev[0].Properties["os_user"] != "root" || ev[0].Subject("user") != u.ID {
		t.Fatalf("admin:user.recovered %+v", ev)
	}
	pub, _ := url.Parse("https://panel.example.test/")
	if link := auth.RecoveryLink(pub, ticket).Reveal(); link != "https://panel.example.test/recover#token="+ticket.Reveal() {
		t.Fatalf("link %s", link)
	}

	st.require(auth.MfaRequiredAll)
	st.mu.Lock()
	st.password = false
	st.mu.Unlock()
	redeem := func(path, tok string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: path,
			Body: map[string]string{"ticket": tok, "new_password": "the recovered root password"}})
	}
	if res := redeem("/api/client/auth/recover?token="+ticket.Reveal(), ticket.Reveal()); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("query-string ticket: %d %s", res.Status, res.Body)
	}
	if res := redeem("/api/client/auth/recover", strings.Repeat("a", 129)); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
		t.Fatalf("long ticket: %d %s", res.Status, res.Body)
	}
	res := redeem("/api/client/auth/recover", ticket.Reveal())
	if res.Status != http.StatusOK {
		t.Fatalf("redeem: %d %s", res.Status, res.Body)
	}
	var lr struct {
		State string `json:"state"`
	}
	res.JSON(t, &lr)
	if lr.State != auth.StateMfaSetupRequired {
		t.Fatalf("redeem state %s, want mfa_setup_required under enforcement", lr.State)
	}
	s := mustAuthenticate(t, p, secret.New(sessionCookieOf(t, res)))
	if s.Method != auth.MethodRecovery || s.State != auth.StateMfaSetupRequired {
		t.Fatalf("recovered session %+v", s)
	}
	if ev := rec.Events(t, activity.AuthRecoveryRedeem); len(ev) != 1 || ev[0].Subject("user") != u.ID {
		t.Fatalf("auth:recovery.redeem %+v", ev)
	}
	if again := redeem("/api/client/auth/recover", ticket.Reveal()); again.Status != http.StatusUnprocessableEntity || again.Code() != string(apierrors.RecoveryTicketInvalid) {
		t.Fatalf("second redeem: %d %s", again.Status, again.Body)
	}
	// A stale ticket: the password changed after the recovery (a newer
	// auth_version) — refused; an expired one too.
	stale, err := p.App.Auth.Recover(ctx, u.Username, "root")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1", u.ID); err != nil {
		t.Fatal(err)
	}
	if res := redeem("/api/client/auth/recover", stale.Reveal()); res.Code() != string(apierrors.RecoveryTicketInvalid) {
		t.Fatalf("stale ticket: %d %s", res.Status, res.Body)
	}
	expired, err := p.App.Auth.Recover(ctx, u.Username, "root")
	if err != nil {
		t.Fatal(err)
	}
	p.Clock.Advance(auth.RecoveryTicketTTL)
	if res := redeem("/api/client/auth/recover", expired.Reveal()); res.Code() != string(apierrors.RecoveryTicketInvalid) {
		t.Fatalf("expired ticket: %d %s", res.Status, res.Body)
	}
	// Garbage never spends the budget; open tickets do (30 per IP and hour).
	for range 40 {
		if res := redeem("/api/client/auth/recover", strings.Repeat("A", auth.TicketTokenLen)); res.Code() != string(apierrors.RecoveryTicketInvalid) {
			t.Fatalf("garbage: %d %s", res.Status, res.Body)
		}
	}
	limited := false
	for range auth.RedeemPerIP + 1 {
		tk, err := p.App.Auth.Recover(ctx, u.Username, "root")
		if err != nil {
			t.Fatal(err)
		}
		if res := redeem("/api/client/auth/recover", tk.Reveal()); res.Status == http.StatusTooManyRequests {
			limited = true
		}
	}
	if !limited {
		t.Fatal("no redeem limit after 31 open tickets")
	}
}

// SPEC-0009 AC-18 (D79): reset and setup completion create no session:
// 204 without Set-Cookie, and no session row of the user exists.
// AC: SPEC-0009 AC-18
func TestResetAndSetupCreateNoSession(t *testing.T) {
	p, _, m := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("resetnosession", false)
	loginAs(t, p, u, false)
	if err := p.App.Auth.RequestPasswordReset(ctx, u.Email, auth.CaptchaSolution{}, testClient); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/password-reset/confirm",
		Body: map[string]string{"token": m.Last(t, auth.TemplatePasswordReset, u.ID).Token.Reveal(), "password": resetPhrase}})
	if res.Status != http.StatusNoContent || res.Header.Get("Set-Cookie") != "" || sessionCount(t, p, u.ID) != 0 {
		t.Fatalf("reset confirm: %d cookie %q sessions %d", res.Status, res.Header.Get("Set-Cookie"), sessionCount(t, p, u.ID))
	}
	pu := passwordless(t, p, "setupnosession")
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/account-setup",
		Body: map[string]string{"token": m.Last(t, auth.TemplateAccountSetup, pu.ID).Token.Reveal(), "password": setupPhrase}})
	if res.Status != http.StatusNoContent || res.Header.Get("Set-Cookie") != "" || sessionCount(t, p, pu.ID) != 0 {
		t.Fatalf("setup: %d cookie %q sessions %d", res.Status, res.Header.Get("Set-Cookie"), sessionCount(t, p, pu.ID))
	}
}

// SPEC-0009 AC-18 (D38, D63): a ticket is refused for another purpose,
// session, user or auth_version, after its expiry and a second time.
// AC: SPEC-0009 AC-18
func TestAttackTicketPurposeBinding(t *testing.T) {
	p, _, _ := flowPanel(t)
	ctx := context.Background()
	u := p.CreateUser("ticketholder", false)
	v := p.CreateUser("ticketthief", false)
	sa := mustAuthenticate(t, p, loginAs(t, p, u, false).Token)
	sb := mustAuthenticate(t, p, loginAs(t, p, u, false).Token)
	bind := auth.TicketBinding{Purpose: auth.PurposeOAuthLink, UserID: u.ID, SessionID: sa.ID, AuthVersion: sa.AuthVersion}
	issue := func(b auth.TicketBinding, ttl time.Duration) auth.Ticket {
		var tk auth.Ticket
		if err := inTx(t, p, func(tx pgx.Tx) error {
			var err error
			tk, err = p.App.Auth.IssueTicket(ctx, tx, b, ttl)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	consume := func(tok secret.Secret, want auth.TicketBinding) error {
		return inTx(t, p, func(tx pgx.Tx) error {
			_, err := p.App.Auth.ConsumeTicket(ctx, tx, tok, want)
			return err
		})
	}
	for name, want := range map[string]auth.TicketBinding{
		"purpose":      {Purpose: auth.PurposeOAuthLogin, UserID: u.ID, SessionID: sa.ID, AuthVersion: sa.AuthVersion},
		"purpose sudo": {Purpose: auth.PurposeOAuthSudo, UserID: u.ID, SessionID: sa.ID, AuthVersion: sa.AuthVersion},
		"session":      {Purpose: auth.PurposeOAuthLink, UserID: u.ID, SessionID: sb.ID, AuthVersion: sa.AuthVersion},
		"user":         {Purpose: auth.PurposeOAuthLink, UserID: v.ID, SessionID: sa.ID, AuthVersion: sa.AuthVersion},
		"auth_version": {Purpose: auth.PurposeOAuthLink, UserID: u.ID, SessionID: sa.ID, AuthVersion: sa.AuthVersion + 1},
		"unbound":      {Purpose: auth.PurposeOAuthLink},
	} {
		tk := issue(bind, time.Minute)
		if err := consume(tk.Token, want); !errors.Is(err, auth.ErrChallengeInvalid) {
			t.Errorf("%s mismatch: %v", name, err)
		}
	}
	tk := issue(bind, time.Minute)
	if err := consume(tk.Token, bind); err != nil {
		t.Fatalf("matching ticket: %v", err)
	}
	if err := consume(tk.Token, bind); !errors.Is(err, auth.ErrChallengeInvalid) {
		t.Fatalf("second use: %v", err)
	}
	late := issue(bind, time.Minute)
	p.Clock.Advance(time.Minute)
	if err := consume(late.Token, bind); !errors.Is(err, auth.ErrChallengeInvalid) {
		t.Fatalf("expired ticket: %v", err)
	}
	for _, garbage := range []string{"", "x", strings.Repeat("A", auth.TicketTokenLen+1), strings.Repeat("!", auth.TicketTokenLen)} {
		if err := consume(secret.New(garbage), bind); !errors.Is(err, auth.ErrChallengeInvalid) {
			t.Fatalf("garbage %q: %v", garbage, err)
		}
	}
	if err := inTx(t, p, func(tx pgx.Tx) error {
		_, err := p.App.Auth.IssueTicket(ctx, tx, auth.TicketBinding{Purpose: auth.PurposeSudo, UserID: u.ID}, time.Minute)
		return err
	}); err == nil {
		t.Fatal("a token-bearing sudo ticket was issued")
	}
}

// SPEC-0009 D65, SPEC-0010 D7, D26: two concurrent demotions of the last
// two root admins through the root guard: exactly one succeeds.
func TestRootGuard(t *testing.T) {
	p, _, _ := flowPanel(t)
	ctx := context.Background()
	a := p.CreateUser("roota", true)
	b := p.CreateUser("rootb", true)
	p.CreateUser("notroot", false)
	demote := func(id string) error {
		return db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			if err := p.App.Auth.RootGuard().Remove(ctx, tx, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "UPDATE auth.users SET root_admin = false WHERE id = $1", id)
			return err
		})
	}
	for round := range 5 {
		if _, err := p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = true WHERE id = ANY($1)", []string{a.ID, b.ID}); err != nil {
			t.Fatal(err)
		}
		errs := make(chan error, 2)
		start := make(chan struct{})
		for _, id := range []string{a.ID, b.ID} {
			go func() {
				<-start
				errs <- demote(id)
			}()
		}
		close(start)
		var ok, refused int
		for range 2 {
			switch err := <-errs; {
			case err == nil:
				ok++
			case errors.Is(err, auth.ErrLastRootAdmin):
				refused++
			default:
				t.Fatal(err)
			}
		}
		var roots int
		if err := p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.users WHERE root_admin").Scan(&roots); err != nil {
			t.Fatal(err)
		}
		if ok != 1 || refused != 1 || roots != 1 {
			t.Fatalf("round %d: %d succeeded, %d refused, %d roots left", round, ok, refused, roots)
		}
	}
	// Review L5: a setup-pending root (no password, cannot log in) is no
	// usable root: with it and one usable root left, that root cannot go.
	if _, err := p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = true WHERE id = ANY($1)", []string{a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE id = $1", b.ID); err != nil {
		t.Fatal(err)
	}
	if err := demote(a.ID); !errors.Is(err, auth.ErrLastRootAdmin) {
		t.Fatalf("demoting the last usable root beside a setup-pending one: %v", err)
	}
	if err := problemCode(auth.ErrLastRootAdmin); err != apierrors.LastRootAdmin {
		t.Fatalf("code %s", err)
	}
}

// Review L5, SPEC-0009 D12, D65: the root guard counts a root only when it
// can log in with the methods enabled now. With password login off, a root
// with a password but no second factor cannot (D12 break-glass needs a
// factor), so it does not keep another root removable; with password login
// on it does.
func TestRootGuardUsableRoots(t *testing.T) {
	p, _, st := statesPanel(t)
	ctx := context.Background()
	a := p.CreateUser("guardfactor", true)
	b := p.CreateUser("guardpassword", true)
	st.give(a.ID, auth.FactorTOTP)
	check := func(id string) error {
		var guard error
		_ = db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			guard = p.App.Auth.RootGuard().Remove(ctx, tx, id)
			return errors.New("roll back") // only the decision is tested
		})
		return guard
	}
	if err := check(a.ID); err != nil {
		t.Fatalf("password login on, removing a: %v", err)
	}
	st.mu.Lock()
	st.password = false
	st.mu.Unlock()
	if err := check(a.ID); !errors.Is(err, auth.ErrLastRootAdmin) {
		t.Fatalf("password login off, removing the root with the factor: %v", err)
	}
	if err := check(b.ID); err != nil {
		t.Fatalf("password login off, removing the root without a factor: %v", err)
	}
}
