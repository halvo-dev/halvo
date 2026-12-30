// Package http holds the handlers of the avatars (SPEC-0009 D102, D104;
// TASK-0548): the picture for everybody who may see the user, and the own
// upload. Removing the picture of another user is an admin operation
// (admin/http).
package http

import (
	"log/slog"
	"net/http"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/profile/avatars"
)

// maxAge is how long a browser keeps a picture without asking again.
const maxAge = 24 * time.Hour

// Handlers implements the avatar operations of the client API.
type Handlers struct {
	svc    *avatars.Service
	logger *slog.Logger
}

// New returns the handlers.
func New(svc *avatars.Service, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, logger: logger}
}

// GetAvatar implements GET /api/client/avatars/{avatar_id}. The version in the
// address is for the browser's cache alone.
func (h *Handlers) GetAvatar(w http.ResponseWriter, r *http.Request, avatarID openapi.AvatarID, _ openapi.GetAvatarParams) {
	i, err := h.svc.Picture(r.Context(), authz.SubjectFrom(r.Context()), avatarID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	icon.ServeVersioned(w, r, i, maxAge)
}

// UploadAccountAvatar implements PUT /api/client/account/avatar.
func (h *Handlers) UploadAccountAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sess, ok := authhttp.SessionFrom(ctx)
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	// Before the body is read.
	if err := h.svc.CheckUpload(ctx); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	body, done, err := h.svc.ReadBody(r, sess.User.ID)
	defer done()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	address, err := h.svc.Upload(ctx, sess, client(r), body)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.AccountAvatar{AvatarUrl: &address})
}

// DeleteAccountAvatar implements DELETE /api/client/account/avatar.
func (h *Handlers) DeleteAccountAvatar(w http.ResponseWriter, r *http.Request) {
	sess, ok := authhttp.SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if err := h.svc.Delete(r.Context(), sess, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func client(r *http.Request) auth.Client {
	return auth.Client{IP: authhttp.ClientIP(r), UserAgent: r.UserAgent()}
}
