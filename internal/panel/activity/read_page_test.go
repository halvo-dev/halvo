package activity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// pages reads a list page by page and returns it with its total and marks.
func pages[E any](t *testing.T, q activity.PageQuery, read func(activity.PageQuery) (activity.Page[E], error)) (list []E, own []bool) {
	t.Helper()
	for q.Skip = 0; ; q.Skip += q.Limit {
		p, err := read(q)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Data) != len(p.Own) || len(p.Data) != max(min(q.Limit, p.Total-q.Skip), 0) {
			t.Fatalf("after %d of %d: %d events, %d marks", q.Skip, p.Total, len(p.Data), len(p.Own))
		}
		if len(p.Data) == 0 {
			if len(list) != p.Total {
				t.Fatalf("%d events, total %d", len(list), p.Total)
			}
			return list, own
		}
		list, own = append(list, p.Data...), append(own, p.Own...)
	}
}

func (w *visWorld) activity() *activity.Reader {
	return &activity.Reader{Pool: w.p.Pool, Authz: w.p.App.Authz, Setting: func(ctx context.Context, k gensettings.Key) (bool, error) {
		return w.p.App.Settings.Bool(ctx, nil, k)
	}}
}

func sameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	g, err1 := json.Marshal(got)
	w, err2 := json.Marshal(want)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if string(g) != string(w) {
		t.Errorf("%s:\n%s\nwant\n%s", what, g, w)
	}
}

// TASK-0530: the numbered lists have the events of the native lists with the
// same projection, in both orders, for every kind of subject.
func TestNumberedPagesAreTheNativeLists(t *testing.T) {
	w := newVisWorld(t)
	ctx, reader := context.Background(), w.activity()
	keyID := ids.New(ids.Key)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO auth.api_keys (id, user_id, kind, prefix, key_sha256, description, created_at)
		VALUES ($1, $2, 'account', 'abcdefgh', sha256('k'::bytea), 'k', now())`, keyID, w.owner.ID); err != nil {
		t.Fatal(err)
	}
	key := func(id string) genactivity.Actor { return genactivity.Actor{Kind: genactivity.APIKeyActor, ID: id} }
	rename := props(t, genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"})
	at := w.p.Clock.Now().Add(time.Minute)
	w.record(
		genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: key(keyID), ServerID: w.srv, Properties: rename},
		genactivity.Event{Name: genactivity.ServerSettingsRename, Actor: key(ids.New(ids.Key)), ServerID: w.srv, Properties: rename},
		// Three events of the same time.
		genactivity.Event{OccurredAt: at, Name: genactivity.ServerSettingsRename, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID}, ServerID: w.srv, Properties: rename},
		genactivity.Event{OccurredAt: at, Name: genactivity.ServerSettingsRename, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.member.ID}, ServerID: w.srv, Properties: rename},
		genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordReset, Actor: genactivity.Actor{Kind: genactivity.SystemActor},
			Subjects: []genactivity.Subject{{Type: "user", ID: w.owner.ID}}, Properties: map[string]any{}},
		genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordChange, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID},
			Subjects: []genactivity.Subject{{Type: "user", ID: w.owner.ID}}, Properties: map[string]any{}},
		// Of a time when the owner was an admin. The world has one of the root admin.
		genactivity.Event{Name: genactivity.AdminServerSuspend, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID},
			Subjects: []genactivity.Subject{{Type: "server", ID: w.srv}}, Properties: map[string]any{}},
	)
	all, limit := genactivity.All(), int64(100)
	for name, subj := range map[string]authz.Subject{
		"root": {UserID: w.root.ID, RootAdmin: true}, "owner": {UserID: w.owner.ID}, "reader": {UserID: w.reader.ID},
		"key of the owner": authz.NewKeySubject(w.owner.ID, keyID, authz.AccountKey, nil, false),
	} {
		server, err := reader.Server(ctx, subj, w.srv, activity.Query{Limit: &limit})
		if err != nil {
			t.Fatal(err)
		}
		account, err := reader.Account(ctx, subj, activity.AccountQuery{Query: activity.Query{Limit: &limit}})
		if err != nil {
			t.Fatal(err)
		}
		if len(server.Data) < 5 {
			t.Fatalf("%s: only %d server events", name, len(server.Data))
		}
		for _, size := range []int{1, 2, 3, 50} {
			for _, oldest := range []bool{false, true} {
				q := activity.PageQuery{Events: all, OldestFirst: oldest, Limit: size, MaxTotal: 100}
				events, _ := pages(t, q, func(q activity.PageQuery) (activity.Page[openapi.ServerActivityEvent], error) {
					return reader.ServerPage(ctx, subj, w.srv, q)
				})
				mine, _ := pages(t, q, func(q activity.PageQuery) (activity.Page[openapi.ActivityEvent], error) {
					return reader.AccountPage(ctx, subj, q)
				})
				if oldest {
					slices.Reverse(events)
					slices.Reverse(mine)
				}
				sameJSON(t, name+" server", events, server.Data)
				sameJSON(t, name+" account", append([]openapi.ActivityEvent{}, mine...), account.Data)
			}
		}
	}

	// What somebody did as an admin is in the list of their account only while
	// they may read the audit log, and a key needs the scope for it as well.
	admin := activity.PageQuery{Events: []genactivity.Name{genactivity.AdminServerSuspend}, Limit: 10, MaxTotal: 100}
	for name, c := range map[string]struct {
		subj authz.Subject
		want int
	}{
		"root": {authz.Subject{UserID: w.root.ID, RootAdmin: true}, 1}, "former admin": {authz.Subject{UserID: w.owner.ID}, 0},
		"key of the root without the scope": {authz.NewKeySubject(w.root.ID, ids.New(ids.Key), authz.AccountKey, []string{"server.details.read"}, true), 0},
	} {
		if p, err := reader.AccountPage(ctx, c.subj, admin); err != nil || p.Total != c.want || len(p.Data) != c.want {
			t.Errorf("%s: %d of %d admin events, %v, want %d", name, len(p.Data), p.Total, err, c.want)
		}
	}

	// The marks: the user and their own key, not the key of another user.
	q := activity.PageQuery{Events: []genactivity.Name{genactivity.ServerSettingsRename}, OldestFirst: true, Limit: 10, MaxTotal: 100}
	for name, c := range map[string]struct {
		user string
		want []bool
	}{"owner": {w.owner.ID, []bool{true, true, false, true, false}}, "reader": {w.reader.ID, make([]bool, 5)}} {
		_, own := pages(t, q, func(q activity.PageQuery) (activity.Page[openapi.ServerActivityEvent], error) {
			return reader.ServerPage(ctx, authz.Subject{UserID: c.user}, w.srv, q)
		})
		if !slices.Equal(own, c.want) {
			t.Errorf("%s: own events %v, want %v", name, own, c.want)
		}
	}
}

// TASK-0530: the list has only the events asked for, a list that is too long
// has no page, and the access is that of the native list.
func TestNumberedPageBounds(t *testing.T) {
	w := newVisWorld(t)
	ctx, reader := context.Background(), w.activity()
	owner := authz.Subject{UserID: w.owner.ID}
	read := func(subj authz.Subject, q activity.PageQuery) (activity.Page[openapi.ServerActivityEvent], error) {
		return reader.ServerPage(ctx, subj, w.srv, q)
	}
	two := []genactivity.Name{genactivity.ServerSettingsRename, genactivity.ServerSubuserCreate}
	for name, c := range map[string]struct {
		q            activity.PageQuery
		total, count int
	}{
		"two events":      {activity.PageQuery{Events: two, Limit: 10, MaxTotal: 100}, 2, 2},
		"one event":       {activity.PageQuery{Events: two[:1], Limit: 10, MaxTotal: 100}, 1, 1},
		"no event":        {activity.PageQuery{Limit: 10, MaxTotal: 100}, 0, 0},
		"as many as may":  {activity.PageQuery{Events: two, Limit: 10, MaxTotal: 2}, 2, 2},
		"too many":        {activity.PageQuery{Events: two, Limit: 10, MaxTotal: 1}, 2, 0},
		"beyond the end":  {activity.PageQuery{Events: two, Skip: 2, Limit: 10, MaxTotal: 100}, 2, 0},
		"far beyond, old": {activity.PageQuery{Events: two, OldestFirst: true, Skip: 1 << 40, Limit: 10, MaxTotal: 100}, 2, 0},
	} {
		if p, err := read(owner, c.q); err != nil || p.Total != c.total || len(p.Data) != c.count {
			t.Errorf("%s: %d of %d events, %v", name, len(p.Data), p.Total, err)
		}
	}
	for _, q := range []activity.PageQuery{{Limit: 0, MaxTotal: 1}, {Skip: -1, Limit: 1, MaxTotal: 1}, {Limit: 1}} {
		if _, err := read(owner, q); err == nil {
			t.Errorf("%+v is accepted", q)
		}
		if _, err := reader.AccountPage(ctx, owner, q); err == nil {
			t.Errorf("%+v is accepted for the account", q)
		}
	}
	q := activity.PageQuery{Events: two, Limit: 10, MaxTotal: 100}
	refused := func(what string, subj authz.Subject, code apierrors.Code) {
		t.Helper()
		if p, err := read(subj, q); problem.CodeOf(err) != code || p.Data != nil || p.Total != 0 {
			t.Errorf("%s: %+v, %v, want %s", what, p, err, code)
		}
	}
	refused("member without the permission", authz.Subject{UserID: w.member.ID}, apierrors.Forbidden)
	refused("stranger", authz.Subject{UserID: w.stranger.ID}, apierrors.NotFound)
	refused("key without the scope", authz.NewKeySubject(w.owner.ID, ids.New(ids.Key), authz.AccountKey, []string{"server.details.read"}, false), apierrors.Forbidden)
	if _, err := reader.AccountPage(ctx, authz.Subject{}, q); problem.CodeOf(err) != apierrors.Unauthorized {
		t.Errorf("nobody has an account: %v", err)
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, w.srv); err != nil {
		t.Fatal(err)
	}
	refused("owner of a suspended server", owner, apierrors.ServerSuspended)
	w.get(w.ownerCk, "/api/client/servers/"+w.srv+"/activity", http.StatusConflict)
}
