package notifications_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/notifications"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0013 AC-04 (TASK-0123): notifications (kinds, recipients, node
// restriction, bounded params, relative links, cursor, read state,
// retention) and banners (audience, window, dismissal, system banners).

// D30(3), SPEC-0008 D65: strings ≤ 256 bytes cut at the last complete code
// point, the object ≤ 2 KiB by cutting the longest value first, at most 16
// keys, invalid keys dropped; never refused.
func TestBoundParams(t *testing.T) {
	long := strings.Repeat("ä", 200) // 400 bytes
	out := notifications.BoundParams(map[string]string{"server_name": long, "Bad-Key": "x", "ok": "a\nb"})
	if v := out["server_name"]; len(v) > notifications.MaxParamBytes || !utf8.ValidString(v) || len(v) != 256 {
		t.Fatalf("value %d bytes valid=%v", len(v), utf8.ValidString(v))
	}
	if _, ok := out["Bad-Key"]; ok {
		t.Fatal("an invalid key survived")
	}
	if out["ok"] != "a b" {
		t.Fatalf("control character kept: %q", out["ok"])
	}
	many := map[string]string{}
	for i := range 20 {
		many[fmt.Sprintf("k%02d", i)] = strings.Repeat("x", 250)
	}
	out = notifications.BoundParams(many)
	if len(out) != notifications.MaxParams {
		t.Fatalf("%d keys", len(out))
	}
	b, _ := json.Marshal(out)
	if len(b) > notifications.MaxParamsBytes {
		t.Fatalf("object %d bytes", len(b))
	}
	if out["k00"] == "" && out["k15"] == "" {
		t.Fatal("cut more than needed")
	}
}

// D30(3), SPEC-0009 D80: a link is a relative SPA path, never a URL, a
// query, a fragment or a dot segment.
func TestValidLink(t *testing.T) {
	for _, ok := range []string{"/servers/srv_01/backups", "/admin/updates", "/"} {
		if !notifications.ValidLink(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "https://x.example/a", "//x.example", "/a?token=1", "/a#t", "/a/../b", "/./a", "servers", "/a b"} {
		if notifications.ValidLink(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

type world struct {
	t     *testing.T
	p     *paneltest.Panel
	root  paneltest.User
	admin string
	owner paneltest.User
	node  string
	srv   string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &world{t: t, p: p, root: p.CreateUser("root", true)}
	w.admin = p.Login(w.root)
	w.owner = p.CreateUser("owner", false)
	d := p.EnrollNode("node-a")
	d.MustHello(t)
	w.node = d.NodeID
	w.srv, _ = p.CreateServer(w.admin, w.node, w.owner.ID)
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) subuser(name string, perms ...string) paneltest.User {
	w.t.Helper()
	u := w.p.CreateUser(name, false)
	if perms == nil {
		perms = []string{}
	}
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), w.srv, u.ID, perms)
	return u
}

// role gives u an admin role with perms, restricted to nodes (none: all).
func (w *world) role(u paneltest.User, nodes []string, perms ...string) {
	w.t.Helper()
	id := ids.New(ids.Role)
	var nodeIDs any
	if nodes != nil {
		nodeIDs = nodes
	}
	w.exec(`INSERT INTO authz.roles (id, name, permissions, node_ids, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`, id, "r-"+u.Username, perms, nodeIDs)
	w.exec(`INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, u.ID, id)
}

func (w *world) record(ev genactivity.Event) {
	w.t.Helper()
	ev.Actor = genactivity.Actor{Kind: genactivity.SystemActor}
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error { return w.p.App.Recorder.Record(context.Background(), tx, ev) }); err != nil {
		w.t.Fatal(err)
	}
}

func props(t *testing.T, b interface {
	Build() (map[string]any, error)
}) map[string]any {
	t.Helper()
	p, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// recipients lists the users holding a notification of kind.
func (w *world) recipients(kind notifications.Kind) map[string]bool {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), `SELECT user_id FROM notifications.notifications WHERE kind=$1`, string(kind))
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			w.t.Fatal(err)
		}
		out[u] = true
	}
	return out
}

type listJSON struct {
	Data []struct {
		ID     string            `json:"id"`
		Kind   string            `json:"kind"`
		Params map[string]string `json:"params"`
		Link   *string           `json:"link"`
		ReadAt *time.Time        `json:"read_at"`
	} `json:"data"`
	NextCursor  *string `json:"next_cursor"`
	UnreadCount int     `json:"unread_count"`
}

func (w *world) list(cookie, query string) listJSON {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/notifications" + query, Cookie: cookie})
	if res.Status != http.StatusOK {
		w.t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	var out listJSON
	res.JSON(w.t, &out)
	return out
}

// D13, D30(3): catalog events through the Recorder's outbox: backup and
// restore notifications reach the owner and the subusers holding
// server.backups.read, an install failure the owner and every subuser, a
// transfer the owner only; a successful install notifies nobody. The rows
// store kind and params, never text, with a relative link.
func TestNotificationsFromCatalogEvents(t *testing.T) {
	w := newWorld(t)
	reader := w.subuser("reader", "server.backups.read")
	other := w.subuser("other", "server.console.read")
	subjects := []genactivity.Subject{{Type: "server", ID: w.srv}, {Type: "backup", ID: ids.New(ids.Backup)}}
	w.record(genactivity.Event{Name: genactivity.ServerBackupFail, ServerID: w.srv, Subjects: subjects,
		Properties: props(t, genactivity.ServerBackupFailProperties{ErrorType: "urn:halvo:problem:backup_failed"})})
	if got := w.recipients(notifications.BackupFailed); len(got) != 2 || !got[w.owner.ID] || !got[reader.ID] {
		t.Fatalf("backup_failed recipients %v", got)
	}
	w.record(genactivity.Event{Name: genactivity.ServerBackupRestoreComplete, ServerID: w.srv, Subjects: subjects,
		Properties: props(t, genactivity.ServerBackupRestoreCompleteProperties{SkippedAbsoluteSymlinks: 0})})
	if got := w.recipients(notifications.RestoreFinished); len(got) != 2 || got[other.ID] {
		t.Fatalf("restore_finished recipients %v", got)
	}
	w.record(genactivity.Event{Name: genactivity.ServerInstallFinish, ServerID: w.srv, Subjects: subjects[:1],
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: true, ExitCode: 0})})
	if got := w.recipients(notifications.ServerInstallFailed); len(got) != 0 {
		t.Fatalf("a successful install notified %v", got)
	}
	w.record(genactivity.Event{Name: genactivity.ServerInstallFinish, ServerID: w.srv, Subjects: subjects[:1],
		Properties: props(t, genactivity.ServerInstallFinishProperties{Succeeded: false, ExitCode: 3})})
	if got := w.recipients(notifications.ServerInstallFailed); len(got) != 3 {
		t.Fatalf("server_install_failed recipients %v", got)
	}
	w.record(genactivity.Event{Name: genactivity.AdminServerTransferFail, ServerID: w.srv,
		Subjects:   []genactivity.Subject{{Type: "server", ID: w.srv}, {Type: "transfer", ID: ids.New(ids.Transfer)}},
		Properties: props(t, genactivity.AdminServerTransferFailProperties{SourceNodeId: w.node, TargetNodeId: w.node, ErrorCode: "node_offline", Attempt: 1})})
	if got := w.recipients(notifications.TransferFailed); len(got) != 1 || !got[w.owner.ID] {
		t.Fatalf("transfer_failed recipients %v", got)
	}
	var params, link string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT params::text, link FROM notifications.notifications WHERE kind='backup_failed' AND user_id=$1`, w.owner.ID).Scan(&params, &link); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(params, `"server_name": "srv"`) || link != "/servers/"+w.srv+"/backups" {
		t.Fatalf("params %s link %s", params, link)
	}
	if !notifications.ValidLink(link) {
		t.Fatal("stored link is no SpaLink")
	}
}

// D13: the owner's list, newest first, with cursor pages, the unread
// filter and count, read and read-all (foreign and unknown IDs ignored);
// a subuser whose grant was revoked no longer sees the server's
// notifications (re-filtered on every read).
func TestNotificationListAndReadState(t *testing.T) {
	w := newWorld(t)
	reader := w.subuser("reader", "server.backups.read")
	ctx := context.Background()
	for i := range 3 {
		if err := w.p.App.InApp.Insert(ctx, notifications.Input{Kind: notifications.BackupFailed, ServerID: w.srv, Link: "/servers/" + w.srv + "/backups",
			Params: map[string]string{"server_name": fmt.Sprintf("s%d", i)}}, []string{w.owner.ID, reader.ID}); err != nil {
			t.Fatal(err)
		}
	}
	owner := w.p.Login(w.owner)
	all := w.list(owner, "")
	if len(all.Data) != 3 || all.UnreadCount != 3 || all.Data[0].Params["server_name"] != "s2" {
		t.Fatalf("list %+v", all)
	}
	first := w.list(owner, "?limit=2")
	if len(first.Data) != 2 || first.NextCursor == nil {
		t.Fatalf("page 1 %+v", first)
	}
	second := w.list(owner, "?limit=2&cursor="+*first.NextCursor)
	if len(second.Data) != 1 || second.NextCursor != nil || second.Data[0].ID != all.Data[2].ID {
		t.Fatalf("page 2 %+v", second)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read", Cookie: owner,
		Body: map[string]any{"ids": []string{all.Data[0].ID, ids.New(ids.Notification)}}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("read: %d %s", res.Status, res.Body)
	}
	if got := w.list(owner, "?unread=true"); len(got.Data) != 2 || got.UnreadCount != 2 {
		t.Fatalf("unread %+v", got)
	}
	// Another user's IDs are ignored.
	readerCookie := w.p.Login(reader)
	mine := w.list(readerCookie, "")
	w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read", Cookie: owner, Body: map[string]any{"ids": []string{mine.Data[0].ID}}})
	if got := w.list(readerCookie, ""); got.UnreadCount != 3 {
		t.Fatalf("the owner marked the reader's notification: %+v", got)
	}
	for _, bad := range []any{map[string]any{"ids": []string{}}, map[string]any{"ids": []string{"x"}}, map[string]any{"ids": []string{all.Data[0].ID, all.Data[0].ID}}} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read", Cookie: owner, Body: bad}); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read-all", Cookie: owner}); res.Status != http.StatusNoContent {
		t.Fatalf("read-all: %d %s", res.Status, res.Body)
	}
	if got := w.list(owner, "?unread=true"); len(got.Data) != 0 || got.UnreadCount != 0 {
		t.Fatalf("after read-all %+v", got)
	}
	// S-03: the revoked grant hides the server's notifications at once.
	w.exec(`UPDATE authz.subusers SET permissions='{server.console.read}' WHERE user_id=$1`, reader.ID)
	if got := w.list(readerCookie, ""); len(got.Data) != 0 || got.UnreadCount != 0 {
		t.Fatalf("revoked subuser still sees %+v", got)
	}
}

// D13: at most 500 per user (the oldest dropped) and 90 days retention. A
// server's notifications go with it by the foreign key cascade of 00095
// (TestNetworkModesAndNotificationsMigrationUpDown deletes the server).
func TestNotificationRetention(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := notifications.Input{Kind: notifications.TransferFinished, ServerID: w.srv, Params: map[string]string{"server_name": "srv"}}
	for range notifications.MaxPerUser + 5 {
		if err := w.p.App.InApp.Insert(ctx, in, []string{w.owner.ID}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications.notifications WHERE user_id=$1`, w.owner.ID).Scan(&n); err != nil || n != notifications.MaxPerUser {
		t.Fatalf("%d rows %v", n, err)
	}
	w.exec(`UPDATE notifications.notifications SET created_at = $2 WHERE id IN (SELECT id FROM notifications.notifications WHERE user_id=$1 ORDER BY id LIMIT 10)`,
		w.owner.ID, w.p.Clock.Now().AddDate(0, 0, -91))
	pruned, err := w.p.App.InApp.Prune(ctx, w.p.Clock.Now())
	if err != nil || pruned != 10 {
		t.Fatalf("pruned %d %v", pruned, err)
	}
	if err := w.p.App.InApp.Insert(ctx, notifications.Input{Kind: notifications.TransferFinished, Link: "https://evil.example/"}, []string{w.owner.ID}); err == nil {
		t.Fatal("an absolute link was stored")
	}
}

// D13, D30(3), SPEC-0010 node restriction: direct calls for system states
// reach the admins holding the kind's grant when produced (node kinds only
// those with admin.nodes.read on that node), once per occurrence.
func TestSystemStateNotifications(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	nodeAdmin := w.p.CreateUser("nodeadmin", false)
	otherAdmin := w.p.CreateUser("otheradmin", false)
	updater := w.p.CreateUser("updater", false)
	other := w.p.EnrollNode("node-b")
	w.role(nodeAdmin, []string{w.node}, "admin.nodes.read")
	w.role(otherAdmin, []string{other.NodeID}, "admin.nodes.read")
	w.role(updater, nil, "admin.updates.read")
	w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id=$1`, w.node, w.p.Clock.Now().Add(-time.Hour))
	w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id=$1`, other.NodeID, w.p.Clock.Now())
	sys := w.p.App.InApp.System
	sys.Updates = func(context.Context) (notifications.UpdateState, error) {
		return notifications.UpdateState{Available: "9.9.9"}, nil
	}
	w.p.App.InApp.System = sys
	for range 2 {
		if err := w.p.App.InApp.Evaluate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := w.recipients(notifications.NodeOffline)
	if len(got) != 2 || !got[w.root.ID] || !got[nodeAdmin.ID] || got[otherAdmin.ID] {
		t.Fatalf("node_offline recipients %v", got)
	}
	var n int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications.notifications WHERE kind='node_offline'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("node_offline rows %d (not idempotent) %v", n, err)
	}
	if got := w.recipients(notifications.UpdateAvailable); len(got) != 2 || !got[w.root.ID] || !got[updater.ID] {
		t.Fatalf("update_available recipients %v", got)
	}
	if got := w.recipients(notifications.RecoveryWordsMissing); len(got) != 1 || !got[w.root.ID] {
		t.Fatalf("recovery_words_missing recipients %v", got)
	}
	// The node admin sees it; after losing the role, no longer.
	cookie := w.p.Login(nodeAdmin)
	// The test daemon reports version "test", so the node is outdated too.
	l := w.list(cookie, "")
	if len(l.Data) != 2 || l.UnreadCount != 2 {
		t.Fatalf("node admin list %+v", l)
	}
	for _, n := range l.Data {
		if (n.Kind != "node_offline" && n.Kind != "node_outdated") || n.Link == nil || *n.Link != "/admin/nodes/"+w.node || n.Params["node_name"] != "node-a" {
			t.Fatalf("node admin item %+v", n)
		}
	}
	w.exec(`DELETE FROM authz.user_roles WHERE user_id=$1`, nodeAdmin.ID)
	if l := w.list(cookie, ""); len(l.Data) != 0 {
		t.Fatalf("revoked node admin still sees %+v", l)
	}
}

type bannerJSON struct {
	ID          string  `json:"id"`
	Source      string  `json:"source"`
	Kind        *string `json:"kind"`
	Severity    string  `json:"severity"`
	Dismissible bool    `json:"dismissible"`
}

func (w *world) banners(cookie string) []bannerJSON {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/banners", Cookie: cookie})
	if res.Status != http.StatusOK {
		w.t.Fatalf("banners: %d %s", res.Status, res.Body)
	}
	var out struct {
		Data []bannerJSON `json:"data"`
	}
	res.JSON(w.t, &out)
	return out.Data
}

func (w *world) putBanners(cookie string, list ...map[string]any) paneltest.Response {
	if list == nil {
		list = []map[string]any{}
	}
	return w.p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/settings/banners", Cookie: cookie,
		Body: map[string]any{"banners": list}})
}

func banner(en, severity, audience string, starts, ends any) map[string]any {
	return map[string]any{"text": map[string]any{"en": en, "de": en + " (de)"}, "severity": severity, "audience": audience, "starts_at": starts, "ends_at": ends}
}

func ids2(list []bannerJSON) []string {
	out := make([]string, 0, len(list))
	for _, b := range list {
		out = append(out, b.ID)
	}
	return out
}

// D14, D25(16), D30(1), D31(2): admin banners under admin.settings.manage
// (validation, ≤ 10, IDs kept with their dismissals, recorded), shown by
// window and audience, dismissible per user except critical (409); a
// banner that is not active is 404.
func TestAdminBanners(t *testing.T) {
	w := newWorld(t)
	owner := w.p.Login(w.owner)
	if res := w.putBanners(owner, banner("x", "info", "all", nil, nil)); res.Status != http.StatusForbidden {
		t.Fatalf("owner: %d %s", res.Status, res.Body)
	}
	now := w.p.Clock.Now().UTC()
	for name, list := range map[string][]map[string]any{
		"/banners/0/ends_at":  {banner("x", "info", "all", now.Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))},
		"/banners/0/severity": {banner("x", "loud", "all", nil, nil)},
		"/banners/0/text/en":  {banner("a\u0007b", "info", "all", nil, nil)},
		"/banners/0/id": {func() map[string]any {
			b := banner("x", "info", "all", nil, nil)
			b["id"] = ids.New(ids.Banner)
			return b
		}()},
	} {
		if res := w.putBanners(w.admin, list...); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), name) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	eleven := make([]map[string]any, 11)
	for i := range eleven {
		eleven[i] = banner("x", "info", "all", nil, nil)
	}
	if res := w.putBanners(w.admin, eleven...); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("11 banners: %d", res.Status)
	}
	res := w.putBanners(w.admin,
		banner("all users", "info", "all", nil, nil),
		banner("admins only", "warning", "admins", nil, nil),
		banner("critical", "critical", "all", nil, nil),
		banner("future", "info", "all", now.Add(time.Hour).Format(time.RFC3339), nil),
		banner("expired", "info", "all", nil, now.Add(-time.Minute).Format(time.RFC3339)))
	if res.Status != http.StatusOK {
		t.Fatalf("put: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminSettingsUpdate, activitytest.Prop("changed", []any{"banners"}))
	var stored struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	res.JSON(t, &stored)
	if len(stored.Data) != 5 {
		t.Fatalf("stored %s", res.Body)
	}
	allID, adminsID, criticalID, futureID := stored.Data[0].ID, stored.Data[1].ID, stored.Data[2].ID, stored.Data[3].ID
	if got := ids2(w.banners(owner)); len(got) != 2 || got[0] != criticalID || got[1] != allID {
		t.Fatalf("owner banners %v (critical first, admins-only, future and expired hidden)", got)
	}
	rootList := w.banners(w.admin)
	if !strings.Contains(strings.Join(ids2(rootList), ","), adminsID) {
		t.Fatalf("root misses the admins banner: %v", ids2(rootList))
	}
	dismiss := func(cookie, id string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/banners/" + id + "/dismiss", Cookie: cookie})
	}
	if res := dismiss(owner, allID); res.Status != http.StatusNoContent {
		t.Fatalf("dismiss: %d %s", res.Status, res.Body)
	}
	if res := dismiss(owner, allID); res.Status != http.StatusNoContent {
		t.Fatalf("dismiss again: %d %s", res.Status, res.Body)
	}
	if res := dismiss(owner, criticalID); res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Fatalf("dismiss critical: %d %s", res.Status, res.Body)
	}
	if res := dismiss(owner, futureID); res.Status != http.StatusNotFound {
		t.Fatalf("dismiss inactive: %d %s", res.Status, res.Body)
	}
	if res := dismiss(owner, adminsID); res.Status != http.StatusNotFound {
		t.Fatalf("dismiss an admins banner as a user: %d %s", res.Status, res.Body)
	}
	if got := ids2(w.banners(owner)); len(got) != 1 || got[0] != criticalID {
		t.Fatalf("after dismissal %v", got)
	}
	if !strings.Contains(strings.Join(ids2(w.banners(w.admin)), ","), allID) {
		t.Fatal("a dismissal of one user hid the banner for another")
	}
	// Keeping the ID keeps the dismissal; removing the banner drops it.
	keep := banner("all users", "info", "all", nil, nil)
	keep["id"] = allID
	if res := w.putBanners(w.admin, keep); res.Status != http.StatusOK {
		t.Fatalf("keep: %d %s", res.Status, res.Body)
	}
	if got := w.banners(owner); len(got) != 0 {
		t.Fatalf("kept banner shows again: %v", ids2(got))
	}
	if res := w.putBanners(w.admin); res.Status != http.StatusOK {
		t.Fatalf("clear: %d %s", res.Status, res.Body)
	}
	var left int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM notifications.dismissals`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d dismissals of removed banners %v", left, err)
	}
	get := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/banners", Cookie: owner})
	if get.Status != http.StatusForbidden {
		t.Fatalf("owner reads admin banners: %d", get.Status)
	}
}

// D14, D30(4): system banners from the panel's state: mail_delivery_paused
// for settings or update admins only, node_guard_failed (critical, not
// dismissible) for admins of that node, maintenance and update_in_progress
// for everyone with the run as subject.
func TestSystemBanners(t *testing.T) {
	w := newWorld(t)
	owner := w.p.Login(w.owner)
	run := ids.New(ids.UpdateRun)
	sys := w.p.App.InApp.System
	sys.MailPaused = func(context.Context) (bool, error) { return true, nil }
	sys.Updates = func(context.Context) (notifications.UpdateState, error) {
		return notifications.UpdateState{OpenRun: run}, nil
	}
	w.p.App.InApp.System = sys
	w.exec(`UPDATE servers.servers SET network_mode='macvlan', runtime_state='offline', last_exit_reason='network_guard_failed', last_exit_at=now() WHERE id=$1`, w.srv)
	kinds := func(list []bannerJSON) map[string]bannerJSON {
		out := map[string]bannerJSON{}
		for _, b := range list {
			if b.Kind != nil {
				out[*b.Kind] = b
			}
		}
		return out
	}
	root := kinds(w.banners(w.admin))
	if b, ok := root["mail_delivery_paused"]; !ok || b.ID != "system-mail_delivery_paused" || b.Severity != "warning" {
		t.Fatalf("root banners %v", root)
	}
	guard, ok := root["node_guard_failed"]
	if !ok || guard.ID != "system-node_guard_failed-"+w.node || guard.Severity != "critical" || guard.Dismissible {
		t.Fatalf("guard banner %+v", guard)
	}
	if b, ok := root["update_in_progress"]; !ok || b.ID != "system-update_in_progress-"+run || b.Severity != "info" {
		t.Fatalf("update banner %+v", b)
	}
	user := kinds(w.banners(owner))
	if _, ok := user["mail_delivery_paused"]; ok {
		t.Fatal("a user sees the mail banner")
	}
	if _, ok := user["node_guard_failed"]; ok {
		t.Fatal("a user sees the guard banner")
	}
	if _, ok := user["update_in_progress"]; !ok {
		t.Fatal("update_in_progress is for everyone")
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/banners/" + guard.ID + "/dismiss", Cookie: w.admin}); res.Status != http.StatusConflict {
		t.Fatalf("dismiss guard: %d %s", res.Status, res.Body)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/banners/system-mail_delivery_paused/dismiss", Cookie: w.admin}); res.Status != http.StatusNoContent {
		t.Fatalf("dismiss mail: %d %s", res.Status, res.Body)
	}
	if _, ok := kinds(w.banners(w.admin))["mail_delivery_paused"]; ok {
		t.Fatal("dismissed mail banner shows")
	}
	w.exec(`UPDATE servers.servers SET runtime_state='running' WHERE id=$1`, w.srv)
	if _, ok := kinds(w.banners(w.admin))["node_guard_failed"]; ok {
		t.Fatal("the guard banner outlived the running server")
	}
}

// Review F3 (coordinator decision): a dismissal of a subject-less system
// banner holds for one occurrence of its condition only. mail_delivery_paused
// shows again after the pause ended (observed on a read or by the evaluator)
// and came back; update_index_expired is bound to the expiry it was
// dismissed for, so a later expiry shows again.
func TestSystemBannerDismissalPerOccurrence(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	paused := true
	expired := w.p.Clock.Now().Add(-time.Hour).UTC()
	sys := w.p.App.InApp.System
	sys.MailPaused = func(context.Context) (bool, error) { return paused, nil }
	sys.Updates = func(context.Context) (notifications.UpdateState, error) {
		return notifications.UpdateState{IndexExpired: true, IndexExpiredSince: expired}, nil
	}
	w.p.App.InApp.System = sys
	has := func(id string) bool {
		for _, b := range w.banners(w.admin) {
			if b.ID == id {
				return true
			}
		}
		return false
	}
	dismiss := func(id string) {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/banners/" + id + "/dismiss", Cookie: w.admin}); res.Status != http.StatusNoContent {
			t.Fatalf("dismiss %s: %d %s", id, res.Status, res.Body)
		}
	}
	const mail, index = "system-mail_delivery_paused", "system-update_index_expired"
	dismiss(mail)
	dismiss(index)
	if has(mail) || has(index) {
		t.Fatal("dismissed banners show")
	}
	// The pause ends (seen by a read) and comes back: a new occurrence.
	paused = false
	if has(mail) {
		t.Fatal("mail banner without a pause")
	}
	paused = true
	if !has(mail) {
		t.Fatal("a new pause stays hidden by the old dismissal")
	}
	// The same through the evaluator only.
	dismiss(mail)
	paused = false
	if err := w.p.App.InApp.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	paused = true
	if !has(mail) {
		t.Fatal("the evaluator kept the dismissal of an ended pause")
	}
	// A later expiry of the index is a new occurrence.
	if has(index) {
		t.Fatal("the same expiry shows again")
	}
	expired = expired.Add(30 * 24 * time.Hour)
	if !has(index) {
		t.Fatal("a new expiry stays hidden")
	}
	if err := w.p.App.InApp.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var stale int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications.dismissals WHERE banner_id LIKE 'system-update_index_expired%'`).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("%d dismissals of a past expiry kept %v", stale, err)
	}
}

// Review F8: more than 16 visible guard failures collapse into one
// system-node_guard_failed banner without a subject, with the node count.
func TestGuardBannerAggregation(t *testing.T) {
	w := newWorld(t)
	for i := range notifications.MaxGuardBanners + 1 {
		node, srv := ids.New(ids.Node), ids.New(ids.Server)
		w.exec(`INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at) VALUES ($1, $2, $3, 0, 0, now())`,
			node, fmt.Sprintf("guard-%02d", i), fmt.Sprintf("http://127.0.0.1:%d", 19000+i))
		w.exec(`INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning, runtime_state,
			observed_generation, created_at, network_mode, last_exit_reason, last_exit_at)
			VALUES ($1, 'g', $2, $3, 'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now(), 'macvlan', 'network_guard_failed', now())`, srv, node, w.owner.ID)
	}
	var guards []bannerJSON
	for _, b := range w.banners(w.admin) {
		if b.Kind != nil && *b.Kind == "node_guard_failed" {
			guards = append(guards, b)
		}
	}
	if len(guards) != 1 || guards[0].ID != "system-node_guard_failed" || guards[0].Dismissible {
		t.Fatalf("guard banners %+v", guards)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/banners", Cookie: w.admin})
	if !strings.Contains(string(res.Body), fmt.Sprintf(`"node_count":"%d"`, notifications.MaxGuardBanners+1)) {
		t.Fatalf("no node_count: %s", res.Body)
	}
}

// Review F5: banner times are stored with microseconds; repeating the
// stored list with nanosecond times changes nothing and records nothing.
func TestBannerTimesMicroseconds(t *testing.T) {
	w := newWorld(t)
	at := "2030-01-02T03:04:05.123456789Z"
	b := banner("x", "info", "all", at, nil)
	res := w.putBanners(w.admin, b)
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), "2030-01-02T03:04:05.123456Z") {
		t.Fatalf("first put: %d %s", res.Status, res.Body)
	}
	var stored struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	res.JSON(t, &stored)
	b["id"] = stored.Data[0].ID
	if res := w.putBanners(w.admin, b); res.Status != http.StatusOK {
		t.Fatalf("repeat: %d %s", res.Status, res.Body)
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM activity.events WHERE event='admin:settings.update'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d settings events %v, want 1", n, err)
	}
}

// TASK-0239 (TASK-0218 follow-up): a decommissioned node is gone for the
// admin; until it is deleted it must not keep raising node_offline (the
// fence clears last_seen_at) or the other node notifications.
func TestSystemStateSkipsDecommissionedNode(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	lost := w.p.EnrollNode("node-lost")
	w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id=$1`, w.node, w.p.Clock.Now())
	// The decommission fence: epoch + 1, key removed, last_seen_at cleared.
	w.exec(`UPDATE infra.nodes SET enrollment_epoch = enrollment_epoch + 1, public_key = NULL, last_seen_at = NULL,
 decommissioned_at = $2 WHERE id=$1`, lost.NodeID, w.p.Clock.Now())
	if err := w.p.App.InApp.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications.notifications WHERE node_id=$1`, lost.NodeID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d notifications for the decommissioned node %v, want 0", n, err)
	}
	if got := w.recipients(notifications.NodeOffline); len(got) != 0 {
		t.Fatalf("node_offline recipients %v, want none", got)
	}
	// Re-enrollment clears the mark: the node counts again.
	w.exec(`UPDATE infra.nodes SET decommissioned_at = NULL, public_key = decode(repeat('01', 32), 'hex') WHERE id=$1`, lost.NodeID)
	if err := w.p.App.InApp.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.recipients(notifications.NodeOffline); len(got) != 1 || !got[w.root.ID] {
		t.Fatalf("node_offline recipients after re-enrollment %v", got)
	}
}
