// Package http implements the webhooks REST contract of SPEC-0008
// (D21-D27, D42, D48): global webhooks on the admin routes and server
// webhooks on the client routes.
package http

import (
	"log/slog"
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// Handlers adapts validated HTTP requests to the webhook service.
type Handlers struct {
	logger *slog.Logger
	svc    *webhooks.Service
}

// New returns the handler group. WithService binds its domain implementation.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the service at startup.
func (h *Handlers) WithService(s *webhooks.Service) *Handlers { h.svc = s; return h }

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}

func meta(r *http.Request) webhooks.Meta {
	return webhooks.Meta{IP: authhttp.ClientIP(r), UserAgent: activity.UserAgent(r.UserAgent())}
}

func global() webhooks.Scope                 { return webhooks.Scope{} }
func server(id string) webhooks.Scope        { return webhooks.Scope{Server: id} }
func subject(r *http.Request) authz.Subject  { return authz.SubjectFrom(r.Context()) }
func page(c *string, l *int64) webhooks.Page { return webhooks.Page{Cursor: c, Limit: l} }

func (h *Handlers) list(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, pg webhooks.Page) {
	out, err := h.svc.List(r.Context(), subject(r), sc, pg)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) events(w http.ResponseWriter, r *http.Request, sc webhooks.Scope) {
	names, err := h.svc.Events(r.Context(), subject(r), sc)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, openapi.WebhookEventCatalog{Events: names})
	}
}

// body authorizes the write before it reads the request body.
func (h *Handlers) body(w http.ResponseWriter, r *http.Request, sc webhooks.Scope) (jsonbody.Object, bool) {
	if h.fail(w, r, h.svc.CheckManage(r.Context(), subject(r), sc)) {
		return nil, false
	}
	obj, err := jsonbody.Read(r)
	return obj, !h.fail(w, r, err)
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request, sc webhooks.Scope) {
	obj, ok := h.body(w, r, sc)
	if !ok {
		return
	}
	out, err := h.svc.Create(r.Context(), subject(r), sc, obj, meta(r))
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusCreated, out)
	}
}

func (h *Handlers) get(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string) {
	out, err := h.svc.Get(r.Context(), subject(r), sc, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) update(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string) {
	obj, ok := h.body(w, r, sc)
	if !ok {
		return
	}
	out, err := h.svc.Update(r.Context(), subject(r), sc, id, obj, meta(r))
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) remove(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string) {
	if !h.fail(w, r, h.svc.Delete(r.Context(), subject(r), sc, id, meta(r))) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handlers) test(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string) {
	out, err := h.svc.Test(r.Context(), subject(r), sc, id)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) rotate(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string) {
	out, err := h.svc.RotateSecret(r.Context(), subject(r), sc, id, meta(r))
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) deliveries(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, id string, pg webhooks.Page) {
	jsonbody.Page(w, r, h.logger, func(each func(webhooks.Delivery) error) (*string, error) {
		return h.svc.Deliveries(r.Context(), subject(r), sc, id, pg, each)
	}, func(err error) { h.fail(w, r, err) })
}

func (h *Handlers) redeliver(w http.ResponseWriter, r *http.Request, sc webhooks.Scope, webhookID, deliveryID string, key *string) {
	out, err := h.svc.Redeliver(r.Context(), subject(r), sc, webhookID, deliveryID, key, meta(r))
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusCreated, out)
	}
}

// RedeliverAdminWebhookDelivery queues a global webhook delivery again.
func (h *Handlers) RedeliverAdminWebhookDelivery(w http.ResponseWriter, r *http.Request, id openapi.WebhookID, deliveryID openapi.WebhookDeliveryID, p openapi.RedeliverAdminWebhookDeliveryParams) {
	h.redeliver(w, r, global(), id, deliveryID, p.IdempotencyKey)
}

// RedeliverServerWebhookDelivery queues a server webhook delivery again.
func (h *Handlers) RedeliverServerWebhookDelivery(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, id openapi.WebhookID, deliveryID openapi.WebhookDeliveryID, p openapi.RedeliverServerWebhookDeliveryParams) {
	h.redeliver(w, r, server(serverID), id, deliveryID, p.IdempotencyKey)
}

// ListAdminWebhooks lists the global webhooks.
func (h *Handlers) ListAdminWebhooks(w http.ResponseWriter, r *http.Request, p openapi.ListAdminWebhooksParams) {
	h.list(w, r, global(), page(p.Cursor, p.Limit))
}

// ListAdminWebhookEvents lists the events a global webhook can subscribe to.
func (h *Handlers) ListAdminWebhookEvents(w http.ResponseWriter, r *http.Request) {
	h.events(w, r, global())
}

// CreateAdminWebhook creates a global webhook.
func (h *Handlers) CreateAdminWebhook(w http.ResponseWriter, r *http.Request) {
	h.create(w, r, global())
}

// GetAdminWebhook returns a global webhook.
func (h *Handlers) GetAdminWebhook(w http.ResponseWriter, r *http.Request, id openapi.WebhookID) {
	h.get(w, r, global(), id)
}

// UpdateAdminWebhook updates a global webhook.
func (h *Handlers) UpdateAdminWebhook(w http.ResponseWriter, r *http.Request, id openapi.WebhookID) {
	h.update(w, r, global(), id)
}

// DeleteAdminWebhook deletes a global webhook.
func (h *Handlers) DeleteAdminWebhook(w http.ResponseWriter, r *http.Request, id openapi.WebhookID) {
	h.remove(w, r, global(), id)
}

// TestAdminWebhook sends a test delivery of a global webhook.
func (h *Handlers) TestAdminWebhook(w http.ResponseWriter, r *http.Request, id openapi.WebhookID) {
	h.test(w, r, global(), id)
}

// RotateAdminWebhookSecret rotates a global webhook's secret.
func (h *Handlers) RotateAdminWebhookSecret(w http.ResponseWriter, r *http.Request, id openapi.WebhookID) {
	h.rotate(w, r, global(), id)
}

// ListAdminWebhookDeliveries is a global webhook's delivery log.
func (h *Handlers) ListAdminWebhookDeliveries(w http.ResponseWriter, r *http.Request, id openapi.WebhookID, p openapi.ListAdminWebhookDeliveriesParams) {
	h.deliveries(w, r, global(), id, page(p.Cursor, p.Limit))
}

// ListServerWebhooks lists a server's webhooks.
func (h *Handlers) ListServerWebhooks(w http.ResponseWriter, r *http.Request, s openapi.ServerID, p openapi.ListServerWebhooksParams) {
	h.list(w, r, server(s), page(p.Cursor, p.Limit))
}

// ListServerWebhookEvents lists the events a server webhook can subscribe to.
func (h *Handlers) ListServerWebhookEvents(w http.ResponseWriter, r *http.Request, s openapi.ServerID) {
	h.events(w, r, server(s))
}

// CreateServerWebhook creates a server webhook.
func (h *Handlers) CreateServerWebhook(w http.ResponseWriter, r *http.Request, s openapi.ServerID) {
	h.create(w, r, server(s))
}

// GetServerWebhook returns a server webhook.
func (h *Handlers) GetServerWebhook(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID) {
	h.get(w, r, server(s), id)
}

// UpdateServerWebhook updates a server webhook.
func (h *Handlers) UpdateServerWebhook(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID) {
	h.update(w, r, server(s), id)
}

// DeleteServerWebhook deletes a server webhook.
func (h *Handlers) DeleteServerWebhook(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID) {
	h.remove(w, r, server(s), id)
}

// TestServerWebhook sends a test delivery of a server webhook.
func (h *Handlers) TestServerWebhook(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID) {
	h.test(w, r, server(s), id)
}

// RotateServerWebhookSecret rotates a server webhook's secret.
func (h *Handlers) RotateServerWebhookSecret(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID) {
	h.rotate(w, r, server(s), id)
}

// ListServerWebhookDeliveries is a server webhook's delivery log.
func (h *Handlers) ListServerWebhookDeliveries(w http.ResponseWriter, r *http.Request, s openapi.ServerID, id openapi.WebhookID, p openapi.ListServerWebhookDeliveriesParams) {
	h.deliveries(w, r, server(s), id, page(p.Cursor, p.Limit))
}
