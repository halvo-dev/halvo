package http_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// providerSeeds are identity-provider bodies (S-07): well-formed creates
// and updates and the shapes a hostile admin client sends.
var providerSeeds = []string{
	`{"kind":"oidc","name":"Keycloak","issuer":"https://id.example","client_id":"c","client_secret":"s","scopes":["openid"],"allowed_algs":["RS256"],"ca_pem":null}`,
	`{"name":"Renamed","enabled":true,"azp_required":false}`,
	`{"kind":"steam","name":"Steam"}`,
	`{}`, `{"name":1}`, `{"kind":"oidc","name":"x","scopes":"openid"}`, `{"kind":"oidc","name":"x","scopes":[1]}`,
	`{"kind":"oidc","name":"x","allowed_algs":[` + strings.Repeat(`"RS256",`, 20) + `"RS256"]}`, `{"kind":"oidc","name":"x","ca_pem":7}`,
	`{"kind":"oidc","name":"x","unknown":true}`, `{"kind":"oidc","name":"` + strings.Repeat("n", 65) + `"}`,
	`{"kind":"oidc","name":"x","client_secret":"` + strings.Repeat("s", 1025) + `"}`, `{"kind":"oidc","name":"x","enabled":"yes"}`,
	`{"kind":"oidc","name":"x","ca_pem":"` + strings.Repeat("a", auth.CAPEMMax+1) + `"}`,
}

// checkProviderBody parses data as both bodies: success never yields an
// out-of-contract member, failure is always a problem.
func checkProviderBody(t testing.TB, data []byte) {
	obj, err := jsonbody.Parse(data)
	if err != nil {
		return
	}
	for _, create := range []bool{true, false} {
		in, err := authhttp.ParseProviderInput(obj, create)
		if err != nil {
			var p *problem.Error
			if !errors.As(err, &p) {
				t.Fatalf("non-problem error %v", err)
			}
			continue
		}
		if in.Name.Set && utf8.RuneCountInString(in.Name.V) > 64 {
			t.Fatalf("name %q accepted", in.Name.V)
		}
		if in.ClientSecret.Set && in.ClientSecret.V.Len() > 4096 {
			t.Fatal("oversized secret accepted")
		}
		if in.Scopes.Set && len(in.Scopes.V) > 16 || in.AllowedAlgs.Set && len(in.AllowedAlgs.V) > 16 {
			t.Fatal("oversized list accepted")
		}
		if in.CAPEM.Set && in.CAPEM.V != nil && len(*in.CAPEM.V) > auth.CAPEMMax {
			t.Fatal("oversized ca_pem accepted")
		}
		if !create && in.Kind != "" {
			t.Fatal("an update carried a kind")
		}
	}
}

// FuzzProviderBodies is the identity-provider body target (D78, S-07).
func FuzzProviderBodies(f *testing.F) {
	for _, s := range providerSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) { checkProviderBody(t, data) })
}

// TestAttackProviderBodies runs the corpus in `task attack`.
func TestAttackProviderBodies(t *testing.T) {
	for _, s := range providerSeeds {
		checkProviderBody(t, []byte(s))
	}
	obj, err := jsonbody.Parse([]byte(providerSeeds[0]))
	if err != nil {
		t.Fatal(err)
	}
	if in, err := authhttp.ParseProviderInput(obj, true); err != nil || in.Kind != "oidc" || !in.CAPEM.Set || in.CAPEM.V != nil {
		t.Fatalf("seed refused: %v %+v", err, in)
	}
}

// T-A01, D14, D34, D63 over HTTP: the state-writing starts need a
// same-origin navigation; a malformed callback answers the neutral 302
// without a cookie; the provider endpoints never return the secret.
func TestAttackIdentityRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	p.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p.App.Auth.SetWait(func(context.Context, time.Duration) error { return nil })
	ctx := context.Background()
	root := p.CreateUser("idproutes", true)
	cookie := sudo(t, p, p.Login(root), root.Password)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/identity-providers", Cookie: cookie,
		Body: map[string]any{"kind": "github", "name": "GitHub", "client_id": "cid", "client_secret": "top secret value", "enabled": true}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var created struct {
		ID string `json:"id"`
	}
	res.JSON(t, &created)
	for _, path := range []string{"/api/application/identity-providers", "/api/application/identity-providers/" + created.ID} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		if res.Status != http.StatusOK || strings.Contains(string(res.Body), "top secret value") || strings.Contains(string(res.Body), `"client_secret"`) ||
			!strings.Contains(string(res.Body), `"has_client_secret":true`) {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
	}
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/providers"})
	if res.Status != http.StatusOK || strings.Contains(string(res.Body), "cid") || !strings.Contains(string(res.Body), created.ID) {
		t.Fatalf("providers: %d %s", res.Status, res.Body)
	}
	// A login start: a 302 to the fixed GitHub endpoint with PKCE, and the
	// binding cookie.
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/" + created.ID + "/start"})
	loc := res.Header.Get("Location")
	if res.Status != http.StatusFound || !strings.HasPrefix(loc, "https://github.com/login/oauth/authorize?") || !strings.Contains(loc, "code_challenge_method=S256") {
		t.Fatalf("start: %d %s", res.Status, loc)
	}
	var oauthCookie *http.Cookie
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == authhttp.OAuthCookieName {
			oauthCookie = c
		}
	}
	if oauthCookie == nil || !oauthCookie.HttpOnly || !oauthCookie.Secure || oauthCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("binding cookie %+v", oauthCookie)
	}
	// The link and IdP sudo starts refuse a cross-site or unmarked request
	// before writing a state row.
	for _, path := range []string{"/api/client/account/identities/" + created.ID + "/link", "/api/client/auth/sudo/oauth/" + created.ID + "/start"} {
		for _, site := range []string{"cross-site", "same-site", ""} {
			req := paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie, Headers: map[string]string{}}
			if site != "" {
				req.Headers["Sec-Fetch-Site"] = site
			}
			if res := p.Do(req); res.Status != http.StatusForbidden || res.Code() != "cross_origin_rejected" {
				t.Fatalf("%s with Sec-Fetch-Site %q: %d %s", path, site, res.Status, res.Body)
			}
		}
	}
	var states int
	if err := p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.oauth_states").Scan(&states); err != nil || states != 1 {
		t.Fatalf("%d state rows (%v), want only the login start's", states, err)
	}
	// Without a linked identity the IdP sudo start is 400 oauth_failed.
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/sudo/oauth/" + created.ID + "/start", Cookie: cookie,
		Headers: map[string]string{"Sec-Fetch-Site": "same-origin"}})
	if res.Status != http.StatusBadRequest || res.Code() != "oauth_failed" {
		t.Fatalf("sudo start without identity: %d %s", res.Status, res.Body)
	}
	// Malformed and unknown callbacks: the same neutral 302, no cookie. (A
	// repeated parameter is refused by the generated router with 422 before
	// the handler runs; that needs the router's error hook in httpapi.go,
	// outside TASK-0083's paths, and is recorded as an open point.)
	for _, q := range []string{"", "?state=" + strings.Repeat("A", 43) + "&code=x", "?state=%00&code=%ff",
		"?error=access_denied", "?openid.mode=id_res&openid.ns=x", "?state=" + strings.Repeat("A", 200)} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/" + created.ID + "/callback" + q, Cookie: cookie})
		if res.Status != http.StatusFound || res.Header.Get("Location") != p.URL+"/login#error=oauth_failed" || len(res.Header.Values("Set-Cookie")) != 0 {
			t.Fatalf("callback %q: %d %s %v", q, res.Status, res.Header.Get("Location"), res.Header.Values("Set-Cookie"))
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/oauth/" + ids.New(ids.IdentityProvider) + "/start"}); res.Status != http.StatusNotFound {
		t.Fatalf("unknown provider start: %d", res.Status)
	}
}

// The list of a user's sign-in providers answers like the other reads of
// TASK-0545: only a session whose role has the permission and dominates the
// user. It has the fields an admin needs and nothing the provider says about the
// user, and its provider ID is the one that the unlink takes.
//
// Task: TASK-0666 AC-02 AC-03
func TestAttackAdminUserIdentities(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("listroot", true)
	admin, weak := p.CreateUser("listadmin", false), p.CreateUser("listweak", false)
	grantExportRole(t, p, root, admin, permissions.AdminUsersIdentityUnlink)
	grantExportRole(t, p, root, weak, permissions.AdminUsersManage, permissions.AdminUsersSshKeysRead, permissions.AdminUsersApiKeysRead)
	user, other, rootTarget := p.CreateUser("listuser", false), p.CreateUser("listother", false), p.CreateUser("listroottarget", true)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	idps := []string{ids.New(ids.IdentityProvider), ids.New(ids.IdentityProvider)}
	for i, kind := range []string{"github", "discord"} {
		// The second provider is switched off: its link is listed all the same.
		exec(`INSERT INTO auth.identity_providers (id, kind, name, client_id, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, 'client', $4, now(), now())`, idps[i], kind, "Login "+kind, i == 0)
	}
	link := func(userID, idpID, linked string) string {
		t.Helper()
		id := ids.New(ids.Identity)
		exec(`INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, external_name, created_at)
			VALUES ($1, $2, $3, 'issuer.example', 'subject-' || $2, 'Name at the provider', $4)`, id, userID, idpID, linked)
		return id
	}
	discord, github := link(user.ID, idps[1], "2026-11-01T00:00:00Z"), link(user.ID, idps[0], "2026-11-02T03:04:05Z")
	link(other.ID, idps[0], "2026-11-03T00:00:00Z")
	link(rootTarget.ID, idps[0], "2026-11-03T00:00:00Z")

	key := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.SudoLogin(root),
		Body: map[string]any{"description": "list", "scopes": []string{"admin.users.manage"}}})
	var created struct {
		Key string `json:"key"`
	}
	key.JSON(t, &created)
	if key.Status != http.StatusCreated {
		t.Fatalf("create key: %d %s", key.Status, key.Body)
	}
	list := func(userID, cookie, bearer string) paneltest.Response {
		req := paneltest.Request{Method: http.MethodGet, Path: "/api/application/users/" + userID + "/identities", Cookie: cookie}
		if bearer != "" {
			req.Headers = map[string]string{"Authorization": "Bearer " + bearer}
		}
		return p.Do(req)
	}
	cookie := p.Login(admin)
	for _, c := range []struct {
		what   string
		res    paneltest.Response
		status int
		code   string
	}{
		{"without a session", list(user.ID, "", ""), http.StatusUnauthorized, "unauthorized"},
		{"without the permission", list(user.ID, p.Login(weak), ""), http.StatusForbidden, "forbidden"},
		{"by a key", list(user.ID, "", created.Key), http.StatusForbidden, "api_key_not_allowed"},
		{"by the user", list(user.ID, p.Login(user), ""), http.StatusForbidden, "forbidden"},
		{"of a root admin", list(rootTarget.ID, cookie, ""), http.StatusForbidden, "target_not_dominated"},
		{"of the own account", list(admin.ID, cookie, ""), http.StatusForbidden, "forbidden"},
		{"of an unknown user", list(ids.New(ids.User), cookie, ""), http.StatusNotFound, "not_found"},
		{"of an unknown user without the permission", list(ids.New(ids.User), p.Login(weak), ""), http.StatusForbidden, "forbidden"},
	} {
		if c.res.Status != c.status || c.res.Code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.what, c.res.Status, c.res.Body, c.status, c.code)
		}
	}

	last := activitytest.LastID(t, p.Pool)
	got := list(user.ID, cookie, "")
	want := fmt.Sprintf(`{"data":[{"created_at":"2026-11-01T00:00:00Z","id":%q,"idp_id":%q,"idp_name":"Login discord","kind":"discord"},`+
		`{"created_at":"2026-11-02T03:04:05Z","id":%q,"idp_id":%q,"idp_name":"Login github","kind":"github"}]}`, discord, idps[1], github, idps[0])
	if got.Status != http.StatusOK || strings.TrimSpace(string(got.Body)) != want || got.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %d %q\n%s\nwant\n%s", got.Status, got.Header.Get("Cache-Control"), got.Body, want)
	}
	if activitytest.LastID(t, p.Pool) != last {
		t.Error("the list recorded an event")
	}

	// Every listed provider can be unlinked, and nobody else's link goes with it.
	var answer struct {
		Data []struct {
			IdpID string `json:"idp_id"`
		} `json:"data"`
	}
	got.JSON(t, &answer)
	sudoCookie := p.SudoLogin(admin)
	for _, i := range answer.Data {
		res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/users/" + user.ID + "/identities/" + i.IdpID, Cookie: sudoCookie})
		if res.Status != http.StatusNoContent {
			t.Fatalf("unlink %s: %d %s", i.IdpID, res.Status, res.Body)
		}
	}
	if got := list(user.ID, cookie, ""); got.Status != http.StatusOK || strings.TrimSpace(string(got.Body)) != `{"data":[]}` {
		t.Errorf("after the unlink: %d %s", got.Status, got.Body)
	}
	if got := list(other.ID, cookie, ""); strings.Count(string(got.Body), `"idp_id"`) != 1 {
		t.Errorf("another user: %d %s", got.Status, got.Body)
	}
}
