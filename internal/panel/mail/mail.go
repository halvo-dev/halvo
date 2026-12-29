// Package mail owns the mail outbox (SPEC-0008 D12, D35, D57): rows are
// written in the transaction of the change that causes them, by the
// Recorder's mail OutboxWriter (TASK-0070) or directly through Enqueue and
// EnqueueAuth (auth and authz, TASK-0069). Delivery, templates and rate
// bounds are TASK-0070's; this file is the write API every other module
// uses, so no module queries mail.* itself.
package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// Templates are the built-in templates (D14; the SPEC-0009 D77 auth mails
// from email_mfa_code on); the outbox CHECK lists the same (00078).
var Templates = []string{
	"account_setup", "password_reset", "password_changed", "subuser_added", "subuser_removed",
	"install_finished", "reinstall_finished", "backup_finished", "restore_finished", "test",
	"email_mfa_code", "recovery_code_used", "passkey_suspect", "factor_added", "factor_removed",
	"email_change_confirm", "email_change_notice",
	// SPEC-0011 D42 (TASK-0105; outbox CHECK of 00090).
	"transfer_finished",
}

// AuthTemplates carry a link token or a code in mail.auth_payloads (D35)
// and their payload lifetimes (D15: setup 7 days, D16: reset 60 minutes;
// SPEC-0009 D5: an email code 10 minutes, D33: an email change link
// 24 hours). They are the reserved auth lane of 00078.
var AuthTemplates = map[string]time.Duration{
	"account_setup":        7 * 24 * time.Hour,
	"password_reset":       60 * time.Minute,
	"email_mfa_code":       10 * time.Minute,
	"email_change_confirm": 24 * time.Hour,
}

// Locales of the built-in templates (D13; SPEC-0013 D15). A message can have
// any of i18n.Locales; Render uses English for the others.
var Locales = i18n.Supported

// MaxDataBytes bounds the canonical template data (outbox CHECK).
const MaxDataBytes = 16384

// maxDataDepth bounds the nesting of the template data, which is flat today.
const maxDataDepth = 8

// ErrInvalidMessage wraps every refusal of a message; nothing was written.
var ErrInvalidMessage = errors.New("mail: invalid message")

// Message is one outbox row. Data is the template's allowlisted data
// (D13) and never holds a token or a secret: auth links travel only in the
// encrypted payload of EnqueueAuth (D35).
type Message struct {
	Template         string
	RecipientUserID  string
	RecipientAddress string
	// Locale "" is the recipient's language (RecipientLocale, SPEC-0013
	// D16).
	Locale string
	Data   map[string]any
	// CauseActorID and CauseServerID are the D41 fairness keys.
	CauseActorID  string
	CauseServerID string
	// EventID links the row to the recorded event, if any.
	EventID int64
	// ExpiresAt overrides the auth payload lifetime of AuthTemplates.
	ExpiresAt time.Time
}

// Enqueuer is the mail write API of D57.
type Enqueuer interface {
	Enqueue(ctx context.Context, tx pgx.Tx, m Message) (int64, error)
	EnqueueAuth(ctx context.Context, tx pgx.Tx, m Message, token secret.Secret) (int64, error)
}

// Outbox implements Enqueuer.
type Outbox struct {
	Clock  clock.Clock
	Master secret.Secret
	// Prefs (the auth service) and Settings (app.default_locale) resolve
	// a message without a Locale (RecipientLocale, SPEC-0013 D16); nil
	// skips that step.
	Prefs    AccountPrefs
	Settings Settings

	// drops counts dropped notifications per fairness key until
	// FlushDrops writes them (D63): the counter never touches the
	// caller's transaction, so a drop can neither serialize nor deadlock
	// business transactions on a hot row.
	mu    sync.Mutex
	drops map[string]int64
	// refused counts the notifications that could not be queued, until the
	// next Delivery.Sweep logs them.
	refused map[refusal]int
}

// refusal is why a notification mail was not queued, and the server that
// caused it, if any.
type refusal struct{ template, serverID, reason string }

// Reasons of a refusal.
const (
	refusedMessage       = "message"
	refusedConfiguration = "mail_configuration"
)

var _ Enqueuer = (*Outbox)(nil)

func (o *Outbox) now() time.Time {
	if o.Clock == nil {
		return time.Now()
	}
	return o.Clock.Now()
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// withLocale fills an empty Locale with the recipient's language
// (SPEC-0013 D16), read in the caller's transaction.
func (o *Outbox) withLocale(ctx context.Context, tx pgx.Tx, m Message) (Message, error) {
	if m.Locale != "" {
		return m, nil
	}
	l, err := RecipientLocale(ctx, tx, o.Prefs, o.Settings, m.RecipientUserID, "")
	if err != nil {
		return Message{}, err
	}
	m.Locale = l
	return m, nil
}

// storable reports whether the outbox can hold the JSON object raw: it is within
// its bounds, and no string or key holds U+0000, which PostgreSQL jsonb refuses
// (D59). It reads the decoded strings: the encoded text of the six characters
// \u0000 holds the escape sequence of U+0000 too.
func storable(raw []byte) bool {
	dec, err := strictjson.NewDecoder(raw, strictjson.Limits{MaxBytes: MaxDataBytes, MaxDepth: maxDataDepth})
	if err != nil {
		return false
	}
	for depth := 0; ; {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch v := tok.(type) {
		case string:
			if strings.ContainsRune(v, 0) {
				return false
			}
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else if depth--; depth == 0 {
				return true
			}
		}
	}
}

func (o *Outbox) params(m Message) (store.InsertOutboxParams, error) {
	if !slices.Contains(Templates, m.Template) {
		return store.InsertOutboxParams{}, fmt.Errorf("%w: unknown template", ErrInvalidMessage)
	}
	if m.Locale == "" {
		m.Locale = "en"
	}
	if !slices.Contains(i18n.Locales, m.Locale) {
		return store.InsertOutboxParams{}, fmt.Errorf("%w: unknown locale", ErrInvalidMessage)
	}
	addr := m.RecipientAddress
	if len(addr) < 3 || len(addr) > 254 || !utf8.ValidString(addr) || strings.ContainsFunc(addr, func(r rune) bool { return r < 0x21 || r == 0x7f }) || !strings.Contains(addr, "@") {
		return store.InsertOutboxParams{}, fmt.Errorf("%w: recipient address", ErrInvalidMessage)
	}
	data := m.Data
	if data == nil {
		data = map[string]any{}
	}
	raw, err := genactivity.CanonicalJSON(data)
	if err != nil {
		return store.InsertOutboxParams{}, fmt.Errorf("%w: data: %w", ErrInvalidMessage, err)
	}
	if !storable(raw) {
		return store.InsertOutboxParams{}, fmt.Errorf("%w: data", ErrInvalidMessage)
	}
	p := store.InsertOutboxParams{
		Template: m.Template, RecipientUserID: optional(m.RecipientUserID), RecipientAddress: addr, Locale: m.Locale,
		Data: raw, Now: o.now(), CauseActorID: optional(m.CauseActorID), CauseServerID: optional(m.CauseServerID),
	}
	if m.EventID > 0 {
		id := m.EventID
		p.EventID = &id
	}
	return p, nil
}

// MaxPendingNotifications bounds the outbox (D63): at most this many
// pending notification mails per instance, and MaxPendingPerKey per
// fairness key, so one tenant cannot fill the instance bound; auth mails
// are never dropped.
const (
	MaxPendingNotifications = 10000
	MaxPendingPerKey        = 500
)

// FairKey is the D41 fairness key of a message, as the generated
// mail.outbox.fair_key column computes it.
func FairKey(m Message) string {
	switch {
	case m.CauseServerID != "":
		return "srv:" + m.CauseServerID
	case m.CauseActorID != "":
		return "act:" + m.CauseActorID
	}
	return "rcpt:" + strings.ToLower(m.RecipientAddress)
}

// Enqueue writes one pending outbox row in tx and returns its ID. It never
// sends: delivery is a job after commit (D12, parity D2). Auth templates
// must use EnqueueAuth. When the outbox already holds
// MaxPendingNotifications pending notifications, the message is dropped
// and counted per fairness key in mail.dropped (D63): Enqueue returns 0
// and no error, so the change itself proceeds. The bound is checked in the
// caller's transaction, so concurrent transactions can each add one row at
// the bound.
func (o *Outbox) Enqueue(ctx context.Context, tx pgx.Tx, m Message) (int64, error) {
	if tx == nil {
		return 0, errors.New("mail: Enqueue needs the caller's transaction")
	}
	if _, auth := AuthTemplates[m.Template]; auth {
		return 0, fmt.Errorf("%w: %s needs EnqueueAuth", ErrInvalidMessage, m.Template)
	}
	m, err := o.withLocale(ctx, tx, m)
	if err != nil {
		return 0, err
	}
	p, err := o.params(m)
	if err != nil {
		return 0, err
	}
	q := store.New(tx)
	key := truncate(FairKey(m), 300)
	perKey, err := q.CountPendingForKey(ctx, store.CountPendingForKeyParams{FairKey: key, MaxRows: MaxPendingPerKey})
	if err != nil {
		return 0, fmt.Errorf("mail: count pending: %w", err)
	}
	if perKey >= MaxPendingPerKey {
		o.drop(key)
		return 0, nil
	}
	pending, err := q.CountPendingNotifications(ctx, MaxPendingNotifications)
	if err != nil {
		return 0, fmt.Errorf("mail: count pending: %w", err)
	}
	if pending >= MaxPendingNotifications {
		o.drop(key)
		return 0, nil
	}
	id, err := q.InsertOutbox(ctx, p)
	if err != nil {
		return 0, fmt.Errorf("mail: insert outbox: %w", err)
	}
	return id, nil
}

func (o *Outbox) drop(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.drops == nil {
		o.drops = map[string]int64{}
	}
	o.drops[key]++
}

func (o *Outbox) refuse(r refusal) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refused == nil {
		o.refused = map[refusal]int{}
	}
	o.refused[r]++
}

func (o *Outbox) takeRefused() map[refusal]int {
	o.mu.Lock()
	defer o.mu.Unlock()
	taken := o.refused
	o.refused = nil
	return taken
}

// Dropped returns the counts not yet flushed (tests).
func (o *Outbox) Dropped() map[string]int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.drops)
}

// FlushDrops writes the counted drops to mail.dropped in one short
// transaction of its own (keys in sorted order, so concurrent flushes
// cannot deadlock). A count is kept for the next flush when the write
// fails; counts of a process that stops before its next flush are lost
// (a diagnostic counter, not domain state).
func (o *Outbox) FlushDrops(ctx context.Context, pool *pgxpool.Pool) error {
	o.mu.Lock()
	pending := o.drops
	o.drops = nil
	o.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(pending))
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		for _, k := range keys {
			if err := q.CountDropped(ctx, store.CountDroppedParams{FairKey: k, N: pending[k], Now: o.now()}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		o.mu.Lock()
		if o.drops == nil {
			o.drops = map[string]int64{}
		}
		for k, n := range pending {
			o.drops[k] += n
		}
		o.mu.Unlock()
		return fmt.Errorf("mail: flush dropped: %w", err)
	}
	return nil
}

// PayloadIdentity is the envelope identity of one auth payload: the AAD
// binds the ciphertext to its outbox row.
func PayloadIdentity(outboxID int64) string {
	return "mail/auth_payload/" + strconv.FormatInt(outboxID, 10)
}

// EnqueueAuth writes an auth mail (D35): it cancels the recipient's older
// pending mails of the same template and deletes their payloads (the caller
// invalidates the older token in the same transaction), inserts the row and
// stores token envelope-encrypted with its own data key in
// mail.auth_payloads. The token is never part of the row, an error or a log.
func (o *Outbox) EnqueueAuth(ctx context.Context, tx pgx.Tx, m Message, token secret.Secret) (int64, error) {
	if tx == nil {
		return 0, errors.New("mail: EnqueueAuth needs the caller's transaction")
	}
	lifetime, auth := AuthTemplates[m.Template]
	if !auth {
		return 0, fmt.Errorf("%w: %s is not an auth template", ErrInvalidMessage, m.Template)
	}
	if m.RecipientUserID == "" || token.IsZero() {
		return 0, fmt.Errorf("%w: auth mails need a recipient user and a token", ErrInvalidMessage)
	}
	if o.Master.IsZero() {
		return 0, errors.New("mail: no master key for auth payloads")
	}
	m, err := o.withLocale(ctx, tx, m)
	if err != nil {
		return 0, err
	}
	p, err := o.params(m)
	if err != nil {
		return 0, err
	}
	q := store.New(tx)
	canceled, err := q.CancelPending(ctx, store.CancelPendingParams{RecipientUserID: &m.RecipientUserID, Template: m.Template})
	if err != nil {
		return 0, fmt.Errorf("mail: cancel older: %w", err)
	}
	if len(canceled) > 0 {
		if _, err := q.DeletePayloads(ctx, canceled); err != nil {
			return 0, fmt.Errorf("mail: delete older payloads: %w", err)
		}
	}
	id, err := q.InsertOutbox(ctx, p)
	if err != nil {
		return 0, fmt.Errorf("mail: insert outbox: %w", err)
	}
	sealed, err := keys.Seal(o.Master, PayloadIdentity(id), token)
	if err != nil {
		return 0, errors.New("mail: seal auth payload")
	}
	expires := m.ExpiresAt
	if expires.IsZero() {
		expires = p.Now.Add(lifetime)
	}
	if err := q.InsertAuthPayload(ctx, store.InsertAuthPayloadParams{OutboxID: id, Ciphertext: sealed, ExpiresAt: expires}); err != nil {
		return 0, fmt.Errorf("mail: insert auth payload: %w", err)
	}
	return id, nil
}

// OpenPayload decrypts the auth payload of one outbox row (the delivery
// job of TASK-0070).
func (o *Outbox) OpenPayload(outboxID int64, ciphertext []byte) (secret.Secret, error) {
	return keys.Open(o.Master, PayloadIdentity(outboxID), ciphertext)
}
