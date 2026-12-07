// SPEC-0013 notifications and banners (TASK-0123): the generated router
// reaches these methods of the servers handlers; they delegate to the
// notifications module's handlers (internal/panel/notifications/http),
// wired by the composition root.

package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Notifications are the seven SPEC-0013 operations of TASK-0123.
type Notifications interface {
	ListNotifications(w http.ResponseWriter, r *http.Request, params openapi.ListNotificationsParams)
	MarkNotificationsRead(w http.ResponseWriter, r *http.Request)
	MarkAllNotificationsRead(w http.ResponseWriter, r *http.Request)
	ListBanners(w http.ResponseWriter, r *http.Request)
	DismissBanner(w http.ResponseWriter, r *http.Request, id openapi.BannerID)
	GetAdminBanners(w http.ResponseWriter, r *http.Request)
	UpdateAdminBanners(w http.ResponseWriter, r *http.Request)
}

// SetNotifications wires the notification handlers (set once at startup).
func (h *Handlers) SetNotifications(n Notifications) { h.notify = n }

func (h *Handlers) notifications(w http.ResponseWriter, r *http.Request) Notifications {
	if h.notify == nil {
		problem.Write(w, r, h.logger, problem.New(apierrors.Internal, "notifications are not wired"))
	}
	return h.notify
}

// ListNotifications implements GET /api/client/notifications.
func (h *Handlers) ListNotifications(w http.ResponseWriter, r *http.Request, params openapi.ListNotificationsParams) {
	if n := h.notifications(w, r); n != nil {
		n.ListNotifications(w, r, params)
	}
}

// MarkNotificationsRead implements POST /api/client/notifications/read.
func (h *Handlers) MarkNotificationsRead(w http.ResponseWriter, r *http.Request) {
	if n := h.notifications(w, r); n != nil {
		n.MarkNotificationsRead(w, r)
	}
}

// MarkAllNotificationsRead implements POST /api/client/notifications/read-all.
func (h *Handlers) MarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	if n := h.notifications(w, r); n != nil {
		n.MarkAllNotificationsRead(w, r)
	}
}

// ListBanners implements GET /api/client/banners.
func (h *Handlers) ListBanners(w http.ResponseWriter, r *http.Request) {
	if n := h.notifications(w, r); n != nil {
		n.ListBanners(w, r)
	}
}

// DismissBanner implements POST /api/client/banners/{banner_id}/dismiss.
func (h *Handlers) DismissBanner(w http.ResponseWriter, r *http.Request, id openapi.BannerID) {
	if n := h.notifications(w, r); n != nil {
		n.DismissBanner(w, r, id)
	}
}

// GetAdminBanners implements GET /api/application/settings/banners.
func (h *Handlers) GetAdminBanners(w http.ResponseWriter, r *http.Request) {
	if n := h.notifications(w, r); n != nil {
		n.GetAdminBanners(w, r)
	}
}

// UpdateAdminBanners implements PUT /api/application/settings/banners.
func (h *Handlers) UpdateAdminBanners(w http.ResponseWriter, r *http.Request) {
	if n := h.notifications(w, r); n != nil {
		n.UpdateAdminBanners(w, r)
	}
}
