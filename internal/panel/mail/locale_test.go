package mail_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

func setLanguage(t *testing.T, p *paneltest.Panel, u paneltest.User, lang string) {
	t.Helper()
	if _, err := p.App.Auth.UpdateAccount(context.Background(), sessionOf(t, p, u), auth.AccountUpdate{Language: &lang}, testAuthClient); err != nil {
		t.Fatal(err)
	}
}

func setDefaultLocale(t *testing.T, p *paneltest.Panel, lang string) {
	t.Helper()
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}},
		map[string]settings.Change{"app.default_locale": {Value: lang}}); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0013 D16, SPEC-0009 D96 (TASK-0124, S-16): a mail is in the
// recipient's stored account language (auth.Service.StoredLanguage);
// Accept-Language and app.default_locale decide for an account without a
// stored choice, without a recipient account or without the auth service
// (a CLI command). The Outbox fills an empty Locale (Notifier and auth
// mails) and keeps an explicit one.
func TestRecipientLocale(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	none := p.CreateUser("nolang", false)
	de := p.CreateUser("chose-de", false)
	en := p.CreateUser("chose-en", false)
	setLanguage(t, p, de, "de")
	setLanguage(t, p, en, "en")
	fr := p.CreateUser("chose-fr", false)
	setLanguage(t, p, fr, "fr")
	setDefaultLocale(t, p, "de")
	// Languages without templates, whatever this build ships.
	supported := i18n.Supported
	defer func() { i18n.Supported = supported }()
	i18n.Supported = []string{"en", "de"}

	locale := func(prefs mail.AccountPrefs, userID, acceptLanguage string) string {
		t.Helper()
		l, err := mail.RecipientLocale(ctx, p.Pool, prefs, p.App.Settings, userID, acceptLanguage)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, c := range []struct {
		name   string
		prefs  mail.AccountPrefs
		user   string
		accept string
		want   string
	}{
		{"no stored choice: the default", p.App.Auth, none.ID, "", "de"},
		{"no stored choice: accept-language first", p.App.Auth, none.ID, "en-US", "en"},
		{"stored de", p.App.Auth, de.ID, "en", "de"},
		{"stored en beats the default", p.App.Auth, en.ID, "", "en"},
		{"stored en beats accept-language", p.App.Auth, en.ID, "de", "en"},
		// Task: TASK-0672 AC-02
		{"stored fr has no templates: English, not the default", p.App.Auth, fr.ID, "de", "en"},
		{"no recipient account: the default", p.App.Auth, "", "", "de"},
		{"no recipient account: accept-language first", p.App.Auth, "", "en-US", "en"},
		{"unsupported accept-language: the default", p.App.Auth, "", "fr", "de"},
		{"without the auth service: the default", nil, none.ID, "", "de"},
	} {
		if got := locale(c.prefs, c.user, c.accept); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	i18n.Supported = supported
	if got := locale(p.App.Auth, fr.ID, "de"); got != "fr" {
		t.Errorf("stored fr, translated: %s", got)
	}

	write := func(o *mail.Outbox, m mail.Message) string {
		t.Helper()
		if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			_, err := o.Enqueue(ctx, tx, m)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r, ok := lastRow(t, p, m.RecipientUserID)
		if !ok {
			t.Fatal("no row")
		}
		return r.locale
	}
	if got := write(p.App.Mail, mail.Message{Template: "password_changed", RecipientUserID: de.ID, RecipientAddress: de.Email}); got != "de" {
		t.Fatalf("stored de: %s", got)
	}
	if got := write(p.App.Mail, mail.Message{Template: "password_changed", RecipientUserID: none.ID, RecipientAddress: none.Email}); got != "de" {
		t.Fatalf("no choice under app.default_locale=de: %s", got)
	}
	if got := write(p.App.Mail, mail.Message{Template: "password_changed", RecipientUserID: en.ID, RecipientAddress: en.Email}); got != "en" {
		t.Fatalf("stored en under app.default_locale=de: %s", got)
	}
	if got := write(p.App.Mail, mail.Message{Template: "password_changed", RecipientUserID: de.ID, RecipientAddress: de.Email, Locale: "en"}); got != "en" {
		t.Fatalf("explicit locale: %s", got)
	}
	cli := &mail.Outbox{Clock: p.Clock, Settings: p.App.Settings}
	if got := write(cli, mail.Message{Template: "password_changed", RecipientUserID: none.ID, RecipientAddress: none.Email}); got != "de" {
		t.Fatalf("CLI outbox without auth: %s", got)
	}
	mails := mail.AuthMails{Outbox: p.App.Mail, Prefs: p.App.Auth}
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		return mails.EmailCode(ctx, tx, de.ID, de.Email, mail.CodePurposeMfa, secret.New("12345678"))
	}); err != nil {
		t.Fatal(err)
	}
	if r, _ := lastRow(t, p, de.ID); r.template != "email_mfa_code" || r.locale != "de" {
		t.Fatalf("auth mail %+v", r)
	}
	for _, c := range []struct {
		user paneltest.User
		want string
	}{{none, "de"}, {en, "en"}} {
		if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			return mails.EmailCode(ctx, tx, c.user.ID, c.user.Email, mail.CodePurposeMfa, secret.New("12345678"))
		}); err != nil {
			t.Fatal(err)
		}
		if r, _ := lastRow(t, p, c.user.ID); r.template != "email_mfa_code" || r.locale != c.want {
			t.Fatalf("auth mail to %s: %+v, want %s", c.user.ID, r, c.want)
		}
	}
}
