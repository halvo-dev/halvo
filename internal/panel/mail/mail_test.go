package mail_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

func setup(t *testing.T) (*paneltest.Panel, paneltest.User) {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	return p, p.CreateUser("alice", false)
}

func enqueueAuth(t *testing.T, p *paneltest.Panel, m mail.Message, token string) int64 {
	t.Helper()
	var id int64
	err := db.InTx(context.Background(), p.Pool, func(tx pgx.Tx) error {
		var err error
		id, err = p.App.Mail.EnqueueAuth(context.Background(), tx, m, secret.New(token))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// D12, D57: Enqueue writes one pending row in the caller's transaction and
// refuses what the outbox could not hold or deliver.
func TestEnqueue(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	msg := mail.Message{Template: "subuser_added", RecipientUserID: u.ID, RecipientAddress: u.Email, Data: map[string]any{"server_name": "<b>srv</b>", "permission_count": 3}}
	boom := errors.New("rolled back")
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := p.App.Mail.Enqueue(ctx, tx, msg); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	var id int64
	if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
		var err error
		id, err = p.App.Mail.Enqueue(ctx, tx, msg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	var state, locale, data string
	var next time.Time
	if err := p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM mail.outbox), state, locale, data::text, next_attempt_at FROM mail.outbox WHERE id = $1`, id).Scan(&n, &state, &locale, &data, &next); err != nil {
		t.Fatal(err)
	}
	if n != 1 || state != "pending" || locale != "en" || data != `{"server_name": "<b>srv</b>", "permission_count": 3}` || !next.Equal(p.Clock.Now().Truncate(time.Microsecond)) {
		t.Fatalf("row %d %s %s %s %v", n, state, locale, data, next)
	}
	deep := map[string]any{}
	for range 8 {
		deep = map[string]any{"x": deep}
	}
	for name, m := range map[string]mail.Message{
		"unknown template": {Template: "phish", RecipientAddress: u.Email},
		"auth template":    {Template: "password_reset", RecipientUserID: u.ID, RecipientAddress: u.Email},
		"locale":           {Template: "test", RecipientAddress: u.Email, Locale: "xx"},
		"address":          {Template: "test", RecipientAddress: "a b@example.test"},
		"NUL":              {Template: "test", RecipientAddress: u.Email, Data: map[string]any{"x": "a\x00"}},
		"too deep":         {Template: "test", RecipientAddress: u.Email, Data: deep},
		"too large":        {Template: "test", RecipientAddress: u.Email, Data: map[string]any{"x": strings.Repeat("a", mail.MaxDataBytes)}},
	} {
		err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error { _, err := p.App.Mail.Enqueue(ctx, tx, m); return err })
		if !errors.Is(err, mail.ErrInvalidMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// escapeText is printable text. Its JSON encoding holds the escape sequence of
// a NUL.
const escapeText = `world \u0000 one`

// The outbox refuses a NUL, not a text that only spells its escape sequence.
//
// Task: TASK-0661
func TestEnqueueRefusesOnlyARealNUL(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		data  map[string]any
		valid bool
	}{
		{"text", map[string]any{"x": escapeText}, true},
		{"key", map[string]any{escapeText: "x"}, true},
		{"backslash before a NUL", map[string]any{"x": "\\\x00"}, false},
		{"text and NUL", map[string]any{"a": escapeText, "b": "\x00"}, false},
		{"NUL in a key", map[string]any{"a\x00": "x"}, false},
		{"NUL in a list", map[string]any{"x": []string{"a", "b\x00"}}, false},
		{"NUL below a key", map[string]any{"x": map[string]any{"y": []any{1, "\x00"}}}, false},
	} {
		var data string
		err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			id, err := p.App.Mail.Enqueue(ctx, tx, mail.Message{Template: "test", RecipientAddress: u.Email, Data: tc.data})
			if err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT data::text FROM mail.outbox WHERE id = $1`, id).Scan(&data)
		})
		if !tc.valid {
			if !errors.Is(err, mail.ErrInvalidMessage) {
				t.Errorf("%s: %v, want ErrInvalidMessage", tc.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		} else if got := jsonData(t, data); !reflect.DeepEqual(got, tc.data) {
			t.Errorf("%s: stored %v, want %v", tc.name, got, tc.data)
		}
	}
}

// D35, D57: the token lives only in the encrypted payload (never in the
// row), the payload opens only for its row, and a re-issue cancels the
// older pending mail of the same template and user with its payload.
func TestEnqueueAuth(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	const token1, token2 = "first-token-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "second-token-BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	msg := mail.Message{Template: "password_reset", RecipientUserID: u.ID, RecipientAddress: u.Email}
	first := enqueueAuth(t, p, msg, token1)
	other := enqueueAuth(t, p, mail.Message{Template: "account_setup", RecipientUserID: u.ID, RecipientAddress: u.Email}, "setup-token")
	second := enqueueAuth(t, p, msg, token2)
	rows, err := p.Pool.Query(ctx, `SELECT o.id, o.state, o.template, o.data::text, p.ciphertext, p.expires_at FROM mail.outbox o LEFT JOIN mail.auth_payloads p ON p.outbox_id = o.id ORDER BY o.id`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID         int64
		State      string
		Template   string
		Data       string
		Ciphertext []byte
		Expires    *time.Time
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != first || got[0].State != "canceled" || got[0].Ciphertext != nil ||
		got[1].ID != other || got[1].State != "pending" || got[2].ID != second || got[2].State != "pending" {
		t.Fatalf("rows %+v", got)
	}
	if want := p.Clock.Now().Add(time.Hour).Truncate(time.Microsecond); !got[2].Expires.Equal(want) {
		t.Fatalf("reset payload expires %v, want %v", got[2].Expires, want)
	}
	if want := p.Clock.Now().Add(7 * 24 * time.Hour).Truncate(time.Microsecond); !got[1].Expires.Equal(want) {
		t.Fatalf("setup payload expires %v, want %v", got[1].Expires, want)
	}
	for _, r := range got {
		if strings.Contains(r.Data, "token") || strings.Contains(string(r.Ciphertext), token2) {
			t.Fatalf("token visible in row %d", r.ID)
		}
	}
	opened, err := p.App.Mail.OpenPayload(second, got[2].Ciphertext)
	if err != nil || opened.Reveal() != token2 {
		t.Fatalf("open: %v", err)
	}
	if _, err := p.App.Mail.OpenPayload(other, got[2].Ciphertext); err == nil {
		t.Fatal("a payload opened for another row")
	}
	for name, m := range map[string]mail.Message{
		"not auth":   {Template: "test", RecipientUserID: u.ID, RecipientAddress: u.Email},
		"no user":    {Template: "password_reset", RecipientAddress: u.Email},
		"bad locale": {Template: "password_reset", RecipientUserID: u.ID, RecipientAddress: u.Email, Locale: "xx"},
	} {
		err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			_, err := p.App.Mail.EnqueueAuth(ctx, tx, m, secret.New("t"))
			return err
		})
		if !errors.Is(err, mail.ErrInvalidMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	err = db.InTx(ctx, p.Pool, func(tx pgx.Tx) error { _, err := p.App.Mail.EnqueueAuth(ctx, tx, msg, secret.Secret{}); return err })
	if !errors.Is(err, mail.ErrInvalidMessage) {
		t.Fatalf("empty token: %v", err)
	}
}

// A mail in every language of Halvo is queued, and its row renders: in
// English where the language has no templates.
//
// Task: TASK-0672 AC-02
func TestEnqueueInEveryLocale(t *testing.T) {
	p, u := setup(t)
	ctx := context.Background()
	r := renderer(t)
	render := func(locale string) mail.Rendered {
		t.Helper()
		d, err := r.Data("subuser_added", locale, data(t, map[string]any{"server_name": "Lobby", "permission_count": 3}), secret.New(""))
		if err != nil {
			t.Fatal(locale, err)
		}
		out, err := r.Render("subuser_added", locale, d)
		if err != nil {
			t.Fatal(locale, err)
		}
		return out
	}
	english := render("en")
	for _, l := range i18n.Locales {
		id := enqueue(t, p, mail.Message{Template: "subuser_added", RecipientUserID: u.ID, RecipientAddress: u.Email, Locale: l,
			Data: map[string]any{"server_name": "Lobby", "permission_count": 3}})
		var stored string
		if err := p.Pool.QueryRow(ctx, `SELECT locale FROM mail.outbox WHERE id = $1`, id).Scan(&stored); err != nil || stored != l {
			t.Fatalf("%s: stored %q, %v", l, stored, err)
		}
		if translated := slices.Contains(i18n.Supported, l); (render(stored) == english) != (!translated || l == "en") {
			t.Errorf("%s: translated %t, but the mail is %+v", l, translated, render(stored))
		}
	}
}
