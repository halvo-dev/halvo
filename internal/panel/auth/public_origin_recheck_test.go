package auth_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

func TestRecheckTASK0189EnvironmentPasskeyRoot(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	if _, err := w.p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
		t.Fatal(err)
	}
	root := w.p.CreateUser("env-root", true)
	cred, _, _ := w.enrollPasskey(root)
	w.exec("UPDATE auth.users SET password_hash=NULL,setup_pending=true WHERE id=$1", root.ID)
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil {
		t.Fatal(err)
	}
	master, err := keys.LoadMasterKey(w.p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	next, _ := url.Parse("https://new.example.com")
	a, err := app.New(app.Options{Pool: w.p.Pool, Clock: w.p.Clock, Logger: w.p.Logger, PublicURL: next, Dev: true, Signing: w.p.Signing, Master: master,
		Env: func(k string) string {
			if k == "HALVO_PUBLIC_URL" {
				return next.String()
			}
			return ""
		},
	})
	if err != nil {
		wantCode(t, err, apierrors.PublicUrlRootLoginRequired)
		if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	w.p.App = a
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err == nil {
		t.Fatal("old-domain credential unexpectedly worked")
	} else {
		t.Logf("env startup accepted new RP; previously usable only root passkey now fails: %v", err)
	}
	t.Error("public_url_root_login_required gate bypassed through environment startup")
}

func TestRecheckTASK0189RootFallbackRemovalSerializes(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	ev := activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}
	if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
		t.Fatal(err)
	}
	w.p.App.Auth.SetPublicURLSource(func() (*url.URL, error) { return w.p.App.Settings.PublicURL(ctx, nil, nil, false) })
	root := w.p.CreateUser("parallel-fallback-root", true)
	cred, _, _ := w.enrollPasskey(root)
	grant, err := w.passkeySudo(w.authed(cred), cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	sudo := mustAuthenticate(t, w.p, grant.Token)
	setup, err := w.p.App.Auth.BeginTotpSetup(ctx, sudo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Auth.ConfirmTotpSetup(ctx, sudo, w.code(secretOf(t, setup)), testClient); err != nil {
		t.Fatal(err)
	}
	w.exec("DELETE FROM auth.recovery_codes WHERE user_id=$1", root.ID)
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := w.p.App.Settings.ApplyInTx(ctx, tx, map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- w.p.App.Auth.DisableTotp(ctx, sudo, testClient) }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{}))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantCode(t, paneltest.Outcome(t, done), apierrors.MfaLastFactor)
	t.Log("concurrent removal waited for URL commit and refused to remove the last usable root factor")
}

func TestRecheckTASK0189DeleteLastUsablePasskeyAfterReregistration(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	ev := activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}
	if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
		t.Fatal(err)
	}
	w.p.App.Auth.SetPublicURLSource(func() (*url.URL, error) { return w.p.App.Settings.PublicURL(ctx, nil, nil, false) })
	user := w.p.CreateUser("re-register-user", false)
	old, _, _ := w.enrollPasskey(user)
	w.exec("UPDATE auth.users SET password_hash=NULL,setup_pending=true WHERE id=$1", user.ID)
	grant, err := w.passkeySudo(w.authed(old), old, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	sudo := mustAuthenticate(t, w.p, grant.Token)
	if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}); err != nil {
		t.Fatal(err)
	}
	w.a = webauthntest.New("new.example.com", "https://new.example.com")
	fresh, pk, _ := w.enrollOn(sudo, true, true, 0, 1)
	freshSudo, err := w.passkeySudo(w.authed(fresh), fresh, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	err = w.p.App.Auth.DeletePasskey(ctx, mustAuthenticate(t, w.p, freshSudo.Token), pk.ID, testClient)
	if err != nil {
		wantCode(t, err, apierrors.IdentityLastLoginMethod)
		if _, err := w.passkeyLogin(fresh, webauthntest.Tweak{}); err != nil {
			t.Fatal(err)
		}
		return
	}
	_, err = w.passkeyLogin(fresh, webauthntest.Tweak{})
	if err == nil {
		t.Fatal("deleted credential authenticated")
	}
	var count int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM auth.passkeys WHERE user_id=$1 AND rp_id='new.example.com'`, user.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	t.Logf("last current-RP passkey deleted; passwordless account retains %d current-RP credentials", count)
	t.Error("old-RP passkey counted as a login method when deleting the only usable credential")
}

func TestPublicOriginPasskeyDeletionChecksThisAccount(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		root, password, suspect, covered bool
	}{
		{"passwordless", false, false, false, false}, {"root-with-another-root", true, false, true, false}, {"last-usable-second-factor", false, true, true, false}, {"enforced-factor-with-recovery", false, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPkWorld(t)
			ctx := t.Context()
			ev := activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}
			if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
				t.Fatal(err)
			}
			w.p.App.Auth.SetPublicURLSource(func() (*url.URL, error) { return w.p.App.Settings.PublicURL(ctx, nil, nil, false) })
			user := w.p.CreateUser("current-rp-account", false)
			old, oldPK, _ := w.enrollPasskey(user)
			if !tc.password {
				w.exec(`UPDATE auth.users SET password_hash=NULL,setup_pending=true WHERE id=$1`, user.ID)
			}
			grant, err := w.passkeySudo(w.authed(old), old, webauthntest.Tweak{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}); err != nil {
				t.Fatal(err)
			}
			w.a = webauthntest.New("new.example.com", "https://new.example.com")
			fresh, freshPK, _ := w.enrollOn(mustAuthenticate(t, w.p, grant.Token), true, true, 0, 1)
			grant, err = w.passkeySudo(w.authed(fresh), fresh, webauthntest.Tweak{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.suspect {
				_, pk, _ := w.enrollOn(mustAuthenticate(t, w.p, grant.Token), true, true, 0, 1)
				w.exec(`UPDATE auth.passkeys SET suspect=true WHERE id=$1`, pk.ID)
			}
			if tc.root {
				w.exec(`UPDATE auth.users SET root_admin=true WHERE id=$1`, user.ID)
				w.p.CreateUser("another-usable-root", true)
			}
			if tc.covered {
				w.policy(auth.MfaRequiredAll)
			} else {
				w.exec(`DELETE FROM auth.recovery_codes WHERE user_id=$1`, user.ID)
			}
			grant, err = w.passkeySudo(w.authed(fresh), fresh, webauthntest.Tweak{})
			if err != nil {
				t.Fatal(err)
			}
			sudo := mustAuthenticate(t, w.p, grant.Token)
			code := apierrors.IdentityLastLoginMethod
			if tc.password {
				code = apierrors.MfaLastFactor
			}
			wantCode(t, w.p.App.Auth.DeletePasskey(ctx, sudo, freshPK.ID, testClient), code)
			if _, err := w.passkeyLogin(fresh, webauthntest.Tweak{}); err != nil {
				t.Fatal("refusal removed usable key", err)
			}
			if err := w.p.App.Auth.DeletePasskey(ctx, sudo, oldPK.ID, testClient); err != nil {
				t.Fatal("old-RP key cleanup refused", err)
			}
		})
	}
}

func TestPublicOriginEnvironmentRemovalPreservesRoot(t *testing.T) {
	w := newPkWorld(t)
	ctx := t.Context()
	ev := activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}
	if _, err := w.p.App.Settings.Update(ctx, ev, map[string]settings.Change{"app.public_url": {Value: "https://db.example.com"}}); err != nil {
		t.Fatal(err)
	}
	master, err := keys.LoadMasterKey(w.p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	restart := func(override string) (*app.App, error) {
		u := w.p.PublicURL
		if override != "" {
			u, _ = url.Parse(override)
		}
		return app.New(app.Options{Pool: w.p.Pool, Clock: w.p.Clock, Logger: w.p.Logger, PublicURL: u, Dev: true, Signing: w.p.Signing, Master: master, Hasher: paneltest.FastHasher{}, Env: func(k string) string {
			if k == "HALVO_PUBLIC_URL" {
				return override
			}
			return ""
		}})
	}
	a, err := restart(pkOrigin)
	if err != nil {
		t.Fatal(err)
	}
	w.p.App = a
	root := w.p.CreateUser("override-only-root", true)
	cred, _, _ := w.enrollPasskey(root)
	w.exec(`UPDATE auth.users SET password_hash=NULL,setup_pending=true WHERE id=$1`, root.ID)
	_, err = restart("")
	wantCode(t, err, apierrors.PublicUrlRootLoginRequired)
	if w.p.App.Infra.PanelOrigin() != pkOrigin {
		t.Fatal("refused override removal changed effective origin")
	}
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil {
		t.Fatal("refused removal stranded the root", err)
	}
	a, err = restart(pkOrigin)
	if err != nil {
		t.Fatal("restoring the prior override did not recover startup", err)
	}
	w.p.App = a
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil {
		t.Fatal(err)
	}
}
