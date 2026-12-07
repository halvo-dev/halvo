// Package authfake wraps the SPEC-0008 D57 hooks the auth and authz
// modules call, the activity Recorder and the auth mail queue, for tests.
// Install puts the panel's real ones (App.Recorder, App.Mail) behind them,
// so every recorded event and queued mail still goes through the real
// module, and keeps a transcript in tables of its own schema: the events as
// canonical envelopes and the mails with their plain link token (the real
// outbox stores it encrypted), so tests can redeem it. Both write through
// the caller's transaction, so a rolled back change leaves nothing in
// either. The Mailer adds switches for Configured, an injected failure and
// simulated work. Only tests import this package.
package authfake

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

const schema = `CREATE SCHEMA IF NOT EXISTS authfake;
CREATE TABLE IF NOT EXISTS authfake.events (
    seq             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text NOT NULL,
    mail_suppressed boolean NOT NULL,
    envelope        jsonb NOT NULL
);
CREATE TABLE IF NOT EXISTS authfake.mails (
    seq       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    template  text NOT NULL,
    user_id   text NOT NULL,
    address   text NOT NULL,
    data      jsonb NOT NULL,
    token     text NOT NULL
);`

// New creates the fake tables on pool and returns both fakes; the mailer
// starts configured.
func New(t testing.TB, pool *pgxpool.Pool, now func() time.Time) (*Recorder, *Mailer) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), schema); err != nil {
		t.Fatal(err)
	}
	m := &Mailer{pool: pool}
	m.configured.Store(true)
	return &Recorder{pool: pool, now: now}, m
}

// Recorder validates every event like the real Recorder (ValidateEvent
// after filling OccurredAt) and appends its canonical envelope in tx.
type Recorder struct {
	pool  *pgxpool.Pool
	now   func() time.Time
	inner activity.Recorder
}

// Record implements activity.Recorder.
func (r *Recorder) Record(ctx context.Context, tx pgx.Tx, ev activity.Event, opts ...activity.RecordOption) error {
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = r.now()
	}
	if err := activity.ValidateEvent(ev); err != nil {
		return err
	}
	env, err := activity.CanonicalEnvelope(ev)
	if err != nil {
		return err
	}
	if r.inner != nil {
		if err := r.inner.Record(ctx, tx, ev, opts...); err != nil {
			return err
		}
	}
	suppressed := false
	for _, o := range opts {
		suppressed = suppressed || o.SuppressesMail()
	}
	_, err = tx.Exec(ctx, `INSERT INTO authfake.events (name, mail_suppressed, envelope) VALUES ($1, $2, $3)`,
		string(ev.Name), suppressed, env)
	return err
}

// Event is one recorded event as its canonical envelope.
type Event struct {
	Name           string
	MailSuppressed bool
	Raw            string
	Actor          struct {
		Kind    string  `json:"kind"`
		ID      *string `json:"id"`
		IsAdmin bool    `json:"is_admin"`
	} `json:"actor"`
	Subjects []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"subjects"`
	Properties map[string]any `json:"properties"`
	IP         *string        `json:"ip"`
	UserAgent  *string        `json:"user_agent"`
	ServerID   *string        `json:"server_id"`
}

// Subject returns the ID of the event's subject of type typ ("" if none).
func (e Event) Subject(typ string) string {
	for _, s := range e.Subjects {
		if s.Type == typ {
			return s.ID
		}
	}
	return ""
}

// Events returns the committed events named name (every event for ""),
// oldest first.
func (r *Recorder) Events(t testing.TB, name activity.Name) []Event {
	t.Helper()
	rows, err := r.pool.Query(context.Background(),
		`SELECT name, mail_suppressed, envelope::text FROM authfake.events WHERE $1 = '' OR name = $1 ORDER BY seq`, string(name))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Name, &e.MailSuppressed, &e.Raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(e.Raw), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Mailer is the auth mail queue (EnqueueAuth) with a switch for
// Configured and an injected failure.
type Mailer struct {
	pool       *pgxpool.Pool
	configured atomic.Bool
	fail       atomic.Bool
	// work is the simulated duration of one EnqueueAuth (nanoseconds),
	// spent by advancing the test clock (SetWork).
	work    atomic.Int64
	advance func(time.Duration)
	inner   mail.Enqueuer
}

// ErrInjected is the failure of a Mailer whose FailNext was set.
var ErrInjected = errors.New("authfake: injected mail failure")

// SetConfigured switches whether mail counts as configured.
func (m *Mailer) SetConfigured(ok bool) { m.configured.Store(ok) }

// SetWork makes every EnqueueAuth advance the test clock by d, the
// measurable work of the real enqueue (envelope encryption, outbox rows)
// for the response-floor tests. It needs a Mailer from Install.
func (m *Mailer) SetWork(d time.Duration) { m.work.Store(int64(d)) }

// FailNext makes the next EnqueueAuth fail (rollback tests).
func (m *Mailer) FailNext() { m.fail.Store(true) }

// Configured implements auth.AuthMailer.
func (m *Mailer) Configured(context.Context) (bool, error) { return m.configured.Load(), nil }

// EnqueueAuth implements auth.AuthMailer: the mail row, with its token, in
// tx (the real one encrypts the token into mail.auth_payloads).
func (m *Mailer) EnqueueAuth(ctx context.Context, tx pgx.Tx, msg auth.AuthMail, token secret.Secret) error {
	if d := time.Duration(m.work.Load()); d > 0 && m.advance != nil {
		m.advance(d)
	}
	if m.fail.CompareAndSwap(true, false) {
		return ErrInjected
	}
	if m.inner != nil {
		if _, err := m.inner.EnqueueAuth(ctx, tx, mail.Message{
			Template: msg.Template, RecipientUserID: msg.RecipientUserID, RecipientAddress: msg.RecipientAddress, Data: msg.Data,
		}, token); err != nil {
			return err
		}
	}
	data, err := json.Marshal(msg.Data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO authfake.mails (template, user_id, address, data, token) VALUES ($1, $2, $3, $4, $5)`,
		msg.Template, msg.RecipientUserID, msg.RecipientAddress, data, token.Reveal())
	return err
}

// The SPEC-0009 D68 mails: the fake queues each as a transcript row (the
// template of D77, the plain code or token if any) and nothing else; the
// real templates are TASK-0086's.

// SendEmailCode implements auth.AuthMailer.
func (m *Mailer) SendEmailCode(ctx context.Context, tx pgx.Tx, userID, address, purpose string, code secret.Secret) error {
	return m.transcript(ctx, tx, auth.TemplateEmailMfaCode, userID, address, map[string]any{"purpose": purpose}, code)
}

// SendRecoveryCodeUsed implements auth.AuthMailer.
func (m *Mailer) SendRecoveryCodeUsed(ctx context.Context, tx pgx.Tx, userID string) error {
	return m.transcript(ctx, tx, auth.TemplateRecoveryCodeUsed, userID, "", map[string]any{}, secret.Secret{})
}

// SendPasskeySuspect implements auth.AuthMailer.
func (m *Mailer) SendPasskeySuspect(ctx context.Context, tx pgx.Tx, userID, passkeyID string) error {
	return m.transcript(ctx, tx, auth.TemplatePasskeySuspect, userID, "", map[string]any{"passkey_id": passkeyID}, secret.Secret{})
}

// SendFactorChanged implements auth.AuthMailer.
func (m *Mailer) SendFactorChanged(ctx context.Context, tx pgx.Tx, userID string, kind auth.FactorKind, added bool) error {
	template := auth.TemplateFactorRemoved
	if added {
		template = auth.TemplateFactorAdded
	}
	return m.transcript(ctx, tx, template, userID, "", map[string]any{"kind": string(kind)}, secret.Secret{})
}

// SendEmailChange implements auth.AuthMailer.
func (m *Mailer) SendEmailChange(ctx context.Context, tx pgx.Tx, userID, newAddress string, token secret.Secret) error {
	return m.transcript(ctx, tx, auth.TemplateEmailChangeConfirm, userID, newAddress, map[string]any{}, token)
}

// SendEmailChangeNotice implements auth.AuthMailer.
func (m *Mailer) SendEmailChangeNotice(ctx context.Context, tx pgx.Tx, userID, oldAddress, newAddress string) error {
	return m.transcript(ctx, tx, auth.TemplateEmailChangeNotice, userID, oldAddress, map[string]any{"new_address": newAddress}, secret.Secret{})
}

func (m *Mailer) transcript(ctx context.Context, tx pgx.Tx, template, userID, address string, data map[string]any, token secret.Secret) error {
	if m.fail.CompareAndSwap(true, false) {
		return ErrInjected
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO authfake.mails (template, user_id, address, data, token) VALUES ($1, $2, $3, $4, $5)`,
		template, userID, address, raw, token.Reveal())
	return err
}

// Mail is one queued auth mail.
type Mail struct {
	Template, UserID, Address string
	Data                      map[string]any
	Token                     secret.Secret
}

// Mails returns the committed mails of template (every mail for ""),
// oldest first.
func (m *Mailer) Mails(t testing.TB, template string) []Mail {
	t.Helper()
	rows, err := m.pool.Query(context.Background(),
		`SELECT template, user_id, address, data::text, token FROM authfake.mails WHERE $1 = '' OR template = $1 ORDER BY seq`, template)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Mail
	for rows.Next() {
		var ml Mail
		var data, token string
		if err := rows.Scan(&ml.Template, &ml.UserID, &ml.Address, &data, &token); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(data), &ml.Data); err != nil {
			t.Fatal(err)
		}
		ml.Token = secret.New(token)
		out = append(out, ml)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Last returns the newest mail of template to userID; it fails the test
// if there is none.
func (m *Mailer) Last(t testing.TB, template, userID string) Mail {
	t.Helper()
	all := m.Mails(t, template)
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].UserID == userID {
			return all[i]
		}
	}
	t.Fatalf("no %s mail for %s", template, userID)
	return Mail{}
}

// Install wires both wrappers, with the panel's real Recorder and mail
// outbox behind them, into its auth service and subuser service and
// returns them.
func Install(p *paneltest.Panel) (*Recorder, *Mailer) {
	p.T.Helper()
	rec, m := New(p.T, p.Pool, p.Clock.Now)
	m.advance = p.Clock.Advance
	rec.inner, m.inner = p.App.Recorder, p.App.Mail
	p.App.Auth.SetRecorder(rec)
	p.App.Auth.SetMailer(m)
	p.App.Subusers.SetRecorder(rec)
	return rec, m
}
