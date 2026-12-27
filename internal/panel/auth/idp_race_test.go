package auth_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/idptest"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The TASK-0083 fix round (cross-review rv0083 R1–R4): deterministic
// interleavings with the auth hook points and PostgreSQL lock waits as
// barriers, and the log redaction of provider error content.

// never is a barrier channel that never closes (WaitReadyOrBlocked then
// waits for a lock wait).
var never = make(chan struct{})

// race runs first, pausing it at the first HookLoginMethodsChecked (after
// its remaining-method check, before its write, holding the login-method
// lock); while it is paused it starts second and waits until second waits
// for a lock. Then first commits and race returns both results. A second
// that reaches the hook while first is still paused fails the test: the
// two transitions were not serialized.
func (w *idpWorld) race(first, second func() error) (error, error) {
	w.t.Helper()
	var paused, released atomic.Bool
	secondErr := make(chan error, 1)
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point != auth.HookLoginMethodsChecked {
			return
		}
		if paused.CompareAndSwap(false, true) {
			go func() { secondErr <- second() }()
			w.p.WaitReadyOrBlocked(w.t, never)
			released.Store(true)
			return
		}
		if !released.Load() {
			w.t.Error("the second transition passed its check while the first was in flight")
		}
	})
	defer w.p.App.Auth.Hooks.Set(nil)
	errFirst := first()
	if !paused.Load() {
		w.t.Fatalf("the first transition never reached its check: %v", errFirst)
	}
	return errFirst, paneltest.Outcome(w.t, secondErr)
}

// passwordless returns a non-root user without a password and its sudo
// session (taken while it still had one).
func (w *idpWorld) passwordless(name string) (paneltest.User, auth.Session) {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	s := w.sudo(u)
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", u.ID); err != nil {
		w.t.Fatal(err)
	}
	return u, s
}

func (w *idpWorld) identityOf(userID, idpID string) string {
	w.t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT id FROM auth.identities WHERE user_id = $1 AND idp_id = $2", userID, idpID).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// loginMethods is the number of stored login methods of userID.
func (w *idpWorld) loginMethods(userID string) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT (password_hash IS NOT NULL)::int
		+ (SELECT count(*) FROM auth.passkeys p WHERE p.user_id = u.id)
		+ (SELECT count(*) FROM auth.identities i JOIN auth.identity_providers ip ON ip.id = i.idp_id WHERE i.user_id = u.id AND ip.enabled)
		FROM auth.users u WHERE u.id = $1`, userID).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// Review R2: credential removals and provider deletions are serialized
// on the login-method lock and decide on the remaining methods under it,
// so two removals that each rely on the other's method cannot both
// commit.
func TestAttackLastLoginMethodRaces(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	root := w.sudo(w.root)

	t.Run("unlink P vs delete Q", func(t *testing.T) {
		p := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("P1") })
		q := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Q1") })
		u, s := w.passwordless("raceunlink")
		linkDirect(w, u.ID, p, "u1-p")
		linkDirect(w, u.ID, q, "u1-q")
		unlink, del := w.race(
			func() error { return w.p.App.Auth.UnlinkIdentity(ctx, s, w.identityOf(u.ID, p), testClient) },
			func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, q, testClient) })
		if unlink != nil || problemCode(del) != apierrors.IdentityLastLoginMethod {
			t.Fatalf("unlink %v, delete %v", unlink, del)
		}
		if w.loginMethods(u.ID) != 1 {
			t.Fatal("the account lost its last login method")
		}
	})
	t.Run("passkey delete vs delete Q", func(t *testing.T) {
		q := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Q2") })
		pw := &pkWorld{mfaWorld: w.mfaWorld, a: webauthntest.New(pkRPID, pkOrigin), browser: auth.NewBrowserBinding()}
		u := w.p.CreateUser("racepasskey", false)
		s := w.sudo(u)
		_, pk, _ := pw.enrollOn(s, true, true, 0, 1)
		if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", u.ID); err != nil {
			t.Fatal(err)
		}
		linkDirect(w, u.ID, q, "u2-q")
		delPk, delQ := w.race(
			func() error { return w.p.App.Auth.DeletePasskey(ctx, s, pk.ID, testClient) },
			func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, q, testClient) })
		if delPk != nil || problemCode(delQ) != apierrors.IdentityLastLoginMethod {
			t.Fatalf("passkey %v, provider %v", delPk, delQ)
		}
		if w.loginMethods(u.ID) != 1 {
			t.Fatal("the account lost its last login method")
		}
	})
	t.Run("delete P vs delete Q", func(t *testing.T) {
		p := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("P3") })
		q := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Q3") })
		u, _ := w.passwordless("racedelete")
		linkDirect(w, u.ID, p, "u3-p")
		linkDirect(w, u.ID, q, "u3-q")
		delP, delQ := w.race(
			func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, p, testClient) },
			func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, q, testClient) })
		if delP != nil || problemCode(delQ) != apierrors.IdentityLastLoginMethod {
			t.Fatalf("delete P %v, delete Q %v", delP, delQ)
		}
		if w.loginMethods(u.ID) != 1 {
			t.Fatal("the account lost its last login method")
		}
	})
	t.Run("unlink P vs disable Q", func(t *testing.T) {
		// Policy (D43): a disable is an admin's reversible trust narrowing
		// and is allowed even when it leaves a non-root user without a
		// usable method; it is serialized with the unlink, so the unlink
		// decided on Q still enabled.
		p := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("P4") })
		q := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Q4") })
		u, s := w.passwordless("racedisable")
		linkDirect(w, u.ID, p, "u4-p")
		linkDirect(w, u.ID, q, "u4-q")
		unlink, disable := w.race(
			func() error { return w.p.App.Auth.UnlinkIdentity(ctx, s, w.identityOf(u.ID, p), testClient) },
			func() error {
				_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, q, auth.ProviderInput{Enabled: auth.Some(false)}, testClient)
				return err
			})
		if unlink != nil || disable != nil {
			t.Fatalf("unlink %v, disable %v", unlink, disable)
		}
		// The unlink now sees Q disabled and refuses.
		linkDirect(w, u.ID, p, "u4-p2")
		if err := w.p.App.Auth.UnlinkIdentity(ctx, s, w.identityOf(u.ID, p), testClient); problemCode(err) != apierrors.IdentityLastLoginMethod {
			t.Fatalf("unlink beside a disabled provider: %v", err)
		}
	})
}

// rootB makes a second root with an identity of idpID. Without password
// it has no other stored method; with password it keeps its password,
// which the caller makes unusable by switching password login off
// (passwordLoginOff): a stored method that completes no login (D12).
func (w *idpWorld) rootB(name, idpID string, password bool) paneltest.User {
	w.t.Helper()
	b := w.p.CreateUser(name, true)
	if !password {
		if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.users SET password_hash = NULL, setup_pending = false WHERE id = $1", b.ID); err != nil {
			w.t.Fatal(err)
		}
	}
	linkDirect(w, b.ID, idpID, name+"-subject")
	return b
}

// passwordLoginOff switches auth.password_login off (D12).
func (w *idpWorld) passwordLoginOff() {
	w.p.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredNone, PasswordLogin: false}, nil
	})
}

// removeRoot demotes target in a transaction that takes the root guard
// first; while the guard holds, during runs (it must block on the guard's
// lock), then the demotion commits.
func (w *idpWorld) removeRoot(target string, during func() error) (error, error) {
	w.t.Helper()
	ctx := context.Background()
	other := make(chan error, 1)
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if err := w.p.App.Auth.RootGuard().Remove(ctx, tx, target); err != nil {
			return err
		}
		if during != nil {
			go func() { other <- during() }()
			w.p.WaitReadyOrBlocked(w.t, never)
		}
		_, err := tx.Exec(ctx, "UPDATE auth.users SET root_admin = false WHERE id = $1", target)
		return err
	})
	if during == nil {
		return err, nil
	}
	return err, paneltest.Outcome(w.t, other)
}

// Review R1: provider disable and deletion take the root guard's lock and
// keep a usable root, so neither can commit beside a concurrent root
// removal that relied on the provider.
func TestAttackProviderChangesVersusRootGuard(t *testing.T) {
	ctx := context.Background()
	t.Run("root removal, then disable", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		w.rootB("rootbdisable", p, false)
		root := w.sudo(w.root)
		removal, disable := w.removeRoot(w.root.ID, func() error {
			_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, p, auth.ProviderInput{Enabled: auth.Some(false)}, testClient)
			return err
		})
		if removal != nil || problemCode(disable) != apierrors.Conflict {
			t.Fatalf("removal %v, disable %v", removal, disable)
		}
	})
	t.Run("root removal, then delete", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		w.rootB("rootbdelete", p, true)
		root := w.sudo(w.root)
		w.passwordLoginOff()
		removal, del := w.removeRoot(w.root.ID, func() error {
			return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, p, testClient)
		})
		if removal != nil || problemCode(del) != apierrors.IdentityLastLoginMethod {
			t.Fatalf("removal %v, delete %v", removal, del)
		}
	})
	t.Run("disable, then root removal", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		w.rootB("rootbdisable2", p, false)
		root := w.sudo(w.root)
		disable, removal := w.race(
			func() error {
				_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, p, auth.ProviderInput{Enabled: auth.Some(false)}, testClient)
				return err
			},
			func() error { err, _ := w.removeRoot(w.root.ID, nil); return err })
		if disable != nil || problemCode(removal) != apierrors.LastRootAdmin {
			t.Fatalf("disable %v, removal %v", disable, removal)
		}
	})
	t.Run("delete, then root removal", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		r := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("R") })
		w.rootB("rootbdelete2", p, true)
		linkDirect(w, w.root.ID, r, "root-r") // the first root stays usable through R
		root := w.sudo(w.root)
		w.passwordLoginOff()
		del, removal := w.race(
			func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, p, testClient) },
			func() error { err, _ := w.removeRoot(w.root.ID, nil); return err })
		if del != nil || problemCode(removal) != apierrors.LastRootAdmin {
			t.Fatalf("delete %v, removal %v", del, removal)
		}
	})
	t.Run("sequential: the disable of the last usable root's provider", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		w.rootB("rootbonly", p, false)
		root := w.sudo(w.root)
		if _, err := w.p.Pool.Exec(ctx, "UPDATE auth.users SET root_admin = false WHERE id = $1", w.root.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, p, auth.ProviderInput{Enabled: auth.Some(false)}, testClient); err == nil {
			t.Fatal("a non-root admin disabled the last usable root's provider")
		}
	})
}

// Review R3: the provider is locked FOR SHARE at the commit of a login,
// link or IdP sudo and must still be enabled at the state's revision: a
// change that commits during the exchange fails the flow, and a change
// that comes after the lock waits for the commit.
func TestAttackProviderChangeDuringCallback(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("r3user", false)
	idp := w.provider(auth.KindOIDC, nil)
	w.linkVia(u, idp)
	root := w.sudo(w.root)
	during := func(change auth.ProviderInput, run func() (auth.CallbackResult, error)) (auth.CallbackResult, error) {
		t.Helper()
		var once sync.Once
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point != auth.HookOAuthVerified {
				return
			}
			once.Do(func() {
				if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idp, change, testClient); err != nil {
					t.Errorf("change during the callback: %v", err)
				}
			})
		})
		defer w.p.App.Auth.Hooks.Set(nil)
		return run()
	}
	login := func() (auth.CallbackResult, error) { return w.login(idp) }
	before := len(w.rec.Events(t, activity.AuthLogin))
	res, err := during(auth.ProviderInput{AllowedAlgs: auth.Some([]string{"ES256"})}, login)
	w.wantFail(res, err, "/login")
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idp, auth.ProviderInput{AllowedAlgs: auth.Some([]string{"RS256"})}, testClient); err != nil {
		t.Fatal(err)
	}
	res, err = during(auth.ProviderInput{Enabled: auth.Some(false)}, login)
	w.wantFail(res, err, "/login")
	if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idp, auth.ProviderInput{Enabled: auth.Some(true)}, testClient); err != nil {
		t.Fatal(err)
	}
	if n := len(w.rec.Events(t, activity.AuthLogin)); n != before {
		t.Fatalf("%d logins recorded during refused callbacks", n-before)
	}
	// An issuer change of a provider without identities during its first
	// link: nothing is linked.
	fresh := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.Name = auth.Some("Fresh") })
	v := w.p.CreateUser("r3link", false)
	vs, vt := w.sudoToken(v)
	loc, err := w.p.App.Auth.StartIdentityLink(ctx, vs, fresh, w.browser, w.client())
	if err != nil {
		t.Fatal(err)
	}
	q := w.approve(loc)
	var once sync.Once
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == auth.HookOAuthVerified {
			once.Do(func() {
				if _, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, fresh, auth.ProviderInput{Issuer: auth.Some(w.idp.Issuer + "/moved")}, testClient); err != nil {
					t.Errorf("issuer change: %v", err)
				}
			})
		}
	})
	res, err = w.callback(fresh, q, vt)
	w.p.App.Auth.Hooks.Set(nil)
	w.wantFail(res, err, "/account/security")
	if w.identities(v.ID) != 0 {
		t.Fatal("an identity authenticated against the old issuer was linked")
	}
	// A change after the commit-time lock waits for the commit.
	changed := make(chan error, 1)
	var started atomic.Bool
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point != auth.HookOAuthLocked || !started.CompareAndSwap(false, true) {
			return
		}
		go func() {
			_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idp, auth.ProviderInput{Name: auth.Some("Renamed during commit")}, testClient)
			changed <- err
		}()
		w.p.WaitReadyOrBlocked(t, never)
		select {
		case err := <-changed:
			t.Errorf("the update did not wait for the callback's commit: %v", err)
		default:
		}
	})
	res, err = w.login(idp)
	w.p.App.Auth.Hooks.Set(nil)
	if err != nil || res.Login == nil || res.Login.Session.User.ID != u.ID {
		t.Fatalf("login with a waiting update: %v", err)
	}
	if err := paneltest.Outcome(t, changed); err != nil {
		t.Fatalf("the waiting update: %v", err)
	}
}

// A sign-in and a sudo re-authentication read the identity before they wait for
// the user row, and a removal of the identity holds that row. After the wait
// the identity is gone, disabled or somebody else's, so the flow fails: no
// session and no sudo mode come from it (S-03).
//
// Task: TASK-0545 AC-02
func TestAttackSignInDuringIdentityRemoval(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		// prepare returns the removal; it pauses at HookLoginMethodsChecked
		// while it holds the user row.
		prepare func(w *idpWorld, u, other paneltest.User, idpID string) func() error
	}{
		{"an admin's unlink", func(w *idpWorld, u, _ paneltest.User, idpID string) func() error {
			admin := auth.HumanAdmin(w.sudo(w.root), testClient)
			return func() error { return w.p.App.Auth.Admin().UnlinkIdentity(ctx, admin, u.ID, idpID) }
		}},
		{"the user's own unlink", func(w *idpWorld, u, _ paneltest.User, idpID string) func() error {
			s, id := w.sudo(u), w.identityOf(u.ID, idpID)
			return func() error { return w.p.App.Auth.UnlinkIdentity(ctx, s, id, testClient) }
		}},
		{"the deletion of the provider", func(w *idpWorld, _, _ paneltest.User, idpID string) func() error {
			root := w.sudo(w.root)
			return func() error { return w.p.App.Auth.DeleteIdentityProvider(ctx, root, true, idpID, testClient) }
		}},
		{"the disabling of the provider", func(w *idpWorld, _, _ paneltest.User, idpID string) func() error {
			root := w.sudo(w.root)
			return func() error {
				_, err := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, idpID, auth.ProviderInput{Enabled: auth.Some(false)}, testClient)
				return err
			}
		}},
		{"a move to another account", func(w *idpWorld, u, other paneltest.User, idpID string) func() error {
			return func() error {
				return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE", u.ID); err != nil {
						return err
					}
					w.p.App.Auth.Hooks.Run(ctx, auth.HookLoginMethodsChecked)
					_, err := tx.Exec(ctx, "UPDATE auth.identities SET user_id = $2 WHERE user_id = $1 AND idp_id = $3", u.ID, other.ID, idpID)
					return err
				})
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, purpose := range []string{"sign-in", "sudo"} {
				t.Run(purpose, func(t *testing.T) {
					w := newIdpWorld(t)
					idp := w.provider(auth.KindOIDC, nil)
					u, other := w.p.CreateUser("removal-user", false), w.p.CreateUser("removal-other", false)
					w.linkVia(u, idp)
					page, token, loc := "/login", secret.Secret{}, ""
					if purpose == "sudo" {
						s, tok := w.session(u)
						var err error
						if loc, err = w.p.App.Auth.StartSudoOAuth(ctx, s, idp, w.browser, w.client()); err != nil {
							t.Fatal(err)
						}
						page = "/account/security"
						token = tok
					} else {
						loc = w.start(idp)
					}
					q, remove := w.approve(loc), c.prepare(w, u, other, idp)
					logins, sudos := len(w.rec.Events(t, activity.AuthLogin)), len(w.rec.Events(t, activity.AuthSudo))
					var res auth.CallbackResult
					removed, err := w.race(remove, func() error {
						var err error
						res, err = w.callback(idp, q, token)
						return err
					})
					if removed != nil {
						t.Fatal(removed)
					}
					w.wantFail(res, err, page)
					if n := countRows(t, w.p, "SELECT count(*) FROM auth.sessions WHERE auth_method = 'oidc'"); n != 0 {
						t.Errorf("%d sessions through the removed identity", n)
					}
					if l, s := len(w.rec.Events(t, activity.AuthLogin)), len(w.rec.Events(t, activity.AuthSudo)); l != logins || s != sudos {
						t.Errorf("%d sign-ins and %d sudo grants recorded", l-logins, s-sudos)
					}
				})
			}
		})
	}
}

// Review R4: provider error content (a token endpoint body, an OAuth
// error_description, a JWKS error body) never reaches the logs; only a
// fixed reason, the status and an allowlisted error code do.
func TestAttackProviderErrorsNotLogged(t *testing.T) {
	w := newIdpWorld(t)
	u := w.p.CreateUser("r4user", false)
	idp := w.provider(auth.KindOIDC, nil)
	w.linkVia(u, idp)
	const marker = "halvo-r4-marker-7f3c"
	cases := []idptest.Tweak{
		{TokenStatus: 400, TokenBody: `{"error":"invalid_grant","error_description":"` + marker + ` client_secret=` + w.idp.ClientSecret + `","error_uri":"https://idp.example/` + marker + `"}`},
		{TokenStatus: 400, TokenBody: `{"error":"` + marker + `"}`},
		{TokenStatus: 500, TokenBody: "upstream debug: " + marker + " " + w.idp.ClientSecret},
		{TokenStatus: 200, TokenBody: "not json " + marker},
		{JWKSStatus: 500, JWKSBody: "jwks debug " + marker},
	}
	for i, tw := range cases {
		w.idp.SetTweak(tw)
		res, err := w.login(idp)
		w.wantFail(res, err, "/login")
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("case %d: the error carries provider content: %v", i, err)
		}
	}
	w.idp.SetTweak(idptest.Tweak{})
	logs := w.p.Logs.String()
	if !strings.Contains(logs, "oauth callback refused") || !strings.Contains(logs, "token endpoint status 400, error invalid_grant") ||
		!strings.Contains(logs, "token endpoint status 400, error other") {
		t.Fatalf("the refusals were not logged with their class:\n%s", logs)
	}
	if strings.Contains(logs, marker) || strings.Contains(logs, w.idp.ClientSecret) {
		t.Fatal("provider error content or the client secret reached the logs")
	}
}

// isDeadlock reports a PostgreSQL deadlock abort (SQLSTATE 40P01).
func isDeadlock(err error) bool { return err != nil && strings.Contains(err.Error(), "40P01") }

// widen is a trust-widening update (an added algorithm, root + sudo).
func widen(w *idpWorld, root auth.Session, idpID string) error {
	_, err := w.p.App.Auth.UpdateIdentityProvider(context.Background(), root, true, idpID,
		auth.ProviderInput{AllowedAlgs: auth.Some([]string{"RS256", "ES256", "EdDSA", "PS256"})}, testClient)
	return err
}

// Review R5: a provider update locks every user row it may need before
// the provider row, so it never waits for a user while holding the
// provider (no 40P01 against a disable or a link callback, which lock the
// user first and the provider afterwards).
func TestAttackProviderUpdateLockOrder(t *testing.T) {
	ctx := context.Background()
	t.Run("user lock held, then provider FOR SHARE (the reviewer's schedule)", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		root := w.sudo(w.root)
		linkDirect(w, w.root.ID, p, "root-lock-order")
		tx, err := w.p.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, "SELECT id FROM auth.users WHERE id = $1 FOR UPDATE", w.root.ID); err != nil {
			t.Fatal(err)
		}
		updated := make(chan error, 1)
		go func() { updated <- widen(w, root, p) }()
		w.p.WaitReadyOrBlocked(t, never)
		// lockProviderRevision's strength, and a disable's FOR UPDATE: the
		// update waits on the user and holds no provider lock yet.
		for _, q := range []string{
			"SELECT enabled, revision FROM auth.identity_providers WHERE id = $1 FOR SHARE",
			"SELECT id FROM auth.identity_providers WHERE id = $1 FOR UPDATE",
		} {
			if _, err := tx.Exec(ctx, q, p); err != nil {
				t.Fatalf("provider lock while the update waits: %v", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := paneltest.Outcome(t, updated); err != nil {
			t.Fatalf("the widening update: %v (deadlock %v)", err, isDeadlock(err))
		}
	})
	t.Run("disable vs widening update", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		root := w.sudo(w.root)
		linkDirect(w, w.root.ID, p, "root-disable-widen")
		var paused atomic.Bool
		widened := make(chan error, 1)
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			// The disable has locked the root (a linked user) and waits
			// before the provider; the widening update must queue on the
			// root's row, not take the provider first.
			if point != auth.HookProviderUsersLocked || !paused.CompareAndSwap(false, true) {
				return
			}
			go func() { widened <- widen(w, root, p) }()
			w.p.WaitReadyOrBlocked(t, never)
		})
		_, disable := w.p.App.Auth.UpdateIdentityProvider(ctx, root, true, p, auth.ProviderInput{Enabled: auth.Some(false)}, testClient)
		w.p.App.Auth.Hooks.Set(nil)
		widenErr := paneltest.Outcome(t, widened)
		if disable != nil || widenErr != nil || !paused.Load() {
			t.Fatalf("disable %v (deadlock %v), widen %v (deadlock %v)", disable, isDeadlock(disable), widenErr, isDeadlock(widenErr))
		}
		got, err := w.p.App.Auth.GetIdentityProvider(ctx, p)
		if err != nil || got.Enabled || len(got.AllowedAlgs) != 4 {
			t.Fatalf("both changes must have applied: %+v %v", got, err)
		}
	})
	t.Run("root link callback vs widening update", func(t *testing.T) {
		w := newIdpWorld(t)
		p := w.provider(auth.KindOIDC, nil)
		updater := w.sudo(w.root)
		s, token := w.sudoToken(w.root)
		loc, err := w.p.App.Auth.StartIdentityLink(ctx, s, p, w.browser, w.client())
		if err != nil {
			t.Fatal(err)
		}
		q := w.approve(loc)
		var paused atomic.Bool
		widened := make(chan error, 1)
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			// The link holds the root's row and has not inserted the
			// identity (the provider's foreign-key lock) yet.
			if point != auth.HookOAuthUserLocked || !paused.CompareAndSwap(false, true) {
				return
			}
			go func() { widened <- widen(w, updater, p) }()
			w.p.WaitReadyOrBlocked(t, never)
		})
		res, linkErr := w.callback(p, q, token)
		w.p.App.Auth.Hooks.Set(nil)
		widenErr := paneltest.Outcome(t, widened)
		if linkErr != nil || widenErr != nil || !paused.Load() {
			t.Fatalf("link %v (deadlock %v, %+v), widen %v (deadlock %v)", linkErr, isDeadlock(linkErr), res, widenErr, isDeadlock(widenErr))
		}
		if w.identities(w.root.ID) != 1 {
			t.Fatal("the link did not commit")
		}
	})
}

// G1 walk-through T-A01 (D43): a role assignment that holds the target's
// user row lock while the callback reaches FindLinkTarget commits first;
// the callback then waits for the lock and must see the new role, not its
// statement snapshot from before the wait.
func TestAttackAutoLinkVersusRoleAssignment(t *testing.T) {
	w := newIdpWorld(t)
	ctx := context.Background()
	idp := w.provider(auth.KindOIDC, func(in *auth.ProviderInput) { in.LinkByEmail = auth.Some(true) })
	u := w.p.CreateUser("racelink", false)
	w.verifyEmail(u.ID)
	name := "racelink-nodes"
	keys := []string{string(permissions.AdminNodesManage)}
	scope := authz.AllNodes()
	role, err := w.p.App.Roles.Create(ctx, authz.Subject{UserID: w.root.ID, RootAdmin: true},
		authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	// The role writer's order (authz.Roles.AssignRoles): user row first,
	// then the assignment.
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT 1 FROM auth.users WHERE id = $1 FOR UPDATE", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())", u.ID, role.ID); err != nil {
		t.Fatal(err)
	}
	w.idp.SetUser(idptest.User{Subject: "race-1", Email: u.Email, EmailVerified: true})
	var res auth.CallbackResult
	done := make(chan error, 1)
	go func() {
		var err error
		res, err = w.login(idp)
		done <- err
	}()
	w.p.WaitReadyOrBlocked(t, never)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = paneltest.Outcome(t, done)
	w.wantFail(res, err, "/login")
	if w.identities(u.ID) != 0 {
		t.Fatal("auto-linked a user whose admin role committed during the lock wait")
	}
}
