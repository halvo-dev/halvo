// Package activitytest asserts recorded activity events in panel tests
// (SPEC-0008 D6). It reads activity.events and activity.event_subjects of a
// test database directly, so it observes exactly what the Recorder stored
// in the committed change transaction, and checks every match against the
// catalog again.
//
// internal/panel/activity/coverage_test.go requires every catalog event to
// appear in an AssertRecorded call under the module its emitted_by names.
// The package imports only gen/activity and pgx, so any panel package's
// tests can use it without an import cycle. The daemon cannot import it
// (import boundary): daemon events are asserted directly in the daemon's
// own tests (TASK-0073), which the coverage check accepts for
// emitted_by: daemon.
package activitytest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
)

// Querier is the read access the helpers need (a pool or a transaction).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Subject is one stored subject in its recorded order.
type Subject struct {
	Type string
	ID   string
}

// Event is one stored event.
type Event struct {
	ID             int64
	OccurredAt     time.Time
	Name           genactivity.Name
	Scope          string
	ActorKind      string
	ActorID        string
	ActorIsAdmin   bool
	IP             string
	UserAgent      string
	BatchID        string
	ServerID       string
	ReportedByNode bool
	Subjects       []Subject
	// Properties are decoded with json.Number for numbers.
	Properties map[string]any
	// Raw is the stored properties document.
	Raw string
}

// Subject returns the ID of the first subject of type typ ("" if none).
func (e Event) Subject(typ string) string {
	for _, s := range e.Subjects {
		if s.Type == typ {
			return s.ID
		}
	}
	return ""
}

// String renders the event for failure messages.
func (e Event) String() string {
	return fmt.Sprintf("%s#%d actor=%s:%s admin=%v server=%s subjects=%v props=%s ip=%s batch=%s",
		e.Name, e.ID, e.ActorKind, e.ActorID, e.ActorIsAdmin, e.ServerID, e.Subjects, e.Raw, e.IP, e.BatchID)
}

// Want is one condition a matching event must meet.
type Want struct {
	desc  string
	match func(Event) bool
}

// Server requires the event's server_id.
func Server(id string) Want {
	return Want{"server=" + id, func(e Event) bool { return e.ServerID == id }}
}

// HasSubject requires a subject of type typ with id.
func HasSubject(typ, id string) Want {
	return Want{"subject " + typ + "=" + id, func(e Event) bool {
		for _, s := range e.Subjects {
			if s.Type == typ && s.ID == id {
				return true
			}
		}
		return false
	}}
}

// Actor requires the actor kind and ID ("" = no actor ID).
func Actor(kind genactivity.ActorKind, id string) Want {
	return Want{"actor " + string(kind) + ":" + id, func(e Event) bool { return e.ActorKind == string(kind) && e.ActorID == id }}
}

// Admin requires actor_is_admin.
func Admin(admin bool) Want {
	return Want{fmt.Sprintf("admin=%v", admin), func(e Event) bool { return e.ActorIsAdmin == admin }}
}

// IP requires the stored IP (its text form, "" = none).
func IP(ip string) Want {
	return Want{"ip=" + ip, func(e Event) bool { return e.IP == ip }}
}

// Batch requires the batch ID.
func Batch(id string) Want {
	return Want{"batch=" + id, func(e Event) bool { return e.BatchID == id }}
}

// Prop requires property key to equal v (compared as JSON).
func Prop(key string, v any) Want {
	want, err := json.Marshal(v)
	return Want{fmt.Sprintf("%s=%s", key, want), func(e Event) bool {
		got, ok := e.Properties[key]
		if !ok || err != nil {
			return false
		}
		raw, err := json.Marshal(got)
		return err == nil && bytes.Equal(raw, want)
	}}
}

// Props requires exactly these properties (compared as JSON).
func Props(want map[string]any) Want {
	raw, err := json.Marshal(want)
	return Want{"props=" + string(raw), func(e Event) bool {
		if err != nil || len(e.Properties) != len(want) {
			return false
		}
		got, err := json.Marshal(e.Properties)
		return err == nil && bytes.Equal(got, raw)
	}}
}

// After requires an event ID greater than id (events of a later step).
func After(id int64) Want {
	return Want{fmt.Sprintf("id>%d", id), func(e Event) bool { return e.ID > id }}
}

// Events returns every stored event named name (all events for ""), in
// recording order.
func Events(t testing.TB, q Querier, name genactivity.Name) []Event {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		SELECT e.id, e.occurred_at, e.event, e.scope, e.actor_kind, coalesce(e.actor_id, ''), e.actor_is_admin,
		       coalesce(host(e.ip), ''), coalesce(e.user_agent, ''), coalesce(e.batch_id, ''), coalesce(e.server_id, ''),
		       e.reported_by_node, e.properties::text,
		       coalesce((SELECT array_agg(s.subject_type ORDER BY s.position) FROM activity.event_subjects s
		                 WHERE s.event_id = e.id AND s.occurred_at = e.occurred_at), '{}'),
		       coalesce((SELECT array_agg(s.subject_id ORDER BY s.position) FROM activity.event_subjects s
		                 WHERE s.event_id = e.id AND s.occurred_at = e.occurred_at), '{}')
		FROM activity.events e WHERE $1 = '' OR e.event = $1 ORDER BY e.id`, string(name))
	if err != nil {
		t.Fatalf("activitytest: query: %v", err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var types, ids []string
		if err := rows.Scan(&e.ID, &e.OccurredAt, &e.Name, &e.Scope, &e.ActorKind, &e.ActorID, &e.ActorIsAdmin,
			&e.IP, &e.UserAgent, &e.BatchID, &e.ServerID, &e.ReportedByNode, &e.Raw, &types, &ids); err != nil {
			t.Fatalf("activitytest: scan: %v", err)
		}
		for i := range types {
			e.Subjects = append(e.Subjects, Subject{Type: types[i], ID: ids[i]})
		}
		dec := json.NewDecoder(strings.NewReader(e.Raw))
		dec.UseNumber()
		if err := dec.Decode(&e.Properties); err != nil {
			t.Fatalf("activitytest: properties of %d: %v", e.ID, err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("activitytest: rows: %v", err)
	}
	return out
}

func matching(list []Event, want []Want) []Event {
	var out []Event
	for _, e := range list {
		ok := true
		for _, w := range want {
			if !w.match(e) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, e)
		}
	}
	return out
}

func describe(want []Want) string {
	parts := make([]string, len(want))
	for i, w := range want {
		parts[i] = w.desc
	}
	return strings.Join(parts, ", ")
}

// AssertRecorded fails t unless at least one stored event named name meets
// every want, and returns the matching events. Each match is checked
// against the catalog again: its scope, its subject types and its exact
// property keys and types (D2, D53).
func AssertRecorded(t testing.TB, q Querier, name genactivity.Name, want ...Want) []Event {
	t.Helper()
	d, ok := genactivity.Describe(name)
	if !ok || d.TestOnly {
		t.Fatalf("activitytest: %s is not a recordable catalog event", name)
	}
	all := Events(t, q, name)
	got := matching(all, want)
	if len(got) == 0 {
		var b strings.Builder
		for _, e := range all {
			b.WriteString("\n  ")
			b.WriteString(e.String())
		}
		t.Fatalf("activitytest: no %s event with %s; recorded:%s", name, describe(want), b.String())
	}
	for _, e := range got {
		if e.Scope != d.Scope {
			t.Fatalf("activitytest: %s stored with scope %s", e, e.Scope)
		}
		for _, s := range e.Subjects {
			if s.Type == "server" && d.Scope == "server" {
				continue
			}
			found := false
			for _, typ := range d.Subjects {
				found = found || typ == s.Type
			}
			if !found {
				t.Fatalf("activitytest: %s has a subject type outside the catalog", e)
			}
		}
		if err := genactivity.ValidateProperties(name, e.Properties); err != nil {
			t.Fatalf("activitytest: %s fails the catalog: %v", e, err)
		}
	}
	return got
}

// AssertOne is AssertRecorded with exactly one matching event.
func AssertOne(t testing.TB, q Querier, name genactivity.Name, want ...Want) Event {
	t.Helper()
	got := AssertRecorded(t, q, name, want...)
	if len(got) != 1 {
		t.Fatalf("activitytest: %d %s events with %s, want 1", len(got), name, describe(want))
	}
	return got[0]
}

// AssertNotRecorded fails t if a stored event named name meets every want.
func AssertNotRecorded(t testing.TB, q Querier, name genactivity.Name, want ...Want) {
	t.Helper()
	if got := matching(Events(t, q, name), want); len(got) > 0 {
		t.Fatalf("activitytest: unexpected %s", got[0])
	}
}

// Count returns the number of stored events named name meeting every want.
func Count(t testing.TB, q Querier, name genactivity.Name, want ...Want) int {
	t.Helper()
	return len(matching(Events(t, q, name), want))
}

// LastID returns the highest stored event ID (0 if none), for After.
func LastID(t testing.TB, q Querier) int64 {
	t.Helper()
	rows, err := q.Query(context.Background(), `SELECT coalesce(max(id), 0) FROM activity.events`)
	if err != nil {
		t.Fatalf("activitytest: last id: %v", err)
	}
	id, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("activitytest: last id: %v", err)
	}
	return id
}
