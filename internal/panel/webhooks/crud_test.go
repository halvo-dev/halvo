package webhooks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

// AC-11 (D21, D30, D49): CRUD for both scopes with their limits; server
// webhooks subscribe only to their server's events; halvo:webhook.test and
// non-webhook names are never subscribable; reads carry no secret.
// AC: SPEC-0008 AC-11
func TestCRUDAndLimits(t *testing.T) {
	w := newWorld(t)
	endpoint := "https://hooks.example.com/x"
	// Server scope: the owner manages them; limit 10.
	var first created
	for i := range 10 {
		c, _ := w.create(w.ownerC, w.serverPath(""), hook(endpoint, "server:backup.complete"), http.StatusCreated)
		if c.Scope != "server" || c.ServerID == nil || *c.ServerID != w.srv || c.SecretVersion != 1 || len(c.Secret) != 43 || !c.Active {
			t.Fatalf("%+v", c)
		}
		if i == 0 {
			first = c
		}
	}
	if _, res := w.create(w.ownerC, w.serverPath(""), hook(endpoint, "server:backup.complete"), http.StatusConflict); res.Code() != "webhook_limit_reached" {
		t.Fatal(res.Code())
	}
	// Reads never return the secret.
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(first.ID), Cookie: w.ownerC})
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), `"secret"`) || strings.Contains(string(res.Body), first.Secret) {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	list := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath("") + "?limit=4", Cookie: w.ownerC})
	var page struct {
		Data       []created `json:"data"`
		NextCursor *string   `json:"next_cursor"`
	}
	list.JSON(t, &page)
	if len(page.Data) != 4 || page.NextCursor == nil || page.Data[0].ID != first.ID {
		t.Fatalf("%s", list.Body)
	}
	seen := len(page.Data)
	for page.NextCursor != nil {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath("") + "?limit=4&cursor=" + *page.NextCursor, Cookie: w.ownerC})
		page.Data, page.NextCursor = nil, nil
		res.JSON(t, &page)
		seen += len(page.Data)
	}
	if seen != 10 {
		t.Fatalf("paged %d webhooks", seen)
	}
	// Server webhooks: only server:* events; never the test event.
	for _, ev := range []string{"admin:server.create", "account:password.change", "halvo:webhook.test", "server:nope", "server:backup.complete"} {
		body := hook(endpoint, ev)
		if ev == "server:backup.complete" {
			body["events"] = []string{ev, ev}
		}
		w.exec(`DELETE FROM webhooks.webhooks WHERE id <> $1`, first.ID)
		if _, res := w.create(w.ownerC, w.serverPath(""), body, http.StatusUnprocessableEntity); res.Code() != "validation_failed" {
			t.Fatalf("%s: %s", ev, res.Body)
		}
	}
	// Global scope: admin only, any webhook event but never the test event.
	if _, res := w.create(w.ownerC, "/api/application/webhooks", hook(endpoint, "server:backup.complete"), http.StatusForbidden); res.Code() != "forbidden" {
		t.Fatal(res.Code())
	}
	if _, res := w.create(w.rootC, "/api/application/webhooks", hook(endpoint, "halvo:webhook.test"), http.StatusUnprocessableEntity); res.Code() != "validation_failed" {
		t.Fatal(res.Code())
	}
	g, _ := w.create(w.rootC, "/api/application/webhooks", hook(endpoint, "admin:server.create", "account:password.change", "server:backup.complete"), http.StatusCreated)
	if g.Scope != "global" || g.ServerID != nil {
		t.Fatalf("%+v", g)
	}
	// Scopes do not mix: a global ID is not found on a server route and back.
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(g.ID), Cookie: w.rootC}); res.Status != http.StatusNotFound {
		t.Fatalf("%d", res.Status)
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: adminPath(first.ID), Cookie: w.rootC}); res.Status != http.StatusNotFound {
		t.Fatalf("%d", res.Status)
	}
	for i := 1; i < 100; i++ {
		w.create(w.rootC, "/api/application/webhooks", hook(endpoint, "server:backup.complete"), http.StatusCreated)
	}
	if _, res := w.create(w.rootC, "/api/application/webhooks", hook(endpoint, "server:backup.complete"), http.StatusConflict); res.Code() != "webhook_limit_reached" {
		t.Fatal(res.Code())
	}
	// A stranger does not see the server's webhooks (404 before 403).
	stranger := w.p.CreateUser("stranger", false)
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(""), Cookie: w.p.Login(stranger)}); res.Status != http.StatusNotFound {
		t.Fatalf("%d", res.Status)
	}
	// Delete: 204, then 404.
	for range 2 {
		res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.serverPath(first.ID), Cookie: w.ownerC})
		if res.Status != http.StatusNoContent && res.Status != http.StatusNotFound {
			t.Fatalf("%d", res.Status)
		}
	}
	if n := w.count(`SELECT count(*) FROM webhooks.webhooks WHERE id = $1`, first.ID); n != 0 {
		t.Fatal("not deleted")
	}
}

// AC-11, T-B12 (D22, D33): http is refused except for global webhooks with
// webhooks.allow_private_network; server webhooks are never private, even
// with the setting on.
// AC: SPEC-0008 AC-11
func TestEndpointRules(t *testing.T) {
	w := newWorld(t)
	for _, ep := range []string{"http://hooks.example.com/x", "http://127.0.0.1:9/x", "https://127.0.0.1/x", "https://10.0.0.1/x", "https://" + strings.Join([]string{"u", "p"}, ":") + "@hooks.example.com/"} {
		if _, res := w.create(w.rootC, "/api/application/webhooks", hook(ep, "server:backup.complete"), http.StatusUnprocessableEntity); res.Code() != "webhook_endpoint_refused" {
			t.Fatalf("%s: %s", ep, res.Body)
		}
	}
	w.setting("webhooks.allow_private_network", true)
	w.create(w.rootC, "/api/application/webhooks", hook("http://127.0.0.1:9/x", "server:backup.complete"), http.StatusCreated)
	w.create(w.rootC, "/api/application/webhooks", hook("https://10.0.0.1/x", "server:backup.complete"), http.StatusCreated)
	for _, ep := range []string{"http://127.0.0.1:9/x", "https://127.0.0.1/x", "https://10.0.0.1/x", "https://[::1]/x"} {
		if _, res := w.create(w.ownerC, w.serverPath(""), hook(ep, "server:backup.complete"), http.StatusUnprocessableEntity); res.Code() != "webhook_endpoint_refused" {
			t.Fatalf("server %s: %s", ep, res.Body)
		}
	}
}

// AC-22, AC-11, S-13 (D25, D42, D46 (8), D48): header values and the
// endpoint are confidential (no response, event or log shows them); the
// protected table applies case-insensitively; PATCH is keep/value/null.
// AC: SPEC-0008 AC-11
// AC: SPEC-0008 AC-22
func TestHeadersConfidential(t *testing.T) {
	w := newWorld(t)
	body := hook("https://hooks.example.com/path/with-token-AAA?key=token-BBB", "server:backup.complete")
	body["headers"] = []map[string]string{{"name": "X-Api-Key", "value": "value-CCC"}, {"name": "X-Free-Name", "value": "value-DDD"}}
	c, res := w.create(w.ownerC, w.serverPath(""), body, http.StatusCreated)
	secrets := []string{"token-AAA", "token-BBB", "value-CCC", "value-DDD", "value-EEE"}
	if leak := contains(res.Body, secrets...); leak != "" {
		t.Fatalf("create response contains %s", leak)
	}
	if c.EndpointDisplay != "https://hooks.example.com/…" || len(c.Headers) != 2 || !c.Headers[0].HasValue || c.Headers[0].Name != "X-Api-Key" {
		t.Fatalf("%s", res.Body)
	}
	// Protected names, case variants; Authorization only on global webhooks.
	for _, name := range []string{"x-HALVO-Signature", "CONTENT-type", "Proxy-Authorization", "cookie", "Host", "authorization"} {
		b := hook("https://hooks.example.com/", "server:backup.complete")
		b["headers"] = []map[string]string{{"name": name, "value": "v"}}
		if _, res := w.create(w.ownerC, w.serverPath(""), b, http.StatusUnprocessableEntity); res.Code() != "webhook_header_protected" {
			t.Fatalf("%s: %s", name, res.Body)
		}
		patch := map[string]any{"headers": map[string]any{name: map[string]string{"value": "v"}}}
		if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.serverPath(c.ID), Cookie: w.ownerC, Body: patch}); res.Code() != "webhook_header_protected" {
			t.Fatalf("patch %s: %s", name, res.Body)
		}
	}
	g := hook("https://hooks.example.com/", "server:backup.complete")
	g["headers"] = []map[string]string{{"name": "Authorization", "value": "Bearer value-EEE"}}
	gc, res := w.create(w.rootC, "/api/application/webhooks", g, http.StatusCreated)
	if leak := contains(res.Body, secrets...); leak != "" {
		t.Fatalf("global create contains %s", leak)
	}
	// CR/LF injection and duplicates are refused.
	for _, hs := range [][]map[string]string{{{"name": "X-A", "value": "a\r\nX-B: c"}}, {{"name": "X-A", "value": "1"}, {"name": "x-a", "value": "2"}}} {
		b := hook("https://hooks.example.com/", "server:backup.complete")
		b["headers"] = hs
		if _, res := w.create(w.ownerC, w.serverPath(""), b, http.StatusUnprocessableEntity); res.Code() != "validation_failed" {
			t.Fatalf("%v: %s", hs, res.Body)
		}
	}
	patch := func(headers map[string]any) paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.serverPath(c.ID), Cookie: w.ownerC, Body: map[string]any{"headers": headers}})
	}
	if res := patch(map[string]any{"X-Missing": map[string]bool{"keep": true}}); res.Code() != "webhook_header_unknown" {
		t.Fatalf("%s", res.Body)
	}
	res = patch(map[string]any{"x-api-key": map[string]bool{"keep": true}, "X-Free-Name": nil, "X-New": map[string]string{"value": "value-EEE"}})
	var view created
	res.JSON(t, &view)
	if res.Status != http.StatusOK || len(view.Headers) != 2 || view.Headers[0].Name != "X-Api-Key" || view.Headers[1].Name != "X-New" {
		t.Fatalf("%s", res.Body)
	}
	if leak := contains(res.Body, secrets...); leak != "" {
		t.Fatalf("patch response contains %s", leak)
	}
	// The merged set stays ≤ 16: 15 new names on top of 2 is refused.
	many := map[string]any{}
	for i := range 15 {
		many[fmt.Sprintf("X-H%d", i)] = map[string]string{"value": "v"}
	}
	if res := patch(many); res.Code() != "validation_failed" {
		t.Fatalf("%s", res.Body)
	}
	// Nothing confidential in the stored rows' plaintext, events or logs.
	var raw []byte
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT convert_to(endpoint_display || headers::text || encode(endpoint, 'escape'), 'UTF8') FROM webhooks.webhooks WHERE id = $1`, c.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if leak := contains(raw, secrets...); leak != "" {
		t.Fatalf("stored row contains %s in plaintext", leak)
	}
	var events []byte
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT coalesce(jsonb_agg(properties)::text, '')::bytea FROM activity.events WHERE event LIKE '%webhook%'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if leak := contains(events, secrets...); leak != "" {
		t.Fatalf("events contain %s", leak)
	}
	if leak := contains([]byte(w.p.Logs.String()), append(secrets, c.Secret, gc.Secret)...); leak != "" {
		t.Fatalf("logs contain %s", leak)
	}
	if !strings.Contains(string(events), `"endpoint_origin": "https://hooks.example.com"`) {
		t.Fatalf("events: %s", events)
	}
}

// D3, D59: CRUD and rotation record their catalog events with names only.
func TestCRUDEvents(t *testing.T) {
	w := newWorld(t)
	c, _ := w.create(w.ownerC, w.serverPath(""), hook("https://hooks.example.com/x?t=1", "server:backup.complete"), http.StatusCreated)
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.serverPath(c.ID), Cookie: w.ownerC, Body: map[string]any{"name": "renamed", "description": "d", "active": true}})
	if res.Status != http.StatusOK {
		t.Fatalf("%s", res.Body)
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: w.serverPath(c.ID) + "/rotate-secret", Cookie: w.ownerC})
	var rot created
	res.JSON(t, &rot)
	if res.Status != http.StatusOK || rot.SecretVersion != 2 || rot.Secret == c.Secret || len(rot.Secret) != 43 {
		t.Fatalf("%s", res.Body)
	}
	if n := w.count(`SELECT count(*) FROM webhooks.webhook_secrets WHERE webhook_id = $1`, c.ID); n != 1 {
		t.Fatalf("%d secret versions kept", n)
	}
	w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.serverPath(c.ID), Cookie: w.ownerC})
	g, _ := w.create(w.rootC, "/api/application/webhooks", hook("https://hooks.example.com/", "server:backup.complete"), http.StatusCreated)
	w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: adminPath(g.ID), Cookie: w.rootC, Body: map[string]any{"events": []string{"admin:server.create"}}})
	w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(g.ID) + "/rotate-secret", Cookie: w.rootC})
	w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: adminPath(g.ID), Cookie: w.rootC})
	rows, err := w.p.Pool.Query(context.Background(), `SELECT event, server_id, properties::text FROM activity.events WHERE event LIKE '%:webhook.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var ev, props string
		var server *string
		if err := rows.Scan(&ev, &server, &props); err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		_ = json.Unmarshal([]byte(props), &p)
		compact, _ := json.Marshal(p)
		got = append(got, fmt.Sprintf("%s %v %s", ev, server != nil, compact))
	}
	want := []string{
		`server:webhook.create true {"endpoint_origin":"https://hooks.example.com","name":"hook"}`,
		`server:webhook.update true {"changed":["name","description"]}`,
		`server:webhook.rotate-secret true {"secret_version":2}`,
		`server:webhook.delete true {"endpoint_origin":"https://hooks.example.com","name":"renamed"}`,
		`admin:webhook.create false {"endpoint_origin":"https://hooks.example.com","name":"hook"}`,
		`admin:webhook.update false {"changed":["events"]}`,
		`admin:webhook.rotate-secret false {"secret_version":2}`,
		`admin:webhook.delete false {"endpoint_origin":"https://hooks.example.com","name":"hook"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !ids.Valid(ids.Webhook, c.ID) {
		t.Fatal(c.ID)
	}
	// D6 coverage: the same events through the shared assertion helper,
	// with their subjects and actors.
	server := []activitytest.Want{activitytest.Server(w.srv), activitytest.HasSubject("webhook", c.ID), activitytest.Actor(genactivity.UserActor, w.owner.ID), activitytest.Admin(false)}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerWebhookCreate, append(server, activitytest.Prop("name", "hook"))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerWebhookUpdate, append(server, activitytest.Prop("changed", []string{"name", "description"}))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerWebhookRotateSecret, append(server, activitytest.Prop("secret_version", 2))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerWebhookDelete, append(server, activitytest.Prop("name", "renamed"))...)
	admin := []activitytest.Want{activitytest.Server(""), activitytest.HasSubject("webhook", g.ID), activitytest.Actor(genactivity.UserActor, w.root.ID)}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminWebhookCreate, append(admin, activitytest.Prop("endpoint_origin", "https://hooks.example.com"))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminWebhookUpdate, append(admin, activitytest.Prop("changed", []string{"events"}))...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminWebhookRotateSecret, admin...)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminWebhookDelete, admin...)
}

// D24: an invalid template is refused at save time (syntax, bounds, unknown
// placeholder for the subscribed events).
func TestTemplateRefusedAtSave(t *testing.T) {
	w := newWorld(t)
	for _, tmpl := range []string{`{"a":`, `{"a":"{{properties.paths}}"}`, strings.Repeat("[", 33) + strings.Repeat("]", 33), `{"a":"{{secret}}"}`} {
		b := hook("https://hooks.example.com/", "server:backup.complete")
		b["payload_template"] = tmpl
		if _, res := w.create(w.ownerC, w.serverPath(""), b, http.StatusUnprocessableEntity); res.Code() != "webhook_template_invalid" {
			t.Fatalf("%s: %s", tmpl, res.Body)
		}
	}
	b := hook("https://hooks.example.com/", "server:backup.complete")
	b["payload_template"] = `{"content":"{{server.name}}: {{properties.bytes}} bytes"}`
	c, _ := w.create(w.ownerC, w.serverPath(""), b, http.StatusCreated)
	// Changing the events re-validates the stored template.
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.serverPath(c.ID), Cookie: w.ownerC, Body: map[string]any{"events": []string{"server:backup.start"}}})
	if res.Code() != "webhook_template_invalid" {
		t.Fatalf("%s", res.Body)
	}
}

// The service tells when a webhook was last changed. The native API does not
// show it.
//
// Task: TASK-0528 AC-04
func TestWebhookUpdatedAt(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("admin:server.create")
	read := func() webhooks.Webhook {
		t.Helper()
		got, err := w.p.App.Webhooks.Get(t.Context(), paneltest.Subject(w.root), webhooks.Scope{}, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(); got.UpdatedAt.IsZero() || !got.UpdatedAt.Equal(got.CreatedAt) {
		t.Errorf("a new webhook: %v, created %v", got.UpdatedAt, got.CreatedAt)
	}
	w.p.Clock.Advance(time.Hour)
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: adminPath(c.ID), Cookie: w.rootC, Body: map[string]any{"name": "Renamed"}})
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), "updated_at") || strings.Contains(string(res.Body), "UpdatedAt") {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if got := read(); !got.UpdatedAt.Equal(got.CreatedAt.Add(time.Hour)) {
		t.Errorf("after an update: %v, created %v", got.UpdatedAt, got.CreatedAt)
	}
}
