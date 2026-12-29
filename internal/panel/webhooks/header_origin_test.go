package webhooks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

type fieldProblem struct {
	Code   string `json:"code"`
	Errors []struct {
		Pointer string `json:"pointer"`
		Code    string `json:"code"`
	} `json:"errors"`
}

func pointers(t *testing.T, res paneltest.Response) []string {
	t.Helper()
	if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
		t.Fatalf("%d %s, want 422 validation_failed", res.Status, res.Body)
	}
	var p fieldProblem
	res.JSON(t, &p)
	var out []string
	for _, e := range p.Errors {
		if e.Code != "validation_failed" {
			t.Fatalf("%s: %s", e.Pointer, e.Code)
		}
		out = append(out, e.Pointer)
	}
	slices.Sort(out)
	return out
}

// Header values are write-only (D42), so a new receiver gets none that the
// caller did not send: an update that changes scheme, host or port and keeps
// a stored value is refused at that header, whether the header is named with
// keep or not named at all. A new path or query keeps the values.
// Task: TASK-0687 AC-01 (S-13)
func TestAttackStoredHeaderToNewOrigin(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true) // http endpoints on global webhooks
	keep, value := map[string]bool{"keep": true}, map[string]string{"value": "new"}
	type update struct {
		name     string
		endpoint string
		headers  map[string]any
		refused  []string // the pointers of the 422; none is accepted
	}
	const other = "https://other.example.com/hook"
	updates := []update{
		{"other host, headers absent", other, nil, []string{"/headers/X-Api-Key", "/headers/X-Team"}},
		{"other host, both kept", other, map[string]any{"X-Api-Key": keep, "X-Team": keep}, []string{"/headers/X-Api-Key", "/headers/X-Team"}},
		{"other host, other spelling", other, map[string]any{"x-api-key": keep, "X-Team": nil}, []string{"/headers/x-api-key"}},
		{"other host, one sent again", other, map[string]any{"X-Api-Key": value}, []string{"/headers/X-Team"}},
		{"other host, only a new header", other, map[string]any{"X-New": value}, []string{"/headers/X-Api-Key", "/headers/X-Team"}},
		{"subdomain", "https://a.hooks.example.com/hook", nil, []string{"/headers/X-Api-Key", "/headers/X-Team"}},
		{"other port", "https://hooks.example.com:8443/hook", nil, []string{"/headers/X-Api-Key", "/headers/X-Team"}},
		{"new path and query", "https://hooks.example.com/other?key=1", map[string]any{"X-Api-Key": keep}, nil},
		{"same origin, other spelling", "https://HOOKS.example.com:443/hook", nil, nil},
		{"other host, sent again and deleted", other, map[string]any{"x-api-key": value, "X-Team": nil}, nil},
	}
	scopes := []struct {
		name, cookie, list string
		path               func(string) string
		updates            []update
	}{
		{"server", w.ownerC, w.serverPath(""), w.serverPath, updates},
		{"global", w.rootC, "/api/application/webhooks", adminPath, append(slices.Clone(updates),
			update{"other scheme on the same port", "http://hooks.example.com:443/hook", nil, []string{"/headers/X-Api-Key", "/headers/X-Team"}})},
	}
	for _, sc := range scopes {
		for _, u := range sc.updates {
			t.Run(sc.name+"/"+u.name, func(t *testing.T) {
				body := hook("https://hooks.example.com/hook", "server:backup.complete")
				body["headers"] = []map[string]string{{"name": "X-Api-Key", "value": "k"}, {"name": "X-Team", "value": "blue"}}
				c, _ := w.create(sc.cookie, sc.list, body, http.StatusCreated)
				defer w.exec(`DELETE FROM webhooks.webhooks WHERE id = $1`, c.ID)
				row := func() (out string) {
					if err := w.p.Pool.QueryRow(t.Context(), `SELECT w::text FROM webhooks.webhooks w WHERE id = $1`, c.ID).Scan(&out); err != nil {
						t.Fatal(err)
					}
					return out
				}
				before := row()
				patch := map[string]any{"name": "renamed", "endpoint": u.endpoint}
				if u.headers != nil {
					patch["headers"] = u.headers
				}
				res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: sc.path(c.ID), Cookie: sc.cookie, Body: patch})
				if u.refused == nil {
					if res.Status != http.StatusOK || row() == before {
						t.Fatalf("%d %s", res.Status, res.Body)
					}
					return
				}
				if got := pointers(t, res); !slices.Equal(got, u.refused) {
					t.Fatalf("refused at %v, want %v", got, u.refused)
				}
				if row() != before {
					t.Fatal("a refused update changed the webhook")
				}
			})
		}
	}
}

// The receiver's view of the rule: a new path of the same receiver still gets
// the stored value, another receiver only the value of the update.
// Task: TASK-0687 AC-01 (S-13)
func TestNewOriginGetsOnlySentHeaders(t *testing.T) {
	w := newWorld(t)
	w.setting("webhooks.allow_private_network", true)
	attacker := newReceiver(t)
	body := hook(w.recv.url("/hook"), "server:backup.complete")
	body["headers"] = []map[string]string{{"name": "Authorization", "value": "Bearer stored"}}
	c, _ := w.create(w.rootC, "/api/application/webhooks", body, http.StatusCreated)
	patch := func(body map[string]any, status int) {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: adminPath(c.ID), Cookie: w.rootC, Body: body}); res.Status != status {
			t.Fatalf("%d %s, want %d", res.Status, res.Body, status)
		}
	}
	send := func() {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: adminPath(c.ID) + "/test", Cookie: w.rootC}); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
	}
	last := func(r *receiver, n int) string {
		t.Helper()
		got := r.requests()
		if len(got) != n {
			t.Fatalf("%d requests, want %d", len(got), n)
		}
		return got[n-1].Header.Get("Authorization")
	}
	patch(map[string]any{"endpoint": w.recv.url("/moved?key=1")}, http.StatusOK)
	send()
	if got := last(w.recv, 1); got != "Bearer stored" {
		t.Fatalf("new path: Authorization %q", got)
	}
	patch(map[string]any{"endpoint": attacker.url("/hook")}, http.StatusUnprocessableEntity)
	send()
	if got := last(w.recv, 2); got != "Bearer stored" {
		t.Fatalf("after the refusal: Authorization %q", got)
	}
	patch(map[string]any{"endpoint": attacker.url("/hook"), "headers": map[string]any{"Authorization": map[string]string{"value": "Bearer own"}}}, http.StatusOK)
	send()
	if got := last(attacker, 1); got != "Bearer own" {
		t.Fatalf("new receiver: Authorization %q", got)
	}
}
