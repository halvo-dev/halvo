package activity_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func summary(t *testing.T, p *paneltest.Panel, cookie string, since time.Time, headers map[string]string) openapi.ActivitySummary {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/activity/summary?since=" + url.QueryEscape(since.Format(time.RFC3339Nano)), Cookie: cookie, Headers: headers})
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("summary %d %s", res.Status, res.Body)
	}
	var out openapi.ActivitySummary
	res.JSON(t, &out)
	return out
}

func summaryKey(t *testing.T, p *paneltest.Panel, u paneltest.User, scopes []string) (string, string) {
	t.Helper()
	body := map[string]any{"description": "summary"}
	if scopes != nil {
		body["scopes"] = scopes
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: p.SudoLogin(u), Body: body})
	if res.Status != http.StatusCreated {
		t.Fatalf("key %d %s", res.Status, res.Body)
	}
	var out struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	res.JSON(t, &out)
	return out.ID, out.Key
}

// Task: TASK-0454 AC-03
func TestAttackActivitySummaryVisibility(t *testing.T) {
	w := newVisWorld(t)
	since := w.p.Clock.Now().Add(-time.Hour)
	for _, ck := range []string{w.rootCk, w.strangerCk, w.memberCk} {
		if got := summary(t, w.p, ck, since, nil); len(got.Events) != 0 {
			t.Fatalf("ungranted events %+v", got)
		}
	}
	// A real node-scoped admin grant adds no client activity visibility.
	name, keys, nodes := "summary-node-reader", []string{string(permissions.AdminServersRead)}, authz.OnNodes(w.nodeID)
	root := authz.Subject{UserID: w.root.ID, RootAdmin: true}
	role, err := w.p.App.Roles.Create(context.Background(), root, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &nodes})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), root, w.stranger.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Authz.Check(context.Background(), authz.Subject{UserID: w.stranger.ID}, permissions.AdminServersRead, authz.AdminNode(w.nodeID)); err != nil {
		t.Fatalf("node-scoped admin grant missing: %v", err)
	}
	if got := summary(t, w.p, w.p.Login(w.stranger), since, nil); len(got.Events) != 0 {
		t.Fatalf("node-scoped admin rights added client events %+v", got)
	}
	got := summary(t, w.p, w.readerCk, since, nil)
	if len(got.Events) != 2 || got.Events[0].Event != "server:settings.rename" || got.Events[1].Event != "server:subuser.create" {
		t.Fatalf("member events %+v", got)
	}
	if got := summary(t, w.p, w.ownerCk, since, nil); len(got.Events) != 0 {
		t.Fatalf("own/admin actions counted %+v", got)
	}
	_, restricted := summaryKey(t, w.p, w.reader, []string{"server.details.read"})
	if got := summary(t, w.p, "", since, map[string]string{"Authorization": "Bearer " + restricted}); len(got.Events) != 0 {
		t.Fatalf("key scope widened %+v", got)
	}
	_, allowed := summaryKey(t, w.p, w.reader, []string{"server.activity.read"})
	if got := summary(t, w.p, "", since, map[string]string{"Authorization": "Bearer " + allowed}); len(got.Events) != 2 {
		t.Fatalf("allowed key %+v", got)
	}
	_, memberKey := summaryKey(t, w.p, w.member, []string{"server.activity.read"})
	if got := summary(t, w.p, "", since, map[string]string{"Authorization": "Bearer " + memberKey}); len(got.Events) != 0 {
		t.Fatalf("key widened user grants %+v", got)
	}
	keyID, own := summaryKey(t, w.p, w.owner, nil)
	w.record(genactivity.Event{Name: genactivity.ServerSettingsRename, ServerID: w.srv, Actor: genactivity.Actor{Kind: genactivity.APIKeyActor, ID: keyID}, Properties: map[string]any{"old_name": "a", "new_name": "b"}})
	if got := summary(t, w.p, "", since, map[string]string{"Authorization": "Bearer " + own}); len(got.Events) != 0 {
		t.Fatalf("own key action counted %+v", got)
	}
	ctx := context.Background()
	if _, err := w.p.Pool.Exec(ctx, "UPDATE authz.subusers SET permissions='{server.details.read}' WHERE id=$1", w.readerSub); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, w.p, "", since, map[string]string{"Authorization": "Bearer " + allowed}); len(got.Events) != 0 {
		t.Fatalf("revoked grant cached %+v", got)
	}
	w.record(genactivity.Event{Name: genactivity.ServerSettingsRename, ServerID: w.srv, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Properties: map[string]any{"old_name": "a", "new_name": "b"}})
	if got := summary(t, w.p, w.ownerCk, since, nil); len(got.Events) != 1 || got.Events[0].Count != 1 {
		t.Fatalf("system event absent %+v", got)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE servers.servers SET suspended_at=$2 WHERE id=$1", w.srv, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, w.p, w.ownerCk, since, nil); len(got.Events) != 0 {
		t.Fatalf("suspended events %+v", got)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE servers.servers SET suspended_at=NULL, deletion_state='pending' WHERE id=$1", w.srv); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, w.p, w.ownerCk, since, nil); len(got.Events) != 0 {
		t.Fatalf("deleting events %+v", got)
	}
}

// Task: TASK-0454 AC-03
func TestAttackActivitySummaryRootKeySuspended(t *testing.T) {
	w := newVisWorld(t)
	server, _ := w.p.CreateServer(w.rootCk, w.nodeID, w.root.ID)
	since := w.p.Clock.Now()
	w.record(genactivity.Event{Name: genactivity.ServerSettingsRename, ServerID: server,
		Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Properties: map[string]any{"old_name": "a", "new_name": "b"}})
	_, key := summaryKey(t, w.p, w.root, []string{"server.activity.read", "server.details.read"})
	headers := map[string]string{"Authorization": "Bearer " + key}
	if got := summary(t, w.p, "", since, headers); len(got.Events) != 1 || got.Events[0].Count != 1 {
		t.Fatalf("root-owned active server missing from key summary %+v", got)
	}
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET suspended_at=$2 WHERE id=$1", server, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, w.p, w.rootCk, since, nil); len(got.Events) != 1 || got.Events[0].Count != 1 {
		t.Fatalf("root session lost suspended-server activity %+v", got)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + server + "/activity", Headers: headers})
	if res.Status != http.StatusConflict || res.Code() != "server_suspended" {
		t.Fatalf("key server activity %d %s", res.Status, res.Body)
	}
	if got := summary(t, w.p, "", since, headers); len(got.Events) != 0 {
		t.Fatalf("root account key gained suspended-server activity %+v", got)
	}
}

// Task: TASK-0454 AC-03
func TestActivitySummaryTimeBounds(t *testing.T) {
	w := newVisWorld(t)
	now := w.p.Clock.Now()
	got := summary(t, w.p, w.readerCk, now.Add(-365*24*time.Hour), nil)
	if !got.Since.Equal(now.Add(-31*24*time.Hour)) || !got.Until.Equal(now) || got.Truncated {
		t.Fatalf("bounds %+v", got)
	}
	for _, suffix := range []string{"", "?since=invalid", "?since=" + url.QueryEscape(now.Add(time.Microsecond).Format(time.RFC3339Nano))} {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/activity/summary" + suffix, Cookie: w.readerCk})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%q: %d %s", suffix, res.Status, res.Body)
		}
	}
	got = summary(t, w.p, w.readerCk, now, nil)
	if len(got.Events) != 0 || got.Events == nil {
		t.Fatalf("empty %+v", got)
	}
	// Events at since are excluded; an event one microsecond later is included.
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties)
	 VALUES ($1,'server:settings.rename','server','system',$2,'{}'), ($1::timestamptz+interval '1 microsecond','server:settings.rename','server','system',$2,'{}')`, now, w.srv); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(time.Microsecond)
	got = summary(t, w.p, w.readerCk, now, nil)
	if len(got.Events) != 1 || got.Events[0].Count != 1 {
		t.Fatalf("exclusive since %+v", got)
	}
}

// Task: TASK-0454 AC-03
func TestActivitySummaryNewestCapTopServersAndIndex(t *testing.T) {
	w := newVisWorld(t)
	ctx := context.Background()
	servers := []string{w.srv}
	for range 3 {
		srv, _ := w.p.CreateServer(w.rootCk, w.nodeID, w.owner.ID)
		servers = append(servers, srv)
	}
	now := w.p.Clock.Now()
	// A distinct old event must disappear when more than 10,000 newer ones
	// match. Other tenants' newer rows cannot consume the caller's cap.
	foreign, _ := w.p.CreateServer(w.rootCk, w.nodeID, w.stranger.ID)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties)
	 SELECT $1,'server:reinstall','server','system',$2,'{}' FROM generate_series(1,12000)`, now, foreign); err != nil {
		t.Fatal(err)
	}
	for i, srv := range servers {
		if _, err := w.p.Pool.Exec(ctx, `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties)
		 SELECT $1::timestamptz - n * interval '1 microsecond','server:settings.rename','server','system',$2,'{}' FROM generate_series(1,$3) n`, now, srv, []int{1000, 2000, 3000, 4006}[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties)
	 VALUES ($1::timestamptz-interval '1 minute','server:reinstall','server','system',$2,'{}'),
	 ($1::timestamptz+interval '1 microsecond','server:reinstall','server','system',$2,'{}')`, now, w.srv); err != nil {
		t.Fatal(err)
	}
	got := summary(t, w.p, w.ownerCk, now.Add(-2*time.Minute), nil)
	if !got.Truncated || len(got.Events) != 1 || got.Events[0].Count != 10000 || len(got.Events[0].Servers) != 3 {
		t.Fatalf("cap %+v", got)
	}
	for i, s := range got.Events[0].Servers {
		if s.ServerId != servers[3-i] || s.Count != int64(4000-i*1000) {
			t.Fatalf("top servers %+v", got.Events[0].Servers)
		}
	}
	// Exactly 10,000 rows must not claim truncation.
	got = summary(t, w.p, w.ownerCk, now.Add(-4001*time.Microsecond), nil)
	if got.Truncated || len(got.Events) != 1 || got.Events[0].Count != 10000 {
		t.Fatalf("exact cap %+v", got)
	}
	// EXPLAIN the exact named query source, with the same bind parameters.
	raw, err := os.ReadFile("store/queries.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, query, ok := strings.Cut(string(raw), "-- name: ListSummaryEvents :many")
	if !ok {
		t.Fatal("summary query not found")
	}
	query, _, _ = strings.Cut(query, "-- name:")
	args := []any{w.owner.ID, "server.activity.read", now.Add(-time.Hour), now, false, false}
	for i, name := range []string{"user_id", "activity_permission", "since", "until", "show_admin", "root_admin"} {
		query = strings.ReplaceAll(query, "sqlc.arg("+name+")", fmt.Sprintf("$%d", i+1))
	}
	if _, err := w.p.Pool.Exec(ctx, "VACUUM (ANALYZE) activity.events"); err != nil {
		t.Fatal(err)
	}
	rows, err := w.p.Pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(plan.String())
	if !strings.Contains(plan.String(), "Index Cond: ((server_id = s.id)") {
		t.Fatal("summary plan has no indexed event range scan")
	}
}

// Task: TASK-0454 AC-03
func TestActivitySummaryEventLimit(t *testing.T) {
	w := newVisWorld(t)
	now := w.p.Clock.Now()
	var names []string
	for _, name := range genactivity.All() {
		if strings.HasPrefix(string(name), "server:") {
			names = append(names, string(name))
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties) VALUES ($1,$2,'server','system',$3,'{}')`, now, name, w.srv); err != nil {
			t.Fatal(err)
		}
	}
	got := summary(t, w.p, w.ownerCk, now.Add(-time.Microsecond), nil)
	if len(got.Events) != min(64, len(names)) || got.Truncated {
		t.Fatalf("event limit %+v", got)
	}
	for i, event := range got.Events {
		if event.Event != names[i] || event.Count != 1 {
			t.Fatalf("event order %+v", got.Events)
		}
	}
}

// Task: TASK-0454 AC-01
// Task: TASK-0454 AC-02
// Task: TASK-0454 AC-03
func TestDashboardSummaryOnTwoLogins(t *testing.T) {
	runtime, _ := paneltest.TwoLoginDatabaseURL(t)
	p := paneltest.New(t, paneltest.Options{DBURL: runtime})
	owner, root := p.CreateUser("summary-runtime", false), p.CreateUser("summary-root", true)
	cookie, admin := p.Login(owner), p.Login(root)
	d := p.EnrollNode("summary")
	d.MustHello(t)
	server, _ := p.CreateServer(admin, d.NodeID, owner.ID)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/dashboard-seen", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("runtime marker %d %s", res.Status, res.Body)
	}
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO activity.events (occurred_at,event,scope,actor_kind,server_id,properties) VALUES ($1,'server:settings.rename','server','system',$2,'{}')`, p.Clock.Now(), server); err != nil {
		t.Fatal(err)
	}
	got := summary(t, p, cookie, p.Clock.Now().Add(-time.Microsecond), nil)
	if len(got.Events) != 1 || got.Events[0].Count != 1 {
		t.Fatalf("runtime summary %+v", got)
	}
}
