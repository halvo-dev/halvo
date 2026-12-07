// Package activity is the panel's activity log (SPEC-0008 D1–D10, D40, D55,
// D57): the only writer of activity.events (the Recorder, inside the
// caller's transaction), the server, account and admin reads with the D4
// visibility rules, partition maintenance and retention, and the ingest of
// node activity batches (D9, D37, D51).
package activity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// ErrInvalidEvent wraps every refusal of an event by the catalog check
// (unknown or test-only name, subject, property, bound). Nothing is written
// to the database before the check, so the caller's transaction stays
// usable.
var ErrInvalidEvent = errors.New("activity: invalid event")

// OutboxKind names one fan-out of recorded events (D57).
type OutboxKind string

// The outbox kinds. Mail is suppressed by genactivity.WithoutMail().
const (
	OutboxMail     OutboxKind = "mail"
	OutboxWebhooks OutboxKind = "webhooks"
)

// Recorded is a stored event as the outbox writers see it: the validated
// input with its OccurredAt filled, the catalog definition and its row ID.
type Recorded struct {
	ID         int64
	Event      genactivity.Event
	Definition genactivity.Definition
}

// OutboxWriter writes the outbox rows of one recorded event in the event's
// transaction (D12, D23, D57). It decides from Definition (Mail, Webhook)
// whether the event concerns it; it must only insert (D32, D52) and never
// make a network call.
type OutboxWriter interface {
	WriteOutbox(ctx context.Context, tx pgx.Tx, ev Recorded) error
}

// OutboxFunc adapts a function to OutboxWriter.
type OutboxFunc func(ctx context.Context, tx pgx.Tx, ev Recorded) error

// WriteOutbox implements OutboxWriter.
func (f OutboxFunc) WriteOutbox(ctx context.Context, tx pgx.Tx, ev Recorded) error {
	return f(ctx, tx, ev)
}

// Recorder implements genactivity.Recorder (D57).
type Recorder struct {
	clock clock.Clock

	mu     sync.RWMutex
	kinds  []OutboxKind
	outbox map[OutboxKind]OutboxWriter
}

var _ genactivity.Recorder = (*Recorder)(nil)

// NewRecorder returns a Recorder without outbox writers: until TASK-0070
// and TASK-0071 register theirs, Record writes events only (D57).
func NewRecorder(clk clock.Clock) *Recorder {
	if clk == nil {
		clk = clock.System{}
	}
	return &Recorder{clock: clk, outbox: map[OutboxKind]OutboxWriter{}}
}

// RegisterOutbox adds the writer of kind; writers run in registration
// order after the event insert. A kind is registered once.
func (r *Recorder) RegisterOutbox(kind OutboxKind, w OutboxWriter) error {
	if kind == "" || w == nil {
		return errors.New("activity: outbox kind and writer required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.outbox[kind]; dup {
		return fmt.Errorf("activity: outbox %q registered twice", kind)
	}
	r.kinds = append(r.kinds, kind)
	r.outbox[kind] = w
	return nil
}

// Prepare fills OccurredAt (the Recorder's clock, microsecond precision as
// stored), truncates free-text string properties to their byte bound
// (D65), adds the implied server subject of server-scope events (§ Catalog
// properties: "the server subject is implied for server:*") and runs the
// complete catalog check. It is what Record stores.
func (r *Recorder) Prepare(ev genactivity.Event) (genactivity.Event, genactivity.Definition, error) {
	d, ok := genactivity.Describe(ev.Name)
	if !ok || d.TestOnly {
		return ev, d, fmt.Errorf("%w: unknown or test-only event", ErrInvalidEvent)
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = r.clock.Now()
	}
	ev.OccurredAt = ev.OccurredAt.UTC().Truncate(time.Microsecond)
	if !ev.ReceivedAt.IsZero() {
		ev.ReceivedAt = ev.ReceivedAt.UTC().Truncate(time.Microsecond)
	}
	// D65: a free-text string over its byte bound is truncated, never a
	// reason to refuse the event.
	ev.Properties = truncateProperties(d, ev.Properties)
	if d.Scope == "server" && ev.ServerID != "" && !hasSubject(ev.Subjects, "server", ev.ServerID) {
		ev.Subjects = append([]genactivity.Subject{{Type: "server", ID: ev.ServerID}}, ev.Subjects...)
	}
	if err := genactivity.ValidateEvent(ev); err != nil {
		return ev, d, fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	return ev, d, nil
}

func hasSubject(list []genactivity.Subject, typ, id string) bool {
	for _, s := range list {
		if s.Type == typ && s.ID == id {
			return true
		}
	}
	return false
}

// Record appends ev and its outbox rows in tx (D6, D57). It never commits or
// rolls back tx and makes no network call. A refused event returns an error
// wrapping ErrInvalidEvent before any statement ran.
func (r *Recorder) Record(ctx context.Context, tx pgx.Tx, ev genactivity.Event, opts ...genactivity.RecordOption) error {
	if tx == nil {
		return errors.New("activity: Record needs the caller's transaction")
	}
	ev, d, err := r.Prepare(ev)
	if err != nil {
		return err
	}
	if ev, err = keyActor(ctx, tx, ev); err != nil {
		return err
	}
	props, err := genactivity.CanonicalJSON(ev.Properties)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	params := store.InsertEventParams{
		OccurredAt: ev.OccurredAt, ClockAdjusted: ev.ClockAdjusted, Event: string(ev.Name), Scope: d.Scope,
		ActorKind: string(ev.Actor.Kind), ActorID: optional(ev.Actor.ID), ActorIsAdmin: ev.Actor.IsAdmin,
		UserAgent: optional(ev.UserAgent), BatchID: optional(ev.BatchID), ServerID: optional(ev.ServerID),
		Properties: props, ReportedByNode: ev.ReportedByNode,
	}
	if !ev.ReceivedAt.IsZero() {
		at := ev.ReceivedAt
		params.ReceivedAt = &at
	}
	if ev.IP.IsValid() {
		ip := ev.IP // stored as given (D4)
		params.Ip = &ip
	}
	// F9: the inserts and the outbox rows live in one savepoint, so any
	// failure leaves neither the event nor partial outbox rows in tx, even
	// for a caller that ignores the error and commits.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("activity: savepoint: %w", err)
	}
	if err := r.write(ctx, sp, ev, d, params, opts); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return fmt.Errorf("activity: release savepoint: %w", err)
	}
	return nil
}

func (r *Recorder) write(ctx context.Context, tx pgx.Tx, ev genactivity.Event, d genactivity.Definition, params store.InsertEventParams, opts []genactivity.RecordOption) error {
	q := store.New(tx)
	id, err := q.InsertEvent(ctx, params)
	if err != nil {
		return fmt.Errorf("activity: insert event: %w", err)
	}
	if len(ev.Subjects) > 0 {
		types := make([]string, len(ev.Subjects))
		subjectIDs := make([]string, len(ev.Subjects))
		for i, s := range ev.Subjects {
			types[i], subjectIDs[i] = s.Type, s.ID
		}
		if err := q.InsertSubjects(ctx, store.InsertSubjectsParams{EventID: id, OccurredAt: ev.OccurredAt, SubjectTypes: types, SubjectIds: subjectIDs}); err != nil {
			return fmt.Errorf("activity: insert subjects: %w", err)
		}
	}
	withoutMail := false
	for _, o := range opts {
		withoutMail = withoutMail || o.SuppressesMail()
	}
	r.mu.RLock()
	kinds := append([]OutboxKind(nil), r.kinds...)
	writers := make([]OutboxWriter, len(kinds))
	for i, k := range kinds {
		writers[i] = r.outbox[k]
	}
	r.mu.RUnlock()
	rec := Recorded{ID: id, Event: ev, Definition: d}
	for i, k := range kinds {
		if k == OutboxMail && withoutMail {
			continue
		}
		if err := writers[i].WriteOutbox(ctx, tx, rec); err != nil {
			return fmt.Errorf("activity: %s outbox: %w", k, err)
		}
	}
	return nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// NewBatchID returns a fresh batch ID (D7): 32 hex characters, shared by the
// related events of one operation.
func NewBatchID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// UserAgent bounds a request's User-Agent for an event (D1: ≤ 255 bytes):
// it is cut at a UTF-8 boundary, and a value that is not a valid RFC 9110
// field value (control characters, invalid UTF-8) is dropped, so a
// recorded change never fails on its client's header.
func UserAgent(ua string) string {
	if !utf8.ValidString(ua) || strings.ContainsFunc(ua, func(r rune) bool { return (r < 0x20 && r != '\t') || r == 0x7f }) {
		return ""
	}
	for len(ua) > genactivity.MaxUserAgentBytes {
		_, size := utf8.DecodeLastRuneInString(ua)
		ua = ua[:len(ua)-size]
	}
	return ua
}

// keyActor applies SPEC-0009 D18 to every event recorded in a request that
// an API key authenticated (review rv0086 F2): an event whose producer
// named the key's user (or the key) as the actor records the key instead
// (actor_kind api_key, the key's ID), whichever module built the event.
// actor_is_admin keeps the key user's semantics: on a server event, the
// only place it is read (D4), the rule is recomputed in tx for the key's
// user (a root admin who neither owns the server nor is a subuser of it),
// because a producer computing it from the key subject sees no root flag;
// on other events the producer's value stays. Events of other actors
// (system, node, another user) and events outside key requests are
// unchanged.
func keyActor(ctx context.Context, tx pgx.Tx, ev genactivity.Event) (genactivity.Event, error) {
	sub := authz.SubjectFrom(ctx)
	if sub.Key == nil || sub.Key.ID() == "" || sub.UserID == "" {
		return ev, nil
	}
	switch {
	case ev.Actor.Kind == genactivity.UserActor && ev.Actor.ID == sub.UserID:
	case ev.Actor.Kind == genactivity.APIKeyActor && ev.Actor.ID == sub.Key.ID():
	default:
		return ev, nil
	}
	admin := ev.Actor.IsAdmin
	if ev.ServerID != "" {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth.users WHERE id = $2 AND root_admin)
			AND NOT EXISTS (SELECT 1 FROM servers.servers WHERE id = $1 AND owner_id = $2)
			AND NOT EXISTS (SELECT 1 FROM authz.subusers WHERE server_id = $1 AND user_id = $2)`, ev.ServerID, sub.UserID).Scan(&admin); err != nil {
			return ev, fmt.Errorf("activity: key actor: %w", err)
		}
	}
	ev.Actor = genactivity.Actor{Kind: genactivity.APIKeyActor, ID: sub.Key.ID(), IsAdmin: admin}
	return ev, nil
}
