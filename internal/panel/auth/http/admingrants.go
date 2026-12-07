package http

import (
	"errors"
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// errNoAuthorizer is the fail-closed answer of an unwired authorizer.
var errNoAuthorizer = errors.New("auth http: admin grants without an authorizer")

// GetAccountAdminGrants implements GET /api/client/account/admin-grants
// (SPEC-0010 D53): the session user's own effective admin grants, read
// through the authorizer that decides every admin request
// (authz.Authorizer.AdminGrants: implications expanded, node scopes merged
// per permission across roles, D27; unknown stored keys ignored). There is
// no user parameter, so only the caller's own grants are ever returned. A
// root admin gets root true and no grants. auth_version is the session's:
// a role change bumps the user's auth_version and so ends this session
// (D6); the next session reads the new grants.
//
// The response only drives what the SPA shows; every admin request is
// still decided by authz on the server (S-01).
func (h *Handlers) GetAccountAdminGrants(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if h.authz == nil {
		problem.Write(w, r, h.logger, errNoAuthorizer)
		return
	}
	// The subject RequireSession derived from this session; the access
	// class (account_read) refuses API keys before the handler runs, and a
	// key subject is never answered here.
	subject := authz.SubjectFrom(r.Context())
	if subject.Key != nil || subject.UserID != sess.User.ID {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	g, err := h.authz.AdminGrants(r.Context(), subject)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, AdminGrantsOut(g, sess.AuthVersion))
}

// AdminGrantsOut is the wire form of g (D53): root without grants, else
// every admin permission g holds on at least one node, in catalog order,
// with its node scope.
func AdminGrantsOut(g authz.AdminGrants, authVersion int64) openapi.AccountAdminGrants {
	out := openapi.AccountAdminGrants{Root: g.Root(), Grants: []openapi.AdminGrant{}, AuthVersion: authVersion}
	if g.Root() {
		return out
	}
	for _, p := range g.Permissions() {
		sc := g.Nodes(p)
		nodes := make([]openapi.NodeID, 0, len(sc.NodeIDs))
		if !sc.All {
			nodes = append(nodes, sc.NodeIDs...)
		}
		out.Grants = append(out.Grants, openapi.AdminGrant{
			Permission: string(p),
			Scope:      openapi.AdminGrantScope{All: sc.All, NodeIds: nodes},
		})
	}
	return out
}
