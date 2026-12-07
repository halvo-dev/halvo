package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// subWorld is one server of an owner on an enrolled node, with sessions.
type subWorld struct {
	p        *paneltest.Panel
	admin    string // root admin session
	root     paneltest.User
	owner    paneltest.User
	ownerS   string
	nodeID   string
	serverID string
}

func newSubWorld(t *testing.T) *subWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &subWorld{p: p, root: p.CreateUser("root", true), owner: p.CreateUser("owner", false)}
	w.admin, w.ownerS = p.Login(w.root), p.Login(w.owner)
	d := p.EnrollNode("subusers")
	d.MustHello(t)
	w.nodeID = d.NodeID
	w.serverID, _ = p.CreateServer(w.admin, d.NodeID, w.owner.ID)
	return w
}

func (w *subWorld) path(rest string) string { return "/api/client/servers/" + w.serverID + rest }

type subuserBody struct {
	ID          string   `json:"id"`
	Email       string   `json:"email"`
	Permissions []string `json:"permissions"`
}

// add creates a subuser as session and requires 201.
func (w *subWorld) add(t *testing.T, session, email string, perms ...string) subuserBody {
	t.Helper()
	if perms == nil {
		perms = []string{}
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: session,
		Body: map[string]any{"email": email, "permissions": perms}})
	if res.Status != http.StatusCreated {
		t.Fatalf("add %s: %d %s", email, res.Status, res.Body)
	}
	var b subuserBody
	res.JSON(t, &b)
	return b
}

func (w *subWorld) grantGeneration(t *testing.T) int64 {
	t.Helper()
	var gg int64
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT grant_generation FROM servers.servers WHERE id = $1", w.serverID).Scan(&gg); err != nil {
		t.Fatal(err)
	}
	return gg
}

type serverView struct {
	ID                   string   `json:"id"`
	Access               string   `json:"access"`
	SubuserID            *string  `json:"subuser_id"`
	EffectivePermissions []string `json:"effective_permissions"`
	Suspended            bool     `json:"suspended"`
}

func (w *subWorld) get(t *testing.T, session string) (serverView, paneltest.Response) {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path(""), Cookie: session})
	var v serverView
	if res.Status == http.StatusOK {
		res.JSON(t, &v)
	}
	return v, res
}

func (w *subWorld) list(t *testing.T, session string) []serverView {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers?limit=100", Cookie: session})
	if res.Status != http.StatusOK {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	var l struct {
		Data []serverView `json:"data"`
	}
	res.JSON(t, &l)
	return l.Data
}

func serverKeys() []string {
	var out []string
	for _, p := range permissions.All() {
		if d, ok := permissions.Describe(p); ok && d.Scope == permissions.ServerScope {
			out = append(out, string(p))
		}
	}
	return out
}

var subuserIDPattern = regexp.MustCompile(`^sub_[0-9a-z]{26}$`)

// SPEC-0005 AC-16 (§ Behavior 4, D16, D21, D22, D52): the subuser
// operations over authz.Subusers with {subuser_id}; no user ID in any
// response; 404 for strangers and subusers of another server; the granting
// rule with 403 pointers; self-removal through Server.subuser_id without
// server.subusers.delete; listServers with access.
// AC: SPEC-0005 AC-04
// AC: SPEC-0005 AC-16
func TestSubuserHTTP(t *testing.T) {
	w := newSubWorld(t)
	ctx := context.Background()
	friend := w.p.CreateUser("friend", false)
	helper := w.p.CreateUser("helper", false)
	stranger := w.p.CreateUser("stranger", false)
	friendS, helperS, strangerS := w.p.Login(friend), w.p.Login(helper), w.p.Login(stranger)
	other, _ := w.p.CreateServer(w.admin, w.nodeID, w.owner.ID)

	// The owner adds an existing account; the email is trimmed and lowercased.
	f := w.add(t, w.ownerS, "  FRIEND@example.test ", "server.console.read", "server.files.read")
	if !subuserIDPattern.MatchString(f.ID) || f.Email != friend.Email || !slices.Equal(f.Permissions, []string{"server.console.read", "server.files.read"}) {
		t.Fatalf("created %+v", f)
	}
	// helper may manage subusers but holds no files keys.
	h := w.add(t, w.ownerS, helper.Email, "server.subusers.read", "server.subusers.create", "server.subusers.update", "server.console.read")

	// List: ordered by email, never a user ID.
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path("/subusers"), Cookie: w.ownerS})
	if res.Status != http.StatusOK {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	for _, id := range []string{friend.ID, helper.ID, w.owner.ID} {
		if bytes.Contains(res.Body, []byte(id)) {
			t.Fatalf("list leaks a user ID: %s", res.Body)
		}
	}
	var l struct {
		Data []subuserBody `json:"data"`
	}
	res.JSON(t, &l)
	if len(l.Data) != 2 || l.Data[0].Email != friend.Email || l.Data[1].Email != helper.Email {
		t.Fatalf("list %+v", l.Data)
	}

	// 404 for a stranger and for a subuser of another server (P-PERM-04),
	// also on a membership ID of the right server.
	for name, req := range map[string]paneltest.Request{
		"stranger list":         {Method: http.MethodGet, Path: w.path("/subusers"), Cookie: strangerS},
		"stranger delete":       {Method: http.MethodDelete, Path: w.path("/subusers/" + f.ID), Cookie: strangerS},
		"other server list":     {Method: http.MethodGet, Path: "/api/client/servers/" + other + "/subusers", Cookie: friendS},
		"other server path":     {Method: http.MethodDelete, Path: "/api/client/servers/" + other + "/subusers/" + f.ID, Cookie: w.ownerS},
		"unknown membership":    {Method: http.MethodDelete, Path: w.path("/subusers/sub_00000000000000000000000000"), Cookie: w.ownerS},
		"other server get":      {Method: http.MethodGet, Path: "/api/client/servers/" + other, Cookie: friendS},
		"stranger update":       {Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: strangerS, Body: map[string]any{"permissions": []string{}}},
		"other server create":   {Method: http.MethodPost, Path: "/api/client/servers/" + other + "/subusers", Cookie: helperS, Body: map[string]any{"email": "x@example.test", "permissions": []string{}}},
		"other server membersh": {Method: http.MethodPatch, Path: "/api/client/servers/" + other + "/subusers/" + f.ID, Cookie: w.ownerS, Body: map[string]any{"permissions": []string{}}},
	} {
		if res := w.p.Do(req); res.Status != http.StatusNotFound || res.Code() != "not_found" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// A subuser without server.subusers.read: 403 (it sees the server).
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path("/subusers"), Cookie: friendS}); res.Status != http.StatusForbidden {
		t.Errorf("friend list: %d %s", res.Status, res.Body)
	}

	// Granting rule (D16) at the HTTP layer: helper cannot add or remove a
	// key it does not hold (403 with the pointer), cannot edit itself.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: helperS,
		Body: map[string]any{"email": "new@example.test", "permissions": []string{"server.console.read", "server.files.delete"}}})
	if res.Status != http.StatusForbidden || res.Code() != "forbidden" || !strings.Contains(string(res.Body), `"pointer":"/permissions/1"`) {
		t.Errorf("add a non-held key: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: helperS,
		Body: map[string]any{"permissions": []string{"server.console.read"}}})
	if res.Status != http.StatusForbidden || !strings.Contains(string(res.Body), `"pointer":"/permissions"`) {
		t.Errorf("remove a non-held key: %d %s", res.Status, res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + h.ID), Cookie: helperS,
		Body: map[string]any{"permissions": []string{}}})
	if res.Status != http.StatusForbidden {
		t.Errorf("self-edit: %d %s", res.Status, res.Body)
	}
	for name, body := range map[string]map[string]any{
		"unknown key":   {"permissions": []string{"server.console.read", "server.nope"}},
		"admin key":     {"permissions": []string{"admin.users.read"}},
		"implicit key":  {"permissions": []string{"server.details.read"}},
		"duplicate key": {"permissions": []string{"server.console.read", "server.console.read"}},
		"not a string":  {"permissions": []any{"server.console.read", 7}},
		"unknown field": {"permissions": []string{}, "user_id": friend.ID},
		"no array":      {"permissions": "server.console.read"},
	} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: w.ownerS, Body: body})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"/`) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// The owner cannot be a subuser of its own server (422 /email).
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS,
		Body: map[string]any{"email": w.owner.Email, "permissions": []string{}}})
	if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/email"`) {
		t.Errorf("owner as subuser: %d %s", res.Status, res.Body)
	}
	// An existing membership is 409 conflict.
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS,
		Body: map[string]any{"email": friend.Email, "permissions": []string{}}})
	if res.Status != http.StatusConflict || res.Code() != "conflict" {
		t.Errorf("existing membership: %d %s", res.Status, res.Body)
	}

	// Update without a change: 200 and no revocation; with a change: the
	// new set and RevokeServer (grant_generation + 1).
	gg := w.grantGeneration(t)
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: w.ownerS,
		Body: map[string]any{"permissions": []string{"server.files.read", "server.console.read"}}})
	if res.Status != http.StatusOK || w.grantGeneration(t) != gg {
		t.Fatalf("no-op update: %d %s gg %d → %d", res.Status, res.Body, gg, w.grantGeneration(t))
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: w.ownerS,
		Body: map[string]any{"permissions": []string{"server.console.read", "server.files.sftp"}}})
	var upd subuserBody
	res.JSON(t, &upd)
	if res.Status != http.StatusOK || upd.ID != f.ID || !slices.Equal(upd.Permissions, []string{"server.console.read", "server.files.sftp"}) || w.grantGeneration(t) != gg+1 {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	if bytes.Contains(res.Body, []byte(friend.ID)) {
		t.Fatalf("update leaks the user ID: %s", res.Body)
	}

	// listServers (D22): the subuser sees the server with access subuser and
	// its own membership; the owner with access owner; a stranger nothing.
	fl := w.list(t, friendS)
	if len(fl) != 1 || fl[0].ID != w.serverID || fl[0].Access != "subuser" || fl[0].SubuserID == nil || *fl[0].SubuserID != f.ID {
		t.Fatalf("friend's list %+v", fl)
	}
	if ol := w.list(t, w.ownerS); len(ol) != 2 || ol[0].Access != "owner" || ol[0].SubuserID != nil {
		t.Fatalf("owner's list %+v", ol)
	}
	if sl := w.list(t, strangerS); len(sl) != 0 {
		t.Fatalf("stranger's list %+v", sl)
	}
	if v, _ := w.get(t, w.admin); v.Access != "admin" || v.SubuserID != nil {
		t.Fatalf("root admin's view %+v", v)
	}

	// Self-removal (D16, AC-04): friend holds no server.subusers.delete and
	// leaves through Server.subuser_id; the removal revokes.
	v, _ := w.get(t, friendS)
	if v.SubuserID == nil || slices.Contains(v.EffectivePermissions, "server.subusers.delete") {
		t.Fatalf("friend's view %+v", v)
	}
	// Removing someone else without the permission is 403.
	if res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path("/subusers/" + h.ID), Cookie: friendS}); res.Status != http.StatusForbidden {
		t.Fatalf("friend removes helper: %d %s", res.Status, res.Body)
	}
	gg = w.grantGeneration(t)
	if res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path("/subusers/" + *v.SubuserID), Cookie: friendS}); res.Status != http.StatusNoContent {
		t.Fatalf("leave: %d %s", res.Status, res.Body)
	}
	if w.grantGeneration(t) != gg+1 {
		t.Fatal("leaving did not revoke")
	}
	if _, res := w.get(t, friendS); res.Status != http.StatusNotFound {
		t.Fatalf("after leaving: %d %s", res.Status, res.Body)
	}
	var n int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM authz.subusers WHERE server_id = $1", w.serverID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d memberships left: %v", n, err)
	}
	// The owner removes helper.
	if res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path("/subusers/" + h.ID), Cookie: w.ownerS}); res.Status != http.StatusNoContent {
		t.Fatalf("remove: %d %s", res.Status, res.Body)
	}
}

// SPEC-0005 AC-16 (§ Behavior 7.3): POST …/subusers accepts the
// Idempotency-Key of SPEC-0001: a replay answers the stored body without a
// second membership; the key with another body is idempotency_key_reused.
// AC: SPEC-0005 AC-16
func TestSubuserCreateIdempotency(t *testing.T) {
	w := newSubWorld(t)
	req := paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS,
		Body: map[string]any{"email": "idem@example.test", "permissions": []string{"server.console.read"}}, Headers: map[string]string{"Idempotency-Key": "k1"}}
	first := w.p.Do(req)
	second := w.p.Do(req)
	if first.Status != http.StatusCreated || second.Status != http.StatusCreated || !bytes.Equal(first.Body, second.Body) {
		t.Fatalf("replay: %d %s / %d %s", first.Status, first.Body, second.Status, second.Body)
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM authz.subusers WHERE server_id = $1", w.serverID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d memberships: %v", n, err)
	}
	req.Body = map[string]any{"email": "other@example.test", "permissions": []string{}}
	if res := w.p.Do(req); res.Status != http.StatusUnprocessableEntity || res.Code() != "idempotency_key_reused" {
		t.Fatalf("reused key: %d %s", res.Status, res.Body)
	}
	req.Headers = map[string]string{"Idempotency-Key": strings.Repeat("k", 129)}
	if res := w.p.Do(req); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid key: %d %s", res.Status, res.Body)
	}
}

// SPEC-0005 AC-50 (D52, T-B15): an add for an existing and for an unknown
// email give the same status, the same body members in the same order, an
// opaque sub_… ID and no user ID; both wait for the 300 ms floor from the
// request start (the injected wait, no real sleep); every attempt past the
// permission check is charged before its outcome is known.
// AC: SPEC-0005 AC-50
func TestSubuserEnumerationProtection(t *testing.T) {
	w := newSubWorld(t)
	known := w.p.CreateUser("known", false)
	w.p.Waits.Take()

	keysOf := func(body []byte) []string {
		dec := json.NewDecoder(bytes.NewReader(body))
		var keys []string
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, k.(string))
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				t.Fatal(err)
			}
		}
		return keys
	}
	add := func(email string) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS,
			Body: map[string]any{"email": email, "permissions": []string{"server.console.read"}}})
	}
	a, b := add(known.Email), add("unknown-person@example.test")
	if a.Status != http.StatusCreated || b.Status != a.Status {
		t.Fatalf("status %d / %d", a.Status, b.Status)
	}
	if ka, kb := keysOf(a.Body), keysOf(b.Body); !slices.Equal(ka, kb) {
		t.Fatalf("body members %v / %v", ka, kb)
	}
	var created string
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT id FROM auth.users WHERE email = 'unknown-person@example.test'").Scan(&created); err != nil {
		t.Fatal(err)
	}
	for _, res := range []paneltest.Response{a, b} {
		var s subuserBody
		res.JSON(t, &s)
		if !subuserIDPattern.MatchString(s.ID) || bytes.Contains(res.Body, []byte(known.ID)) || bytes.Contains(res.Body, []byte(created)) ||
			bytes.Contains(res.Body, []byte(`"usr_`)) {
			t.Fatalf("body %s", res.Body)
		}
	}
	// The manual clock did not move: each add waited the whole floor.
	if got := w.p.Waits.Take(); !slices.Equal(got, []time.Duration{servers.SubuserFloor, servers.SubuserFloor}) {
		t.Fatalf("floor waits %v", got)
	}
	// The floor counts from the request start: time spent inside the
	// request shortens the wait (seam on the injected clock).
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		w.p.Clock.Advance(120 * time.Millisecond)
		return nil
	})
	if res := add("timed@example.test"); res.Status != http.StatusCreated {
		t.Fatalf("timed add: %d %s", res.Status, res.Body)
	}
	w.p.App.Servers.SetBeforeCommit(nil)
	if got := w.p.Waits.Take(); !slices.Equal(got, []time.Duration{servers.SubuserFloor - 120*time.Millisecond}) {
		t.Fatalf("floor waits %v", got)
	}

	// Budget before outcome (D52): 10 attempts per 15 min per server count
	// existing, unknown, duplicate and invalid requests alike; the 11th is
	// 429 whatever its body.
	attempts := []paneltest.Response{
		add(known.Email),    // 409: already a subuser
		add("not-an-email"), // 422
		w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS, Body: `{"email":`}), // 400
	}
	for i := range 4 {
		attempts = append(attempts, add("more-"+string(rune('a'+i))+"@example.test"))
	}
	for i, res := range attempts {
		if res.Status == http.StatusTooManyRequests {
			t.Fatalf("attempt %d already limited", i)
		}
	}
	// 3 + 3 + 4 = 10 attempts.
	res := add("eleventh@example.test")
	if res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("11th attempt: %d %s", res.Status, res.Body)
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.users WHERE email = 'eleventh@example.test'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("a limited attempt created an account: %d %v", n, err)
	}
	// Refused before the permission check: not charged, no floor.
	stranger := w.p.Login(w.p.CreateUser("stranger", false))
	w.p.Waits.Take()
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.path("/subusers"), Cookie: stranger,
		Body: map[string]any{"email": "x@example.test", "permissions": []string{}}}); res.Status != http.StatusNotFound {
		t.Fatalf("stranger: %d %s", res.Status, res.Body)
	}
	if got := w.p.Waits.Take(); len(got) != 0 {
		t.Fatalf("stranger waited %v", got)
	}
}

// SPEC-0005 AC-42 (D43, D15, D20): effective_permissions on getServer and
// listServers for root, owner, a subuser with and without
// server.subusers.read, a suspended server and a deleting one; the next
// request after an update shows the new set.
// AC: SPEC-0005 AC-42
func TestEffectivePermissions(t *testing.T) {
	w := newSubWorld(t)
	ctx := context.Background()
	reader := w.p.CreateUser("reader", false)
	plain := w.p.CreateUser("plain", false)
	readerS, plainS := w.p.Login(reader), w.p.Login(plain)
	r := w.add(t, w.ownerS, reader.Email, "server.subusers.read", "server.console.read")
	w.add(t, w.ownerS, plain.Email, "server.files.read")
	all := serverKeys()

	check := func(name, session string, want []string) {
		t.Helper()
		want = inCatalogOrder(want)
		v, res := w.get(t, session)
		if res.Status != http.StatusOK || !slices.Equal(v.EffectivePermissions, want) {
			t.Errorf("%s get: %d %v, want %v", name, res.Status, v.EffectivePermissions, want)
		}
		found := false
		for _, s := range w.list(t, session) {
			if s.ID == w.serverID {
				found = true
				if !slices.Equal(s.EffectivePermissions, want) {
					t.Errorf("%s list: %v, want %v", name, s.EffectivePermissions, want)
				}
			}
		}
		if !found && !strings.HasPrefix(name, "root") {
			t.Errorf("%s: server missing from the list", name)
		}
	}
	check("root", w.admin, all)
	check("owner", w.ownerS, all)
	check("reader", readerS, []string{"server.details.read", "server.console.read", "server.subusers.read"})
	// Without server.subusers.read the subuser still sees its own set.
	check("plain", plainS, []string{"server.details.read", "server.files.read"})

	// Fresh after an update: no cross-request cache.
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.path("/subusers/" + r.ID), Cookie: w.ownerS,
		Body: map[string]any{"permissions": []string{"server.subusers.read"}}}); res.Status != http.StatusOK {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	check("reader after update", readerS, []string{"server.details.read", "server.subusers.read"})

	// Suspended (fixture row, D61): non-root holds only server.details.read;
	// root is unchanged; every client operation except GET is 409.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE servers.servers SET suspended_at = now() WHERE id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	check("root suspended", w.admin, all)
	check("owner suspended", w.ownerS, []string{"server.details.read"})
	check("reader suspended", readerS, []string{"server.details.read"})
	if v, _ := w.get(t, w.ownerS); !v.Suspended {
		t.Error("suspended not shown")
	}
	for name, req := range map[string]paneltest.Request{
		"list subusers":  {Method: http.MethodGet, Path: w.path("/subusers"), Cookie: w.ownerS},
		"add subuser":    {Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS, Body: map[string]any{"email": "s@example.test", "permissions": []string{}}},
		"update subuser": {Method: http.MethodPatch, Path: w.path("/subusers/" + r.ID), Cookie: w.ownerS, Body: map[string]any{"permissions": []string{}}},
		"leave":          {Method: http.MethodDelete, Path: w.path("/subusers/" + r.ID), Cookie: readerS},
		"root removes":   {Method: http.MethodDelete, Path: w.path("/subusers/" + r.ID), Cookie: w.admin},
		"console token":  {Method: http.MethodPost, Path: w.path("/console-token"), Cookie: w.ownerS},
		"files token":    {Method: http.MethodPost, Path: w.path("/files-token"), Cookie: w.ownerS, Body: map[string]string{"access": "read"}},
		"sftp details":   {Method: http.MethodGet, Path: w.path("/sftp"), Cookie: w.ownerS},
		"allocations":    {Method: http.MethodGet, Path: w.path("/allocations"), Cookie: readerS},
		"power":          {Method: http.MethodPost, Path: w.path("/power"), Cookie: w.ownerS, Body: map[string]string{"action": "start"}},
	} {
		if res := w.p.Do(req); res.Status != http.StatusConflict || res.Code() != "server_suspended" {
			t.Errorf("%s while suspended: %d %s", name, res.Status, res.Body)
		}
	}
	// A stranger still gets 404, not 409.
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path("/subusers"), Cookie: w.p.Login(w.p.CreateUser("stranger", false))}); res.Status != http.StatusNotFound {
		t.Errorf("stranger while suspended: %d %s", res.Status, res.Body)
	}

	// Deleting (any deletion state): nobody holds anything, root included:
	// 404 and gone from every list.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE servers.servers SET suspended_at = NULL, deletion_state = 'pending' WHERE id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	for name, session := range map[string]string{"root": w.admin, "owner": w.ownerS, "reader": readerS} {
		if _, res := w.get(t, session); res.Status != http.StatusNotFound {
			t.Errorf("%s get while deleting: %d %s", name, res.Status, res.Body)
		}
		for _, s := range w.list(t, session) {
			if s.ID == w.serverID {
				t.Errorf("%s lists a deleting server", name)
			}
		}
		if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.path("/subusers"), Cookie: session}); res.Status != http.StatusNotFound {
			t.Errorf("%s subusers while deleting: %d %s", name, res.Status, res.Body)
		}
	}
}

// SPEC-0005 § Negative cases S-03 (TASK-0047): update, delete and leave
// revoke inside authz.Subusers in the handler's transaction: a failure
// before commit rolls the membership change and the revocation back
// together.
func TestSubuserRevocationRollsBack(t *testing.T) {
	w := newSubWorld(t)
	ctx := context.Background()
	friend := w.p.CreateUser("friend", false)
	friendS := w.p.Login(friend)
	f := w.add(t, w.ownerS, friend.Email, "server.console.read")
	state := func() string {
		var s string
		if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT grant_generation FROM servers.servers WHERE id = $1) || '/' ||
			(SELECT count(*) FROM authz.revocation_log) || '/' || (SELECT count(*) FROM authz.revocation_commands) || '/' ||
			(SELECT coalesce(string_agg(id || ':' || array_to_string(permissions, ','), ';'), '') FROM authz.subusers WHERE server_id = $1)`,
			w.serverID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	w.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return errors.New("injected") })
	for name, req := range map[string]paneltest.Request{
		"update": {Method: http.MethodPatch, Path: w.path("/subusers/" + f.ID), Cookie: w.ownerS, Body: map[string]any{"permissions": []string{}}},
		"delete": {Method: http.MethodDelete, Path: w.path("/subusers/" + f.ID), Cookie: w.ownerS},
		"leave":  {Method: http.MethodDelete, Path: w.path("/subusers/" + f.ID), Cookie: friendS},
		"create": {Method: http.MethodPost, Path: w.path("/subusers"), Cookie: w.ownerS, Body: map[string]any{"email": "rb@example.test", "permissions": []string{}}},
	} {
		if res := w.p.Do(req); res.Status != http.StatusInternalServerError {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
		if after := state(); after != before {
			t.Fatalf("%s left state behind: %s → %s", name, before, after)
		}
	}
	w.p.App.Servers.SetBeforeCommit(nil)
	var n int
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.users WHERE email = 'rb@example.test'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rolled-back create left an account: %d %v", n, err)
	}
}

// SPEC-0005 AC-16 (D23): listUsers over auth.Directory: a query of one
// character is 422, pages follow next_cursor, no password hash leaves.
// AC: SPEC-0005 AC-16
func TestListUsers(t *testing.T) {
	w := newSubWorld(t)
	for _, n := range []string{"alpha1", "alpha2", "alpha3", "beta"} {
		w.p.CreateUser(n, false)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users?query=a", Cookie: w.admin}); res.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(res.Body), `"pointer":"/query"`) {
		t.Fatalf("short query: %d %s", res.Status, res.Body)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users?query=alpha", Cookie: w.ownerS}); res.Status != http.StatusForbidden {
		t.Fatalf("non-admin: %d %s", res.Status, res.Body)
	}
	type page struct {
		Data []struct {
			ID           string    `json:"id"`
			Username     string    `json:"username"`
			Email        string    `json:"email"`
			RootAdmin    bool      `json:"root_admin"`
			SetupPending bool      `json:"setup_pending"`
			CreatedAt    time.Time `json:"created_at"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	var names []string
	path := "/api/application/users?query=ALPHA&limit=2"
	for range 3 {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.admin})
		if res.Status != http.StatusOK || bytes.Contains(res.Body, []byte("argon2")) || bytes.Contains(res.Body, []byte("password")) {
			t.Fatalf("page: %d %s", res.Status, res.Body)
		}
		var pg page
		res.JSON(t, &pg)
		for _, u := range pg.Data {
			names = append(names, u.Username)
		}
		if pg.NextCursor == nil {
			break
		}
		path = "/api/application/users?query=alpha&limit=2&cursor=" + *pg.NextCursor
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"alpha1", "alpha2", "alpha3"}) {
		t.Fatalf("pages %v", names)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/users?limit=0", Cookie: w.admin}); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("limit 0: %d %s", res.Status, res.Body)
	}
}

// inCatalogOrder sorts keys like gen/permissions (the order of
// effective_permissions).
func inCatalogOrder(keys []string) []string {
	var out []string
	for _, k := range serverKeys() {
		if slices.Contains(keys, k) {
			out = append(out, k)
		}
	}
	return out
}

// SPEC-0005 D20 (TASK-0047 AC 5): the HTTP layer installs the grant cache
// for every REST request: getServer checks visibility and then every
// server key for effective_permissions, yet the subuser's row is read once
// per request (one warning for its ignored stored key), and the next
// request reads it again.
func TestGrantCachePerRequest(t *testing.T) {
	w := newSubWorld(t)
	friend := w.p.CreateUser("friend", false)
	friendS := w.p.Login(friend)
	w.add(t, w.ownerS, friend.Email, "server.console.read")
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE authz.subusers SET permissions = permissions || '{server.retired.key}' WHERE server_id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	warnings := func() int { return strings.Count(w.p.Logs.String(), "server.retired.key") }
	before := warnings()
	if _, res := w.get(t, friendS); res.Status != http.StatusOK {
		t.Fatalf("get: %d %s", res.Status, res.Body)
	}
	if n := warnings() - before; n != 1 {
		t.Fatalf("%d grant reads in one request, want 1", n)
	}
	if _, res := w.get(t, friendS); res.Status != http.StatusOK || warnings()-before != 2 {
		t.Fatalf("second request: %d, %d reads", res.Status, warnings()-before)
	}
}
