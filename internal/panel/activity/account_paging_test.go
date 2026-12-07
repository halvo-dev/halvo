package activity_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// TASK-0068 R4 (D4): the account list merges two index branches (events
// the user performed, account events about the user) with a UNION; paging
// through it with a small limit returns every visible event exactly once,
// in (occurred_at, id) order, also across ties of occurred_at, events in
// both branches and hidden events between the pages.
func TestAccountActivityPaging(t *testing.T) {
	w := newVisWorld(t)
	ctx := context.Background()
	me := genactivity.Actor{Kind: genactivity.UserActor, ID: w.member.ID}
	system := genactivity.Actor{Kind: genactivity.SystemActor}
	aboutMe := []genactivity.Subject{{Type: "user", ID: w.member.ID}}
	aboutOther := []genactivity.Subject{{Type: "user", ID: w.reader.ID}}
	base := w.p.Clock.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	var evs []genactivity.Event
	for i := range 7 {
		// Three events share each timestamp: one per branch and one in
		// both, so the page boundaries fall inside ties.
		at := base.Add(time.Duration(i) * time.Second)
		evs = append(evs,
			genactivity.Event{OccurredAt: at, Name: genactivity.ServerSettingsRename, Actor: me, ServerID: w.srv,
				Properties: props(t, genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"})},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordReset, Actor: system, Subjects: aboutMe, Properties: map[string]any{}},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordChange, Actor: me, Subjects: aboutMe, Properties: map[string]any{}},
			// Never shown to the member: a failed login about them, an
			// account event about someone else.
			genactivity.Event{OccurredAt: at, Name: genactivity.AuthLoginFailed, Actor: system, Subjects: aboutMe,
				Properties: props(t, genactivity.AuthLoginFailedProperties{Reason: "bad_password"})},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordReset, Actor: system, Subjects: aboutOther, Properties: map[string]any{}},
		)
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		for _, ev := range evs {
			if err := w.p.App.Recorder.Record(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The expected list, straight from the tables.
	rows, err := w.p.Pool.Query(ctx, `SELECT e.id FROM activity.events e
		WHERE e.event <> 'auth:login.failed' AND (
			(e.actor_kind = 'user' AND e.actor_id = $1 AND e.scope <> 'admin')
			OR (e.scope = 'account' AND EXISTS (SELECT 1 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id AND s.subject_type = 'user' AND s.subject_id = $1)))
		ORDER BY e.occurred_at DESC, e.id DESC`, w.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if len(want) < 21 {
		t.Fatalf("only %d visible events seeded", len(want))
	}
	for _, limit := range []string{"1", "2", "5"} {
		var got []int64
		cursor := ""
		for page := 0; ; page++ {
			if page > len(want)+1 {
				t.Fatalf("limit %s: paging does not end", limit)
			}
			q := url.Values{"limit": {limit}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			l, _ := w.get(w.memberCk, "/api/client/account/activity?"+q.Encode(), http.StatusOK)
			for _, e := range l.Data {
				got = append(got, e.ID)
			}
			if l.NextCursor == nil {
				break
			}
			cursor = *l.NextCursor
		}
		if !slices.Equal(got, want) {
			t.Fatalf("limit %s: paged %v, want %v", limit, got, want)
		}
	}
}
