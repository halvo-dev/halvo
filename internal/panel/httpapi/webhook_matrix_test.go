package httpapi_test

import (
	"context"
	"net/http"
	"sync"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

// matrixEndpoint resolves to loopback, which safehttp refuses for webhooks
// without the private-network setting: test sends never touch the network.
const matrixEndpoint = "https://localhost/matrix"

var (
	matrixHooksMu sync.Mutex
	matrixHooks   = map[*world]map[string]string{}
)

// webhookFixture creates a webhook of the scope ("" = global) outside the
// matrix's grant set (the removed permission must not stop the fixture).
func (w *world) webhookFixture(server, name string) string {
	app := w.p.App.Webhooks
	svc := &webhooks.Service{Pool: app.Pool, Clock: app.Clock, Master: app.Master, Authz: authz.New(authz.M1Grants{}),
		Recorder: app.Recorder, Settings: app.Settings, Deliverer: app.Deliverer, Logger: app.Logger}
	obj := jsonbody.Object{"name": name, "type": "regular", "endpoint": matrixEndpoint, "events": []any{"server:backup.complete"}}
	out, err := svc.Create(context.Background(), paneltest.Subject(w.root), webhooks.Scope{Server: server}, obj, webhooks.Meta{})
	if err != nil {
		w.p.T.Fatal(err)
	}
	return out.ID
}

// sharedWebhook is the webhook the read, update, test and rotate rows use.
func (w *world) sharedWebhook(server string) string {
	matrixHooksMu.Lock()
	defer matrixHooksMu.Unlock()
	if matrixHooks[w] == nil {
		matrixHooks[w] = map[string]string{}
	}
	if id := matrixHooks[w][server]; id != "" {
		return id
	}
	id := w.webhookFixture(server, "matrix-shared")
	matrixHooks[w][server] = id
	return id
}

func (w *world) webhookDelivery(webhookID string) string {
	id := ids.New(ids.WebhookDelivery)
	_, err := w.p.Pool.Exec(context.Background(), `INSERT INTO webhooks.deliveries
		(id, webhook_id, event, occurred_at, payload, state, next_attempt_at, created_at)
		VALUES ($1, $2, 'server:backup.complete', $3, $4, 'failed', $3, $3)`, id, webhookID, w.p.Clock.Now(), []byte(`{}`))
	if err != nil {
		w.p.T.Fatal(err)
	}
	return id
}

// dropWebhooks removes the throwaways of earlier create and delete rows,
// so the limits (10 per server, 100 global) never answer instead of authz.
func (w *world) dropWebhooks() {
	if _, err := w.p.Pool.Exec(context.Background(), `DELETE FROM webhooks.webhooks WHERE name <> 'matrix-shared'`); err != nil {
		w.p.T.Fatal(err)
	}
}

// webhookRequests are the SPEC-0008 webhook operations of TASK-0071 in the
// permission matrix (D21, D30).
func (w *world) webhookRequests() map[string]func(string, paneltest.User) paneltest.Request {
	body := map[string]any{"name": "matrix-created", "type": "regular", "endpoint": matrixEndpoint, "events": []string{"server:backup.complete"}}
	adm := "/api/application/webhooks"
	srv := func() string { return "/api/client/servers/" + w.serverID + "/webhooks" }
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listAdminWebhooks": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: adm, Cookie: c}
		},
		"createAdminWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.dropWebhooks()
			return paneltest.Request{Method: http.MethodPost, Path: adm, Cookie: c, Body: body}
		},
		"getAdminWebhook": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: adm + "/" + w.sharedWebhook(""), Cookie: c}
		},
		"updateAdminWebhook": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: adm + "/" + w.sharedWebhook(""), Cookie: c, Body: map[string]any{"description": "matrix"}}
		},
		"deleteAdminWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.dropWebhooks()
			return paneltest.Request{Method: http.MethodDelete, Path: adm + "/" + w.webhookFixture("", "matrix-victim"), Cookie: c}
		},
		"testAdminWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: adm + "/" + w.sharedWebhook("") + "/test", Cookie: c}
		},
		"rotateAdminWebhookSecret": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: adm + "/" + w.sharedWebhook("") + "/rotate-secret", Cookie: c}
		},
		"listAdminWebhookDeliveries": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: adm + "/" + w.sharedWebhook("") + "/deliveries", Cookie: c}
		},
		"redeliverAdminWebhookDelivery": func(c string, _ paneltest.User) paneltest.Request {
			id := w.sharedWebhook("")
			return paneltest.Request{Method: http.MethodPost, Path: adm + "/" + id + "/deliveries/" + w.webhookDelivery(id) + "/redeliver", Cookie: c}
		},
		"listServerWebhooks": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv(), Cookie: c}
		},
		"createServerWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.dropWebhooks()
			return paneltest.Request{Method: http.MethodPost, Path: srv(), Cookie: c, Body: body}
		},
		"getServerWebhook": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv() + "/" + w.sharedWebhook(w.serverID), Cookie: c}
		},
		"updateServerWebhook": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: srv() + "/" + w.sharedWebhook(w.serverID), Cookie: c, Body: map[string]any{"description": "matrix"}}
		},
		"deleteServerWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.dropWebhooks()
			return paneltest.Request{Method: http.MethodDelete, Path: srv() + "/" + w.webhookFixture(w.serverID, "matrix-victim"), Cookie: c}
		},
		"testServerWebhook": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: srv() + "/" + w.sharedWebhook(w.serverID) + "/test", Cookie: c}
		},
		"rotateServerWebhookSecret": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv() + "/" + w.sharedWebhook(w.serverID) + "/rotate-secret", Cookie: c}
		},
		"listServerWebhookDeliveries": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: srv() + "/" + w.sharedWebhook(w.serverID) + "/deliveries", Cookie: c}
		},
		"redeliverServerWebhookDelivery": func(c string, _ paneltest.User) paneltest.Request {
			id := w.sharedWebhook(w.serverID)
			return paneltest.Request{Method: http.MethodPost, Path: srv() + "/" + id + "/deliveries/" + w.webhookDelivery(id) + "/redeliver", Cookie: c}
		},
	}
}
