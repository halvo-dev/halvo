// The SPEC-0010 branding handlers (TASK-0092; D17, D32, D50): uploads are
// bounded, decoded and re-encoded by admin.Branding; the images are served
// with a fixed Content-Type and Content-Security-Policy default-src 'none'.

package http

import (
	"errors"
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
	"github.com/halvo/halvo/internal/panel/platform/upload"
)

// BrandingCSP is the Content-Security-Policy of the served images.
const BrandingCSP = "default-src 'none'"

// WithBranding wires the branding images, the authorizer of their admin
// routes (admin.settings.manage) and the reader of their uploads, which the
// icons share. Without it the branding operations answer 501 not_implemented.
func (h *Handlers) WithBranding(b *admin.Branding, a *authz.Authorizer, uploads *upload.Reader) *Handlers {
	h.branding, h.authz, h.uploads = b, a, uploads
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

// allow checks a node-independent admin permission before the body is read; the
// service decides again.
func (h *Handlers) allow(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	if h.authz == nil {
		h.spec0010Unavailable(w, r)
		return false
	}
	err := h.authz.CheckAdminNode(r.Context(), authz.SubjectFrom(r.Context()), p, "")
	if errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrOtherNode) {
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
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
// (admin.settings.manage). A body over the asset's bound, like every decode
// failure, is 422 branding_invalid.
func (h *Handlers) UploadBrandingAsset(w http.ResponseWriter, r *http.Request, asset openapi.BrandingAsset) {
	svc := h.brandingSvc(w, r)
	if svc == nil || !h.allow(w, r, permissions.AdminSettingsManage) {
		return
	}
	a := admin.Asset(asset)
	maxBytes, _, ok := a.Limits()
	if !ok {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/asset", apierrors.ValidationFailed)))
		return
	}
	body, done, err := h.uploads.Read(r, authz.SubjectFrom(r.Context()).UserID, int64(maxBytes), admin.ErrBrandingInvalid)
	defer done()
	if err != nil {
		problem.Write(w, r, h.logger, err)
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
	if svc == nil || !h.allow(w, r, permissions.AdminSettingsManage) {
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
