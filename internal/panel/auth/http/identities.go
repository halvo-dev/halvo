package http

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Identity providers, external login, linking and IdP sudo (SPEC-0009
// D13, D14, D43, D63, D64, D78, D89; TASK-0083). The access matrix
// (RequireSession) admits each route's session state; the services
// re-check binding, sudo and root in their transaction.

// OAuthCookieName is the cookie a flow's state row is bound to (D13): a
// random value per browser, of which the row stores the SHA-256. It is
// SameSite=Lax so the provider's top-level redirect back carries it.
const OAuthCookieName = "__Host-halvo_oauth"

// oauthBrowser returns the request's __Host-halvo_oauth value; a start
// without a well-formed one gets a new cookie.
func oauthBrowser(w http.ResponseWriter, r *http.Request) secret.Secret {
	if b := presentedOAuthBrowser(r); auth.ValidBrowserBinding(b) {
		return b
	}
	b := auth.NewBrowserBinding()
	http.SetCookie(w, &http.Cookie{
		Name: OAuthCookieName, Value: b.Reveal(), Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	return b
}

func presentedOAuthBrowser(r *http.Request) secret.Secret {
	c, err := r.Cookie(OAuthCookieName)
	if err != nil {
		return secret.Secret{}
	}
	return secret.New(c.Value)
}

// sameOriginNavigation enforces the Sec-Fetch-Site rule of the state-writing
// GETs outside CrossOriginProtection (startIdentityLink, startSudoOAuth):
// same-origin or none, anything else (also a missing header) is refused.
func sameOriginNavigation(r *http.Request) error {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return nil
	}
	return problem.New(apierrors.CrossOriginRejected, "Cross-origin request rejected.")
}

func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
}

// startRedirect answers a start: the provider URL, the neutral page of
// failPage when the provider cannot be reached, a problem otherwise.
func (h *Handlers) startRedirect(w http.ResponseWriter, r *http.Request, loc string, err error, failPage string) {
	if errors.Is(err, auth.ErrOAuthUnreachable) {
		redirect(w, h.svc.PublicPage(failPage+"#error=oauth_failed"))
		return
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	redirect(w, loc)
}

// ListOAuthProviders implements GET /api/client/auth/oauth/providers.
func (h *Handlers) ListOAuthProviders(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	list, err := h.svc.LoginProviders(r.Context())
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.OAuthProviderList{Data: make([]openapi.OAuthProvider, 0, len(list))}
	for _, p := range list {
		out.Data = append(out.Data, openapi.OAuthProvider{Id: p.ID, Kind: openapi.IdentityProviderKind(p.Kind), Name: p.Name})
	}
	jsonbody.Write(w, http.StatusOK, out)
}

func providerNotFound(w http.ResponseWriter, r *http.Request, h *Handlers) {
	problem.Write(w, r, h.logger, auth.ErrProviderNotFound)
}

// StartOAuthLogin implements GET /api/client/auth/oauth/{idp_id}/start.
func (h *Handlers) StartOAuthLogin(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if h.refuseKey(w, r) {
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	loc, err := h.svc.StartOAuthLogin(r.Context(), idpID, oauthBrowser(w, r), client(r))
	h.startRedirect(w, r, loc, err, "/login")
}

// StartIdentityLink implements GET
// /api/client/account/identities/{idp_id}/link (sudo, D63).
func (h *Handlers) StartIdentityLink(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if err := sameOriginNavigation(r); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	loc, err := h.svc.StartIdentityLink(r.Context(), sess, idpID, oauthBrowser(w, r), client(r))
	h.startRedirect(w, r, loc, err, "/account/security")
}

// StartSudoOAuth implements GET /api/client/auth/sudo/oauth/{idp_id}/start
// (D64).
func (h *Handlers) StartSudoOAuth(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if err := sameOriginNavigation(r); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	loc, err := h.svc.StartSudoOAuth(r.Context(), sess, idpID, oauthBrowser(w, r), client(r))
	h.startRedirect(w, r, loc, err, "/account/security")
}

// OauthCallback implements GET /api/client/auth/oauth/{idp_id}/callback:
// every outcome is a 302 to the SPA; the query is validated by the
// service, never by the router (a malformed parameter is a failure like
// any other).
func (h *Handlers) OauthCallback(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID, _ openapi.OauthCallbackParams) {
	if h.refuseKey(w, r) {
		return
	}
	ctx := r.Context()
	in := auth.CallbackInput{
		IdpID: idpID, Query: r.URL.Query(), Browser: presentedOAuthBrowser(r), Presented: cookieToken(r), Client: client(r),
	}
	if len(r.URL.RawQuery) > 8192 {
		in.Query = url.Values{}
	}
	if !in.Presented.IsZero() {
		if sess, rotated, err := h.svc.Authenticate(ctx, in.Presented); err == nil {
			in.Session, in.HasSession = sess, true
			if !rotated.IsZero() {
				setSessionCookie(w, rotated, sess, h.svc.Now())
				in.Presented = rotated
			}
		}
	}
	res, err := h.svc.OAuthCallback(ctx, in)
	if err == nil {
		switch {
		case res.Login != nil:
			setSessionCookie(w, res.Login.Token, res.Login.Session, h.svc.Now())
		case res.Sudo != nil:
			setSessionCookie(w, res.Sudo.Token, res.Sudo.Session, h.svc.Now())
		}
	}
	redirect(w, res.Location)
}

// ListIdentities implements GET /api/client/account/identities.
func (h *Handlers) ListIdentities(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	list, err := h.svc.ListIdentities(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.IdentityList{Data: make([]openapi.Identity, 0, len(list))}
	for _, i := range list {
		out.Data = append(out.Data, openapi.Identity{
			Id: i.ID, IdpId: i.IdpID, IdpName: i.IdpName, Kind: openapi.IdentityProviderKind(i.Kind),
			ExternalName: i.ExternalName, CreatedAt: i.CreatedAt.UTC(),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// ListAdminUserIdentities implements GET
// /api/application/users/{user_id}/identities (admin.users.identity_unlink,
// TASK-0666). What the provider says about the user stays out of the answer.
func (h *Handlers) ListAdminUserIdentities(w http.ResponseWriter, r *http.Request, userID openapi.AdminUserID) {
	// The early answer, as for the other actions on a user; auth.Admin decides
	// under its locks.
	if err := h.adminCheck(r, permissions.AdminUsersIdentityUnlink); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	actor, ok := auth.AdminActorFrom(r.Context(), client(r))
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	list, err := h.svc.Admin().ListIdentities(r.Context(), actor, userID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AdminUserIdentityList{Data: make([]openapi.AdminUserIdentity, 0, len(list))}
	for _, i := range list {
		out.Data = append(out.Data, openapi.AdminUserIdentity{
			Id: i.ID, IdpId: i.IdpID, IdpName: i.IdpName, Kind: openapi.IdentityProviderKind(i.Kind), CreatedAt: i.CreatedAt.UTC(),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// UnlinkIdentity implements DELETE
// /api/client/account/identities/{identity_id} (sudo, D9, D14).
func (h *Handlers) UnlinkIdentity(w http.ResponseWriter, r *http.Request, identityID openapi.IdentityID) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if !ids.Valid(ids.Identity, identityID) {
		problem.Write(w, r, h.logger, auth.ErrIdentityNotFound)
		return
	}
	if err := h.svc.UnlinkIdentity(r.Context(), sess, identityID, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// adminCheck checks an admin permission of the request's subject.
func (h *Handlers) adminCheck(r *http.Request, p permissions.Permission) error {
	if h.authz == nil {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	ctx := r.Context()
	if err := h.authz.Check(ctx, authz.SubjectFrom(ctx), p, authz.Admin()); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
		}
		return err
	}
	return nil
}

func providerJSON(p auth.IdentityProvider) openapi.IdentityProvider {
	algs := make([]openapi.IdentityProviderAlg, 0, len(p.AllowedAlgs))
	for _, a := range p.AllowedAlgs {
		algs = append(algs, openapi.IdentityProviderAlg(a))
	}
	redirectURI := p.RedirectURI
	scopes := p.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return openapi.IdentityProvider{
		Id: p.ID, Kind: openapi.IdentityProviderKind(p.Kind), Name: p.Name, ClientId: p.ClientID,
		HasClientSecret: p.HasClientSecret, Issuer: p.Issuer, DiscoveryUrl: p.DiscoveryURL, Scopes: scopes,
		AllowedAlgs: algs, AzpRequired: p.AzpRequired, AllowPrivateNetwork: p.AllowPrivateNetwork,
		CreateUsers: p.CreateUsers, LinkByEmail: p.LinkByEmail, Enabled: p.Enabled, CaPem: p.CAPEM,
		RedirectUri: &redirectURI, IdentityCount: p.IdentityCount, CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(),
	}
}

// ListIdentityProviders implements GET /api/application/identity-providers
// (admin.settings.read).
func (h *Handlers) ListIdentityProviders(w http.ResponseWriter, r *http.Request, params openapi.ListIdentityProvidersParams) {
	if err := h.adminCheck(r, permissions.AdminSettingsRead); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	after, limit := "", 50
	if params.Cursor != nil {
		if !ids.Valid(ids.IdentityProvider, *params.Cursor) {
			problem.Write(w, r, h.logger, problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed)))
			return
		}
		after = *params.Cursor
	}
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > 100 {
			problem.Write(w, r, h.logger, problem.Validation(problem.Field("/limit", apierrors.ValidationFailed)))
			return
		}
		limit = *params.Limit
	}
	list, next, err := h.svc.ListIdentityProviders(r.Context(), after, limit)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.IdentityProviderList{Data: make([]openapi.IdentityProvider, 0, len(list))}
	for _, p := range list {
		out.Data = append(out.Data, providerJSON(p))
	}
	if next != "" {
		out.NextCursor = &next
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetIdentityProvider implements GET
// /api/application/identity-providers/{idp_id} (admin.settings.read).
func (h *Handlers) GetIdentityProvider(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if err := h.adminCheck(r, permissions.AdminSettingsRead); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	p, err := h.svc.GetIdentityProvider(r.Context(), idpID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, providerJSON(p))
}

// ParseProviderInput reads an IdentityProviderCreate (create) or an
// IdentityProviderUpdate strictly (also the fuzz target).
func ParseProviderInput(obj jsonbody.Object, create bool) (auth.ProviderInput, error) {
	var f jsonbody.Fields
	var in auth.ProviderInput
	members := []string{"name", "client_id", "client_secret", "issuer", "discovery_url", "scopes", "allowed_algs",
		"azp_required", "allow_private_network", "create_users", "link_by_email", "enabled", "ca_pem"}
	if create {
		members = append(members, "kind")
	} else if len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed)
	}
	f.Only("", obj, members...)
	str := func(name string, dst *auth.Opt[string], maxChars int) {
		if _, ok := obj[name]; !ok {
			return
		}
		if v, ok := f.String("", obj, name, true); ok {
			if len([]rune(v)) > maxChars {
				f.Add("/"+name, apierrors.ValidationFailed)
				return
			}
			*dst = auth.Some(v)
		}
	}
	if create {
		kind, ok := f.String("", obj, "kind", true)
		if ok {
			in.Kind = kind
		}
	}
	str("name", &in.Name, 64)
	str("client_id", &in.ClientID, 256)
	str("issuer", &in.Issuer, 512)
	str("discovery_url", &in.DiscoveryURL, 512)
	var sec auth.Opt[string]
	str("client_secret", &sec, 1024)
	if sec.Set {
		in.ClientSecret = auth.Some(secret.New(sec.V))
	}
	list := func(name string, dst *auth.Opt[[]string]) {
		v, ok := obj[name]
		if !ok {
			return
		}
		arr, isArr := v.([]any)
		if !isArr || len(arr) > 16 {
			f.Add("/"+name, apierrors.ValidationFailed)
			return
		}
		out := make([]string, 0, len(arr))
		for i, x := range arr {
			s, isString := x.(string)
			if !isString {
				f.Add("/"+name+"/"+strconv.Itoa(i), apierrors.ValidationFailed)
				return
			}
			out = append(out, s)
		}
		*dst = auth.Some(out)
	}
	list("scopes", &in.Scopes)
	list("allowed_algs", &in.AllowedAlgs)
	flag := func(name string, dst *auth.Opt[bool]) {
		v, ok := obj[name]
		if !ok {
			return
		}
		b, isBool := v.(bool)
		if !isBool {
			f.Add("/"+name, apierrors.ValidationFailed)
			return
		}
		*dst = auth.Some(b)
	}
	flag("azp_required", &in.AzpRequired)
	flag("allow_private_network", &in.AllowPrivateNetwork)
	flag("create_users", &in.CreateUsers)
	flag("link_by_email", &in.LinkByEmail)
	flag("enabled", &in.Enabled)
	if v, ok := obj["ca_pem"]; ok {
		switch x := v.(type) {
		case nil:
			in.CAPEM = auth.Some[*string](nil)
		case string:
			if len(x) > auth.CAPEMMax {
				f.Add("/ca_pem", apierrors.ValidationFailed)
			} else {
				in.CAPEM = auth.Some(&x)
			}
		default:
			f.Add("/ca_pem", apierrors.ValidationFailed)
		}
	}
	if err := f.Err(); err != nil {
		return auth.ProviderInput{}, err
	}
	return in, nil
}

// CreateIdentityProvider implements POST /api/application/identity-providers
// (admin.settings.manage and a human root session in sudo, D89).
func (h *Handlers) CreateIdentityProvider(w http.ResponseWriter, r *http.Request) {
	if err := h.adminCheck(r, permissions.AdminSettingsManage); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseProviderInput(obj, true)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	sess, ok := SessionFrom(r.Context())
	p, err := h.svc.CreateIdentityProvider(r.Context(), sess, ok, in, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, providerJSON(p))
}

// UpdateIdentityProvider implements PATCH
// /api/application/identity-providers/{idp_id} (admin.settings.manage;
// trust-widening changes additionally a human root session in sudo, D43,
// D49, D89).
func (h *Handlers) UpdateIdentityProvider(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if err := h.adminCheck(r, permissions.AdminSettingsManage); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseProviderInput(obj, false)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	sess, ok := SessionFrom(r.Context())
	p, err := h.svc.UpdateIdentityProvider(r.Context(), sess, ok, idpID, in, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, providerJSON(p))
}

// DeleteIdentityProvider implements DELETE
// /api/application/identity-providers/{idp_id} (admin.settings.manage).
func (h *Handlers) DeleteIdentityProvider(w http.ResponseWriter, r *http.Request, idpID openapi.IdentityProviderID) {
	if err := h.adminCheck(r, permissions.AdminSettingsManage); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if !ids.Valid(ids.IdentityProvider, idpID) {
		providerNotFound(w, r, h)
		return
	}
	sess, ok := SessionFrom(r.Context())
	if err := h.svc.DeleteIdentityProvider(r.Context(), sess, ok, idpID, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
