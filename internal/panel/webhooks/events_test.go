package webhooks_test

import (
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

func (w *world) events(cookie, path string) []string {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path + "/events", Cookie: cookie})
	if res.Status != http.StatusOK {
		w.t.Fatalf("GET %s/events: %d %s", path, res.Status, res.Body)
	}
	var out struct {
		Events []string `json:"events"`
	}
	res.JSON(w.t, &out)
	return out.Events
}

// The event list of each scope is what a webhook of that scope can really
// subscribe to: creating a webhook accepts every listed event and refuses
// every other catalog name, the synthetic test event included.
// Task: TASK-0540 AC-02
func TestEventListEqualsSubscribableEvents(t *testing.T) {
	w := newWorld(t)
	const endpoint = "https://hooks.example.com/x"
	for _, sc := range []struct{ name, cookie, path string }{
		{"global", w.rootC, "/api/application/webhooks"},
		{"server", w.ownerC, w.serverPath("")},
	} {
		t.Run(sc.name, func(t *testing.T) {
			listed := w.events(sc.cookie, sc.path)
			if len(listed) == 0 || slices.Contains(listed, string(genactivity.HalvoWebhookTest)) {
				t.Fatalf("listed %v", listed)
			}
			for chunk := range slices.Chunk(listed, webhooks.MaxEvents) {
				w.create(sc.cookie, sc.path, hook(endpoint, chunk...), http.StatusCreated)
			}
			refused := 0
			for _, name := range genactivity.All() {
				if slices.Contains(listed, string(name)) {
					continue
				}
				refused++
				if _, res := w.create(sc.cookie, sc.path, hook(endpoint, string(name)), http.StatusUnprocessableEntity); res.Code() != "validation_failed" {
					t.Errorf("%s: %s", name, res.Body)
				}
			}
			if refused == 0 || refused+len(listed) != len(genactivity.All()) {
				t.Fatalf("%d listed and %d refused of %d catalog events", len(listed), refused, len(genactivity.All()))
			}
		})
	}
}

// The lists follow the access rules of the webhook lists: 404 before 403
// for a server the caller cannot see, and no admin list for its owner.
// Task: TASK-0540 AC-02
func TestEventListAccess(t *testing.T) {
	w := newWorld(t)
	stranger, member := w.p.Login(w.p.CreateUser("stranger", false)), w.p.CreateUser("member", false)
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.details.read}', now(), now())`, ids.New(ids.Subuser), w.srv, member.ID)
	for _, tc := range []struct {
		name, cookie, path string
		status             int
		code               string
	}{
		{"admin list as the owner", w.ownerC, "/api/application/webhooks", http.StatusForbidden, "forbidden"},
		{"foreign server", stranger, w.serverPath(""), http.StatusNotFound, "not_found"},
		{"unknown server", w.ownerC, "/api/client/servers/" + ids.New(ids.Server) + "/webhooks", http.StatusNotFound, "not_found"},
		{"subuser without server.webhooks.read", w.p.Login(member), w.serverPath(""), http.StatusForbidden, "forbidden"},
		{"no session", "", w.serverPath(""), http.StatusUnauthorized, "unauthorized"},
	} {
		if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: tc.path + "/events", Cookie: tc.cookie}); res.Status != tc.status || res.Code() != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, res.Status, res.Body, tc.status, tc.code)
		}
	}
}
