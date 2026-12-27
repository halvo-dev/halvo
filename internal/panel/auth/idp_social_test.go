package auth_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/idptest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TASK-0547: sign-in, link and sudo with Facebook, X and Bitbucket Cloud against
// the command test/e2e/tools/fakeidp, through the policy client of the panel.
// The fake checks what the panel sends as the providers document it; the
// production endpoints are used with "https://" replaced by its address.

// socialKind is what differs between the three kinds.
type socialKind struct {
	kind, method, domain string
	// authorize is the production authorization endpoint.
	authorize, scope string
	// subject is a user ID as the provider returns it, stored as the panel
	// keeps it, and other the ID of another user.
	subject, stored, other string
}

var socialKinds = []socialKind{
	{auth.KindFacebook, auth.MethodFacebook, "facebook.com", "https://www.facebook.com/v27.0/dialog/oauth", "public_profile",
		"10158812345678901", "10158812345678901", "10158812345678902"},
	{auth.KindX, auth.MethodX, "x.com", "https://x.com/i/oauth2/authorize", "users.read tweet.read",
		"1460323737035677698", "1460323737035677698", "1460323737035677699"},
	{auth.KindBitbucket, auth.MethodBitbucket, "bitbucket.org", "https://bitbucket.org/site/oauth2/authorize", "account email",
		"{F7CD4A1E-0B1C-4D2E-8F3A-5B6C7D8E9F01}", "{f7cd4a1e-0b1c-4d2e-8f3a-5b6c7d8e9f01}", "{f7cd4a1e-0b1c-4d2e-8f3a-5b6c7d8e9f02}"},
}

// socialUser is the end user at the provider.
type socialUser struct {
	subject, email string
	confirmed      bool
	name           string
}

// socialStats are the counters of the fake: requests as "<kind>.token" and
// refusals as "<kind>.<reason>".
type socialStats struct {
	Requests map[string]int `json:"requests"`
	Refused  map[string]int `json:"refused"`
}

type socialWorld struct {
	*idpWorld
	issuer string
	http   *http.Client
}

func newSocialWorld(t *testing.T) *socialWorld {
	t.Helper()
	w := &socialWorld{idpWorld: newIdpWorld(t)}
	ca := w.startFakeIdP()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the fake provider wrote no CA")
	}
	w.http = &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}
	t.Cleanup(w.http.CloseIdleConnections)
	w.idp.CAPEM += string(ca) // SetFixedKindNetwork of newIdpWorld points here
	auth.SetSocialEndpoints(w.p.App.Auth, w.issuer)
	return w
}

// startFakeIdP builds and runs the command and returns its CA. It has the
// client of the in-process test provider.
func (w *socialWorld) startFakeIdP() []byte {
	t := w.t
	t.Helper()
	root := filepath.Join("..", "..", "..")
	// go test caches a result by the files the test itself looked at.
	sources, err := filepath.Glob(filepath.Join(root, "test", "e2e", "tools", "fakeidp", "*.go"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("sources of the fake provider: %v %v", sources, err)
	}
	for _, f := range sources {
		if _, err := os.Stat(f); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "install", "./test/e2e/tools/fakeidp")
	build.Dir, build.Env = root, append(os.Environ(), "GOBIN="+dir)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go install: %v\n%s", err, out)
	}
	w.idp.ClientID = "halvo-social-client"
	cmd := exec.CommandContext(t.Context(), "./fakeidp", "-client-id", "halvo-social-client", "-ca-out", "ca.pem")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(w.idp.ClientSecret+"\n")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	issuer, ready := strings.CutPrefix(strings.TrimSpace(line), "ready ")
	if err != nil || !ready {
		t.Fatalf("the fake provider said %q: %v", line, err)
	}
	w.issuer = issuer
	ca, err := fs.ReadFile(os.DirFS(dir), "ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func (w *socialWorld) stats() socialStats {
	w.t.Helper()
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodGet, w.issuer+"/e2e/stats", nil)
	if err != nil {
		w.t.Fatal(err)
	}
	res, err := w.http.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var s socialStats
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// consent plays the browser of u at the provider: it follows loc and returns the
// parameters of the callback.
func (w *socialWorld) consent(loc string, u socialUser) url.Values {
	w.t.Helper()
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodGet, loc, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("X-Fakeidp-Subject", u.subject)
	req.Header.Set("X-Fakeidp-Email", u.email)
	req.Header.Set("X-Fakeidp-Email-Verified", fmt.Sprint(u.confirmed))
	req.Header.Set("X-Fakeidp-Name", u.name)
	res, err := w.http.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	_ = res.Body.Close()
	to, err := url.Parse(res.Header.Get("Location"))
	if err != nil || res.StatusCode != http.StatusFound {
		w.t.Fatalf("the provider refused the authorization: %d, %v", res.StatusCode, w.stats().Refused)
	}
	return to.Query()
}

func (w *socialWorld) signIn(idpID string, u socialUser) (auth.CallbackResult, error) {
	w.t.Helper()
	return w.callback(idpID, w.consent(w.start(idpID), u), secret.Secret{})
}

// refused signs in and wants the neutral failure.
func (w *socialWorld) refused(what, idpID string, u socialUser) {
	w.t.Helper()
	res, err := w.signIn(idpID, u)
	if err == nil || res.Login != nil {
		w.t.Fatalf("%s: signed in as %+v", what, res.Login)
	}
	w.wantFail(res, err, "/login")
}

func (w *socialWorld) users() int {
	w.t.Helper()
	return countRows(w.t, w.p, "SELECT count(*) FROM auth.users")
}

func (w *socialWorld) allIdentities() int {
	w.t.Helper()
	return countRows(w.t, w.p, "SELECT count(*) FROM auth.identities")
}

// Every kind links in the profile and signs in afterwards. The user ID is the
// key: a new name, handle and address change nothing, and somebody else with the
// old name and address does not get in.
//
// Task: TASK-0547 AC-01
// AC: SPEC-0009 AC-31
func TestFacebookXAndBitbucket(t *testing.T) {
	w := newSocialWorld(t)
	ctx := context.Background()
	trap := &trapTransport{host: strings.TrimPrefix(w.issuer, "https://"), next: http.DefaultTransport}
	oldTransport, oldClient := http.DefaultTransport, http.DefaultClient
	http.DefaultTransport, http.DefaultClient = trap, &http.Client{Transport: trap}
	t.Cleanup(func() { http.DefaultTransport, http.DefaultClient = oldTransport, oldClient })

	for _, k := range socialKinds {
		t.Run(k.kind, func(t *testing.T) {
			idp := w.provider(k.kind, nil)
			u := w.p.CreateUser("social-"+k.kind, false)
			who := socialUser{subject: k.subject, email: "social@example.com", confirmed: true, name: "First Name"}
			w.refused("before the link", idp, who)

			s, token := w.sudoToken(u)
			loc, err := w.p.App.Auth.StartIdentityLink(ctx, s, idp, w.browser, w.client())
			if err != nil {
				t.Fatal(err)
			}
			res, err := w.callback(idp, w.consent(loc, who), token)
			if err != nil || res.Location != idpPublic+"/account/security" || res.Login != nil {
				t.Fatalf("link: %+v, %v", res, err)
			}
			if got := mustAuthenticate(t, w.p, token); got.ID != s.ID {
				t.Error("the link replaced the session")
			}
			var issuer, subject, name string
			if err := w.p.Pool.QueryRow(ctx, "SELECT issuer, subject, external_name FROM auth.identities WHERE user_id = $1 AND idp_id = $2", u.ID, idp).
				Scan(&issuer, &subject, &name); err != nil {
				t.Fatal(err)
			}
			if issuer != k.domain || subject != k.stored || name != who.name {
				t.Fatalf("stored identity %q %q %q", issuer, subject, name)
			}
			if evs := w.rec.Events(t, activity.AccountIdentityLink); evs[len(evs)-1].Properties["kind"] != k.kind || evs[len(evs)-1].Subject("user") != u.ID {
				t.Errorf("link event %+v", evs[len(evs)-1])
			}

			loc = w.start(idp)
			at, query, _ := strings.Cut(loc, "?")
			if want := strings.Replace(k.authorize, "https://", w.issuer+"/", 1); at != want {
				t.Errorf("authorization endpoint %s, want %s", at, want)
			}
			q, err := url.ParseQuery(query)
			if err != nil {
				t.Fatal(err)
			}
			want := url.Values{
				"client_id": {w.idp.ClientID}, "response_type": {"code"}, "scope": {k.scope}, "code_challenge_method": {"S256"},
				"redirect_uri": {idpPublic + "/api/client/auth/oauth/" + idp + "/callback"}, "state": q["state"], "code_challenge": q["code_challenge"],
			}
			if !maps.EqualFunc(q, want, slices.Equal) || len(q.Get("state")) < 32 || len(q.Get("code_challenge")) != 43 {
				t.Errorf("authorization parameters %v, want %v", q, want)
			}
			res, err = w.callback(idp, w.consent(loc, who), secret.Secret{})
			if err != nil || res.Login == nil || res.Login.Session.User.ID != u.ID || res.Login.Session.Method != k.method || res.Location != idpPublic+"/" {
				t.Fatalf("sign-in: %+v, %v", res, err)
			}
			if got := mustAuthenticate(t, w.p, res.Login.Token); got.Method != k.method {
				t.Errorf("stored method %q", got.Method)
			}
			if n := withMethod(w.rec.Events(t, activity.AuthLogin), k.kind, u.ID); n != 1 {
				t.Errorf("%d sign-ins recorded with the method %s", n, k.kind)
			}

			renamed := socialUser{subject: k.subject, email: "moved@example.com", name: "Second Name"}
			if res, err := w.signIn(idp, renamed); err != nil || res.Login.Session.User.ID != u.ID {
				t.Fatalf("after a new name and address: %v", err)
			}
			w.refused("another user with the old name and address", idp, socialUser{subject: k.other, email: who.email, confirmed: true, name: who.name})
			if n := w.identities(u.ID); n != 1 {
				t.Errorf("%d identities", n)
			}
		})
	}
	if n := trap.hits.Load(); n != 0 {
		t.Errorf("%d provider requests went through the default client", n)
	}
	st := w.stats()
	for _, k := range socialKinds {
		if st.Requests[k.kind+".token"] == 0 || st.Requests[k.kind+".user"] == 0 {
			t.Errorf("%s: requests %v", k.kind, st.Requests)
		}
	}
	if len(st.Refused) != 0 {
		t.Errorf("the provider refused requests of the panel: %v", st.Refused)
	}
}

// Facebook and X do not say that an address is confirmed, so the adapter drops
// the address they return, and it neither links an account nor creates one.
//
// Task: TASK-0547 AC-02
// AC: SPEC-0009 AC-31
func TestAttackSocialAddressIsNoProof(t *testing.T) {
	w := newSocialWorld(t)
	u := w.p.CreateUser("no-proof", false)
	w.verifyEmail(u.ID)
	// The flow refuses these kinds before it looks at an address, so what the
	// adapter says about it is checked here. Bitbucket shows that the fake
	// returns one.
	adapterSays := func(k socialKind, confirmed bool, wantEmail string) {
		t.Helper()
		who := socialUser{subject: k.subject, email: u.Email, confirmed: confirmed, name: u.Username}
		subject, email, verified, err := auth.AdapterIdentity(t.Context(), w.p.App.Auth, w.provider(k.kind, nil), func(loc string) url.Values { return w.consent(loc, who) })
		if err != nil || subject != k.stored || email != wantEmail || verified != (wantEmail != "") {
			t.Errorf("%s, confirmed %v: subject %q, address %q, verified %v, %v", k.kind, confirmed, subject, email, verified, err)
		}
	}
	adapterSays(socialKinds[0], true, "")
	adapterSays(socialKinds[1], true, "")
	adapterSays(socialKinds[2], true, u.Email)
	adapterSays(socialKinds[2], false, "")
	for _, k := range socialKinds[:2] {
		idp := w.provider(k.kind, nil)
		users := w.users()
		w.refused(k.kind+" with the address of a user", idp, socialUser{subject: k.subject, email: u.Email, confirmed: true, name: u.Username})
		w.refused(k.kind+" with a new address", idp, socialUser{subject: k.subject, email: "new@example.com", confirmed: true, name: "New"})
		if w.allIdentities() != 0 || w.users() != users {
			t.Fatalf("%s: an address linked or created an account", k.kind)
		}
	}
}

// Bitbucket names the primary address and the confirmed ones. Only the one that
// is both links or creates an account, and the rules of the local account hold
// as for every kind: a verified address and no privileged account.
//
// Task: TASK-0547 AC-02
// AC: SPEC-0009 AC-31
func TestAttackBitbucketLinksByConfirmedPrimaryAddress(t *testing.T) {
	w := newSocialWorld(t)
	ctx := context.Background()
	id := func(n int) string { return fmt.Sprintf("{f7cd4a1e-0b1c-4d2e-8f3a-%012d}", n) }
	idp := w.provider(auth.KindBitbucket, func(in *auth.ProviderInput) { in.LinkByEmail = auth.Some(true) })
	u := w.p.CreateUser("bb-user", false)
	me := socialUser{subject: id(1), email: u.Email, confirmed: true, name: "BB"}
	w.refused("an unverified local address", idp, me)
	w.verifyEmail(u.ID)
	unconfirmed := me
	unconfirmed.confirmed = false
	w.refused("an unconfirmed primary address", idp, unconfirmed)
	// The fake lists confirmed secondary addresses before the primary one.
	second := w.p.CreateUser("bb-second", false)
	w.exec("UPDATE auth.users SET email = 'secondary-a.main@example.com', email_verified = true WHERE id = $1", second.ID)
	w.refused("a confirmed secondary address", idp, socialUser{subject: id(2), email: "main@example.com", confirmed: true, name: "Main"})
	w.verifyEmail(w.root.ID)
	w.refused("a root admin", idp, socialUser{subject: id(3), email: w.root.Email, confirmed: true, name: "Root"})
	holder := w.p.CreateUser("bb-holder", false)
	w.verifyEmail(holder.ID)
	w.assignAdminRole(holder.ID, "bb-nodes")
	w.refused("the holder of an admin role", idp, socialUser{subject: id(4), email: holder.Email, confirmed: true, name: "Holder"})
	if n := w.allIdentities(); n != 0 {
		t.Fatalf("%d identities linked by the refused sign-ins", n)
	}
	res, err := w.signIn(idp, me)
	if err != nil || res.Login.Session.User.ID != u.ID || w.identities(u.ID) != 1 {
		t.Fatalf("a confirmed primary address: %v", err)
	}
	// Linked once, the address does not matter any more.
	if res, err := w.signIn(idp, unconfirmed); err != nil || res.Login.Session.User.ID != u.ID {
		t.Fatalf("the linked user with an unconfirmed address: %v", err)
	}

	// create_users, with the same condition.
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp,
		auth.ProviderInput{LinkByEmail: auth.Some(false), CreateUsers: auth.Some(true)}, testClient); err != nil {
		t.Fatal(err)
	}
	users := w.users()
	fresh := socialUser{subject: id(5), email: "fresh@example.com", name: "Fresh User"}
	w.refused("a new user with an unconfirmed address", idp, fresh)
	w.refused("the address of another account", idp, socialUser{subject: id(6), email: "secondary-a.main@example.com", confirmed: true, name: "Taken"})
	if n := w.users(); n != users {
		t.Fatalf("%d users created by refused sign-ins", n-users)
	}
	fresh.confirmed = true
	res, err = w.signIn(idp, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if created, hasPassword, pending, verified := w.userByEmail(fresh.email); created != res.Login.Session.User.ID || hasPassword || pending || !verified {
		t.Fatalf("created user %s: password %v, setup %v, verified %v", created, hasPassword, pending, verified)
	}
}

// The state is bound to the browser, the provider and five minutes, and works
// once: a request with another one never reaches the token endpoint. A code that
// was used, or that was issued for another redirect address, is refused there.
// What the provider answers, and the code, the token and the client secret, stay
// out of the log.
//
// A stolen code in the callback of the thief's own flow is refused only by X,
// which checks PKCE. With Facebook and Bitbucket the thief is signed in as the
// victim: the residual risk of idp_social.go, shown here so that nobody takes it
// for covered.
//
// Task: TASK-0547 AC-01
// AC: SPEC-0009 AC-31
func TestAttackSocialCallback(t *testing.T) {
	w := newSocialWorld(t)
	ctx := context.Background()
	var codes []string
	for _, k := range socialKinds {
		t.Run(k.kind, func(t *testing.T) {
			idp := w.provider(k.kind, nil)
			second := w.provider(k.kind, func(in *auth.ProviderInput) { in.Name = auth.Some("Second " + k.kind) })
			u := w.p.CreateUser("attack-"+k.kind, false)
			who := socialUser{subject: k.subject, email: u.Email, confirmed: true, name: "Name"}
			w.link(u.ID, idp, k.domain, k.stored)
			logins := len(w.rec.Events(t, activity.AuthLogin))
			begin := func() url.Values {
				t.Helper()
				q := w.consent(w.start(idp), who)
				codes = append(codes, q.Get("code"))
				return q
			}
			fails := func(what, at string, q url.Values, reason string) {
				t.Helper()
				before := w.stats()
				res, err := w.callback(at, q, secret.Secret{})
				if err == nil {
					t.Fatalf("%s: signed in", what)
				}
				w.wantFail(res, err, "/login")
				after := w.stats()
				if reason == "" {
					if after.Requests[k.kind+".token"] != before.Requests[k.kind+".token"] {
						t.Errorf("%s reached the token endpoint", what)
					}
					return
				}
				if after.Refused[k.kind+"."+reason] != before.Refused[k.kind+"."+reason]+1 || after.Requests[k.kind+".user"] != before.Requests[k.kind+".user"] {
					t.Errorf("%s: the provider did not refuse it for its %s: %v", what, reason, after.Refused)
				}
			}
			edited := func(q url.Values, key, value string) url.Values {
				q = maps.Clone(q)
				q[key] = []string{value}
				return q
			}

			used := begin()
			if _, err := w.callback(idp, used, secret.Secret{}); err != nil {
				t.Fatal(err)
			}
			logins++
			fails("a replayed callback", idp, used, "")
			fails("a used code with a new state", idp, edited(begin(), "code", used.Get("code")), "code")

			q := begin()
			fails("a changed state", idp, edited(q, "state", strings.Repeat("A", len(q.Get("state")))), "")
			fails("no state", idp, edited(q, "state", ""), "")
			fails("the state of another provider", second, q, "")
			fails("a refusal of the provider", idp, edited(begin(), "error", "access_denied"), "")

			q = begin()
			browser := w.browser
			w.browser = auth.NewBrowserBinding()
			fails("another browser", idp, q, "")
			w.browser = browser

			q = begin()
			w.p.Clock.Advance(auth.OAuthStateTTL + time.Second)
			fails("an expired state", idp, q, "")

			// The attacker's own authorization request with the panel's state.
			forged := func(key, value string) url.Values {
				t.Helper()
				loc, err := url.Parse(w.start(idp))
				if err != nil {
					t.Fatal(err)
				}
				params := loc.Query()
				params.Set(key, value)
				loc.RawQuery = params.Encode()
				q := w.consent(loc.String(), who)
				codes = append(codes, q.Get("code"))
				return q
			}
			fails("a code for another redirect address", idp, forged("redirect_uri", "https://attacker.example/callback"), "redirect_uri")
			stolen := begin().Get("code")
			w.browser = auth.NewBrowserBinding() // the thief's
			q = edited(begin(), "code", stolen)
			if k.kind == auth.KindX {
				fails("a stolen code", idp, q, "pkce_verifier")
			} else {
				if res, err := w.callback(idp, q, secret.Secret{}); err != nil || res.Login.Session.User.ID != u.ID {
					t.Errorf("a stolen code of %s is refused, so its residual risk is gone: update idp_social.go (%v)", k.kind, err)
				}
				logins++
			}
			w.browser = browser

			// The panel's address changed between the start and the callback.
			q = begin()
			w.p.App.Auth.SetPublicURL(mustURL(t, "https://moved.halvo.test"))
			before := w.stats().Refused[k.kind+".redirect_uri"]
			if res, err := w.callback(idp, q, secret.Secret{}); err == nil || res.Login != nil {
				t.Errorf("a code for the old address: %+v", res)
			}
			w.p.App.Auth.SetPublicURL(mustURL(t, idpPublic))
			if n := w.stats().Refused[k.kind+".redirect_uri"]; n != before+1 {
				t.Errorf("%d refusals for the redirect address, want %d", n, before+1)
			}

			if n := len(w.rec.Events(t, activity.AuthLogin)); n != logins {
				t.Errorf("%d sign-ins recorded, want %d", n, logins)
			}

			// A disabled provider is not offered and not contacted.
			q = begin()
			if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, w.sudo(w.root), true, idp, auth.ProviderInput{Enabled: auth.Some(false)}, testClient); err != nil {
				t.Fatal(err)
			}
			fails("a provider that was disabled meanwhile", idp, q, "")
			total := w.stats().Requests
			if _, err := w.p.App.Auth.StartOAuthLogin(ctx, idp, w.browser, w.client()); err == nil {
				t.Error("a disabled provider starts a sign-in")
			}
			list, err := w.p.App.Auth.LoginProviders(ctx)
			if err != nil || slices.ContainsFunc(list, func(p auth.LoginProvider) bool { return p.ID == idp }) ||
				!slices.Contains(list, auth.LoginProvider{ID: second, Kind: k.kind, Name: "Second " + k.kind}) {
				t.Errorf("login page %+v, %v", list, err)
			}
			if after := w.stats().Requests; !maps.Equal(after, total) {
				t.Errorf("a disabled provider was contacted: %v → %v", total, after)
			}
		})
	}
	logs := w.p.Logs.String()
	for _, kept := range []string{"oauth callback refused", "token endpoint status 400"} {
		if !strings.Contains(logs, kept) {
			t.Errorf("the log lacks %q", kept)
		}
	}
	for _, hidden := range append(codes, w.idp.ClientSecret, "fakeidp-access-", "client_secret=", "fbtrace_id") {
		if hidden == "" || strings.Contains(logs, hidden) {
			t.Errorf("the log holds %q", hidden)
		}
	}
}

// The user ID has exactly the documented form, or nobody gets in: a provider
// that changes it must not reach another account. The same ID at another kind or
// at another provider of the same kind is another identity.
//
// Task: TASK-0547 AC-01
// AC: SPEC-0009 AC-31
func TestAttackSocialSubjects(t *testing.T) {
	w := newSocialWorld(t)
	const digits = "12345678901234567890" // valid for Facebook and for X
	victim := w.p.CreateUser("subject-victim", false)
	uuid := socialKinds[2].stored
	idps := map[string]string{}
	for _, k := range socialKinds {
		idps[k.kind] = w.provider(k.kind, nil)
	}
	w.link(victim.ID, idps[auth.KindFacebook], auth.DomainFacebook, digits)
	w.link(victim.ID, idps[auth.KindBitbucket], auth.DomainBitbucket, uuid)
	signedIn := func(kind, subject string) {
		t.Helper()
		if res, err := w.signIn(idps[kind], socialUser{subject: subject, name: "Victim"}); err != nil || res.Login.Session.User.ID != victim.ID {
			t.Fatalf("%s %s: %v", kind, subject, err)
		}
	}
	signedIn(auth.KindFacebook, digits)
	signedIn(auth.KindBitbucket, uuid)
	signedIn(auth.KindBitbucket, strings.ToUpper(uuid))
	w.refused("the ID of another kind", idps[auth.KindX], socialUser{subject: digits, name: "Victim"})
	second := w.provider(auth.KindFacebook, func(in *auth.ProviderInput) { in.Name = auth.Some("Second app") })
	w.refused("the ID at another provider of the kind", second, socialUser{subject: digits, name: "Victim"})
	w.link(victim.ID, idps[auth.KindX], auth.DomainX, digits)
	signedIn(auth.KindX, digits)

	bare := strings.Trim(uuid, "{}")
	for kind, subjects := range map[string][]string{
		auth.KindFacebook: {"0", "0" + digits, "-1", "+1", "1e3", "1.0", "0x10", "\u0661", "abc", strings.Repeat("9", 33),
			`json:" 1"`, `json:"1 "`, `json:"1\n"`, "json:" + digits, "json:null", `json:""`, `json:["` + digits + `"]`, `json:{"id":"` + digits + `"}`, "json:true"},
		auth.KindX: {"0", "0" + digits[1:], "-1", "1e3", "abc", "@handle", strings.Repeat("9", 21), "json:" + digits, "json:null", `json:""`},
		auth.KindBitbucket: {bare, "{" + bare, bare + "}", "{" + bare + "}}", "{" + strings.ReplaceAll(bare, "-", "") + "}", "{" + bare[:35] + "g}", "{" + bare + "0}",
			"557058:" + bare, "victim", "json:null", `json:""`, "json:1"},
	} {
		for _, subject := range subjects {
			// The row that a looser check would find.
			loose := subject
			if raw, isJSON := strings.CutPrefix(subject, "json:"); isJSON && json.Unmarshal([]byte(raw), &loose) != nil {
				loose = strings.Trim(raw, `[]"`)
			}
			if loose != "" {
				tag, err := w.p.Pool.Exec(t.Context(), "UPDATE auth.identities SET subject = $2 WHERE idp_id = $1", idps[kind], loose)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("%s %s: %v %v", kind, loose, tag, err)
				}
			}
			w.refused(kind+" "+subject, idps[kind], socialUser{subject: subject, name: "Victim"})
		}
	}
	if n := w.allIdentities(); n != 3 {
		t.Fatalf("%d identities, want 3", n)
	}
}

// Sudo by the provider: Facebook is asked to ask for the password again, and the
// callback has to bring the linked user.
//
// Task: TASK-0547 AC-01
func TestAttackSocialSudo(t *testing.T) {
	w := newSocialWorld(t)
	ctx := context.Background()
	for _, k := range socialKinds {
		t.Run(k.kind, func(t *testing.T) {
			idp := w.provider(k.kind, nil)
			u := w.p.CreateUser("sudo-"+k.kind, false)
			w.link(u.ID, idp, k.domain, k.stored)
			s, token := w.session(u)
			start := func() string {
				t.Helper()
				loc, err := w.p.App.Auth.StartSudoOAuth(ctx, s, idp, w.browser, w.client())
				if err != nil {
					t.Fatal(err)
				}
				return loc
			}
			for what, loc := range map[string]string{"sudo": start(), "sign-in": w.start(idp)} {
				again := strings.Contains(loc, "auth_type=reauthenticate")
				if want := what == "sudo" && k.kind == auth.KindFacebook; again != want {
					t.Errorf("%s asks for the password again: %v, want %v", what, again, want)
				}
			}
			res, err := w.callback(idp, w.consent(start(), socialUser{subject: k.other, name: "Other"}), token)
			w.wantFail(res, err, "/account/security")
			res, err = w.callback(idp, w.consent(start(), socialUser{subject: k.subject, name: "Me"}), token)
			if err != nil || res.Sudo == nil {
				t.Fatalf("sudo: %v", err)
			}
			if got := mustAuthenticate(t, w.p, res.Sudo.Token); !got.Sudo(w.p.Clock.Now()) || got.ID == s.ID {
				t.Error("no sudo mode on a new session")
			}
			if n := withMethod(w.rec.Events(t, activity.AuthSudo), k.kind, u.ID); n != 1 {
				t.Errorf("%d sudo events with the method %s", n, k.kind)
			}
		})
	}
}

// The endpoints of these kinds are public. A private network or a CA that an
// older release stored for Discord or GitHub does not count, and neither does one
// in the row of a new kind (D99).
//
// Task: TASK-0547 AC-01
// AC: SPEC-0009 AC-31
func TestAttackSocialStoredNetworkExceptions(t *testing.T) {
	if private, ca := auth.ProductionNetwork(); private || ca != nil {
		t.Errorf("the production endpoints allow a private network %v and the CA %v", private, ca)
	}
	w := newSocialWorld(t)
	const subject = "80351110224678912"
	w.idp.SetUser(idptest.User{Subject: subject, Email: "stored@example.com", EmailVerified: true, Name: "Stored", Username: "stored"})
	kinds := append([]socialKind{
		{kind: auth.KindDiscord, domain: auth.DomainDiscord, stored: subject},
		{kind: auth.KindGitHub, domain: auth.DomainGitHub, stored: subject},
	}, socialKinds...)
	for _, k := range kinds {
		t.Run(k.kind, func(t *testing.T) {
			idp := w.provider(k.kind, nil)
			u := w.p.CreateUser("stored-"+k.kind, false)
			w.link(u.ID, idp, k.domain, k.stored)
			signIn := func(private bool, ca *string) (auth.CallbackResult, error) {
				auth.SetFixedKindNetwork(w.p.App.Auth, private, ca)
				defer auth.SetFixedKindNetwork(w.p.App.Auth, true, &w.idp.CAPEM)
				if k.subject == "" { // answered by the in-process server
					return w.login(idp)
				}
				return w.signIn(idp, socialUser{subject: k.subject, name: "Stored"})
			}
			if res, err := signIn(true, &w.idp.CAPEM); err != nil || res.Login.Session.User.ID != u.ID {
				t.Fatalf("the test servers are not reachable at all: %v", err)
			}
			w.exec("UPDATE auth.identity_providers SET allow_private_network = true, ca_pem = $2 WHERE id = $1", idp, w.idp.CAPEM)
			otherCA := idptest.OtherCAPEM()
			for reason, network := range map[string]struct {
				private bool
				ca      *string
			}{
				"address refused by the dial policy": {false, &w.idp.CAPEM},
				"TLS certificate not trusted":        {true, &otherCA},
			} {
				res, err := signIn(network.private, network.ca)
				w.wantFail(res, err, "/login")
				if !strings.Contains(err.Error(), reason) {
					t.Errorf("refused because of %q, want %q", err, reason)
				}
			}
		})
	}
}

// Facebook's user IDs belong to the app, so for another client ID the stored ones
// do not name the linked users, and the client ID stays while there are any. The
// IDs of the other kinds are the same for every app.
//
// Task: TASK-0547 AC-01
// AC: SPEC-0009 AC-31
func TestAttackFacebookAppChange(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	root := w.sudo(w.root)
	for _, kind := range []string{auth.KindDiscord, auth.KindGitHub, auth.KindFacebook, auth.KindX, auth.KindBitbucket} {
		t.Run(kind, func(t *testing.T) {
			idp := w.provider(kind, nil)
			change := func(in auth.ProviderInput) error {
				_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idp, in, testClient)
				return err
			}
			if err := change(auth.ProviderInput{ClientID: auth.Some("first-app")}); err != nil {
				t.Fatalf("without linked users: %v", err)
			}
			u := w.p.CreateUser("app-"+kind, false)
			linkDirect(w, u.ID, idp, "10158812345678901")
			err := change(auth.ProviderInput{ClientID: auth.Some("second-app"), Name: auth.Some("Renamed")})
			got, getErr := w.p.App.Auth.GetIdentityProvider(ctx, idp)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if kind != auth.KindFacebook {
				if err != nil || got.ClientID != "second-app" {
					t.Errorf("another client ID: %q, %v", got.ClientID, err)
				}
				return
			}
			if problemCode(err) != apierrors.IdentityProviderInUse || got.ClientID != "first-app" || got.Name == "Renamed" {
				t.Errorf("another client ID with a linked user: %q %q, %v", got.ClientID, got.Name, err)
			}
			if err := change(auth.ProviderInput{ClientID: auth.Some("first-app"), ClientSecret: auth.Some(secret.New("rotated secret")), Name: auth.Some("Renamed")}); err != nil {
				t.Errorf("the same client ID with a new secret and name: %v", err)
			}
			if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.identities WHERE idp_id = $1", idp); err != nil {
				t.Fatal(err)
			}
			if err := change(auth.ProviderInput{ClientID: auth.Some("second-app")}); err != nil {
				t.Errorf("after the last link is gone: %v", err)
			}
		})
	}
}

// What the kinds with fixed endpoints refuse, at the field: an issuer and
// everything about ID tokens, private networks and own CAs, and for Facebook and
// X what would need a confirmed address (D99, D104). What widens the trust in a
// provider needs a root admin in sudo mode, as for every kind (D43, D89).
//
// Task: TASK-0547 AC-01 AC-02
// AC: SPEC-0009 AC-31
func TestAttackSocialProviderAdministration(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	root := w.sudo(w.root)
	admin := w.sudo(w.p.CreateUser("social-admin", false))
	// A discovery URL is refused at the issuer too.
	refusedAt := func(err error, field string) bool {
		var pe *problem.Error
		return errors.As(err, &pe) && pe.Code == apierrors.ValidationFailed && len(pe.Fields) > 0 && pe.Fields[0].Pointer == "/"+field &&
			(len(pe.Fields) == 1 || field == "discovery_url")
	}
	for _, kind := range []string{auth.KindDiscord, auth.KindGitHub, auth.KindFacebook, auth.KindX, auth.KindBitbucket} {
		t.Run(kind, func(t *testing.T) {
			basic := func() auth.ProviderInput { return auth.ProviderInput{Kind: kind, Name: auth.Some("Social")} }
			created, err := w.p.App.Auth.CreateIdentityProvider(ctx, root, true, basic(), testClient)
			if err != nil || created.Enabled || created.CreateUsers || created.LinkByEmail || created.Kind != kind {
				t.Fatalf("a new provider: %+v, %v", created, err)
			}
			refused := map[string]func(*auth.ProviderInput){
				"issuer":                func(in *auth.ProviderInput) { in.Issuer = auth.Some("https://id.example") },
				"discovery_url":         func(in *auth.ProviderInput) { in.DiscoveryURL = auth.Some("https://id.example/d") },
				"allowed_algs":          func(in *auth.ProviderInput) { in.AllowedAlgs = auth.Some([]string{"RS256"}) },
				"azp_required":          func(in *auth.ProviderInput) { in.AzpRequired = auth.Some(false) },
				"allow_private_network": func(in *auth.ProviderInput) { in.AllowPrivateNetwork = auth.Some(true) },
				"ca_pem":                func(in *auth.ProviderInput) { in.CAPEM = auth.Some(&w.idp.CAPEM) },
			}
			if kind == auth.KindFacebook || kind == auth.KindX {
				refused["create_users"] = func(in *auth.ProviderInput) { in.CreateUsers = auth.Some(true) }
				refused["link_by_email"] = func(in *auth.ProviderInput) { in.LinkByEmail = auth.Some(true) }
			}
			for field, set := range refused {
				in, change := basic(), auth.ProviderInput{}
				set(&in)
				set(&change)
				if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, root, true, in, testClient); !refusedAt(err, field) {
					t.Errorf("create with %s: %v", field, err)
				}
				if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, created.ID, change, testClient); !refusedAt(err, field) {
					t.Errorf("update of %s: %v", field, err)
				}
			}
			if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, created.ID, auth.ProviderInput{
				AllowPrivateNetwork: auth.Some(false), CAPEM: auth.Some[*string](nil), CreateUsers: auth.Some(false), LinkByEmail: auth.Some(false),
			}, testClient); err != nil {
				t.Errorf("the values every provider of the kind has: %v", err)
			}
			widening := []auth.ProviderInput{{ClientID: auth.Some("client")}, {ClientSecret: auth.Some(secret.New("planted secret"))}}
			if _, no := refused["create_users"]; !no {
				widening = append(widening, auth.ProviderInput{CreateUsers: auth.Some(true)}, auth.ProviderInput{LinkByEmail: auth.Some(true)})
			}
			for i, in := range widening {
				if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, admin, true, created.ID, in, testClient); problemCode(err) != apierrors.RootSessionRequired {
					t.Errorf("widening %d by an admin who is not root: %v", i, err)
				}
			}
			if _, err := w.p.App.Auth.CreateIdentityProvider(ctx, admin, true, basic(), testClient); problemCode(err) != apierrors.RootSessionRequired {
				t.Errorf("creation by an admin who is not root: %v", err)
			}
			if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, created.ID, auth.ProviderInput{ClientID: auth.Some("client"), Enabled: auth.Some(true)}, testClient); !refusedAt(err, "client_secret") {
				t.Errorf("switching it on without a client secret: %v", err)
			}
			on, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, created.ID,
				auth.ProviderInput{ClientID: auth.Some("client"), ClientSecret: auth.Some(secret.New("planted secret")), Enabled: auth.Some(true)}, testClient)
			if err != nil || !on.Enabled || !on.HasClientSecret || strings.Contains(fmt.Sprintf("%+v", on), "planted secret") {
				t.Errorf("switching it on: %+v, %v", on, err)
			}
		})
	}
}

// link stores an identity as a link of the profile would.
func (w *socialWorld) link(userID, idpID, issuer, subject string) {
	w.t.Helper()
	linkDirect(w.idpWorld, userID, idpID, subject)
	w.exec("UPDATE auth.identities SET issuer = $3 WHERE user_id = $1 AND idp_id = $2", userID, idpID, issuer)
}

func (w *socialWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}
