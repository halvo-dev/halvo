package auth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/auth/idptest"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The TASK-0083 tests (SPEC-0009 AC-09, AC-29 IdP part, AC-30; T-A01,
// T-B12): every flow runs against idptest through the real D78 policy
// client (the test provider listens on 127.0.0.1 with its own CA, so its
// providers set allow_private_network and ca_pem).

const idpPublic = "https://panel.halvo.test"

type idpWorld struct {
	*mfaWorld
	idp     *idptest.Server
	browser secret.Secret
	root    paneltest.User
	ips     atomic.Int32
	floors  atomic.Int32
}

func newIdpWorld(t *testing.T) *idpWorld {
	t.Helper()
	w := &idpWorld{mfaWorld: newMfaWorld(t), browser: auth.NewBrowserBinding()}
	w.idp = idptest.New(w.p.Clock.Now)
	t.Cleanup(w.idp.Close)
	w.p.App.Auth.SetPublicURL(mustURL(t, idpPublic))
	auth.SetAdapterEndpoints(w.p.App.Auth, w.idp.URL)
	w.p.App.Auth.SetWait(func(context.Context, time.Duration) error {
		w.floors.Add(1)
		return nil
	})
	w.root = w.p.CreateUser("idproot", true)
	return w
}

// client is a fresh client IP per flow (the start limit is per IP).
func (w *idpWorld) client() auth.Client {
	n := w.ips.Add(1)
	return auth.Client{IP: netip.MustParseAddr(fmt.Sprintf("198.51.%d.%d", n/256%256, n%256)), UserAgent: "halvo-test/1"}
}

// provider creates an enabled provider of kind for the test server as the
// root admin in sudo, with mod applied to the input. The kinds with fixed
// endpoints refuse a private network and a CA (D99), so for them the row gets
// both afterwards.
func (w *idpWorld) provider(kind string, mod func(*auth.ProviderInput)) string {
	w.t.Helper()
	in := auth.ProviderInput{Kind: kind, Name: auth.Some("Test " + kind), Enabled: auth.Some(true)}
	fixed := kind != auth.KindOIDC && kind != auth.KindSteam
	if !fixed {
		in.AllowPrivateNetwork, in.CAPEM = auth.Some(true), auth.Some(&w.idp.CAPEM)
	}
	if kind != auth.KindSteam {
		in.ClientID = auth.Some(w.idp.ClientID)
		in.ClientSecret = auth.Some(secret.New(w.idp.ClientSecret))
	}
	if kind == auth.KindOIDC {
		in.Issuer = auth.Some(w.idp.Issuer)
	}
	if mod != nil {
		mod(&in)
	}
	p, err := w.p.App.Auth.CreateIdentityProvider(context.Background(), w.sudo(w.root), true, in, testClient)
	if err != nil {
		w.t.Fatalf("create %s provider: %v", kind, err)
	}
	if fixed {
		if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.identity_providers SET allow_private_network = true, ca_pem = $2 WHERE id = $1", p.ID, w.idp.CAPEM); err != nil {
			w.t.Fatal(err)
		}
	}
	return p.ID
}

// start begins an oauth_login flow in w's browser.
func (w *idpWorld) start(idpID string) string {
	w.t.Helper()
	loc, err := w.p.App.Auth.StartOAuthLogin(context.Background(), idpID, w.browser, w.client())
	if err != nil {
		w.t.Fatalf("start: %v", err)
	}
	return loc
}

// approve plays the provider for loc (Steam: the steamID's assertion).
func (w *idpWorld) approve(loc string) url.Values {
	w.t.Helper()
	var q url.Values
	var err error
	if strings.Contains(loc, "/steam/") {
		q, err = w.idp.SteamAssert(loc, "76561197960287930")
	} else {
		q, err = w.idp.Authorize(loc)
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return q
}

// callback runs the callback of idpID with q in w's browser, with the
// session of token (zero: none).
func (w *idpWorld) callback(idpID string, q url.Values, token secret.Secret) (auth.CallbackResult, error) {
	w.t.Helper()
	in := auth.CallbackInput{IdpID: idpID, Query: q, Browser: w.browser, Presented: token, Client: w.client()}
	if !token.IsZero() {
		if s, err := authenticate(w.t, w.p, token); err == nil {
			in.Session, in.HasSession = s, true
		}
	}
	return w.p.App.Auth.OAuthCallback(context.Background(), in)
}

// login runs a whole oauth_login flow.
func (w *idpWorld) login(idpID string) (auth.CallbackResult, error) {
	w.t.Helper()
	return w.callback(idpID, w.approve(w.start(idpID)), secret.Secret{})
}

func (w *idpWorld) wantFail(res auth.CallbackResult, err error, page string) {
	w.t.Helper()
	if err == nil || res.Login != nil || res.Sudo != nil {
		w.t.Fatalf("callback succeeded: %+v", res)
	}
	if res.Location != idpPublic+page+"#error=oauth_failed" {
		w.t.Fatalf("failure location %q", res.Location)
	}
}

func (w *idpWorld) identities(userID string) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.identities WHERE user_id = $1", userID).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *idpWorld) userByEmail(email string) (id string, hasPassword, setupPending, verified bool) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT id, password_hash IS NOT NULL, setup_pending, email_verified
		FROM auth.users WHERE email = $1`, email).Scan(&id, &hasPassword, &setupPending, &verified); err != nil {
		w.t.Fatal(err)
	}
	return id, hasPassword, setupPending, verified
}

// AC-09: an unlinked identity without create_users or link_by_email fails
// neutrally after the floor; create_users signs up (authenticated, or
// mfa_setup_required under enforcement, D39); the linked identity logs in
// again; a replayed, expired or foreign-browser state is refused before
// the token endpoint.
// AC: SPEC-0009 AC-09
func TestAttackOIDCLoginFlow(t *testing.T) {
	w := newIdpWorld(t)
	idp := w.provider(auth.KindOIDC, nil)
	before := w.floors.Load()
	res, err := w.login(idp)
	w.wantFail(res, err, "/login")
	if w.floors.Load() == before {
		t.Fatal("the no-linked-account failure skipped the response floor (D34)")
	}
	if n := oidcLogins(w); n != 0 {
		t.Fatalf("%d oidc logins recorded for a failure", n)
	}

	if _, err := w.p.App.Auth.UpdateIdentityProvider(context.Background(), w.sudo(w.root), true, idp,
		auth.ProviderInput{CreateUsers: auth.Some(true)}, testClient); err != nil {
		t.Fatal(err)
	}
	loc := w.start(idp)
	for _, want := range []string{"code_challenge_method=S256", "nonce=", "state=", "redirect_uri=" + url.QueryEscape(idpPublic+"/api/client/auth/oauth/"+idp+"/callback")} {
		if !strings.Contains(loc, want) {
			t.Fatalf("authorization URL %s lacks %s", loc, want)
		}
	}
	q := w.approve(loc)
	res, err = w.callback(idp, q, secret.Secret{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Login == nil || res.Login.Session.State != auth.StateAuthenticated || res.Login.Session.Method != auth.MethodOIDC {
		t.Fatalf("signup: %+v", res.Login)
	}
	if res.Location != idpPublic+"/" {
		t.Fatalf("location %q", res.Location)
	}
	id, hasPassword, pending, verified := w.userByEmail("idp-user@example.com")
	if hasPassword || pending || !verified || id != res.Login.Session.User.ID {
		t.Fatalf("created user: password %v, setup_pending %v, email_verified %v", hasPassword, pending, verified)
	}
	if w.identities(id) != 1 {
		t.Fatal("no identity linked")
	}
	if evs := w.rec.Events(t, activity.AccountIdentityLink); len(evs) != 1 || evs[0].Subject("identity_provider") != idp {
		t.Fatalf("identity link events %+v", evs)
	}
	if n := oidcLogins(w); n != 1 {
		t.Fatalf("%d oidc logins", n)
	}

	// The replay never reaches the token endpoint again.
	tokens := w.idp.Hits("/oidc/token")
	res, err = w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/login")
	if w.idp.Hits("/oidc/token") != tokens {
		t.Fatal("a replayed state reached the token endpoint")
	}

	// The linked identity logs in again.
	again, err := w.login(idp)
	if err != nil || again.Login.Session.User.ID != id {
		t.Fatalf("second login: %v %+v", err, again)
	}
	if w.identities(id) != 1 {
		t.Fatal("the second login linked again")
	}

	// Expired state.
	loc = w.start(idp)
	q = w.approve(loc)
	w.p.Clock.Advance(auth.OAuthStateTTL + time.Second)
	res, err = w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/login")

	// Another browser.
	q = w.approve(w.start(idp))
	other := w.browser
	w.browser = auth.NewBrowserBinding()
	res, err = w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/login")
	w.browser = other

	// A state of another provider.
	idp2 := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Second") })
	q = w.approve(w.start(idp))
	res, err = w.callback(idp2, q, secret.Secret{})
	w.wantFail(res, err, "/login")

	// The provider's error answer.
	q = w.approve(w.start(idp))
	q.Set("error", "access_denied")
	res, err = w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/login")
}

func oidcLogins(w *idpWorld) int {
	return withMethod(w.rec.Events(w.t, activity.AuthLogin), auth.MethodOIDC, "")
}

// withMethod counts the events of method (and of userID, if not empty).
func withMethod(evs []authfake.Event, method, userID string) int {
	n := 0
	for _, ev := range evs {
		if ev.Properties["method"] == method && (userID == "" || ev.Subject("user") == userID) {
			n++
		}
	}
	return n
}

// D39, AC-09: an OIDC signup without a password under enforcement lands in
// mfa_setup_required.
// AC: SPEC-0009 AC-09
func TestOIDCSignupUnderEnforcement(t *testing.T) {
	w := newIdpWorld(t)
	idp := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
	w.policy(auth.MfaRequiredAll)
	res, err := w.login(idp)
	if err != nil {
		t.Fatal(err)
	}
	if res.Login.Session.State != auth.StateMfaSetupRequired || res.Location != idpPublic+"/login/setup" {
		t.Fatalf("state %s at %s", res.Login.Session.State, res.Location)
	}
}

// AC-09, D44: every ID token and UserInfo violation is refused.
// AC: SPEC-0009 AC-09
func TestAttackOIDCTokenChecks(t *testing.T) {
	w := newIdpWorld(t)
	user := w.p.CreateUser("oidcchecks", false)
	idp := w.provider(auth.KindOIDC, nil)
	w.linkVia(user, idp)
	d := func(v time.Duration) *time.Duration { return &v }
	str := func(v string) *string { return &v }
	cases := []struct {
		name  string
		tweak idptest.Tweak
		azp   bool
	}{
		{"wrong issuer", idptest.Tweak{Issuer: "https://evil.example/oidc"}, false},
		{"wrong aud", idptest.Tweak{Audience: []string{"another-client"}}, false},
		{"azp of another client", idptest.Tweak{Azp: str("another-client")}, false},
		{"several aud without azp", idptest.Tweak{Audience: []string{w.idp.ClientID, "another-client"}}, false},
		{"azp required but absent", idptest.Tweak{}, true},
		{"alg none", idptest.Tweak{Alg: "none"}, false},
		{"alg HS256", idptest.Tweak{Alg: "HS256"}, false},
		{"wrong nonce", idptest.Tweak{Nonce: str("another-nonce")}, false},
		{"expired", idptest.Tweak{ExpOffset: d(-2 * time.Minute)}, false},
		{"iat in the future", idptest.Tweak{IatOffset: d(5 * time.Minute)}, false},
		{"nbf in the future", idptest.Tweak{NbfOffset: d(5 * time.Minute)}, false},
		{"UserInfo sub differs", idptest.Tweak{UserInfoSub: "subject-2"}, false},
		{"no id_token", idptest.Tweak{NoIDToken: true}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := w.p.App.Auth.UpdateIdentityProvider(context.Background(), w.sudo(w.root), true, idp,
				auth.ProviderInput{AzpRequired: auth.Some(c.azp)}, testClient); err != nil {
				t.Fatal(err)
			}
			w.idp.SetTweak(c.tweak)
			defer w.idp.SetTweak(idptest.Tweak{})
			res, err := w.login(idp)
			w.wantFail(res, err, "/login")
		})
	}
	// The controls: within the skew, a correct azp, several aud with azp.
	for _, tw := range []idptest.Tweak{
		{ExpOffset: d(-30 * time.Second), IatOffset: d(30 * time.Second), NbfOffset: d(30 * time.Second)},
		{Azp: str(w.idp.ClientID)},
		{Audience: []string{w.idp.ClientID, "another-client"}, Azp: str(w.idp.ClientID)},
	} {
		w.idp.SetTweak(tw)
		if res, err := w.login(idp); err != nil || res.Login.Session.User.ID != user.ID {
			t.Fatalf("control %+v: %v", tw, err)
		}
	}
	w.idp.SetTweak(idptest.Tweak{})
	// A discovery document of another issuer: the start fails neutrally.
	w.idp.SetTweak(idptest.Tweak{DiscoveryIssuer: "https://evil.example"})
	if _, err := w.p.App.Auth.StartOAuthLogin(context.Background(), idp, w.browser, w.client()); !errors.Is(err, auth.ErrOAuthUnreachable) {
		t.Fatalf("discovery issuer mismatch: %v", err)
	}
	w.idp.SetTweak(idptest.Tweak{})
	// RFC 9207: an iss parameter of another issuer.
	q := w.approve(w.start(idp))
	q.Set("iss", "https://evil.example/oidc")
	res, err := w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/login")
}

// linkVia links the test provider's current account to u through the
// profile flow (sudo, oauth_link).
func (w *idpWorld) linkVia(u paneltest.User, idpID string) auth.Session {
	w.t.Helper()
	s, token := w.sudoToken(u)
	loc, err := w.p.App.Auth.StartIdentityLink(context.Background(), s, idpID, w.browser, w.client())
	if err != nil {
		w.t.Fatal(err)
	}
	res, err := w.callback(idpID, w.approve(loc), token)
	if err != nil {
		w.t.Fatalf("link: %v", err)
	}
	if res.Location != idpPublic+"/account/security" {
		w.t.Fatalf("link location %q", res.Location)
	}
	return s
}

// sudoToken is a sudo session of u with its cookie token.
func (w *idpWorld) sudoToken(u paneltest.User) (auth.Session, secret.Secret) {
	w.t.Helper()
	s, _ := w.session(u)
	g := enterSudo(w.t, w.p, s, u.Password)
	return mustAuthenticate(w.t, w.p, g.Token), g.Token
}

// AC-30 (D63): an oauth_link callback with the starting session links
// without replacing or rotating it; another session, an expired sudo
// ticket and a re-entered sudo are refused; an oauth_login callback never
// links to the current session.
// AC: SPEC-0009 AC-30
func TestAttackIdentityLinkPurposes(t *testing.T) {
	w := newIdpWorld(t)
	u := w.p.CreateUser("linker", false)
	idp := w.provider(auth.KindOIDC, nil)
	ctx := context.Background()

	link := func(s auth.Session) string {
		loc, err := w.p.App.Auth.StartIdentityLink(ctx, s, idp, w.browser, w.client())
		if err != nil {
			t.Fatal(err)
		}
		return loc
	}
	// Another session of the same user.
	s, _ := w.sudoToken(u)
	q := w.approve(link(s))
	_, otherToken := w.sudoToken(u)
	res, err := w.callback(idp, q, otherToken)
	w.wantFail(res, err, "/account/security")
	// Without any session.
	q = w.approve(link(s))
	res, err = w.callback(idp, q, secret.Secret{})
	w.wantFail(res, err, "/account/security")
	// The sudo ticket expires between start and callback (the state is
	// still valid).
	s, token := w.sudoToken(u)
	w.p.Clock.Advance(auth.SudoLifetime - 2*time.Minute)
	q = w.approve(link(s))
	w.p.Clock.Advance(3 * time.Minute)
	res, err = w.callback(idp, q, token)
	w.wantFail(res, err, "/account/security")
	// A re-entered sudo (the session rotates, the old binding dies).
	s, _ = w.sudoToken(u)
	q = w.approve(link(s))
	g := enterSudo(t, w.p, s, u.Password)
	res, err = w.callback(idp, q, g.Token)
	// The rotation deleted the bound session and with it the state row,
	// so the purpose is unknown: the login page's neutral answer.
	w.wantFail(res, err, "/login")
	if w.identities(u.ID) != 0 {
		t.Fatal("a refused link linked")
	}
	// An oauth_login callback in a logged-in browser never links.
	s, token = w.sudoToken(u)
	res, err = w.callback(idp, w.approve(w.start(idp)), token)
	w.wantFail(res, err, "/login")
	if w.identities(u.ID) != 0 {
		t.Fatal("an oauth_login callback linked to the current session")
	}
	// A newer link start of the session replaces the older one.
	older := w.approve(link(s))
	newer := w.approve(link(s))
	res, err = w.callback(idp, older, token)
	w.wantFail(res, err, "/login")
	var open int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.tickets WHERE session_id = $1 AND purpose = 'oauth_link'", s.ID).Scan(&open); err != nil || open != 1 {
		t.Fatalf("%d open link flows (%v)", open, err)
	}
	// The link with the starting session (the newer flow): linked, session
	// untouched.
	q = newer
	res, err = w.callback(idp, q, token)
	if err != nil || res.Login != nil || res.Sudo != nil {
		t.Fatalf("link: %v %+v", err, res)
	}
	after := mustAuthenticate(t, w.p, token)
	if after.ID != s.ID || !after.Sudo(w.p.Clock.Now()) {
		t.Fatal("the link replaced or rotated the session")
	}
	if w.identities(u.ID) != 1 {
		t.Fatal("not linked")
	}
	// A second link of this provider is a conflict at the start.
	if _, err := w.p.App.Auth.StartIdentityLink(ctx, s, idp, w.browser, w.client()); problemCode(err) != apierrors.Conflict {
		t.Fatalf("second link: %v", err)
	}
	// The identity is now taken: another user cannot link it.
	v := w.p.CreateUser("linker2", false)
	vs, vt := w.sudoToken(v)
	loc, err := w.p.App.Auth.StartIdentityLink(ctx, vs, idp, w.browser, w.client())
	if err != nil {
		t.Fatal(err)
	}
	res, err = w.callback(idp, w.approve(loc), vt)
	w.wantFail(res, err, "/account/security")
	// The link start needs sudo.
	plain, _ := w.session(v)
	if _, err := w.p.App.Auth.StartIdentityLink(ctx, plain, idp, w.browser, w.client()); problemCode(err) != apierrors.SudoRequired {
		t.Fatalf("link without sudo: %v", err)
	}
	if evs := w.rec.Events(t, activity.AccountIdentityLink); len(evs) != 1 || evs[0].Subject("user") != u.ID {
		t.Fatalf("link events %+v", evs)
	}
}

// AC-09, D14, D43: auto-link only to a locally verified, non-privileged
// account with the IdP-verified email.
// AC: SPEC-0009 AC-09
func TestAttackAutoLinkByEmail(t *testing.T) {
	w := newIdpWorld(t)
	idp := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.LinkByEmail = auth.Some(true) })
	u := w.p.CreateUser("autolink", false)
	w.idp.SetUser(idptest.User{Subject: "auto-1", Email: u.Email, EmailVerified: true, Name: "Auto"})
	// The local address is not verified.
	res, err := w.login(idp)
	w.wantFail(res, err, "/login")
	// The IdP does not assert it verified.
	w.verifyEmail(u.ID)
	w.idp.SetUser(idptest.User{Subject: "auto-1", Email: u.Email, EmailVerified: false})
	res, err = w.login(idp)
	w.wantFail(res, err, "/login")
	// Both verified: linked and logged in.
	w.idp.SetUser(idptest.User{Subject: "auto-1", Email: u.Email, EmailVerified: true})
	res, err = w.login(idp)
	if err != nil || res.Login.Session.User.ID != u.ID || w.identities(u.ID) != 1 {
		t.Fatalf("auto-link: %v", err)
	}
	// Never to a root admin.
	w.verifyEmail(w.root.ID)
	w.idp.SetUser(idptest.User{Subject: "auto-2", Email: w.root.Email, EmailVerified: true})
	res, err = w.login(idp)
	w.wantFail(res, err, "/login")
	if w.identities(w.root.ID) != 0 {
		t.Fatal("auto-linked a root admin")
	}
	// Never to the holder of an admin role (D43), however narrow the role.
	holder := w.p.CreateUser("autolink-admin", false)
	w.verifyEmail(holder.ID)
	w.assignAdminRole(holder.ID, "autolink-nodes")
	w.idp.SetUser(idptest.User{Subject: "auto-3", Email: holder.Email, EmailVerified: true})
	res, err = w.login(idp)
	w.wantFail(res, err, "/login")
	if w.identities(holder.ID) != 0 {
		t.Fatal("auto-linked an admin-role holder")
	}
	// A plain user is still linked (D43 excludes only privileged accounts).
	plain := w.p.CreateUser("autolink-plain", false)
	w.verifyEmail(plain.ID)
	w.idp.SetUser(idptest.User{Subject: "auto-4", Email: plain.Email, EmailVerified: true})
	res, err = w.login(idp)
	if err != nil || res.Login.Session.User.ID != plain.ID || w.identities(plain.ID) != 1 {
		t.Fatalf("auto-link of a plain user: %v", err)
	}
}

// assignAdminRole creates a role with one admin permission and assigns it
// to userID through authz.Roles, as the root admin.
func (w *idpWorld) assignAdminRole(userID, name string) {
	w.t.Helper()
	ctx := context.Background()
	rootSubj := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	keys := []string{string(permissions.AdminNodesManage)}
	scope := authz.AllNodes()
	r, err := w.p.App.Roles.Create(ctx, rootSubj, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		w.t.Fatalf("role %s: %v", name, err)
	}
	if _, err := w.p.App.Roles.AssignRoles(ctx, rootSubj, userID, []string{r.ID}); err != nil {
		w.t.Fatal(err)
	}
}

// AC-09: Discord and GitHub through their user APIs, with PKCE and state;
// create_users only with an API-verified email.
// AC: SPEC-0009 AC-09
func TestDiscordAndGitHub(t *testing.T) {
	for _, kind := range []string{auth.KindDiscord, auth.KindGitHub} {
		t.Run(kind, func(t *testing.T) {
			w := newIdpWorld(t)
			idp := w.provider(kind, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
			w.idp.SetUser(idptest.User{Subject: "80351110224678912", Email: kind + "@example.com", EmailVerified: false, Name: "Gamer", Username: "gamer"})
			res, err := w.login(idp)
			w.wantFail(res, err, "/login")
			w.idp.SetUser(idptest.User{Subject: "80351110224678912", Email: kind + "@example.com", EmailVerified: true, Name: "Gamer", Username: "gamer"})
			res, err = w.login(idp)
			if err != nil {
				t.Fatal(err)
			}
			if res.Login.Session.Method != kind {
				t.Fatalf("method %s", res.Login.Session.Method)
			}
			var issuer, subject string
			if err := w.p.Pool.QueryRow(context.Background(), "SELECT issuer, subject FROM auth.identities WHERE user_id = $1",
				res.Login.Session.User.ID).Scan(&issuer, &subject); err != nil {
				t.Fatal(err)
			}
			wantIssuer := map[string]string{auth.KindDiscord: auth.DomainDiscord, auth.KindGitHub: auth.DomainGitHub}[kind]
			if issuer != wantIssuer || subject != "80351110224678912" {
				t.Fatalf("identity %s/%s", issuer, subject)
			}
			if !strings.HasPrefix(res.Login.Session.User.Username, "gamer-") {
				t.Fatalf("username %s", res.Login.Session.User.Username)
			}
			// A replay never reaches the token endpoint again.
			path := map[string]string{auth.KindDiscord: "/discord/oauth2/token", auth.KindGitHub: "/github/login/oauth/access_token"}[kind]
			q := w.approve(w.start(idp))
			if _, err := w.callback(idp, q, secret.Secret{}); err != nil {
				t.Fatal(err)
			}
			hits := w.idp.Hits(path)
			res, err = w.callback(idp, q, secret.Secret{})
			w.wantFail(res, err, "/login")
			if w.idp.Hits(path) != hits {
				t.Fatal("replay reached the token endpoint")
			}
		})
	}
}

// AC-09, D44: Steam's OpenID 2.0 checks.
// AC: SPEC-0009 AC-09
func TestAttackSteam(t *testing.T) {
	w := newIdpWorld(t)
	u := w.p.CreateUser("steamer", false)
	idp := w.provider(auth.KindSteam, nil)
	w.linkVia(u, idp)
	if res, err := w.login(idp); err != nil || res.Login.Session.User.ID != u.ID || res.Login.Session.Method != auth.MethodSteam {
		t.Fatalf("steam login: %v", err)
	}
	loc := w.start(idp)
	if strings.Contains(loc, "code_challenge") {
		t.Fatal("Steam got a PKCE challenge (D69)")
	}
	stale := w.p.Clock.Now().Add(-6*time.Minute).UTC().Format("2006-01-02T15:04:05Z") + "abc"
	cases := []struct {
		name  string
		tweak idptest.Tweak
		edit  func(url.Values)
	}{
		{"wrong op_endpoint", idptest.Tweak{SteamSet: map[string]string{"openid.op_endpoint": "https://evil.example/openid/login"}}, nil},
		{"wrong ns", idptest.Tweak{SteamSet: map[string]string{"openid.ns": "http://openid.net/signon/1.1"}}, nil},
		{"wrong mode", idptest.Tweak{SteamSet: map[string]string{"openid.mode": "cancel"}}, nil},
		{"claimed_id differs from identity", idptest.Tweak{SteamSet: map[string]string{"openid.identity": "https://steamcommunity.com/openid/id/76561197960287931"}}, nil},
		{"claimed_id pattern", idptest.Tweak{SteamSet: map[string]string{
			"openid.claimed_id": "https://evil.example/openid/id/76561197960287930", "openid.identity": "https://evil.example/openid/id/76561197960287930"}}, nil},
		{"signed lacks a field", idptest.Tweak{SteamSet: map[string]string{"openid.signed": "signed,op_endpoint,claimed_id,identity,return_to,response_nonce"}}, nil},
		{"signed field missing", idptest.Tweak{SteamDrop: []string{"openid.assoc_handle"}}, nil},
		{"stale nonce", idptest.Tweak{SteamSet: map[string]string{"openid.response_nonce": stale}}, nil},
		{"invalid signature", idptest.Tweak{SteamInvalid: true}, nil},
		{"return_to of another state", idptest.Tweak{}, func(q url.Values) {
			other := w.approve(w.start(idp))
			q.Set("openid.return_to", other.Get("openid.return_to"))
		}},
		{"tampered field", idptest.Tweak{}, func(q url.Values) {
			q.Set("openid.claimed_id", "https://steamcommunity.com/openid/id/76561197960287931")
			q.Set("openid.identity", "https://steamcommunity.com/openid/id/76561197960287931")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w.idp.SetTweak(c.tweak)
			defer w.idp.SetTweak(idptest.Tweak{})
			q := w.approve(w.start(idp))
			if c.edit != nil {
				c.edit(q)
			}
			res, err := w.callback(idp, q, secret.Secret{})
			w.wantFail(res, err, "/login")
		})
	}
	// A replayed response nonce under a fresh state.
	q := w.approve(w.start(idp))
	if _, err := w.callback(idp, q, secret.Secret{}); err != nil {
		t.Fatal(err)
	}
	fresh := w.approve(w.start(idp))
	replay := url.Values{}
	for k, v := range q {
		replay[k] = v
	}
	replay.Set("state", fresh.Get("state"))
	replay.Set("openid.return_to", fresh.Get("openid.return_to"))
	res, err := w.callback(idp, replay, secret.Secret{})
	w.wantFail(res, err, "/login")
	// check_authentication only ever reached the fixed endpoint.
	for _, c := range w.idp.SteamCallouts() {
		if c != w.idp.URL+"/steam/openid/login" {
			t.Fatalf("check_authentication sent to %s", c)
		}
	}
	if auth.FixedSteamEndpoint() != "https://steamcommunity.com/openid/login" {
		t.Fatal("the production Steam endpoint changed")
	}
	// Steam never creates users or links by email (D14).
	_, err = w.p.App.Auth.CreateIdentityProvider(context.Background(), w.sudo(w.root), true, auth.ProviderInput{
		Kind: auth.KindSteam, Name: auth.Some("Steam 2"), CreateUsers: auth.Some(true),
	}, testClient)
	if problemCode(err) != apierrors.ValidationFailed {
		t.Fatalf("steam create_users: %v", err)
	}
}

// AC-29 (IdP part), D64, D92: an IdP-only account enters sudo by OIDC
// re-authentication (prompt=login, max_age=0, a fresh auth_time) and by a
// fresh Discord callback, with password login switched off too; an old
// auth_time, another identity and another session are refused; afterwards
// it enrolls TOTP and sets a first password.
// AC: SPEC-0009 AC-29
func TestAttackIdPSudo(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	idp := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
	signup, err := w.login(idp)
	if err != nil {
		t.Fatal(err)
	}
	// A user without an identity of the provider cannot start.
	nosudo := w.p.CreateUser("nosudo", false)
	ns, _ := w.session(nosudo)
	if _, err := w.p.App.Auth.StartSudoOAuth(ctx, ns, idp, w.browser, w.client()); problemCode(err) != apierrors.OauthFailed {
		t.Fatalf("sudo start without identity: %v", err)
	}
	// D92: with password login off, the IdP stays a sudo method.
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
	token := signup.Login.Token
	sess := mustAuthenticate(t, w.p, token)
	startSudo := func(s auth.Session) string {
		loc, err := w.p.App.Auth.StartSudoOAuth(ctx, s, idp, w.browser, w.client())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(loc, "prompt=login") || !strings.Contains(loc, "max_age=0") {
			t.Fatalf("sudo URL %s lacks prompt=login and max_age=0", loc)
		}
		return loc
	}
	// An auth_time before the start.
	old := w.p.Clock.Now().Add(-time.Minute)
	w.idp.SetTweak(idptest.Tweak{AuthTime: &old})
	res, err := w.callback(idp, w.approve(startSudo(sess)), token)
	w.wantFail(res, err, "/account/security")
	w.idp.SetTweak(idptest.Tweak{})
	// Another identity of the same provider.
	q := w.approve(startSudo(sess))
	w.idp.SetUser(idptest.User{Subject: "someone-else", Email: "else@example.com", EmailVerified: true})
	res, err = w.callback(idp, q, token)
	w.wantFail(res, err, "/account/security")
	w.idp.SetUser(idptest.User{Subject: "subject-1", Email: "idp-user@example.com", EmailVerified: true, Name: "IdP User"})
	// Another session of the same user.
	other, err := w.login(idp)
	if err != nil {
		t.Fatal(err)
	}
	res, err = w.callback(idp, w.approve(startSudo(sess)), other.Login.Token)
	w.wantFail(res, err, "/account/security")
	// The fresh re-authentication grants sudo on a rotated session.
	res, err = w.callback(idp, w.approve(startSudo(sess)), token)
	if err != nil || res.Sudo == nil {
		t.Fatalf("idp sudo: %v", err)
	}
	sudo := mustAuthenticate(t, w.p, res.Sudo.Token)
	if !sudo.Sudo(w.p.Clock.Now()) || sudo.ID == sess.ID {
		t.Fatal("no sudo on a rotated session")
	}
	if idpSudos := withMethod(w.rec.Events(t, activity.AuthSudo), auth.MethodOIDC, sess.User.ID); idpSudos != 1 {
		t.Fatalf("%d oidc sudo events", idpSudos)
	}
	// Afterwards: TOTP enrollment and a first password (D88).
	if _, err := w.p.App.Auth.BeginTotpSetup(ctx, sudo); err != nil {
		t.Fatalf("totp after idp sudo: %v", err)
	}
	if _, err := w.p.App.Auth.ChangePassword(ctx, auth.ChangePasswordInput{
		Session: sudo, New: secret.New("a first password for the idp user"), ClientIP: testClient.IP,
	}); err != nil {
		t.Fatalf("first password after idp sudo: %v", err)
	}
	// Discord: a fresh callback of the linked subject.
	dw := newIdpWorld(t)
	dIdp := dw.provider(auth.KindDiscord, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
	dw.idp.SetUser(idptest.User{Subject: "80351110224678913", Email: "d@example.com", EmailVerified: true, Username: "duser"})
	dl, err := dw.login(dIdp)
	if err != nil {
		t.Fatal(err)
	}
	ds := mustAuthenticate(t, dw.p, dl.Login.Token)
	loc, err := dw.p.App.Auth.StartSudoOAuth(ctx, ds, dIdp, dw.browser, dw.client())
	if err != nil {
		t.Fatal(err)
	}
	if res, err := dw.callback(dIdp, dw.approve(loc), dl.Login.Token); err != nil || res.Sudo == nil {
		t.Fatalf("discord sudo: %v", err)
	}
}

// The coordinator requirement of TASK-0082: a linked identity of an
// enabled provider is a usable login for the last-method refusal and the
// root guard, and stops being one when the provider is disabled or
// deleted.
func TestAttackIdentityIsALoginMethod(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	idp := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
	res, err := w.login(idp)
	if err != nil {
		t.Fatal(err)
	}
	idpUser := res.Login.Session.User.ID

	// Unlink: the IdP-only account's last method is refused.
	g, err := w.callback(idp, w.approve(func() string {
		loc, err := w.p.App.Auth.StartSudoOAuth(ctx, mustAuthenticate(t, w.p, res.Login.Token), idp, w.browser, w.client())
		if err != nil {
			t.Fatal(err)
		}
		return loc
	}()), res.Login.Token)
	if err != nil {
		t.Fatal(err)
	}
	sudo := mustAuthenticate(t, w.p, g.Sudo.Token)
	list, err := w.p.App.Auth.ListIdentities(ctx, sudo)
	if err != nil || len(list) != 1 || list[0].IdpID != idp || list[0].Kind != auth.KindOIDC {
		t.Fatalf("identities %v %+v", err, list)
	}
	if err := w.p.App.Auth.UnlinkIdentity(ctx, sudo, list[0].ID, testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("unlink last method: %v", err)
	}
	// Deleting the provider is refused while it is someone's last method.
	if err := w.p.App.Auth.DeleteIdentityProvider(ctx, w.sudo(w.root), true, idp, testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("delete last-method provider: %v", err)
	}

	// The root guard: a second root whose only login is the identity.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = true WHERE id = $1", idpUser); err != nil {
		t.Fatal(err)
	}
	guard := func() error {
		return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.p.App.Auth.RootGuard().Remove(ctx, tx, w.root.ID) })
	}
	if err := guard(); err != nil {
		t.Fatalf("the identity root does not count: %v", err)
	}
	// A password-less user with a passkey and a linked identity.
	pw := &pkWorld{mfaWorld: w.mfaWorld, a: webauthntest.New(pkRPID, pkOrigin), browser: auth.NewBrowserBinding()}
	pkUser := w.p.CreateUser("pkidp", false)
	pkSudo := w.sudo(pkUser)
	_, pk, _ := pw.enrollOn(pkSudo, true, true, 0, 1)
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", pkUser.ID); err != nil {
		t.Fatal(err)
	}
	linkDirect(w, pkUser.ID, idp, "pk-subject")

	// Disabled: the identity counts nowhere.
	setEnabled := func(id string, on bool) {
		t.Helper()
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, id, auth.ProviderInput{Enabled: auth.Some(on)}, testClient); err != nil {
			t.Fatal(err)
		}
	}
	setEnabled(idp, false)
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Fatalf("a disabled provider's identity counted for the root guard: %v", err)
	}
	if err := w.p.App.Auth.DeletePasskey(ctx, pkSudo, pk.ID, testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("delete the last passkey beside a disabled identity: %v", err)
	}
	// Enabled again: the guard passes and the passkey may go.
	setEnabled(idp, true)
	if err := guard(); err != nil {
		t.Fatalf("the re-enabled identity does not count: %v", err)
	}
	if err := w.p.App.Auth.DeletePasskey(ctx, pkSudo, pk.ID, testClient); err != nil {
		t.Fatalf("delete a passkey beside a linked identity: %v", err)
	}

	// Deleted: a second provider whose identity is the only usable login
	// of another root while password login is off (its password keeps the
	// provider deletable, D14, but completes no login, D12).
	if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = false WHERE id = $1", idpUser); err != nil {
		t.Fatal(err)
	}
	idpB := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Second") })
	root2 := w.p.CreateUser("idproot2", true)
	linkDirect(w, root2.ID, idpB, "root2-subject")
	rootSudo := w.sudo(w.root)
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
	if err := guard(); err != nil {
		t.Fatalf("the second root's identity does not count: %v", err)
	}
	// Review R1: deleting B would leave no usable root (the first root's
	// password completes no login with password login off), so it is
	// refused although no user loses a stored method.
	if err := w.p.App.Auth.DeleteIdentityProvider(ctx, rootSudo, true, idpB, testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
		t.Fatalf("delete of the last usable root's provider: %v", err)
	}
	// With the first root usable (an identity of the enabled provider A),
	// B may go, and with it the second root's only usable login.
	linkDirect(w, w.root.ID, idp, "root1-subject")
	if err := w.p.App.Auth.DeleteIdentityProvider(ctx, rootSudo, true, idpB, testClient); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := guard(); problemCode(err) != apierrors.LastRootAdmin {
		t.Fatalf("a deleted provider's identity counted: %v", err)
	}
	if evs := w.rec.Events(t, activity.AdminIdentityProviderDelete); len(evs) != 1 || evs[0].Subject("identity_provider") != idpB {
		t.Fatalf("delete events %+v", evs)
	}
}

// linkDirect links an identity of idpID to userID in the database.
func linkDirect(w *idpWorld, userID, idpID, subject string) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, created_at)
		VALUES ($1, $2, $3, $4, $5, now())`, ids.New(ids.Identity), userID, idpID, w.idp.Issuer, subject); err != nil {
		w.t.Fatal(err)
	}
}

// Unlink with another login method left records account:identity.unlink.
func TestUnlinkIdentity(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("unlinker", false)
	idp := w.provider(auth.KindGitHub, nil)
	w.idp.SetUser(idptest.User{Subject: "4242", Email: "gh@example.com", EmailVerified: true, Username: "gh"})
	s := w.linkVia(u, idp)
	list, err := w.p.App.Auth.ListIdentities(ctx, s)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	plain, _ := w.session(u)
	if err := w.p.App.Auth.UnlinkIdentity(ctx, plain, list[0].ID, testClient); problemCode(err) != apierrors.SudoRequired {
		t.Fatalf("unlink without sudo: %v", err)
	}
	if err := w.p.App.Auth.UnlinkIdentity(ctx, w.sudo(u), "ido_00000000000000000000000000", testClient); problemCode(err) != apierrors.NotFound {
		t.Fatalf("unlink unknown: %v", err)
	}
	if err := w.p.App.Auth.UnlinkIdentity(ctx, w.sudo(u), list[0].ID, testClient); err != nil {
		t.Fatal(err)
	}
	if w.identities(u.ID) != 0 {
		t.Fatal("not unlinked")
	}
	if evs := w.rec.Events(t, activity.AccountIdentityUnlink); len(evs) != 1 || evs[0].Properties["kind"] != auth.KindGitHub ||
		evs[0].Subject("identity") != list[0].ID || evs[0].Subject("identity_provider") != idp {
		t.Fatalf("unlink events %+v", evs)
	}
}

// D43, D49, D89: provider administration and the trust rules.
func TestAttackProviderAdministration(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	admin := w.p.CreateUser("idpadmin", false)
	rootPlain, _ := w.session(w.root)
	oidc := func(name string) auth.ProviderInput {
		return auth.ProviderInput{Kind: auth.KindOIDC, Name: auth.Some(name), Issuer: auth.Some(w.idp.Issuer), ClientID: auth.Some("c")}
	}
	// Creation is auth trust: root and sudo, never an API key.
	if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, w.sudo(admin), true, oidc("a"), testClient); problemCode(err) != apierrors.RootSessionRequired {
		t.Fatalf("non-root create: %v", err)
	}
	if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, rootPlain, true, oidc("a"), testClient); problemCode(err) != apierrors.SudoRequired {
		t.Fatalf("root create without sudo: %v", err)
	}
	if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, auth.Session{}, false, oidc("a"), testClient); problemCode(err) != apierrors.RootSessionRequired {
		t.Fatalf("keyed create: %v", err)
	}
	p, err := w.p.App.Auth.CreateIdentityProvider(ctx, w.sudo(w.root), true, oidc("Keycloak"), testClient)
	if err != nil {
		t.Fatal(err)
	}
	if p.Enabled || p.HasClientSecret || p.RedirectURI != idpPublic+"/api/client/auth/oauth/"+p.ID+"/callback" ||
		p.DiscoveryURL == nil || *p.DiscoveryURL != w.idp.Issuer+"/.well-known/openid-configuration" ||
		strings.Join(p.AllowedAlgs, ",") != "RS256,ES256,EdDSA" || strings.Join(p.Scopes, ",") != "openid,email,profile" {
		t.Fatalf("defaults %+v", p)
	}
	if evs := w.rec.Events(t, activity.AdminIdentityProviderCreate); len(evs) != 1 || evs[0].Properties["kind"] != auth.KindOIDC {
		t.Fatalf("create events %+v", evs)
	}
	// Validation.
	bad := []auth.ProviderInput{
		{Kind: "saml", Name: auth.Some("x")},
		{Kind: auth.KindOIDC},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), Issuer: auth.Some("http://plain.example")},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), Issuer: auth.Some("https://a.example?q=1")},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), Scopes: auth.Some([]string{"email"})},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), AllowedAlgs: auth.Some([]string{"HS256"})},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), AllowedAlgs: auth.Some([]string{"none"})},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), Enabled: auth.Some(true)},
		{Kind: auth.KindDiscord, Name: auth.Some("x"), Issuer: auth.Some("https://discord.com")},
		{Kind: auth.KindGitHub, Name: auth.Some("x"), ClientID: auth.Some("c"), Enabled: auth.Some(true)},
		{Kind: auth.KindSteam, Name: auth.Some("x"), ClientID: auth.Some("c")},
		{Kind: auth.KindSteam, Name: auth.Some("x"), LinkByEmail: auth.Some(true)},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), CAPEM: auth.Some(ptr("not a pem"))},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), CAPEM: auth.Some(ptr(w.idp.CAPEM + "trailing garbage"))},
		{Kind: auth.KindOIDC, Name: auth.Some("x"), CAPEM: auth.Some(ptr("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"))},
	}
	for i, in := range bad {
		if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, w.sudo(w.root), true, in, testClient); problemCode(err) != apierrors.ValidationFailed {
			t.Fatalf("bad input %d: %v", i, err)
		}
	}
	// An update that widens nothing: any admin (the handler checked
	// admin.settings.manage), also without sudo or a session.
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, auth.Session{}, false, p.ID, auth.ProviderInput{Name: auth.Some("Renamed")}, testClient); err != nil {
		t.Fatalf("narrow update: %v", err)
	}
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(admin), true, p.ID, auth.ProviderInput{AllowedAlgs: auth.Some([]string{"RS256"})}, testClient); err != nil {
		t.Fatalf("narrowing algorithms: %v", err)
	}
	// Every widening change needs a human root admin in sudo.
	sec := secret.New("new secret")
	widening := []auth.ProviderInput{
		{LinkByEmail: auth.Some(true)}, {CreateUsers: auth.Some(true)}, {AllowedAlgs: auth.Some([]string{"RS256", "PS256"})},
		{Issuer: auth.Some(w.idp.Issuer + "/v2")}, {DiscoveryURL: auth.Some(w.idp.Issuer + "/discovery")},
		{ClientID: auth.Some("other")}, {ClientSecret: auth.Some(sec)}, {AllowPrivateNetwork: auth.Some(true)},
		{CAPEM: auth.Some(&w.idp.CAPEM)},
	}
	for i, in := range widening {
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(admin), true, p.ID, in, testClient); problemCode(err) != apierrors.RootSessionRequired {
			t.Fatalf("widening %d by a non-root: %v", i, err)
		}
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, auth.Session{}, false, p.ID, in, testClient); problemCode(err) != apierrors.RootSessionRequired {
			t.Fatalf("widening %d by a key: %v", i, err)
		}
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, rootPlain, true, p.ID, in, testClient); problemCode(err) != apierrors.SudoRequired {
			t.Fatalf("widening %d by root without sudo: %v", i, err)
		}
	}
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, p.ID, auth.ProviderInput{
		AzpRequired: auth.Some(true), CreateUsers: auth.Some(true),
	}, testClient); err != nil {
		t.Fatal(err)
	}
	for i, in := range []auth.ProviderInput{
		{AzpRequired: auth.Some(false)},
		{Enabled: auth.Some(true), ClientSecret: auth.Some(sec)},
	} {
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(admin), true, p.ID, in, testClient); problemCode(err) != apierrors.RootSessionRequired {
			t.Fatalf("D89 widening %d by a non-root: %v", i, err)
		}
	}
	got, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, p.ID, auth.ProviderInput{
		Enabled: auth.Some(true), ClientSecret: auth.Some(sec), CAPEM: auth.Some(&w.idp.CAPEM),
	}, testClient)
	if err != nil || !got.Enabled || !got.HasClientSecret {
		t.Fatalf("root update: %v %+v", err, got)
	}
	// The secret is envelope-encrypted, never stored or returned in clear.
	var env []byte
	if err := w.p.Pool.QueryRow(ctx, "SELECT client_secret_envelope FROM auth.identity_providers WHERE id = $1", p.ID).Scan(&env); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(env), "new secret") {
		t.Fatal("client secret stored in clear")
	}
	if strings.Contains(fmt.Sprintf("%+v", got), "new secret") {
		t.Fatal("client secret returned")
	}
	evs := w.rec.Events(t, activity.AdminIdentityProviderUpdate)
	if last := evs[len(evs)-1]; fmt.Sprint(last.Properties["changed"]) != "[ca_pem client_secret enabled]" {
		t.Fatalf("changed %v", last.Properties["changed"])
	}
	// With identities, the issuer and the discovery URL stay (D43).
	u := w.p.CreateUser("issuerlock", false)
	linkDirect(w, u.ID, p.ID, "locked")
	for _, in := range []auth.ProviderInput{{Issuer: auth.Some(w.idp.Issuer + "/v2")}, {DiscoveryURL: auth.Some(w.idp.Issuer + "/d")}} {
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, p.ID, in, testClient); problemCode(err) != apierrors.IdentityProviderInUse {
			t.Fatalf("issuer change with identities: %v", err)
		}
	}
	// The login page lists ID, kind and name of enabled providers only.
	list, err := w.p.App.Auth.LoginProviders(ctx)
	if err != nil || len(list) != 1 || list[0].ID != p.ID || list[0].Name != "Renamed" {
		t.Fatalf("login providers %+v %v", list, err)
	}
	// The provider limit.
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.identity_providers (id, kind, name, created_at, updated_at)
		SELECT 'idp_' || lpad(g::text, 26, '0'), 'steam', 'filler', now(), now() FROM generate_series(1, 63) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, w.sudo(w.root), true, oidc("too many"), testClient); problemCode(err) != apierrors.Conflict {
		t.Fatalf("65th provider: %v", err)
	}
	all, next, err := w.p.App.Auth.ListIdentityProviders(ctx, "", 50)
	if err != nil || len(all) != 50 || next == "" {
		t.Fatalf("page 1: %d %q %v", len(all), next, err)
	}
	rest, next2, err := w.p.App.Auth.ListIdentityProviders(ctx, next, 50)
	if err != nil || len(rest) != 14 || next2 != "" {
		t.Fatalf("page 2: %d %q %v", len(rest), next2, err)
	}
}

func ptr(s string) *string { return &s }

// T-B12, D78 and the TASK-0175 review: the policy client of every request
// is built from the protection snapshot of that request (L1); a provider
// without allow_private_network never dials the private test server; the
// response and redirect bounds hold; ca_pem replaces the system roots.
func TestAttackIdPClientPolicy(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	idp := w.provider(auth.KindOIDC, nil)
	srv := netip.MustParseAddrPort(strings.TrimPrefix(w.idp.URL, "https://"))
	var deny atomic.Bool
	snapshots := atomic.Int32{}
	w.p.App.Auth.SetIdPProtection(func(context.Context) ([]netip.AddrPort, []netip.Addr, error) {
		snapshots.Add(1)
		if deny.Load() {
			return []netip.AddrPort{srv}, nil, nil
		}
		return []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:1")}, nil, nil
	})
	unreachable := func(name string) {
		t.Helper()
		if _, err := w.p.App.Auth.StartOAuthLogin(ctx, idp, w.browser, w.client()); !errors.Is(err, auth.ErrOAuthUnreachable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	w.start(idp)
	n := snapshots.Load()
	deny.Store(true)
	hits := w.idp.TotalHits()
	unreachable("a tuple the next snapshot protects")
	if snapshots.Load() == n || w.idp.TotalHits() != hits {
		t.Fatal("the start did not take a new snapshot or still reached the server")
	}
	deny.Store(false)
	w.start(idp)

	// Without allow_private_network the private test server is never
	// dialed.
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{AllowPrivateNetwork: auth.Some(false)}, testClient); err != nil {
		t.Fatal(err)
	}
	hits = w.idp.TotalHits()
	unreachable("no private network")
	if w.idp.TotalHits() != hits {
		t.Fatal("a provider without allow_private_network dialed a loopback address")
	}
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{AllowPrivateNetwork: auth.Some(true)}, testClient); err != nil {
		t.Fatal(err)
	}
	// ca_pem replaces the system roots: another CA refuses the server.
	otherCA := idptest.OtherCAPEM()
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{CAPEM: auth.Some(&otherCA)}, testClient); err != nil {
		t.Fatal(err)
	}
	unreachable("a CA of another server")
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{CAPEM: auth.Some[*string](nil)}, testClient); err != nil {
		t.Fatal(err)
	}
	unreachable("the system roots")
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{CAPEM: auth.Some(&w.idp.CAPEM)}, testClient); err != nil {
		t.Fatal(err)
	}
	// Bounds: 1 MiB per response, 256 KiB JWKS, 3 redirects, depth 32.
	for _, c := range []struct {
		name string
		tw   idptest.Tweak
		ok   bool
	}{
		{"discovery over 1 MiB", idptest.Tweak{DiscoveryPad: auth.IdPMaxResponse}, false},
		{"three redirects", idptest.Tweak{DiscoveryRedirects: 3}, true},
		{"four redirects", idptest.Tweak{DiscoveryRedirects: 4}, false},
		{"JSON deeper than 32", idptest.Tweak{DeepJSON: true}, false},
	} {
		w.idp.SetTweak(c.tw)
		_, err := w.p.App.Auth.StartOAuthLogin(ctx, idp, w.browser, w.client())
		if (err == nil) != c.ok {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	u := w.p.CreateUser("jwksbound", false)
	w.idp.SetTweak(idptest.Tweak{})
	w.linkVia(u, idp)
	w.idp.SetTweak(idptest.Tweak{JWKSPad: auth.IdPMaxJWKS})
	res, err := w.login(idp)
	w.wantFail(res, err, "/login")
	w.idp.SetTweak(idptest.Tweak{JWKSPad: auth.IdPMaxJWKS - 1024})
	if _, err := w.login(idp); err != nil {
		t.Fatalf("a JWKS under the bound: %v", err)
	}
}

// L2 of the TASK-0175 review: ca_pem is parsed strictly.
func TestAttackParseRootCAs(t *testing.T) {
	srv := idptest.New(time.Now)
	defer srv.Close()
	ok := []string{srv.CAPEM, "\n  " + srv.CAPEM + "\n", srv.CAPEM + srv.CAPEM}
	for i, s := range ok {
		if _, err := auth.ParseRootCAs(s); err != nil {
			t.Fatalf("valid %d: %v", i, err)
		}
	}
	bad := []string{
		"", "   ", "garbage", "garbage\n" + srv.CAPEM, srv.CAPEM + "garbage", srv.CAPEM + "\nx\n" + srv.CAPEM,
		strings.Replace(srv.CAPEM, "CERTIFICATE", "PRIVATE KEY", 2),
		strings.Replace(srv.CAPEM, "-----BEGIN CERTIFICATE-----\n", "-----BEGIN CERTIFICATE-----\nProc-Type: 4,ENCRYPTED\n\n", 1),
		"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
		strings.Repeat(srv.CAPEM, 65),
		strings.Repeat(" ", auth.CAPEMMax+1),
	}
	for i, s := range bad {
		if _, err := auth.ParseRootCAs(s); err == nil {
			t.Fatalf("invalid %d accepted", i)
		}
	}
}

// D57, T-B12 and the TASK-0175 review: no discovery, JWKS, token,
// UserInfo, user API or check_authentication request of any adapter
// leaves through http.DefaultClient or http.DefaultTransport.
func TestAttackIdPNeverUsesDefaultClient(t *testing.T) {
	w := newIdpWorld(t)
	host := strings.TrimPrefix(w.idp.URL, "https://")
	trap := &trapTransport{host: host, next: http.DefaultTransport}
	oldTransport, oldClient := http.DefaultTransport, http.DefaultClient
	http.DefaultTransport = trap
	http.DefaultClient = &http.Client{Transport: trap}
	t.Cleanup(func() { http.DefaultTransport, http.DefaultClient = oldTransport, oldClient })

	for _, kind := range []string{auth.KindOIDC, auth.KindDiscord, auth.KindGitHub} {
		idp := w.provider(kind, func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) })
		w.idp.SetUser(idptest.User{Subject: "80351110224678919", Email: kind + "-trap@example.com", EmailVerified: true, Username: kind + "trap"})
		if _, err := w.login(idp); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	steam := w.provider(auth.KindSteam, nil)
	u := w.p.CreateUser("trapsteam", false)
	w.linkVia(u, steam)
	if _, err := w.login(steam); err != nil {
		t.Fatalf("steam: %v", err)
	}
	for _, path := range []string{"/oidc/.well-known/openid-configuration", "/oidc/jwks", "/oidc/token", "/oidc/userinfo",
		"/discord/oauth2/token", "/discord/users/@me", "/github/login/oauth/access_token", "/github/user", "/github/user/emails",
		"/steam/openid/login"} {
		if w.idp.Hits(path) == 0 {
			t.Fatalf("%s was never requested, so the trap proves nothing for it", path)
		}
	}
	if n := trap.hits.Load(); n != 0 {
		t.Fatalf("%d provider requests went through http.DefaultClient/DefaultTransport", n)
	}
}

// trapTransport fails every request to host (counted) and passes the rest
// on.
type trapTransport struct {
	host string
	next http.RoundTripper
	hits atomic.Int32
}

func (t *trapTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == t.host {
		t.hits.Add(1)
		return nil, errors.New("request through http.DefaultTransport")
	}
	return t.next.RoundTrip(r)
}
