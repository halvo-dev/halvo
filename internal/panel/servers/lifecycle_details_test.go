package servers_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0005 AC-18 (D24, D25, D53): admin details (name, description with
// its limits, external_id uniqueness, owner change with the new owner's
// membership removed, RevokeServer, the old owner's 404 and the
// generation unchanged), the client rename with server.settings.rename and
// the client reinstall on the admin's command path.
// AC: SPEC-0005 AC-18
func TestDetailsAndSettings(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	other := w.ownedServer(nil)
	details := func(id string, body map[string]any) paneltest.Response {
		return w.do(w.admin, http.MethodPatch, w.adminPath(id, "/details"), body)
	}
	gen := w.gen(srv)

	res := details(srv, map[string]any{"name": "Lobby", "description": "Line one\nline two", "external_id": "billing:42"})
	okStatus(t, "details", res, http.StatusOK)
	wantJSONKeys(t, "ServerDetailsResult", res, "id", "name", "description", "external_id", "owner_id", "crash_policy", "crash_policy_sources", "oom_killer", "timezone", "autostart")
	var out struct {
		Name, Description string
		ExternalID        *string `json:"external_id"`
	}
	res.JSON(t, &out)
	if out.Name != "Lobby" || out.Description != "Line one\nline two" || out.ExternalID == nil || *out.ExternalID != "billing:42" {
		t.Fatalf("details result %+v", out)
	}
	if w.gen(srv) != gen {
		t.Fatal("details bumped the generation (D7: not daemon-relevant)")
	}
	// SPEC-0008 D3, D6: the changed field names, never the values.
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerDetails, activitytest.Server(srv), activitytest.HasSubject("server", srv),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"changed": []string{"name", "description", "external_id"}}))
	if s := w.server(srv); s["description"] != "Line one\nline two" || s["name"] != "Lobby" {
		t.Fatalf("Server: %v %v", s["name"], s["description"])
	}
	for name, body := range map[string]map[string]any{
		"501 characters":    {"description": strings.Repeat("d", 501)},
		"control character": {"description": "tab\there"},
		"empty name":        {"name": ""},
		"65 character name": {"name": strings.Repeat("n", 65)},
		"external_id form":  {"external_id": "no spaces"},
		"external_id long":  {"external_id": strings.Repeat("x", 65)},
		"unknown member":    {"egg_id": "egg_x"},
		"malformed owner":   {"owner_id": "root"},
	} {
		wantStatus(t, name, details(srv, body), http.StatusUnprocessableEntity, "validation_failed")
	}
	wantPointer(t, details(srv, map[string]any{}), "/")
	wantStatus(t, "500 characters", details(srv, map[string]any{"description": strings.Repeat("ä", 500)}), http.StatusOK, "")
	// external_id is unique (409 /external_id); null clears it.
	res = details(other, map[string]any{"external_id": "billing:42"})
	wantStatus(t, "external_id taken", res, http.StatusConflict, "conflict")
	wantPointer(t, res, "/external_id")
	wantStatus(t, "clear", details(srv, map[string]any{"external_id": nil}), http.StatusOK, "")
	wantStatus(t, "free again", details(other, map[string]any{"external_id": "billing:42"}), http.StatusOK, "")
	wantStatus(t, "unknown owner", details(srv, map[string]any{"owner_id": "usr_01m834d12we2e8b2v8d8353hcz"}), http.StatusUnprocessableEntity, "validation_failed")

	// Owner change: the new owner's membership is removed, every session of
	// the server is revoked, the old owner loses the server.
	next, nextSession := w.user("next")
	w.member(srv, next, "server.console.read")
	gg, entries := w.grantGeneration(srv)
	gen = w.gen(srv)
	wantStatus(t, "owner change", details(srv, map[string]any{"owner_id": next.ID}), http.StatusOK, "")
	if n := w.count("SELECT count(*) FROM authz.subusers WHERE server_id = $1", srv); n != 0 {
		t.Fatalf("the new owner's membership stayed (%d)", n)
	}
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg+1 || e2 != entries+1 {
		t.Fatalf("revocation: gg %d→%d entries %d→%d", gg, gg2, entries, e2)
	}
	if w.gen(srv) != gen {
		t.Fatal("owner change bumped the generation")
	}
	wantStatus(t, "old owner", w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil), http.StatusNotFound, "not_found")
	var s struct {
		Access string `json:"access"`
	}
	w.do(nextSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(t, &s)
	if s.Access != "owner" {
		t.Fatalf("new owner access %q", s.Access)
	}
	// Same owner again: nothing revoked.
	gg, entries = w.grantGeneration(srv)
	wantStatus(t, "same owner", details(srv, map[string]any{"owner_id": next.ID}), http.StatusOK, "")
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg || e2 != entries {
		t.Fatal("an unchanged owner revoked")
	}
	// Non-root admins without admin.servers.details: 403 before the body.
	wantStatus(t, "owner as admin", w.do(nextSession, http.MethodPatch, w.adminPath(srv, "/details"), "{"), http.StatusForbidden, "forbidden")

	// Client rename (server.settings.rename) by a subuser.
	mate, mateSession := w.user("mate")
	w.member(other, mate, "server.settings.rename")
	settings := func(cookie, id string, body any) paneltest.Response {
		return w.do(cookie, http.MethodPatch, w.clientPath(id, "/settings"), body)
	}
	res = settings(mateSession, other, map[string]any{"name": "Renamed", "description": "by a subuser"})
	okStatus(t, "subuser rename", res, http.StatusOK)
	wantJSONKeys(t, "ServerSettingsResult", res, "name", "description")
	if s := w.server(other); s["name"] != "Renamed" || s["description"] != "by a subuser" {
		t.Fatalf("after rename: %v", s)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsRename, activitytest.Server(other), activitytest.Actor(genactivity.UserActor, mate.ID),
		activitytest.Admin(false), activitytest.Props(map[string]any{"old_name": "s", "new_name": "Renamed"}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsDescription, activitytest.Server(other), activitytest.Actor(genactivity.UserActor, mate.ID))
	wantStatus(t, "settings 501", settings(mateSession, other, map[string]any{"description": strings.Repeat("d", 501)}), http.StatusUnprocessableEntity, "")
	wantStatus(t, "settings unknown member", settings(mateSession, other, map[string]any{"external_id": "x"}), http.StatusUnprocessableEntity, "")
	// Without the permission: 403; a stranger: 404.
	plain, plainSession := w.user("plain")
	w.member(other, plain, "server.console.read")
	wantStatus(t, "without rename", settings(plainSession, other, map[string]any{"name": "x"}), http.StatusForbidden, "forbidden")
	_, strangerSession := w.user("stranger")
	wantStatus(t, "stranger", settings(strangerSession, other, map[string]any{"name": "x"}), http.StatusNotFound, "not_found")
	// 10 per minute per server (§ Behavior 7.1); the first rename counted.
	for range 9 {
		wantStatus(t, "within the rate", settings(mateSession, other, map[string]any{"name": "n"}), http.StatusOK, "")
	}
	wantStatus(t, "over the rate", settings(mateSession, other, map[string]any{"name": "n"}), http.StatusTooManyRequests, "rate_limited")

	// Client reinstall (server.settings.reinstall): the admin's command path.
	fixer, fixerSession := w.user("fixer")
	w.member(other, fixer, "server.settings.reinstall")
	wantStatus(t, "reinstall without permission", w.do(plainSession, http.MethodPost, w.clientPath(other, "/reinstall"), nil), http.StatusForbidden, "forbidden")
	res = w.do(fixerSession, http.MethodPost, w.clientPath(other, "/reinstall"), nil)
	okStatus(t, "client reinstall", res, http.StatusAccepted)
	cmd := commandID(t, res)
	if a := w.text("SELECT action FROM servers.commands WHERE id = $1", cmd); a == nil || *a != "reinstall" {
		t.Fatalf("client reinstall queued %v", a)
	}
	if st := w.text("SELECT install_state FROM servers.servers WHERE id = $1", other); st == nil || *st != "pending" {
		t.Fatalf("install state after reinstall %v", st)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerReinstall, activitytest.Server(other), activitytest.Actor(genactivity.UserActor, fixer.ID), activitytest.Admin(false))
	wantStatus(t, "reinstall while installing", w.do(fixerSession, http.MethodPost, w.clientPath(other, "/reinstall"), nil), http.StatusConflict, "server_installing")
}

// SPEC-0005 AC-18 / S-03 rollback: an owner change whose transaction fails
// keeps the owner, the membership and the grant generation.
// AC: SPEC-0005 AC-18
func TestOwnerChangeRollback(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	next, _ := w.user("next")
	w.member(srv, next)
	gg, entries := w.grantGeneration(srv)
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return errors.New("forced failure") })
	res := w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/details"), map[string]any{"owner_id": next.ID})
	w.p.App.Servers.SetBeforeCommit(nil)
	wantStatus(t, "forced failure", res, http.StatusInternalServerError, "internal")
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg || e2 != entries {
		t.Fatal("the revocation survived the rollback")
	}
	if owner := w.text("SELECT owner_id FROM servers.servers WHERE id = $1", srv); *owner != w.owner.ID {
		t.Fatal("the owner change survived the rollback")
	}
	if n := w.count("SELECT count(*) FROM authz.subusers WHERE server_id = $1", srv); n != 1 {
		t.Fatal("the membership removal survived the rollback")
	}
}

// SPEC-0005 AC-20 (D29, D30, S-03): suspending a running server revokes,
// bumps the generation and queues StopServer in one transaction; every
// client operation except GET is 409 server_suspended (D76 also permits
// root-admin stop/kill),
// files and console credentials are refused; admin details, startup and
// allocations stay allowed, reinstall is refused; unsuspend keeps a failed
// install and starts nothing. A failing transaction keeps everything.
// AC: SPEC-0005 AC-20
func TestSuspension(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	w.exec("UPDATE servers.servers SET runtime_state = 'running' WHERE id = $1", srv)
	suspend := func(v bool) paneltest.Response {
		return w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": v})
	}
	gg, entries := w.grantGeneration(srv)
	gen := w.gen(srv)

	// Rollback first: nothing of the suspension survives.
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return errors.New("forced failure") })
	wantStatus(t, "forced failure", suspend(true), http.StatusInternalServerError, "internal")
	w.p.App.Servers.SetBeforeCommit(nil)
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg || e2 != entries || w.gen(srv) != gen || len(w.commands(srv)) != 1 {
		t.Fatal("a rolled back suspension left state behind")
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminServerSuspend) // D6: no event without its change

	res := suspend(true)
	okStatus(t, "suspend", res, http.StatusOK)
	wantJSONKeys(t, "SuspensionResult", res, "suspended", "generation", "stop_command_id")
	var out struct {
		Suspended  bool
		Generation int64
		Stop       *string `json:"stop_command_id"`
	}
	res.JSON(t, &out)
	if !out.Suspended || out.Generation != gen+1 || out.Stop == nil {
		t.Fatalf("suspension result %+v", out)
	}
	if a := w.text("SELECT action FROM servers.commands WHERE id = $1", *out.Stop); *a != "stop" {
		t.Fatalf("stop command action %s", *a)
	}
	if gg2, e2 := w.grantGeneration(srv); gg2 != gg+1 || e2 != entries+1 {
		t.Fatalf("suspension revocation: gg %d→%d entries %d→%d", gg, gg2, entries, e2)
	}
	// Idempotent: a second suspend changes nothing.
	wantStatus(t, "suspend again", suspend(true), http.StatusOK, "")
	if w.gen(srv) != gen+1 {
		t.Fatal("a repeated suspend bumped the generation")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerSuspend, activitytest.Server(srv), activitytest.HasSubject("server", srv), activitytest.Actor(genactivity.UserActor, w.root.ID))

	// GET works; other client operations are 409 except root stop/kill (D76).
	wantStatus(t, "GET server", w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil), http.StatusOK, "")
	var view struct {
		Suspended bool     `json:"suspended"`
		Perms     []string `json:"effective_permissions"`
	}
	w.do(w.ownerSession, http.MethodGet, w.clientPath(srv, ""), nil).JSON(t, &view)
	if !view.Suspended || len(view.Perms) != 1 || view.Perms[0] != "server.details.read" {
		t.Fatalf("suspended view %+v", view)
	}
	for _, c := range []struct {
		method, suffix string
		body           any
	}{
		{http.MethodPost, "/power", map[string]string{"action": "start"}},
		{http.MethodPost, "/power", map[string]string{"action": "restart"}},
		{http.MethodPost, "/power", map[string]string{"action": "stop"}},
		{http.MethodPost, "/power", map[string]string{"action": "kill"}},
		{http.MethodGet, "/startup", nil},
		{http.MethodPatch, "/startup", map[string]any{"variables": map[string]string{}}},
		{http.MethodPatch, "/settings", map[string]any{"name": "x"}},
		{http.MethodPost, "/reinstall", nil},
		{http.MethodPost, "/console-token", nil},
		{http.MethodPost, "/files-token", map[string]string{"access": "read"}},
		{http.MethodGet, "/sftp", nil},
		{http.MethodGet, "/allocations", nil},
		{http.MethodGet, "/subusers", nil},
	} {
		for who, cookie := range map[string]string{"owner": w.ownerSession, "root": w.admin} {
			res := w.do(cookie, c.method, w.clientPath(srv, c.suffix), c.body)
			if action, ok := c.body.(map[string]string); who == "root" && c.suffix == "/power" && ok && (action["action"] == "stop" || action["action"] == "kill") {
				okStatus(t, "root "+action["action"]+" while suspended", res, http.StatusAccepted)
				continue
			}
			wantStatus(t, who+" "+c.method+" "+c.suffix+" while suspended", res, http.StatusConflict, "server_suspended")
		}
	}
	// Admin details, startup and allocations stay allowed; reinstall not.
	wantStatus(t, "admin details", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/details"), map[string]any{"name": "s"}), http.StatusOK, "")
	wantStatus(t, "admin startup", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"),
		map[string]any{"expected_generation": w.config(srv), "variables": map[string]string{"HALVO_TEST_GREETING": "hi"}}), http.StatusOK, "")
	wantStatus(t, "admin allocations", w.build(srv, map[string]any{}), http.StatusOK, "")
	wantStatus(t, "admin reinstall", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/reinstall"), nil), http.StatusConflict, "server_suspended")
	wantStatus(t, "admin startup reinstall", w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/startup"),
		map[string]any{"expected_generation": w.config(srv), "reinstall": true}), http.StatusConflict, "server_suspended")

	// Unsuspend keeps a failed install and starts nothing.
	w.exec("UPDATE servers.servers SET install_state = 'failed', install_error_code = 'install_failed', runtime_state = 'offline' WHERE id = $1", srv)
	cmds := len(w.commands(srv))
	gen = w.gen(srv)
	res = suspend(false)
	okStatus(t, "unsuspend", res, http.StatusOK)
	res.JSON(t, &out)
	if out.Suspended || out.Generation != gen+1 || out.Stop != nil {
		t.Fatalf("unsuspend result %+v", out)
	}
	if st := w.text("SELECT install_state FROM servers.servers WHERE id = $1", srv); *st != "failed" {
		t.Fatalf("unsuspend changed install_state to %s", *st)
	}
	if len(w.commands(srv)) != cmds {
		t.Fatal("unsuspend queued a command")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerUnsuspend, activitytest.Server(srv), activitytest.HasSubject("server", srv))
	// Suspending an offline server queues no stop.
	res = suspend(true)
	res.JSON(t, &out)
	if out.Stop != nil {
		t.Fatal("suspending an offline server queued a stop")
	}
	wantStatus(t, "bad body", w.do(w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{}), http.StatusUnprocessableEntity, "")
}

// SPEC-0005 AC-22 (D28): the install-state toggle without an open install
// (succeeded, failed with install_state_overridden) and with one (409).
// AC: SPEC-0005 AC-22
func TestInstallStateToggle(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	toggle := func(v bool) paneltest.Response {
		return w.do(w.admin, http.MethodPost, w.adminPath(srv, "/install-state"), map[string]any{"installed": v})
	}
	res := toggle(false)
	okStatus(t, "installed false", res, http.StatusOK)
	wantJSONKeys(t, "InstallStateResult", res, "install_state", "install_error_type")
	var out struct {
		State string  `json:"install_state"`
		Type  *string `json:"install_error_type"`
	}
	res.JSON(t, &out)
	if out.State != "failed" || out.Type == nil || *out.Type != "urn:halvo:problem:install_state_overridden" {
		t.Fatalf("installed false: %+v", out)
	}
	res = toggle(true)
	res.JSON(t, &out)
	if out.State != "succeeded" || out.Type != nil {
		t.Fatalf("installed true: %+v", out)
	}
	// SPEC-0008 D56: admin:server.install-state with the new state.
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerInstallState, activitytest.Server(srv), activitytest.Prop("state", "failed"))
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerInstallState, activitytest.Server(srv), activitytest.Prop("state", "succeeded"))
	w.exec("UPDATE servers.servers SET install_state = 'running' WHERE id = $1", srv)
	wantStatus(t, "open install", toggle(true), http.StatusConflict, "server_installing")
	w.exec("UPDATE servers.servers SET install_state = 'pending' WHERE id = $1", srv)
	wantStatus(t, "pending install", toggle(false), http.StatusConflict, "server_installing")
	_, ownerSession := w.owner, w.ownerSession
	wantStatus(t, "non-admin", w.do(ownerSession, http.MethodPost, w.adminPath(srv, "/install-state"), map[string]any{"installed": true}), http.StatusForbidden, "forbidden")
}

// SPEC-0005 AC-24 (D22): the admin list searches name, ID prefix,
// external ID and ip:port, pages with a cursor, excludes tombstones and
// needs admin.servers.read.
// AC: SPEC-0005 AC-24
func TestAdminServerList(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "25565-25566")
	a := w.mustCreateWith(explicit(w.alloc("203.0.113.9", 25565)), map[string]any{"name": "Survival Main", "owner_id": w.owner.ID})
	b := w.ownedServer(map[string]any{"name": "Creative"})
	c := w.ownedServer(map[string]any{"name": "Lobby 100%"})
	tomb := w.ownedServer(map[string]any{"name": "Survival old"})
	w.exec("UPDATE servers.servers SET external_id = 'whmcs-7' WHERE id = $1", b)
	w.exec("UPDATE servers.servers SET deletion_state = 'forced' WHERE id = $1", tomb)
	list := func(q string) []string {
		t.Helper()
		res := w.do(w.admin, http.MethodGet, "/api/application/servers?limit=100"+q, nil)
		okStatus(t, "list "+q, res, http.StatusOK)
		var l struct {
			Data []struct {
				ID      string `json:"id"`
				Primary *struct {
					IP   string `json:"ip"`
					Port int    `json:"port"`
				} `json:"primary_allocation"`
				Deletion *string `json:"deletion_state"`
			} `json:"data"`
		}
		res.JSON(t, &l)
		var out []string
		for _, d := range l.Data {
			out = append(out, d.ID)
			if d.ID == a && (d.Primary == nil || d.Primary.IP != "203.0.113.9" || d.Primary.Port != 25565) {
				t.Fatalf("primary of %s: %+v", a, d.Primary)
			}
		}
		return out
	}
	eq := func(what string, got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
	all := list("")
	for _, id := range all {
		if id == tomb {
			t.Fatal("a tombstone is listed")
		}
	}
	if len(all) != 3 {
		t.Fatalf("all: %v", all)
	}
	eq("name", list("&query=survival"), a)
	eq("name with LIKE metacharacters", list("&query=100%25"), c)
	eq("external id", list("&query=whmcs-7"), b)
	eq("ip:port", list("&query=203.0.113.9:25565"), a)
	eq("ID prefix", list("&query="+b[:20]), withPrefix(b[:20], sortIDs(a, b, c)...)...)
	eq("node filter", list("&node_id="+w.d.NodeID), all...)
	// Pagination.
	res := w.do(w.admin, http.MethodGet, "/api/application/servers?limit=2", nil)
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Next *string `json:"next_cursor"`
	}
	res.JSON(t, &page)
	if len(page.Data) != 2 || page.Next == nil {
		t.Fatalf("page 1: %s", res.Body)
	}
	res = w.do(w.admin, http.MethodGet, "/api/application/servers?limit=2&cursor="+*page.Next, nil)
	res.JSON(t, &page)
	if len(page.Data) != 1 || page.Next != nil {
		t.Fatalf("page 2: %s", res.Body)
	}
	wantStatus(t, "query too long", w.do(w.admin, http.MethodGet, "/api/application/servers?query="+strings.Repeat("q", 129), nil), http.StatusUnprocessableEntity, "")
	wantStatus(t, "non-admin", w.do(w.ownerSession, http.MethodGet, "/api/application/servers", nil), http.StatusForbidden, "forbidden")
}

func sortIDs(ids ...string) []string {
	out := append([]string{}, ids...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// withPrefix keeps the IDs with prefix; the IDs of one test share their
// time-ordered prefix, so the expectation is computed, not assumed.
func withPrefix(prefix string, ids ...string) []string {
	var out []string
	for _, id := range ids {
		if strings.HasPrefix(id, prefix) {
			out = append(out, id)
		}
	}
	return out
}

// D65 (cross-review H1): 64 CJK code points (the API bound) are 192 bytes,
// over the 191-byte name property; both renames succeed and the events
// hold the name cut at a code point boundary.
func TestRenameMultibyteNameRecorded(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	rename := func(name string) {
		t.Helper()
		okStatus(t, "rename", w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/settings"), map[string]any{"name": name}), http.StatusOK)
	}
	rename(strings.Repeat("名", 64))
	rename("Renamed")
	cut := strings.Repeat("名", 63)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsRename, activitytest.Server(srv), activitytest.Props(map[string]any{"old_name": "s", "new_name": cut}))
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerSettingsRename, activitytest.Server(srv), activitytest.Props(map[string]any{"old_name": cut, "new_name": "Renamed"}))
}
