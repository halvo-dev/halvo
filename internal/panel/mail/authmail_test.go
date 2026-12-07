package mail_test

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

var testAuthClient = auth.Client{IP: netip.MustParseAddr("192.0.2.1"), UserAgent: "authmail-test"}

func sessionOf(t *testing.T, p *paneltest.Panel, u paneltest.User) auth.Session {
	t.Helper()
	sess, _, err := p.App.Auth.Authenticate(context.Background(), secret.New(p.Login(u)))
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

type authRow struct {
	id                         int64
	template, lane, locale, to string
	data                       string
}

func lastRow(t *testing.T, p *paneltest.Panel, userID string) (authRow, bool) {
	t.Helper()
	var r authRow
	err := p.Pool.QueryRow(context.Background(), `SELECT id, template, lane, locale, recipient_address, data::text FROM mail.outbox
		WHERE recipient_user_id = $1 ORDER BY id DESC LIMIT 1`, userID).Scan(&r.id, &r.template, &r.lane, &r.locale, &r.to, &r.data)
	if db.IsNoRows(err) {
		return authRow{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

func rowCount(t *testing.T, p *paneltest.Panel, userID string) int {
	t.Helper()
	var n int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM mail.outbox WHERE recipient_user_id = $1`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SPEC-0009 AC-13, AC-05 at the outbox (D5, D54, D82; S-13): a real sudo
// email code request through the panel's mailer writes email_mfa_code in
// the auth lane after 00078 with data {"purpose": "sudo"}; the 8-digit code
// exists only in the encrypted mail.auth_payloads row: it is in no outbox
// data, activity event, River job or log line. The payload's code renders
// into the mail and verifies as the sudo code.
// AC: SPEC-0009 AC-05
// AC: SPEC-0009 AC-13
func TestEmailCodeOnlyInAuthPayload(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	configure(t, p, "127.0.0.1", 2525, "none")
	u := p.CreateUser("coder", false)
	if _, err := p.Pool.Exec(ctx, `UPDATE auth.users SET email_verified = true WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	sess := sessionOf(t, p, u)
	if err := p.App.Auth.RequestSudoEmailCode(ctx, sess, testAuthClient); err != nil {
		t.Fatal(err)
	}
	r, ok := lastRow(t, p, u.ID)
	if !ok || r.template != "email_mfa_code" || r.lane != "auth" || r.to != u.Email || r.data != `{"purpose": "sudo"}` {
		t.Fatalf("outbox row %+v", r)
	}
	var ciphertext []byte
	if err := p.Pool.QueryRow(ctx, `SELECT ciphertext FROM mail.auth_payloads WHERE outbox_id = $1`, r.id).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	code, err := p.App.Mail.OpenPayload(r.id, ciphertext)
	if err != nil || !regexp.MustCompile(`^[0-9]{8}$`).MatchString(code.Reveal()) {
		t.Fatalf("payload %v", err)
	}
	for name, q := range map[string]string{
		"outbox data":     `SELECT count(*) FROM mail.outbox WHERE data::text LIKE '%' || $1 || '%' OR recipient_address LIKE '%' || $1 || '%'`,
		"activity events": `SELECT count(*) FROM activity.events WHERE properties::text LIKE '%' || $1 || '%' OR coalesce(user_agent, '') LIKE '%' || $1 || '%'`,
		"river jobs":      `SELECT count(*) FROM river_job WHERE args::text LIKE '%' || $1 || '%' OR metadata::text LIKE '%' || $1 || '%'`,
		"settings":        `SELECT count(*) FROM platform.settings WHERE coalesce(value::text, '') LIKE '%' || $1 || '%'`,
	} {
		var n int
		if err := p.Pool.QueryRow(ctx, q, code.Reveal()).Scan(&n); err != nil {
			t.Fatal(name, err)
		}
		if n != 0 {
			t.Fatalf("the email code is in %s", name)
		}
	}
	if strings.Contains(p.Logs.String(), code.Reveal()) {
		t.Fatal("the email code is in a log line")
	}
	d, err := p.App.MailDelivery.Renderer.Data(r.template, r.locale, []byte(r.data), code)
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.App.MailDelivery.Renderer.Render(r.template, r.locale, d)
	if err != nil || !strings.Contains(out.Text, code.Reveal()) || strings.Contains(out.Text, "http") {
		t.Fatalf("rendered %v %s", err, out.Text)
	}
	if _, err := p.App.Auth.VerifySudoEmailCode(ctx, sess, code, testAuthClient); err != nil {
		t.Fatalf("the payload's code is not the sudo code: %v", err)
	}
}

// SPEC-0009 AC-19 (D68, D77, D81, D85, D96): the D68 mails of the mail
// module render in the recipient's language and respect the auth-owned
// security_notices toggle: with it off no factor or email change notice is
// written, while recovery_code_used and passkey_suspect (which cannot be
// turned off) and the email change confirmation still are; the two token
// mails use the auth lane, the notices the notify lane; malformed purposes,
// codes and factor kinds are refused without a row.
// AC: SPEC-0009 AC-19
func TestAuthMails(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	u := p.CreateUser("notices", false)
	sess := sessionOf(t, p, u)
	de, off := "de", false
	if _, err := p.App.Auth.UpdateAccount(ctx, sess, auth.AccountUpdate{Language: &de}, testAuthClient); err != nil {
		t.Fatal(err)
	}
	mails := mail.AuthMails{Outbox: p.App.Mail, Prefs: p.App.Auth}
	write := func(fn func(tx pgx.Tx) error) error {
		return db.InTx(ctx, p.Pool, fn)
	}
	expect := func(name, template, lane string, fn func(tx pgx.Tx) error) {
		t.Helper()
		before := rowCount(t, p, u.ID)
		if err := write(fn); err != nil {
			t.Fatal(name, err)
		}
		r, _ := lastRow(t, p, u.ID)
		if rowCount(t, p, u.ID) != before+1 || r.template != template || r.lane != lane || r.locale != "de" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	none := func(name string, fn func(tx pgx.Tx) error, wantErr bool) {
		t.Helper()
		before := rowCount(t, p, u.ID)
		err := write(fn)
		if (err != nil) != wantErr || (wantErr && !errors.Is(err, mail.ErrInvalidMessage)) || rowCount(t, p, u.ID) != before {
			t.Fatalf("%s: %v", name, err)
		}
	}

	expect("factor added", "factor_added", "notify", func(tx pgx.Tx) error { return mails.FactorChanged(ctx, tx, u.ID, "totp", true) })
	r, _ := lastRow(t, p, u.ID)
	if r.data != `{"factor_kind": "totp"}` || r.to != u.Email {
		t.Fatalf("factor_added row %+v", r)
	}
	expect("factor removed", "factor_removed", "notify", func(tx pgx.Tx) error { return mails.FactorChanged(ctx, tx, u.ID, "passkey", false) })
	expect("email change notice", "email_change_notice", "notify", func(tx pgx.Tx) error {
		return mails.EmailChangeNotice(ctx, tx, u.ID, u.Email, "next@example.test")
	})
	expect("email code", "email_mfa_code", "auth", func(tx pgx.Tx) error {
		return mails.EmailCode(ctx, tx, u.ID, u.Email, mail.CodePurposeMfa, secret.New("12345678"))
	})
	expect("email change", "email_change_confirm", "auth", func(tx pgx.Tx) error {
		return mails.EmailChange(ctx, tx, u.ID, "next@example.test", secret.New("tok-123"))
	})

	if _, err := p.App.Auth.UpdateAccount(ctx, sess, auth.AccountUpdate{SecurityNotices: &off}, testAuthClient); err != nil {
		t.Fatal(err)
	}
	none("factor notice off", func(tx pgx.Tx) error { return mails.FactorChanged(ctx, tx, u.ID, "email", true) }, false)
	none("email change notice off", func(tx pgx.Tx) error {
		return mails.EmailChangeNotice(ctx, tx, u.ID, u.Email, "next@example.test")
	}, false)
	expect("recovery code used", "recovery_code_used", "notify", func(tx pgx.Tx) error { return mails.RecoveryCodeUsed(ctx, tx, u.ID) })
	expect("passkey suspect", "passkey_suspect", "notify", func(tx pgx.Tx) error { return mails.PasskeySuspect(ctx, tx, u.ID, "pk_x") })
	expect("email change with notices off", "email_change_confirm", "auth", func(tx pgx.Tx) error {
		return mails.EmailChange(ctx, tx, u.ID, "other@example.test", secret.New("tok-456"))
	})

	none("bad purpose", func(tx pgx.Tx) error { return mails.EmailCode(ctx, tx, u.ID, u.Email, "login", secret.New("12345678")) }, true)
	none("bad code", func(tx pgx.Tx) error {
		return mails.EmailCode(ctx, tx, u.ID, u.Email, mail.CodePurposeSudo, secret.New("1234"))
	}, true)
	none("bad kind", func(tx pgx.Tx) error { return mails.FactorChanged(ctx, tx, u.ID, "sms", true) }, true)
}
