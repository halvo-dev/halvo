package servers_test

import (
	"bytes"
	"context"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// iw is the icon test world (TASK-0571): the lifecycle world with an egg and
// a fake web that serves a picture at https://example.com/icon.png.
type iw struct {
	*lw
	web *paneltest.FakeWeb
	egg string
}

func newIW(t *testing.T) *iw {
	t.Helper()
	pic := icontest.PNG(t, icontest.Solid(40, 60, icontest.Red))
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/icon.png" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(pic)
	}))
	web.PublicHost()
	w := &iw{web: web, lw: &lw{aw: &aw{rw: newRW(t, paneltest.System(), paneltest.Options{EggFetch: web.Config})}}}
	w.owner, w.ownerSession = w.user("owner")
	w.egg = w.p.CreateEgg(w.root, format.TestServer()).ID
	return w
}

func (w *iw) newServer() string {
	return w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": w.egg, "skip_install": true})
}

func (w *iw) eggPath() string { return "/api/application/eggs/" + w.egg + "/icon" }

// upload sets an icon and returns its time.
func (w *iw) upload(cookie, path string, side int) time.Time {
	w.t.Helper()
	res := w.do(cookie, http.MethodPut, path, icontest.PNG(w.t, icontest.Solid(side, side, icontest.Red)))
	wantStatus(w.t, "upload", res, http.StatusOK, "")
	var i struct {
		Width       int       `json:"width"`
		Height      int       `json:"height"`
		ContentType string    `json:"content_type"`
		UpdatedAt   time.Time `json:"updated_at"`
	}
	res.JSON(w.t, &i)
	if i.Width != side || i.Height != side || i.ContentType != "image/png" {
		w.t.Fatalf("upload: %s", res.Body)
	}
	return i.UpdatedAt
}

func (w *iw) stored(serverID string) int {
	return w.count("SELECT count(*) FROM servers.server_icons WHERE server_id = $1", serverID)
}

// wantTimes checks the icon times wherever the API names them.
func (w *iw) wantTimes(what, srv string, own, effective *time.Time) {
	w.t.Helper()
	type item struct {
		ID        string     `json:"id"`
		Own       *time.Time `json:"icon_updated_at"`
		Effective *time.Time `json:"effective_icon_updated_at"`
	}
	var one item
	var admin struct {
		Server item `json:"server"`
	}
	var list, adminList struct {
		Data []item `json:"data"`
	}
	w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(w.t, &one)
	w.do(w.ownerSession, http.MethodGet, "/api/client/servers", nil).JSON(w.t, &list)
	w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil).JSON(w.t, &admin)
	w.do(w.admin, http.MethodGet, "/api/application/servers", nil).JSON(w.t, &adminList)
	if len(list.Data) != 1 || len(adminList.Data) != 1 || one.ID != srv {
		w.t.Fatalf("%s: %+v, %+v, %+v", what, one, list, adminList)
	}
	for name, got := range map[string]item{"getServer": one, "listServers": list.Data[0], "getAdminServer": admin.Server} {
		if !sameTime(got.Own, own) || !sameTime(got.Effective, effective) {
			w.t.Errorf("%s: %s has %v and %v, want %v and %v", what, name, got.Own, got.Effective, own, effective)
		}
	}
	if got := adminList.Data[0]; !sameTime(got.Effective, effective) {
		w.t.Errorf("%s: listAdminServers has %v, want %v", what, got.Effective, effective)
	}
}

// A server shows its own icon, else its egg's, else none, also to users who
// may not read eggs; the times in the API name the icon that is shown.
//
// Task: TASK-0571
func TestServerIconOwnElseEgg(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	path := w.clientPath(srv, "/icon")
	get := func(etag string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.ownerSession, Headers: map[string]string{"If-None-Match": etag}})
	}
	wantStatus(t, "no icon", get(""), http.StatusNotFound, "not_found")
	w.wantTimes("no icon", srv, nil, nil)

	eggAt := w.upload(w.admin, w.eggPath(), 32)
	wantStatus(t, "the egg's own route", w.do(w.ownerSession, http.MethodGet, w.eggPath(), nil), http.StatusForbidden, "")
	eggIcon := get("")
	wantStatus(t, "egg icon", eggIcon, http.StatusOK, "")
	w.wantTimes("egg icon", srv, nil, &eggAt)

	w.p.Clock.Advance(time.Minute)
	ownAt := w.upload(w.ownerSession, path, 48)
	own := get(eggIcon.Header.Get("ETag"))
	wantStatus(t, "own icon", own, http.StatusOK, "")
	if bytes.Equal(own.Body, eggIcon.Body) {
		t.Error("the server shows the egg's icon instead of its own")
	}
	w.wantTimes("own icon", srv, &ownAt, &ownAt)
	for name, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'", "Cache-Control": "private, no-cache"} {
		if got := own.Header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if res := get(own.Header.Get("ETag")); res.Status != http.StatusNotModified || len(res.Body) != 0 {
		t.Errorf("with the ETag: %d with %d bytes", res.Status, len(res.Body))
	}
	// The UI adds ?v= so that browsers fetch a changed icon.
	for _, v := range []string{"?v=" + ownAt.Format(time.RFC3339Nano), "?v=", "?v=../x&v=2"} {
		if res := w.do(w.ownerSession, http.MethodGet, path+v, nil); res.Status != http.StatusOK || !bytes.Equal(res.Body, own.Body) {
			t.Errorf("%s: %d", v, res.Status)
		}
	}

	for range 2 { // the second removes nothing
		wantStatus(t, "delete", w.do(w.ownerSession, http.MethodDelete, path, nil), http.StatusNoContent, "")
	}
	if res := get(""); !bytes.Equal(res.Body, eggIcon.Body) {
		t.Errorf("after the delete: %d, not the egg's icon", res.Status)
	}
	w.wantTimes("after the delete", srv, nil, &eggAt)
	actor, server := activitytest.Actor(genactivity.UserActor, w.owner.ID), activitytest.Server(srv)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsIconUpdate, server, actor, activitytest.Props(map[string]any{"source": "upload"}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsIconDelete, server, actor)
}

// Both lists read the icon times of a page with a fixed number of
// statements, whatever the number of servers and eggs, and each time belongs
// to its server.
//
// Task: TASK-0571
func TestListIconsWithoutQueryPerServer(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	const eggIcon, serverIcon = `INSERT INTO eggs.egg_icons (egg_id, png, sha256, width, height, updated_at)
		VALUES ($1, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, $2)`, `INSERT INTO servers.server_icons (server_id, png, sha256, width, height, updated_at)
		VALUES ($1, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, $2)`
	small, _ := w.user("small")
	own := map[string]*time.Time{}
	effective := map[string]*time.Time{}
	// Servers of one egg each: the first has no icon, the next has its egg's,
	// the third its own and its egg's, the fourth its own, and so on.
	add := func(owner string, n int) {
		egg := w.p.CreateEgg(w.root, format.TestServer()).ID
		srv := w.mustCreateWith(nil, map[string]any{"owner_id": owner, "egg": "egg_id", "egg_id": egg, "skip_install": true})
		at := paneltest.Epoch.Add(time.Duration(n) * time.Hour)
		later := at.Add(time.Minute)
		if n%4 == 1 || n%4 == 2 {
			w.exec(eggIcon, egg, later)
			effective[srv] = &later
		}
		if n%4 >= 2 {
			w.exec(serverIcon, srv, at)
			own[srv], effective[srv] = &at, &at
		}
	}
	add(small.ID, 2)
	for n := range 8 {
		add(w.owner.ID, n)
	}
	var icons, all atomic.Int64
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(sql string) {
		all.Add(1)
		if strings.Contains(sql, "_icons") {
			icons.Add(1)
		}
	})
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	ctx := func() context.Context { return authz.WithGrantCache(context.Background()) }
	for _, c := range []struct {
		owner string
		count int
	}{{small.ID, 1}, {w.owner.ID, 8}} {
		icons.Store(0)
		list, _, err := svc.List(ctx(), authz.Subject{UserID: c.owner}, servers.ListFilter{Limit: 100})
		if err != nil || len(list) != c.count {
			t.Fatalf("list: %d servers, %v", len(list), err)
		}
		if n := icons.Load(); n != 2 { // the servers' and the eggs'
			t.Errorf("%d servers cost %d statements with icons, want 2", c.count, n)
		}
		for _, s := range list {
			if !sameTime(s.IconUpdatedAt, own[s.ID]) || !sameTime(s.EffectiveIconUpdatedAt, effective[s.ID]) {
				t.Errorf("%s: %v and %v, want %v and %v", s.ID, s.IconUpdatedAt, s.EffectiveIconUpdatedAt, own[s.ID], effective[s.ID])
			}
		}
	}
	var before int64
	for _, c := range []struct {
		owner string
		count int
	}{{small.ID, 1}, {w.owner.ID, 8}} {
		all.Store(0)
		list, _, err := svc.ListAdmin(ctx(), paneltest.Subject(w.root), servers.AdminListFilter{OwnerID: &c.owner, Limit: 100})
		if err != nil || len(list) != c.count {
			t.Fatalf("admin list: %d servers, %v", len(list), err)
		}
		if n := all.Load(); before != 0 && n != before {
			t.Errorf("admin list: %d servers cost %d statements, 1 server %d", c.count, n, before)
		}
		before = all.Load()
		for _, s := range list {
			if !sameTime(s.EffectiveIconUpdatedAt, effective[s.ID]) {
				t.Errorf("admin list: %s: %v, want %v", s.ID, s.EffectiveIconUpdatedAt, effective[s.ID])
			}
		}
	}
}

// S-07: a refused upload is 422 icon_invalid and stores nothing; one over
// the 64 KiB of a JSON body passes the router.
//
// Task: TASK-0571
func TestAttackServerIconUploadRefused(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	path := w.clientPath(srv, "/icon")
	valid := icontest.PNG(t, icontest.Solid(32, 32, icontest.Red))
	for name, body := range map[string][]byte{
		"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"/>`), "truncated": valid[:50], "bomb": icontest.Bomb(100000, 100000),
		"too small": icontest.PNG(t, icontest.Solid(16, 15, icontest.Red)), "over 1 MiB": append(bytes.Clone(valid), make([]byte, icon.MaxSourceBytes)...),
	} {
		if res := w.do(w.ownerSession, http.MethodPut, path, body); res.Status != http.StatusUnprocessableEntity || res.Code() != "icon_invalid" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if w.stored(srv) != 0 {
		t.Error("a refused upload was stored")
	}
	large := icontest.PNG(t, icontest.Noise(500, 400))
	if len(large) <= 64<<10 || len(large) >= icon.MaxSourceBytes {
		t.Fatalf("the fixture has %d bytes", len(large))
	}
	wantStatus(t, "64 KiB up to 1 MiB", w.do(w.ownerSession, http.MethodPut, path, large), http.StatusOK, "")
}

// S-01: everyone who sees a server sees its icon, an admin without own
// access included; changing it needs server.settings.change_icon, and a
// user without access gets the 404 of the other server routes.
//
// Task: TASK-0571
func TestServerIconAccess(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	w.upload(w.admin, w.eggPath(), 32)
	name, perms, scope := "server reader", []string{"admin.servers.read"}, authz.AllNodes()
	role, err := w.p.App.Roles.Create(context.Background(), paneltest.Subject(w.root), authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &scope})
	if err != nil {
		t.Fatal(err)
	}
	reader, _ := w.user("reader")
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), paneltest.Subject(w.root), reader.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	mate, mateSession := w.user("mate")
	w.member(srv, mate, "control.console", "server.settings.rename")
	painter, painterSession := w.user("painter")
	w.member(srv, painter, "server.settings.change_icon")
	_, stranger := w.user("stranger")
	const ok, no, hidden = http.StatusOK, http.StatusForbidden, http.StatusNotFound
	for _, c := range []struct {
		name, cookie string
		read, change int
	}{
		{"owner", w.ownerSession, ok, ok},
		{"root without own access", w.admin, ok, ok},
		{"subuser without the key", mateSession, ok, no},
		{"subuser with the key", painterSession, ok, ok},
		{"admin who reads servers", w.p.Login(reader), hidden, hidden},
		{"stranger", stranger, hidden, hidden},
		{"no session", "", http.StatusUnauthorized, http.StatusUnauthorized},
	} {
		server := w.do(c.cookie, http.MethodGet, w.clientPath(srv, ""), nil)
		if server.Status != c.read {
			t.Errorf("%s: getServer is %d, want %d", c.name, server.Status, c.read)
		}
		if res := w.do(c.cookie, http.MethodGet, w.clientPath(srv, "/icon"), nil); res.Status != c.read {
			t.Errorf("%s reads: %d %s, want %d", c.name, res.Status, res.Body, c.read)
		}
		deleted := c.change
		if deleted == ok {
			deleted = http.StatusNoContent
		}
		for _, r := range []struct {
			method, path string
			body         any
			want         int
		}{
			{http.MethodPut, "", icontest.WebP(32, 32), c.change},
			{http.MethodPost, "/fetch", map[string]any{"url": "https://example.com/icon.png"}, c.change},
			{http.MethodDelete, "", nil, deleted},
		} {
			if res := w.do(c.cookie, r.method, w.clientPath(srv, "/icon"+r.path), r.body); res.Status != r.want {
				t.Errorf("%s %s%s: %d %s, want %d", c.name, r.method, r.path, res.Status, res.Body, r.want)
			}
		}
	}
	wantStatus(t, "unknown server", w.do(w.admin, http.MethodGet, w.clientPath(ids.New(ids.Server), "/icon"), nil), hidden, "not_found")

	// The admin list names an icon only to a caller who can read it.
	w.upload(w.admin, w.eggPath(), 32)
	listed := func(cookie string) bool {
		t.Helper()
		var list struct {
			Data []struct {
				Effective *time.Time `json:"effective_icon_updated_at"`
			} `json:"data"`
		}
		w.do(cookie, http.MethodGet, "/api/application/servers", nil).JSON(t, &list)
		if len(list.Data) != 1 {
			t.Fatalf("admin list: %d servers", len(list.Data))
		}
		return list.Data[0].Effective != nil
	}
	readerSession := w.p.Login(reader)
	if !listed(w.admin) || listed(readerSession) {
		t.Errorf("listed: root %v, admin who reads servers %v; want true, false", listed(w.admin), listed(readerSession))
	}
	w.member(srv, reader, "control.console")
	if !listed(readerSession) {
		t.Error("not listed for an admin who is a member")
	}
}

// An upload counts against its own limit per caller, for server and egg
// icons together (S-09): nobody can keep the decoder busy for the others.
//
// Task: TASK-0571
func TestAttackIconUploadLimit(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	path := w.clientPath(srv, "/icon")
	upload := func(cookie, path string) paneltest.Response {
		return w.do(cookie, http.MethodPut, path, icontest.WebP(32, 32))
	}
	for n := range icon.UploadLimit {
		if n%2 == 0 {
			wantStatus(t, "server upload", upload(w.admin, path), http.StatusOK, "")
		} else {
			wantStatus(t, "egg upload", upload(w.admin, w.eggPath()), http.StatusOK, "")
		}
	}
	res := upload(w.admin, path)
	wantStatus(t, "over the limit", res, http.StatusTooManyRequests, "rate_limited")
	if res.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	wantStatus(t, "another caller", upload(w.ownerSession, path), http.StatusOK, "")
}

// An icon is panel data: it can change during a transfer and while the node
// is in maintenance, but not while the server restores or is suspended.
//
// Task: TASK-0571
func TestServerIconStates(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	path := w.clientPath(srv, "/icon")
	change := func(state string, upload, remove int, code string) {
		t.Helper()
		wantStatus(t, state+": upload", w.do(w.ownerSession, http.MethodPut, path, icontest.WebP(32, 32)), upload, code)
		wantStatus(t, state+": fetch", w.do(w.ownerSession, http.MethodPost, path+"/fetch", map[string]any{"url": "https://example.com/icon.png"}), upload, code)
		wantStatus(t, state+": delete", w.do(w.ownerSession, http.MethodDelete, path, nil), remove, code)
	}
	w.exec("UPDATE infra.nodes SET maintenance_mode = true WHERE id = $1", w.d.NodeID)
	change("maintenance", http.StatusOK, http.StatusNoContent, "")
	other, _ := w.p.CreateNode("other")
	w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
		VALUES ($1, $2, $3, $4, 'streaming', false, false, now())`, ids.New(ids.Transfer), srv, w.d.NodeID, other)
	change("transfer", http.StatusOK, http.StatusNoContent, "")
	w.exec("DELETE FROM servers.transfers")

	w.upload(w.ownerSession, path, 32)
	w.exec("UPDATE servers.servers SET restore_state = 'running' WHERE id = $1", srv)
	change("restore", http.StatusConflict, http.StatusConflict, "server_restoring")
	wantStatus(t, "restore: read", w.do(w.ownerSession, http.MethodGet, path, nil), http.StatusOK, "")
	w.exec("UPDATE servers.servers SET restore_state = NULL, suspended_at = now() WHERE id = $1", srv)
	change("suspended", http.StatusConflict, http.StatusConflict, "server_suspended")
	wantStatus(t, "suspended: read", w.do(w.ownerSession, http.MethodGet, path, nil), http.StatusConflict, "server_suspended")
	if w.stored(srv) != 1 {
		t.Error("a refused change removed the icon")
	}
}

// A fetch reaches neither a private address nor the public address of a node
// or an allocation. It says nothing about the target, logs no URL and counts
// against one limit together with the caller's egg fetches (S-09, S-13, S-15).
//
// Task: TASK-0571
func TestAttackServerIconFetch(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	const marker = "FETCH-CANARY"
	fetch := func(cookie, url string) paneltest.Response {
		return w.do(cookie, http.MethodPost, w.clientPath(srv, "/icon/fetch"), map[string]any{"url": url})
	}
	wantStatus(t, "fetch", fetch(w.ownerSession, "https://example.com/icon.png?t="+marker), http.StatusOK, "")
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsIconUpdate, activitytest.Server(srv), activitytest.Props(map[string]any{"source": "url"}))

	const node, alloc = "93.184.215.20", "93.184.215.21"
	w.web.Resolve("node.example", node)
	w.web.Resolve("inside.example", "192.168.0.10")
	w.web.Route(node + ":443")
	w.web.Route(alloc + ":443")
	w.exec("UPDATE infra.nodes SET public_url = 'https://node.example:8443' WHERE id = $1", w.d.NodeID)
	w.mustAllocs(alloc, "25565")
	dials := len(w.web.Dials())
	for _, url := range []string{"https://127.0.0.1/" + marker, "https://169.254.169.254/" + marker, "https://inside.example/" + marker,
		"https://node.example/icon.png?t=" + marker, "https://" + node + "/icon.png?t=" + marker, "https://" + alloc + "/icon.png?t=" + marker} {
		if res := fetch(w.ownerSession, url); res.Status != http.StatusBadGateway || res.Code() != "icon_fetch_failed" ||
			strings.Contains(string(res.Body), marker) || strings.Contains(string(res.Body), "node.example") {
			t.Errorf("%s: %d %s", url, res.Status, res.Body)
		}
	}
	if n := len(w.web.Dials()); n != dials {
		t.Errorf("%d connections to refused addresses", n-dials)
	}
	for n := 7; n < icon.FetchLimit; n++ {
		wantStatus(t, "fetch within the limit", fetch(w.ownerSession, "https://example.com/icon.png"), http.StatusOK, "")
	}
	res := fetch(w.ownerSession, "https://example.com/icon.png")
	wantStatus(t, "over the limit", res, http.StatusTooManyRequests, "rate_limited")
	if res.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}

	// Another caller has their own limit, for server and egg icons together.
	for n := range icon.FetchLimit {
		if n%2 == 0 {
			res = fetch(w.admin, "https://example.com/icon.png")
		} else {
			res = w.do(w.admin, http.MethodPost, w.eggPath()+"/fetch", map[string]any{"url": "https://example.com/icon.png"})
		}
		wantStatus(t, "fetch of another caller", res, http.StatusOK, "")
	}
	wantStatus(t, "server and egg fetches over the limit", fetch(w.admin, "https://example.com/icon.png"), http.StatusTooManyRequests, "rate_limited")
	if strings.Contains(w.p.Logs.String(), marker) {
		t.Error("the log holds the URL")
	}
	if n := w.count("SELECT count(*) FROM activity.events x WHERE to_jsonb(x)::text LIKE '%' || $1 || '%'", marker); n != 0 {
		t.Errorf("%d events hold the URL", n)
	}
}

// The addresses no icon fetch may reach: a node name that does not exist
// has none, any other failed lookup is an error.
//
// Task: TASK-0571
func TestNodeAddresses(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	w.web.Resolve("node.example", "93.184.215.20", "2606:2800:21f:cb07::1")
	names := map[string]string{"named": "https://node.example:8443", "gone": "https://gone.example", "by address": "https://[2606:2800:21f:cb07::2]:8443"}
	for name, url := range names {
		id, _ := w.p.CreateNode(name)
		w.exec("UPDATE infra.nodes SET public_url = $2 WHERE id = $1", id, url)
	}
	w.mustAllocs("203.0.113.9", "25565")
	got, err := w.p.App.Infra.NodeAddresses(t.Context(), w.web.Config.Resolver)
	if err != nil {
		t.Fatal(err)
	}
	have := map[netip.Addr]bool{}
	for _, a := range got {
		have[a] = true
	}
	for _, a := range []string{"93.184.215.20", "2606:2800:21f:cb07::1", "2606:2800:21f:cb07::2", "203.0.113.9"} {
		if !have[netip.MustParseAddr(a)] {
			t.Errorf("%s is missing in %v", a, got)
		}
	}
	// A resolver without an answer: servers_test's fakeResolver fails with an
	// error that is no "not found".
	if got, err := w.p.App.Infra.NodeAddresses(t.Context(), &fakeResolver{}); err == nil {
		t.Errorf("a failed lookup answers %v", got)
	}
}

// Deleting a server removes its icon.
//
// Task: TASK-0571
func TestServerIconDeletedWithServer(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	w.p.App.Servers.SetSender(&recordingSender{})
	srv := w.newServer()
	w.upload(w.ownerSession, w.clientPath(srv, "/icon"), 32)
	cmd := w.mustDelete(srv, false)
	wantStatus(t, "icon while deleting", w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, "/icon"), nil), http.StatusNotFound, "not_found")
	w.mustProcess(paneltest.Result(cmd, ""))
	if w.exists(srv) || w.count("SELECT count(*) FROM servers.server_icons") != 0 {
		t.Error("the icon outlives its server")
	}
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
