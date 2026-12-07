package auth_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth/webauthntest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// Review R2, promoted from the real software-authenticator overlay.
func TestReviewPublicURLPreservesPasskeyOnlyRootLogin(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	if _, err := w.p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
		t.Fatal(err)
	}
	w.p.App.Auth.SetPublicURLSource(func() (*url.URL, error) { return w.p.App.Settings.PublicURL(ctx, nil, nil, false) })
	root := w.p.CreateUser("origin-only-root", true)
	cred, _, _ := w.enrollPasskey(root)
	w.exec("UPDATE auth.users SET password_hash = NULL, setup_pending = true WHERE id = $1", root.ID)
	session := w.authed(cred)
	grant, err := w.passkeySudo(session, cred, webauthntest.Tweak{})
	if err != nil {
		t.Fatal(err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: grant.Token.Reveal(), Body: map[string]any{"values": map[string]any{"app.public_url": "https://new.example.com"}}})
	if res.Status != http.StatusConflict || res.Code() != "public_url_root_login_required" {
		t.Fatalf("unsafe RP transition = %d %s", res.Status, res.Body)
	}
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err != nil {
		t.Fatalf("refused transition disabled the existing root login: %v", err)
	}
}

func TestReviewPasskeyRPRejectsNumericAliases(t *testing.T) {
	w := newPkWorld(t)
	for _, raw := range []string{"https://2130706433", "https://0177.0.0.1", "https://0x7f000001", "https://127.1", "https://127.0.0.1.", "https://[::ffff:127.0.0.1]"} {
		w.p.App.Auth.SetPublicURL(mustURL(t, raw))
		if id, _, ok := w.p.App.Auth.PasskeyRP(); ok {
			t.Errorf("IP alias became a relying-party DNS name: %q -> %q", raw, id)
		}
	}
}

func TestReviewPublicURLFallbackMarksOldPasskeys(t *testing.T) {
	w := newPkWorld(t)
	ctx := context.Background()
	if _, err := w.p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: pkOrigin}}); err != nil {
		t.Fatal(err)
	}
	w.p.App.Auth.SetPublicURLSource(func() (*url.URL, error) { return w.p.App.Settings.PublicURL(ctx, nil, nil, false) })
	root := w.p.CreateUser("fallback-root", true)
	cred, _, _ := w.enrollPasskey(root)
	sess := w.authed(cred)
	grant, err := w.passkeySudo(sess, cred, webauthntest.Tweak{})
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
	if _, err := w.p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}); err != nil {
		t.Fatal(err)
	}
	list, err := w.p.App.Auth.ListPasskeys(ctx, sess)
	if err != nil || len(list) != 1 || !list[0].RequiresReregistration {
		t.Fatalf("old RP credential not marked: %+v, %v", list, err)
	}
	if _, err := w.passkeyLogin(cred, webauthntest.Tweak{}); err == nil {
		t.Fatal("old-domain passkey authenticated on new domain")
	}
	var count int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM activity.events WHERE event='admin:public-url.change' AND properties->>'new_origin'='https://new.example.com' AND properties->>'affected_passkeys'='1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("transition security event = %d, %v", count, err)
	}
}
