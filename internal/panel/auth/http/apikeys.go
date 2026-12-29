package http

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// API-key request authentication and the key routes (SPEC-0009 D16–D20,
// D38, D41, D56; TASK-0084; S-01, S-09, S-13).
//
// A request whose Authorization header uses the Bearer scheme is an API
// key request (D18): the session cookie is ignored, and both together are
// 400 bad_request. RequireSession authenticates the key
// (auth.AuthenticateKey: format, hash, IP allowlist, expiry, password
// binding, the creator's admin.api_keys.manage, the per-key limit, the
// access matrix for the key's kind, compliance) and stores the key and its
// authz subject (scopes ∩ the user's or creator's current grants), so
// every handler decides through authz.Check (S-01). The unauthenticated
// human auth routes (login, reset, setup, recovery, OAuth, passkey login,
// state, providers, email confirm, captcha) refuse every bearer request
// with 403 api_key_not_allowed without reading the key (refuseKey); the
// public routes outside the session model ignore it.

// MaxBearerBytes bounds a presented bearer value before it is parsed.
const MaxBearerBytes = 256

var (
	errCookieAndBearer = problem.New(apierrors.BadRequest, "Send either a session cookie or an API key, not both.")
	errAuthorization   = problem.New(apierrors.BadRequest, "Send at most one Authorization header.")
)

// sessionOnlyOperations are operations of a class that admits a key kind
// whose contract still refuses every key: they need a session in sudo
// mode, which a key never has (TASK-0090 F6: resetAdminUserMfa answers an
// application key 403 api_key_not_allowed, a handler refusal inside the
// application class like D84's root_only settings fields).
var sessionOnlyOperations = map[string]bool{
	"resetAdminUserMfa": true,
}

// routeOperations maps each generated route pattern to its operation ID.
var routeOperations = func() map[string]string {
	m := map[string]string{}
	for _, r := range permissions.Rules() {
		m[r.Method+" "+r.Path] = r.OperationID
	}
	return m
}()

// bearer returns the presented bearer value of r. attempted is true for
// every Authorization value whose scheme starts with "Bearer" in any case
// (rv0084 finding 3: also "Bearer\tx", "Bearer,x" and a bare "Bearer"),
// so a malformed bearer never falls back to the session cookie; a Basic
// header of a reverse proxy is not a key. The value is well-formed only as
// "Bearer", one or more spaces and one token of b64token characters (RFC
// 6750) of at most MaxBearerBytes; a malformed one is returned as the zero
// secret (answered token_invalid). More than one Authorization header
// together with a bearer is errAuthorization.
func bearer(r *http.Request) (presented secret.Secret, attempted bool, err error) {
	values := r.Header.Values("Authorization")
	found := -1
	for i, v := range values {
		if v = strings.TrimLeft(v, " \t"); len(v) >= 6 && strings.EqualFold(v[:6], "Bearer") {
			found = i
		}
	}
	if found < 0 {
		return secret.Secret{}, false, nil
	}
	if len(values) > 1 {
		return secret.Secret{}, true, errAuthorization
	}
	v := strings.TrimLeft(values[found], " \t")
	rest := strings.TrimRight(v[6:], " ")
	token := strings.TrimLeft(rest, " ")
	if len(token) == len(rest) || len(token) == 0 || len(token) > MaxBearerBytes || !b64token(token) {
		return secret.Secret{}, true, nil
	}
	return secret.New(token), true, nil
}

// b64token reports whether s consists of RFC 6750 b64token characters.
func b64token(s string) bool {
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("-._~+/=", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// hasBearer reports whether r carries a Bearer Authorization header.
func hasBearer(r *http.Request) bool {
	_, ok, _ := bearer(r)
	return ok
}

// refuseKey answers 403 api_key_not_allowed to a bearer request on an
// unauthenticated human auth route (D38) and reports whether it did. The
// key is never read or validated there.
func (h *Handlers) refuseKey(w http.ResponseWriter, r *http.Request) bool {
	if !hasBearer(r) {
		return false
	}
	problem.Write(w, r, h.logger, auth.ErrKeyNotAllowed)
	return true
}

// serveKey is RequireSession for a bearer request (D18).
// The order: a class no key reaches refuses first; then more than one
// Authorization header (400), a malformed bearer (401 token_invalid, never
// the session cookie, rv0084 finding 3) and a bearer together with the
// session cookie (400); then the key itself.
func (h *Handlers) serveKey(w http.ResponseWriter, r *http.Request, next http.Handler, presented secret.Secret, headerErr error) {
	class := RouteClass(r)
	if auth.AdmitKey(class, auth.KeyAccount) != nil && auth.AdmitKey(class, auth.KeyApplication) != nil {
		// A class no key kind reaches (D38): refused before the key is
		// read, like the unauthenticated human auth routes (its contract
		// declares api_key_not_allowed, not the key's own refusals).
		problem.Write(w, r, h.logger, auth.ErrKeyNotAllowed)
		return
	}
	if headerErr != nil {
		problem.Write(w, r, h.logger, headerErr)
		return
	}
	if presented.IsZero() {
		problem.Write(w, r, h.logger, auth.ErrKeyInvalid)
		return
	}
	if _, err := r.Cookie(CookieName); err == nil {
		problem.Write(w, r, h.logger, errCookieAndBearer)
		return
	}
	ctx := r.Context()
	key, err := h.svc.AuthenticateKey(ctx, auth.KeyRequest{
		Presented: presented, Client: client(r), Class: class,
		SessionOnly: sessionOnlyOperations[routeOperations[r.Pattern]], CreatorAllowed: h.creatorAllowed,
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	kind := authz.AccountKey
	if key.Kind == auth.KeyApplication {
		kind = authz.ApplicationKey
	}
	ctx = auth.WithAPIKey(ctx, key)
	ctx = authz.WithSubject(ctx, authz.NewKeySubject(key.User.ID, key.ID, kind, key.Scopes, key.User.RootAdmin))
	ctx = authz.WithClient(ctx, authz.Client{IP: ClientIP(r), UserAgent: r.UserAgent()})
	h.svc.Hooks.Run(ctx, auth.HookKeyAuthenticated)
	next.ServeHTTP(w, r.WithContext(ctx))
}

// creatorAllowed reports whether an application key's creator still holds
// admin.api_keys.manage (D20: the creator losing the permission ends the
// key). Without a wired authorizer the grant model's own rule applies
// (authz.KeyGrant: no grants then).
func (h *Handlers) creatorAllowed(ctx context.Context, creator auth.User) (bool, error) {
	if h.authz == nil {
		return true, nil
	}
	err := h.authz.Check(ctx, authz.Subject{UserID: creator.ID, RootAdmin: creator.RootAdmin}, permissions.AdminApiKeysManage, authz.Admin())
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, authz.ErrDenied):
		return false, nil
	default:
		return false, err
	}
}

// ParseKeyCreate reads an ApiKeyCreate strictly (D16, D17, D56): the
// description (required string), format (omitted, or a string; SPEC-0016 D5),
// scopes (omitted, or an array of strings;
// null and [] are refused), allowed_ips (an array of strings) and
// expires_at (null or an RFC 3339 date-time). The service checks the
// values (auth.ValidateKeyInput).
func ParseKeyCreate(obj jsonbody.Object) (auth.CreateKeyInput, error) {
	var f jsonbody.Fields
	var in auth.CreateKeyInput
	f.Only("", obj, "description", "format", "scopes", "allowed_ips", "expires_at")
	in.Description, _ = f.String("", obj, "description", true)
	in.Format = auth.FormatHalvo
	if v, ok := f.String("", obj, "format", false); ok {
		in.Format = auth.KeyFormat(v)
		if v == "" { // the service reads it as omitted
			f.Add("/format", apierrors.ValidationFailed)
		}
	}
	if v, ok := obj["scopes"]; ok {
		list, ok := stringList(v)
		if !ok || len(list) == 0 {
			f.Add("/scopes", apierrors.ValidationFailed)
		}
		in.Scopes = list
		if in.Scopes == nil {
			in.Scopes = []string{}
		}
	}
	if v, ok := obj["allowed_ips"]; ok {
		list, ok := stringList(v)
		if !ok {
			f.Add("/allowed_ips", apierrors.ValidationFailed)
		}
		in.AllowedIPs = list
	}
	if v, ok := obj["expires_at"]; ok && v != nil {
		s, isString := v.(string)
		t, err := time.Parse(time.RFC3339Nano, s)
		if !isString || err != nil || len(s) > 64 {
			f.Add("/expires_at", apierrors.ValidationFailed)
		} else {
			t = t.UTC()
			in.ExpiresAt = &t
		}
	}
	if err := f.Err(); err != nil {
		return auth.CreateKeyInput{}, err
	}
	return in, nil
}

// stringList reads a JSON array of strings (at most 64 entries beyond the
// largest list limit, so a huge array is refused before any work).
func stringList(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) > 128 {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func apiKeyJSON(k auth.KeyInfo) openapi.ApiKey {
	format := openapi.ApiKeyFormat(k.Format)
	out := openapi.ApiKey{
		Id: k.ID, Kind: openapi.ApiKeyKind(k.Kind), Format: &format, Identifier: &k.Identifier, Prefix: k.Prefix, Description: k.Description,
		AllowedIps: k.AllowedIPs, ExpiresAt: utcPtr(k.ExpiresAt), LastUsedAt: utcPtr(k.LastUsedAt),
		LastUsedIp: k.LastUsedIP, CreatedAt: k.CreatedAt.UTC(),
	}
	if out.AllowedIps == nil {
		out.AllowedIps = []string{}
	}
	if k.Scopes != nil {
		scopes := k.Scopes
		out.Scopes = &scopes
	}
	if k.Kind == auth.KeyApplication {
		by := k.UserID
		out.CreatedBy = &by
	}
	return out
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// createKey implements both creation routes.
func (h *Handlers) createKey(w http.ResponseWriter, r *http.Request, kind auth.KeyKind) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if kind == auth.KeyApplication {
		if err := h.adminCheck(r, permissions.AdminApiKeysManage); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseKeyCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in.Kind, in.Client = kind, client(r)
	if kind == auth.KeyApplication {
		// D17: every scope ⊆ the creator's admin permissions now (re-checked
		// at every use against the current ones). Unknown or non-admin
		// scopes are the service's 422 first.
		if _, _, err := auth.ValidateKeyInput(in, h.svc.Now()); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		if err := h.scopesHeld(r, in.Scopes); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	info, key, err := h.svc.CreateKey(r.Context(), sess, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	k := apiKeyJSON(info)
	raw := key.Reveal()
	out := openapi.ApiKeyCreated{
		Id: k.Id, Kind: openapi.ApiKeyCreatedKind(k.Kind), Format: k.Format, Identifier: k.Identifier, Prefix: k.Prefix, Description: k.Description, Scopes: k.Scopes,
		AllowedIps: k.AllowedIps, ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt, LastUsedIp: k.LastUsedIp,
		CreatedAt: k.CreatedAt, CreatedBy: k.CreatedBy, Key: &raw,
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusCreated, out)
}

// scopesHeld is D17's creation check: the creator holds every scope on at
// least one node (SPEC-0010 D27, D30: a node-restricted creator's key may
// carry a node-scoped key; at use it acts only on the creator's nodes of
// that permission, authz.KeyGrant).
func (h *Handlers) scopesHeld(r *http.Request, scopes []string) error {
	forbidden := problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	if h.authz == nil {
		return forbidden
	}
	ctx := r.Context()
	g, err := h.authz.AdminGrants(ctx, authz.SubjectFrom(ctx))
	if err != nil {
		return err
	}
	for _, sc := range scopes {
		if g.Nodes(permissions.Permission(sc)).Empty() {
			return forbidden
		}
	}
	return nil
}

// listKeys implements both list routes.
func (h *Handlers) listKeys(w http.ResponseWriter, r *http.Request, kind auth.KeyKind, limit *int, cursor *string) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if kind == auth.KeyApplication {
		if err := h.adminCheck(r, permissions.AdminApiKeysRead); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	after, n, err := page.Params(limit, cursor, ids.Key)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, err := h.svc.ListKeys(r.Context(), sess, kind, after, n)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.ApiKeyList{Data: make([]openapi.ApiKey, 0, len(list))}
	for _, k := range list {
		out.Data = append(out.Data, apiKeyJSON(k))
	}
	if len(list) == n {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// deleteKey implements both deletion routes (D41, D72): the acting
// session's rotated cookie when the key was its own user's.
func (h *Handlers) deleteKey(w http.ResponseWriter, r *http.Request, kind auth.KeyKind, keyID string) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if kind == auth.KeyApplication {
		if err := h.adminCheck(r, permissions.AdminApiKeysManage); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	if !ids.Valid(ids.Key, keyID) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/key_id", apierrors.ValidationFailed)))
		return
	}
	res, err := h.svc.DeleteKey(r.Context(), sess, kind, keyID, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if res != nil {
		setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ListAccountApiKeys implements GET /api/client/account/api-keys (D16).
func (h *Handlers) ListAccountApiKeys(w http.ResponseWriter, r *http.Request, params openapi.ListAccountApiKeysParams) {
	h.listKeys(w, r, auth.KeyAccount, params.Limit, params.Cursor)
}

// CreateAccountApiKey implements POST /api/client/account/api-keys (sudo,
// D9, D16, D56).
func (h *Handlers) CreateAccountApiKey(w http.ResponseWriter, r *http.Request) {
	h.createKey(w, r, auth.KeyAccount)
}

// DeleteAccountApiKey implements DELETE
// /api/client/account/api-keys/{key_id} (sudo, D41).
func (h *Handlers) DeleteAccountApiKey(w http.ResponseWriter, r *http.Request, keyID openapi.ApiKeyID) {
	h.deleteKey(w, r, auth.KeyAccount, keyID)
}

// ListApplicationApiKeys implements GET /api/application/api-keys
// (admin.api_keys.read, D17).
func (h *Handlers) ListApplicationApiKeys(w http.ResponseWriter, r *http.Request, params openapi.ListApplicationApiKeysParams) {
	h.listKeys(w, r, auth.KeyApplication, params.Limit, params.Cursor)
}

// CreateApplicationApiKey implements POST /api/application/api-keys
// (admin.api_keys.manage, sudo, D17, D56).
func (h *Handlers) CreateApplicationApiKey(w http.ResponseWriter, r *http.Request) {
	h.createKey(w, r, auth.KeyApplication)
}

// DeleteApplicationApiKey implements DELETE
// /api/application/api-keys/{key_id} (admin.api_keys.manage, sudo, D41).
func (h *Handlers) DeleteApplicationApiKey(w http.ResponseWriter, r *http.Request, keyID openapi.ApiKeyID) {
	h.deleteKey(w, r, auth.KeyApplication, keyID)
}
