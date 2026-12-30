package application_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

var globalWebhooks = webhooks.Scope{}

// loopback starts a receiver on this machine and lets global webhooks reach
// it. It gives the address of a path there and the requests that came.
func (w *world) loopback() (url string, requests func() []string) {
	w.t.Helper()
	got := make(chan string, 16)
	receiver := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(body)
		out.WriteHeader(http.StatusNoContent)
	}))
	w.t.Cleanup(receiver.Close)
	_, err := w.App.Settings.Update(w.t.Context(), activity.Origin(w.t.Context(), w.admin),
		map[string]settings.Change{"webhooks.allow_private_network": {Value: true}})
	w.must(err)
	return receiver.URL + "/example-credential", func() (out []string) {
		for {
			select {
			case r := <-got:
				out = append(out, r)
			default:
				return out
			}
		}
	}
}

// Halvo has event names of its own and masks the endpoint.
//
// Task: TASK-0528 AC-01, AC-04 (A87 to A94)
func TestReplayWebhooks(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	event := string(genactivity.AdminServerCreate)
	events := func(f *coretest.Fixture) { body(t, map[string]any{"events": []string{event}})(f) }
	masked := func(attributes map[string]any) {
		attributes["endpoint"], attributes["events"] = "https://hooks.example.com/…", []any{event}
	}
	one := func(want object) { masked(want.attributes()) }
	w.replayWith("A91/create", events, one)
	w.replayWith("A90/one", nil, one)
	w.replayWith("A87/list", nil, func(want object) { masked(want.list()[0]) })
	w.replayWith("A88/types", nil, func(want object) {
		want["data"] = append(want["data"].([]any), map[string]any{"id": "discord", "label": "Discord", "has_preview": false}) //nolint:forcetypeassert // of a recording
	})

	address, requests := w.loopback()
	answer(t, w.call("A93", http.MethodPatch, "/webhooks/1", map[string]any{"endpoint": address, "headers": map[string]any{"Authorization": "example-credential"}}), http.StatusOK)
	w.replayWith("A92/test", nil, func(want object) { want["endpoint"] = strings.TrimSuffix(address, "example-credential") + "…" })
	if got := requests(); len(got) != 1 || !strings.HasPrefix(got[0], "/example-credential example-credential ") {
		t.Errorf("requests %q", got)
	}
	answer(t, w.call("A93", http.MethodPatch, "/webhooks/1", map[string]any{"headers": nil}), http.StatusOK)
	w.replayWith("A93/update", events, one)

	list := answer(t, w.call("A89", http.MethodGet, "/webhooks/events", nil), http.StatusOK)
	ofServers := answer(t, w.call("A89", http.MethodGet, "/webhooks/events?scope=server", nil), http.StatusOK)
	names := func(o object, scope string) (out []string) {
		if o["meta"].(map[string]any)["scope"] != scope { //nolint:forcetypeassert // of the contract
			t.Errorf("meta %v", o["meta"])
		}
		for _, item := range o["data"].([]any) { //nolint:forcetypeassert // of the contract
			e := object(item.(map[string]any)) //nolint:forcetypeassert // of the contract
			if len(e) != 2 || e.text("label") == "" {
				t.Errorf("event %v", e)
			}
			out = append(out, e.text("event"))
		}
		return out
	}
	native, err := w.App.Webhooks.Events(t.Context(), w.admin, globalWebhooks)
	if got := names(list, "global"); err != nil || !slices.Equal(got, native) || !slices.Contains(got, event) {
		t.Errorf("events %v: %v", got, err)
	}
	if got := names(ofServers, "server"); len(got) == 0 || slices.ContainsFunc(got, func(n string) bool { return !strings.HasPrefix(n, "server:") }) {
		t.Errorf("events of servers %v", got)
	}
	if got := answer(t, w.call("A87", http.MethodGet, "/webhooks?scope=server", nil), http.StatusOK).list(); len(got) != 0 {
		t.Errorf("webhooks of servers %v", got)
	}

	w.replay("A94/delete")
	refused(t, w.send("A94/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
	if n := w.count(`SELECT count(*) FROM webhooks.webhooks`); n != 0 {
		t.Errorf("%d webhooks", n)
	}
	for _, name := range []genactivity.Name{genactivity.AdminWebhookCreate, genactivity.AdminWebhookUpdate, genactivity.AdminWebhookDelete} {
		if w.count(`SELECT count(*) FROM activity.events WHERE event = $1`, string(name)) == 0 {
			t.Errorf("no event %s", name)
		}
	}
	if got := answer(t, w.send("A91/create", w.root, events), http.StatusCreated).attributes().int("id"); got != 2 {
		t.Errorf("number %d", got)
	}
}

// No credential of a receiver and no signing secret is in an answer, an event
// or the log; a client that sends an answer back changes nothing.
//
// Task: TASK-0528 AC-04
func TestAttackWebhookSecrets(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	stored := func() (row string) {
		t.Helper()
		w.must(w.Pool.QueryRow(t.Context(), `SELECT string_agg(w::text, '|') FROM webhooks.webhooks w`).Scan(&row))
		return row
	}
	const path, value = "path-credential-1", "header-credential-2"
	in := map[string]any{"name": "Deploys", "endpoint": "https://hooks.example.com/" + path + "?key=" + path, "events": []string{string(genactivity.AdminServerCreate)}, "type": "discord",
		"scope": "global", "server_id": nil, "payload": map[string]any{"content": "{{event}} <@1>"}, "headers": map[string]any{"Authorization": value, "X-Team": value}}
	all := &strings.Builder{}
	see := func(res *httptest.ResponseRecorder, status int) object {
		t.Helper()
		all.WriteString(res.Body.String())
		return answer(t, res, status)
	}
	created := see(w.call("A91", http.MethodPost, "/webhooks", in), http.StatusCreated).attributes()
	headers := created["headers"].(map[string]any) //nolint:forcetypeassert // of the contract
	if !maps.Equal(headers, map[string]any{"Authorization": "[hidden]", "X-Team": "[hidden]"}) || created.text("type") != "discord" || created.text("endpoint") != "https://hooks.example.com/…" ||
		created["payload"].(map[string]any)["content"] != "{{event}} <@1>" { //nolint:forcetypeassert // of the contract
		t.Errorf("created %v", created)
	}
	before := stored()
	back := maps.Clone(created)
	for _, key := range []string{"id", "type_available", "created_at", "updated_at"} {
		delete(back, key)
	}
	w.Clock.Advance(1)
	see(w.call("A93", http.MethodPatch, "/webhooks/1", back), http.StatusOK)
	if stored() != before {
		t.Error("the own answer changed the webhook")
	}
	// Another name for a header that is there takes its place, a missing one is
	// removed.
	back["headers"] = map[string]any{"x-team": "[hidden]", "X-Stage": value}
	got := see(w.call("A93", http.MethodPatch, "/webhooks/1", back), http.StatusOK).attributes()["headers"].(map[string]any) //nolint:forcetypeassert // of the contract
	if len(got) != 2 || got["X-Stage"] != "[hidden]" {
		t.Errorf("headers %v", got)
	}
	see(w.call("A87", http.MethodGet, "/webhooks", nil), http.StatusOK)
	see(w.call("A90", http.MethodGet, "/webhooks/1", nil), http.StatusOK)

	before = stored()
	for _, tt := range []struct {
		field string
		in    map[string]any
	}{
		{"endpoint", map[string]any{"endpoint": "https://other.example.com/…"}},
		{"endpoint", map[string]any{"endpoint": "http://hooks.example.com/" + path}},
		{"endpoint", map[string]any{"endpoint": "https://127.0.0.1/" + path}},
		{"endpoint", map[string]any{"endpoint": "https://169.254.169.254/" + path}},
		{"endpoint", map[string]any{"endpoint": "https://user:" + path + "@hooks.example.com/"}},
		{"headers.X-Other", map[string]any{"headers": map[string]any{"X-Other": "[hidden]"}}},
		{"headers", map[string]any{"headers": map[string]any{"Host": value}}},
		{"headers.not a name", map[string]any{"headers": map[string]any{"not a name": value}}},
		{"events.0", map[string]any{"events": []string{"App\\Events\\ActivityLogged"}}},
		{"events", map[string]any{"events": []string{}}},
		{"scope", map[string]any{"scope": "server"}},
		{"server_id", map[string]any{"server_id": 1}},
		{"type", map[string]any{"type": "slack"}},
		{"payload", map[string]any{"payload": map[string]any{"content": "{{nothing.like.this}}"}}},
	} {
		res := w.call("A93", http.MethodPatch, "/webhooks/1", tt.in)
		refused(t, res, http.StatusUnprocessableEntity, "ValidationException", tt.field)
		all.WriteString(res.Body.String())
		full := maps.Clone(in)
		maps.Copy(full, tt.in)
		res = w.call("A91", http.MethodPost, "/webhooks", full)
		refused(t, res, http.StatusUnprocessableEntity, "ValidationException", tt.field)
		all.WriteString(res.Body.String())
	}
	if stored() != before {
		t.Error("a refused request changed something")
	}
	var recorded string
	w.must(w.Pool.QueryRow(t.Context(), `SELECT string_agg(e::text, '|') FROM activity.events e`).Scan(&recorded))
	for _, hidden := range []string{path, value, "secret"} {
		if strings.Contains(all.String()+recorded+w.Logs.String(), hidden) {
			t.Errorf("%q is in an answer, an event or the log", hidden)
		}
	}
}

// The credentials in the headers of a webhook do not go to another receiver: a
// request with a new origin has a new value for every header or takes it away.
// The native service decides, and the answer names the fields of the contract.
//
// Task: TASK-0528 AC-04 (TASK-0687, S-13)
func TestAttackWebhookNewOrigin(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "test", "compat", "vectors", "webhook-masked.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Answers []struct {
			Name   string
			Stored map[string]any
		}
		Cases []struct {
			Name, Answer string
			Request      map[string]any
			Problems     []string
		}
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, compat.Pelican)
	in := map[string]any{"name": "Deploys", "events": []string{string(genactivity.AdminServerCreate)}}
	var request map[string]any
	var all []string // the fields of all stored headers
	for _, c := range vectors.Cases {
		if c.Name == "new endpoint" {
			request, all = c.Request, c.Problems
			for _, a := range vectors.Answers {
				if a.Name == c.Answer {
					maps.Copy(in, a.Stored)
				}
			}
		}
	}
	answer(t, w.call("A91", http.MethodPost, "/webhooks", in), http.StatusCreated)
	stored := func() (row string) {
		t.Helper()
		w.must(w.Pool.QueryRow(t.Context(), `SELECT w::text FROM webhooks.webhooks w`).Scan(&row))
		return row
	}
	before := stored()
	endpoint := request["endpoint"]
	for name, tt := range map[string]struct {
		in   map[string]any
		want []string
	}{
		"the case of the contract": {request, all},
		"no word about headers":    {map[string]any{"endpoint": endpoint}, all},
		"one new value":            {map[string]any{"endpoint": endpoint, "headers": map[string]any{"Authorization": "new", "x-team": "[hidden]"}}, []string{"headers.x-team"}},
		"another port":             {map[string]any{"endpoint": "https://hooks.example.com:8443/new"}, all},
	} {
		res := w.call("A93", http.MethodPatch, "/webhooks/1", tt.in)
		var body struct {
			Errors []struct {
				Meta struct {
					Field string `json:"source_field"`
				}
			}
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		var fields []string
		for _, e := range body.Errors {
			fields = append(fields, e.Meta.Field)
		}
		if res.Code != http.StatusUnprocessableEntity || len(fields) == 0 || !slices.Equal(fields, tt.want) {
			t.Errorf("%s: %d %s, want %v", name, res.Code, res.Body, tt.want)
		}
	}
	if stored() != before {
		t.Error("a refused request changed the webhook")
	}
	// The other header is not in the set any more.
	got := answer(t, w.call("A93", http.MethodPatch, "/webhooks/1", map[string]any{"endpoint": endpoint, "headers": map[string]any{"Authorization": "new"}}), http.StatusOK).attributes()
	if got.text("endpoint") != "https://other.example.com/…" || !maps.Equal(got["headers"].(map[string]any), map[string]any{"Authorization": "[hidden]"}) { //nolint:forcetypeassert // of the contract
		t.Errorf("changed %v", got)
	}
}

// Webhooks belong to no node, so a role on some nodes has no right to them, and
// reading them is not the right to change them.
//
// Task: TASK-0528 AC-04, negative case 1
func TestAttackWebhookPermissions(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedNodes()
	answer(t, w.send("A91/create", w.root, body(t, map[string]any{"events": []string{string(genactivity.AdminServerCreate)}})), http.StatusCreated)
	all := coretest.Without(permissions.AdminScope)
	one := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[0]}}, all...)
	count := func() int { return w.count(`SELECT count(*) FROM activity.events`) }
	before := count()
	for route, r := range map[string][2]string{
		"A87": {http.MethodGet, "/webhooks"}, "A88": {http.MethodGet, "/webhooks/types"}, "A89": {http.MethodGet, "/webhooks/events"}, "A90": {http.MethodGet, "/webhooks/1"},
		"A91": {http.MethodPost, "/webhooks"}, "A92": {http.MethodPost, "/webhooks/1/test"}, "A93": {http.MethodPatch, "/webhooks/1"}, "A94": {http.MethodDelete, "/webhooks/1"},
	} {
		var in any
		if r[0] == http.MethodPost || r[0] == http.MethodPatch {
			in = map[string]any{"name": "Other"}
		}
		refused(t, w.callAs(one, route, r[0], r[1], in, all...), http.StatusForbidden, "AccessDeniedHttpException", "")
		if r[0] != http.MethodGet {
			refused(t, w.callAs(w.root, route, r[0], r[1], in, permissions.AdminWebhooksRead), http.StatusForbidden, "AccessDeniedHttpException", "")
		}
	}
	if count() != before || w.count(`SELECT count(*) FROM webhooks.webhooks WHERE name = 'Deploys'`) != 1 {
		t.Error("a refused request changed something")
	}
}

// Halvo has no plugins of the panel (AC-04).
//
// Task: TASK-0528 AC-04 (A77 to A86)
func TestPluginRoutes(t *testing.T) {
	t.Parallel()
	tried := 0
	for _, route := range compat.Routes() {
		if !strings.HasPrefix(route.Path, "/api/application/plugins") {
			continue
		}
		tried++
		path := strings.NewReplacer("{plugin}", "example").Replace(route.Path)
		f := coretest.Fixture{Panel: compat.Pelican.String(), ID: route.ID, Case: "none"}
		f.Request.Method, f.Request.Path = route.Method, path
		refused(t, f.Replay(t, nil, nil), http.StatusNotImplemented, "HttpException", "")
	}
	if tried != 10 {
		t.Errorf("%d routes", tried)
	}
}
