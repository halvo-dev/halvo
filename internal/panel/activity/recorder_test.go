package activity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

type recWorld struct {
	t   *testing.T
	p   *paneltest.Panel
	rec *activity.Recorder
	srv string
	usr paneltest.User
	// base holds every counted query's value right after the fixtures:
	// creating the user, logging in and creating the server record their
	// own auth and admin events through the panel's Recorder (TASK-0069),
	// so count reports only what a test itself added.
	base map[string]int
}

// countedQueries are the queries count accepts, each with its arguments
// from the fixtures.
func (w *recWorld) countedQueries() map[string][]any {
	return map[string][]any{
		`SELECT count(*) FROM activity.events`:                                                                        nil,
		`SELECT count(*) FROM activity.event_subjects`:                                                                nil,
		`SELECT count(*) FROM mail.outbox`:                                                                            nil,
		`SELECT count(*) FROM activity.events WHERE batch_id = $1`:                                                    nil,
		`SELECT count(*) FROM activity.event_subjects WHERE subject_type = 'server' AND subject_id = $1`:              {w.srv},
		`SELECT count(*) FROM mail.outbox o JOIN activity.events e ON e.id = o.event_id WHERE o.cause_server_id = $1`: {w.srv},
	}
}

func countKey(q string, args []any) string { return fmt.Sprint(q, args) }

func newRecWorld(t *testing.T) *recWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("root", true)
	d := p.EnrollNode("n")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(admin), d.NodeID, admin.ID)
	w := &recWorld{t: t, p: p, rec: activity.NewRecorder(p.Clock), srv: srv, usr: admin, base: map[string]int{}}
	for q, args := range w.countedQueries() {
		if args == nil && strings.Contains(q, "$1") {
			continue // batch IDs are fresh per test: the fixtures have none
		}
		w.base[countKey(q, args)] = w.raw(q, args...)
	}
	return w
}

func (w *recWorld) raw(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// count is q's value minus its value right after the fixtures.
func (w *recWorld) count(q string, args ...any) int {
	w.t.Helper()
	if _, ok := w.countedQueries()[q]; !ok {
		w.t.Fatalf("count: %q has no fixture baseline; add it to countedQueries", q)
	}
	return w.raw(q, args...) - w.base[countKey(q, args)]
}

func (w *recWorld) renameEvent(batch string) genactivity.Event {
	props, err := genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"}.Build()
	if err != nil {
		w.t.Fatal(err)
	}
	return genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.usr.ID},
		ServerID: w.srv, Properties: props, BatchID: batch}
}

// AC-03 (D2, D49, D53, D59): the catalog check refuses unknown and
// test-only events, foreign subject types, unknown, missing and mistyped
// properties, bounds and U+0000 before any statement runs: the caller's
// transaction stays usable.
// AC: SPEC-0008 AC-03
func TestRecorderRefusals(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	ok := w.renameEvent("")
	cases := map[string]func(ev *genactivity.Event){
		"unknown event": func(ev *genactivity.Event) { ev.Name = "server:nope" },
		"test-only":     func(ev *genactivity.Event) { ev.Name = genactivity.HalvoWebhookTest },
		"wrong subject": func(ev *genactivity.Event) {
			ev.Subjects = []genactivity.Subject{{Type: "backup", ID: ids.New(ids.Backup)}}
		},
		"bad subject id": func(ev *genactivity.Event) { ev.Subjects = []genactivity.Subject{{Type: "server", ID: "srv_x"}} },
		"unknown property": func(ev *genactivity.Event) {
			ev.Properties = map[string]any{"old_name": "a", "new_name": "b", "password": "x"}
		},
		"missing property": func(ev *genactivity.Event) { ev.Properties = map[string]any{"old_name": "a"} },
		"mistyped":         func(ev *genactivity.Event) { ev.Properties = map[string]any{"old_name": 1, "new_name": "b"} },
		// D65: an over-long free-text string is truncated, but invalid
		// UTF-8 and a closed value set still refuse.
		"invalid UTF-8": func(ev *genactivity.Event) {
			ev.Properties = map[string]any{"old_name": strings.Repeat("a", 191) + "\xff", "new_name": "b"}
		},
		"closed value over its bound": func(ev *genactivity.Event) {
			ev.Name = genactivity.ServerPowerStart
			ev.Properties = map[string]any{"command_id": ids.New(ids.Command), "source": "schedule" + strings.Repeat("x", 9)}
		},
		"NUL":       func(ev *genactivity.Event) { ev.Properties = map[string]any{"old_name": "a\x00", "new_name": "b"} },
		"no server": func(ev *genactivity.Event) { ev.ServerID = "" },
		"bad actor": func(ev *genactivity.Event) {
			ev.Actor = genactivity.Actor{Kind: genactivity.UserActor, ID: ids.New(ids.Server)}
		},
		"user agent":    func(ev *genactivity.Event) { ev.UserAgent = "a\nb" },
		"node-reported": func(ev *genactivity.Event) { ev.ReportedByNode = true },
	}
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		for name, mutate := range cases {
			ev := ok
			ev.Properties = map[string]any{"old_name": "a", "new_name": "b"}
			mutate(&ev)
			if err := w.rec.Record(ctx, tx, ev); !errors.Is(err, activity.ErrInvalidEvent) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// The transaction is still usable.
		return w.rec.Record(ctx, tx, ok)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM activity.events`); n != 1 {
		t.Fatalf("%d events", n)
	}
	// The implied server subject of server:* events.
	if n := w.count(`SELECT count(*) FROM activity.event_subjects WHERE subject_type = 'server' AND subject_id = $1`, w.srv); n != 1 {
		t.Fatalf("server subject rows %d", n)
	}
}

// AC-03 (D6): a rolled-back change leaves no event; a committed one has it.
// AC: SPEC-0008 AC-03
func TestRecorderTransactional(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	boom := errors.New("change failed")
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if err := w.rec.Record(ctx, tx, w.renameEvent("")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || w.count(`SELECT count(*) FROM activity.events`)+w.count(`SELECT count(*) FROM activity.event_subjects`) != 0 {
		t.Fatalf("rollback left rows: %v", err)
	}
	if err := w.rec.Record(ctx, nil, w.renameEvent("")); err == nil {
		t.Fatal("Record without the caller's transaction")
	}
}

// AC-03 (D7): related events of one operation share a batch ID; one event
// carries several subjects in their order.
// AC: SPEC-0008 AC-03
func TestRecorderBatchesAndSubjects(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	batch := activity.NewBatchID()
	if len(batch) != 32 || batch == activity.NewBatchID() {
		t.Fatalf("batch ID %q", batch)
	}
	subjects := []genactivity.Subject{{Type: "allocation", ID: ids.New(ids.Alloc)}, {Type: "allocation", ID: ids.New(ids.Alloc)}}
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		for _, s := range subjects {
			props, _ := genactivity.ServerAllocationDeleteProperties{Ip: "192.0.2.1", Port: 25565}.Build()
			ev := genactivity.Event{Name: genactivity.ServerAllocationDelete, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.usr.ID},
				ServerID: w.srv, Subjects: []genactivity.Subject{s}, Properties: props, BatchID: batch}
			if err := w.rec.Record(ctx, tx, ev); err != nil {
				return err
			}
		}
		props, _ := genactivity.AdminServerDetailsProperties{Changed: []string{"name"}}.Build()
		return w.rec.Record(ctx, tx, genactivity.Event{Name: genactivity.AdminServerDetails, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.usr.ID},
			Subjects: []genactivity.Subject{{Type: "server", ID: w.srv}}, Properties: props, BatchID: batch})
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM activity.events WHERE batch_id = $1`, batch); n != 3 {
		t.Fatalf("%d events in the batch", n)
	}
	var order string
	if err := w.p.Pool.QueryRow(ctx, `SELECT string_agg(s.subject_type, ',' ORDER BY s.event_id, s.position) FROM activity.event_subjects s
		JOIN activity.events e ON e.id = s.event_id AND e.occurred_at = s.occurred_at WHERE e.batch_id = $1`, batch).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if order != "server,allocation,server,allocation,server" {
		t.Fatalf("subject order %s", order)
	}
}

// AC-03 (D57): outbox writers run in the event's transaction after the
// insert; WithoutMail suppresses only the mail writer; a writer error fails
// the change; a rollback removes the outbox rows with the event.
// AC: SPEC-0008 AC-03
func TestRecorderOutbox(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	outbox := &mail.Outbox{Clock: w.p.Clock, Master: w.p.App.Mail.Master}
	var webhookCalls int
	var fail bool
	if err := w.rec.RegisterOutbox(activity.OutboxMail, activity.OutboxFunc(func(ctx context.Context, tx pgx.Tx, ev activity.Recorded) error {
		if ev.ID < 1 || ev.Definition.Name != ev.Event.Name {
			return errors.New("incomplete Recorded")
		}
		_, err := outbox.Enqueue(ctx, tx, mail.Message{Template: "subuser_added", RecipientUserID: w.usr.ID, RecipientAddress: w.usr.Email, EventID: ev.ID, CauseServerID: ev.Event.ServerID})
		return err
	})); err != nil {
		t.Fatal(err)
	}
	if err := w.rec.RegisterOutbox(activity.OutboxWebhooks, activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error {
		webhookCalls++
		if fail {
			return errors.New("fan-out failed")
		}
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := w.rec.RegisterOutbox(activity.OutboxMail, activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error { return nil })); err == nil {
		t.Fatal("a kind registered twice")
	}
	record := func(opts ...genactivity.RecordOption) error {
		return db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.rec.Record(ctx, tx, w.renameEvent(""), opts...) })
	}
	if err := record(); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM mail.outbox o JOIN activity.events e ON e.id = o.event_id WHERE o.cause_server_id = $1`, w.srv); n != 1 || webhookCalls != 1 {
		t.Fatalf("outbox rows %d, webhook calls %d", n, webhookCalls)
	}
	if err := record(genactivity.WithoutMail()); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM mail.outbox`); n != 1 || webhookCalls != 2 {
		t.Fatalf("WithoutMail: outbox rows %d, webhook calls %d", n, webhookCalls)
	}
	fail = true
	if err := record(); err == nil {
		t.Fatal("a failing outbox writer did not fail the change")
	}
	if n := w.count(`SELECT count(*) FROM mail.outbox`); n != 1 || w.count(`SELECT count(*) FROM activity.events`) != 2 {
		t.Fatal("a failed change left outbox rows or its event")
	}
}

// AC-19 (D53): canonical properties of exactly 12 288 bytes are accepted
// by the Recorder, 12 289 refused (contracts/activity-fixtures.yaml).
// AC: SPEC-0008 AC-19
func TestRecorderPropertyBudget(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/activity-fixtures.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file fixtureFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	w := newRecWorld(t)
	ctx := context.Background()
	seen := 0
	for _, f := range file.Fixtures {
		if f.Name != "properties-12288" && f.Name != "properties-12289" {
			continue
		}
		seen++
		var props map[string]any
		if err := json.Unmarshal(f.Properties, &props); err != nil {
			t.Fatal(err)
		}
		props["file_count"] = int64(20)
		ev := genactivity.Event{Name: genactivity.ServerSftpWrite, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.usr.ID}, ServerID: w.srv, Properties: props}
		err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.rec.Record(ctx, tx, ev) })
		if f.Valid != (err == nil) {
			t.Fatalf("%s (%d bytes): %v", f.Name, f.CanonicalBytes, err)
		}
	}
	if seen != 2 {
		t.Fatal("boundary fixtures missing")
	}
}

// The request's User-Agent is bounded for the event, never a reason to
// fail the recorded change.
func TestUserAgent(t *testing.T) {
	long := strings.Repeat("é", 200)
	for in, want := range map[string]string{
		"curl/8":  "curl/8",
		"a\nb":    "",
		"\xff":    "",
		long:      strings.Repeat("é", 127),
		"tab\tok": "tab\tok",
	} {
		if got := activity.UserAgent(in); got != want {
			t.Errorf("UserAgent(%.20q) = %.20q", in, got)
		}
	}
}

// F9 (D57): the Recorder's own savepoint removes the event and its outbox
// rows on any failure, even when a careless caller ignores the error and
// commits.
func TestRecorderFailureLeavesNothingBehind(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	outbox := &mail.Outbox{Clock: w.p.Clock}
	if err := w.rec.RegisterOutbox(activity.OutboxMail, activity.OutboxFunc(func(ctx context.Context, tx pgx.Tx, ev activity.Recorded) error {
		_, err := outbox.Enqueue(ctx, tx, mail.Message{Template: "test", RecipientAddress: w.usr.Email, EventID: ev.ID})
		return err
	})); err != nil {
		t.Fatal(err)
	}
	if err := w.rec.RegisterOutbox(activity.OutboxWebhooks, activity.OutboxFunc(func(context.Context, pgx.Tx, activity.Recorded) error {
		return errors.New("fan-out failed")
	})); err != nil {
		t.Fatal(err)
	}
	err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		if err := w.rec.Record(ctx, tx, w.renameEvent("")); err == nil {
			return errors.New("no error")
		}
		return nil // the caller ignores the error and commits
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM activity.events`) + w.count(`SELECT count(*) FROM mail.outbox`); n != 0 {
		t.Fatalf("%d rows left by a failed Record", n)
	}
}

// SPEC-0008 D65: a free-text string over its byte bound (a valid
// multibyte name within the API's code point bound) is truncated at the
// last complete code point within the bound instead of refusing the event;
// the caller's map is not modified.
func TestRecorderTruncatesStringProperties(t *testing.T) {
	w := newRecWorld(t)
	ctx := context.Background()
	for _, tc := range []struct{ name, in, want string }{
		{"two-byte", strings.Repeat("ä", 150), strings.Repeat("ä", 95)},             // 300 bytes -> 190
		{"three-byte", strings.Repeat("名", 64), strings.Repeat("名", 63)},            // 192 bytes -> 189
		{"four-byte", "a" + strings.Repeat("😀", 60), "a" + strings.Repeat("😀", 47)}, // 241 bytes -> 189
		{"at the bound", strings.Repeat("a", 191), strings.Repeat("a", 191)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := w.renameEvent("")
			ev.Properties = map[string]any{"old_name": tc.in, "new_name": "b"}
			if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error { return w.rec.Record(ctx, tx, ev) }); err != nil {
				t.Fatal(err)
			}
			if ev.Properties["old_name"] != tc.in {
				t.Fatal("the caller's properties were modified")
			}
			var got string
			if err := w.p.Pool.QueryRow(ctx, `SELECT properties->>'old_name' FROM activity.events WHERE event = 'server:settings.rename' ORDER BY id DESC LIMIT 1`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want || !utf8.ValidString(got) || len(got) > 191 {
				t.Fatalf("stored %q (%d bytes), want %q", got, len(got), tc.want)
			}
		})
	}
	if got := activity.Truncate("aä", 2); got != "a" {
		t.Fatalf("Truncate cut inside a code point: %q", got)
	}
}
