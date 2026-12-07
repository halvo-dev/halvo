// The SPEC-0010 branding handlers (TASK-0092; D17, D32, D50): uploads are
// bounded, decoded and re-encoded by admin.Branding; the images are served
// with a fixed Content-Type and Content-Security-Policy default-src 'none'.

package http

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// BrandingCSP is the Content-Security-Policy of the served images.
const BrandingCSP = "default-src 'none'"

// WithBranding wires the branding images and the authorizer of their
// admin routes (admin.settings.manage). Without it the branding
// operations answer 501 not_implemented.
func (h *Handlers) WithBranding(b *admin.Branding, a *authz.Authorizer) *Handlers {
	h.branding, h.authz = b, a
	return h
}

// brandingSvc returns the wired branding, or answers 501 and returns nil.
func (h *Handlers) brandingSvc(w http.ResponseWriter, r *http.Request) *admin.Branding {
	if h.branding == nil || h.authz == nil {
		h.spec0010Unavailable(w, r)
		return nil
	}
	return h.branding
}

// checkSettingsManage checks admin.settings.manage (node-independent).
func (h *Handlers) checkSettingsManage(w http.ResponseWriter, r *http.Request) bool {
	err := h.authz.CheckAdminNode(r.Context(), authz.SubjectFrom(r.Context()), permissions.AdminSettingsManage, "")
	if errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrOtherNode) {
		err = problem.New(apierrors.Forbidden, "")
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return false
	}
	return true
}

// settingsEvent is the base of the admin:settings.update event of a
// branding change: the request's actor (its key or user), IP and user
// agent.
func settingsEvent(r *http.Request) genactivity.Event {
	sub := authz.SubjectFrom(r.Context())
	actor := genactivity.Actor{Kind: genactivity.UserActor, ID: sub.UserID}
	if sub.Key != nil {
		actor = genactivity.Actor{Kind: genactivity.APIKeyActor, ID: sub.Key.ID()}
	}
	return genactivity.Event{Actor: actor, IP: authhttp.ClientIP(r), UserAgent: activity.UserAgent(r.UserAgent())}
}

// UploadBrandingAsset implements PUT /api/application/settings/branding/{asset}
// (admin.settings.manage). The body is read into a buffer one byte over
// the asset's bound; anything over it, like every decode failure, is 422
// branding_invalid.
func (h *Handlers) UploadBrandingAsset(w http.ResponseWriter, r *http.Request, asset openapi.BrandingAsset) {
	svc := h.brandingSvc(w, r)
	if svc == nil || !h.checkSettingsManage(w, r) {
		return
	}
	a := admin.Asset(asset)
	maxBytes, _, ok := a.Limits()
	if !ok {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/asset", apierrors.ValidationFailed)))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(maxBytes)+1))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		problem.Write(w, r, h.logger, admin.ErrBrandingInvalid)
		return
	case err != nil:
		problem.Write(w, r, h.logger, problem.New(apierrors.BadRequest, "The request body could not be read."))
		return
	}
	enc, updated, err := svc.Put(r.Context(), settingsEvent(r), a, body)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.BrandingAssetInfo{
		Asset: openapi.BrandingAssetName(a), ContentType: openapi.Imagepng, Width: enc.Width, Height: enc.Height,
		SizeBytes: int64(len(enc.PNG)), UpdatedAt: updated.UTC(),
	})
}

// DeleteBrandingAsset implements DELETE /api/application/settings/branding/{asset}
// (admin.settings.manage; idempotent).
func (h *Handlers) DeleteBrandingAsset(w http.ResponseWriter, r *http.Request, asset openapi.BrandingAsset) {
	svc := h.brandingSvc(w, r)
	if svc == nil || !h.checkSettingsManage(w, r) {
		return
	}
	if _, _, ok := admin.Asset(asset).Limits(); !ok {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/asset", apierrors.ValidationFailed)))
		return
	}
	if err := svc.Delete(r.Context(), settingsEvent(r), admin.Asset(asset)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetBrandingLogo implements GET /branding/logo.png (public).
func (h *Handlers) GetBrandingLogo(w http.ResponseWriter, r *http.Request) {
	h.serveBranding(w, r, admin.AssetLogo)
}

// GetBrandingFavicon implements GET /branding/favicon.png (public).
func (h *Handlers) GetBrandingFavicon(w http.ResponseWriter, r *http.Request) {
	h.serveBranding(w, r, admin.AssetFavicon)
}

func (h *Handlers) serveBranding(w http.ResponseWriter, r *http.Request, a admin.Asset) {
	if h.branding == nil {
		h.spec0010Unavailable(w, r)
		return
	}
	img, err := h.branding.Get(r.Context(), a)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "image/png")
	hd.Set("Content-Security-Policy", BrandingCSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Length", strconv.Itoa(len(img.PNG)))
	hd.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(img.PNG)
	}
}
