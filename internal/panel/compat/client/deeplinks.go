package client

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The pages of the web interface that a link can lead to.
const (
	serverPage      = "/servers/"
	adminServerPage = "/admin/servers/"
	adminUserPage   = "/admin/users/"
	loginPage       = "/login"
)

// ServeLink sends a visitor from a page of the other panels to the page of
// Halvo that shows the same object (D36), and reports whether it did; the web
// interface answers the others. A visitor without a session goes to the login
// and comes back with the same link, whether or not the object exists. One
// who may not see the object gets the same page as for one that does not
// exist, so a link never gives away an ID. The answer can have a new session
// cookie, also the one that the web interface writes. While the panel updates
// itself no link is looked up, and no session changes.
func (h *Handler) ServeLink(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.EscapedPath()
	if !isLink(path) {
		return false
	}
	target, err := h.linkTarget(w, r, path)
	if problem.CodeOf(err) == apierrors.Maintenance {
		core.ServeUpdating(w)
		return true
	}
	if err != nil {
		h.Logger.LogAttrs(r.Context(), slog.LevelError, "link of another panel failed", slog.String("error", err.Error()))
	}
	if err != nil || target == "" {
		return false
	}
	w.Header().Set("Location", target)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusFound)
	return true
}

// isLink reports whether path has one of the forms of D36. Pages of Halvo
// below /admin/servers/ have none of them.
func isLink(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if parts[0] == "server" {
		return len(parts) > 1
	}
	if len(parts) != 4 || parts[0] != "admin" {
		return false
	}
	return parts[2] == "view" && (parts[1] == "servers" || parts[1] == "users") || parts[1] == "servers" && parts[3] == "edit"
}

// linkTarget is where a link leads to, or "" when the web interface answers.
// It is built from fixed pages and a native ID, or is the login with the path
// of the request, never an address that the request names.
func (h *Handler) linkTarget(w http.ResponseWriter, r *http.Request, path string) (string, error) {
	ctx := r.Context()
	if on, err := (core.PanelSettings{Service: h.Settings}).Enabled(ctx); err != nil || !on {
		return "", err
	}
	if h.updating() {
		return "", core.Updating()
	}
	visitor, ok, err := h.visitor(w, r)
	if err != nil {
		return "", err
	}
	if !ok {
		return loginPage + "?" + url.Values{"next": {path}}.Encode(), nil
	}
	page, ok, err := h.Identity.Link(ctx, path)
	if err != nil || !ok {
		return "", err
	}
	if err := h.mayOpen(ctx, visitor, page); err != nil {
		if code := problem.CodeOf(err); code == apierrors.NotFound || code == apierrors.Forbidden {
			return "", nil
		}
		return "", err
	}
	return page, nil
}

// visitor is the user of the session, if it is signed in completely. A
// session that has to go through a further step does that at the login.
func (h *Handler) visitor(w http.ResponseWriter, r *http.Request) (authz.Subject, bool, error) {
	session, err := authhttp.Authenticate(w, r, h.Auth)
	if err != nil {
		if code := problem.CodeOf(err); code == apierrors.Unauthorized || code == apierrors.AccountSuspended {
			err = nil
		}
		return authz.Subject{}, false, err
	}
	return authz.Subject{UserID: session.User.ID, RootAdmin: session.User.RootAdmin}, session.State == auth.StateAuthenticated, nil
}

// mayOpen asks the native service of a page whether the visitor may see what
// it shows.
func (h *Handler) mayOpen(ctx context.Context, visitor authz.Subject, page string) error {
	var err error
	if id, ok := strings.CutPrefix(page, serverPage); ok {
		_, err = h.Servers.Get(ctx, visitor, id)
	} else if id, ok := strings.CutPrefix(page, adminServerPage); ok {
		_, err = h.Servers.AdminServer(ctx, visitor, id)
	} else if id, ok := strings.CutPrefix(page, adminUserPage); ok {
		_, err = h.AdminUsers.Get(ctx, visitor, id)
	} else {
		return problem.New(apierrors.NotFound, "")
	}
	return err
}
