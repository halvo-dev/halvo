package client_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/ids"
)

// visit opens a page in a browser that does not follow a redirect.
func (w *world) visit(cookie, path string) paneltest.Response {
	w.t.Helper()
	follow := w.HTTP.CheckRedirect
	defer func() { w.HTTP.CheckRedirect = follow }()
	w.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return w.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
}

// uuid is the one of a native entity.
func (w *world) uuid(id string) string {
	w.t.Helper()
	uuid, err := identity.UUID(id)
	w.must(err)
	return uuid
}

// Every page of the other panels that an integration links to leads to the
// page of the same object. Without a session it leads to the login, which
// comes back to the link.
//
// Task: TASK-0530 AC-04 (SPEC-0016 AC-16, D36)
func TestLinksOfTheOtherPanels(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pterodactyl, paneltest.Options{})
	alpha, short := w.servers["Alpha"], strings.TrimPrefix(w.path("Alpha"), "/api/client/servers/")
	owner, admin := w.Login(w.owner), w.Login(w.admin)
	for _, c := range []struct{ cookie, path, want string }{
		{owner, "/server/" + short, "/servers/" + alpha},
		{owner, "/server/" + short + "/", "/servers/" + alpha},
		{owner, "/server/" + short + "/files", "/servers/" + alpha},
		{owner, "/server/" + short + "/settings?tab=x", "/servers/" + alpha},
		{owner, "/server/" + w.uuid(alpha), "/servers/" + alpha},
		{admin, "/admin/servers/view/1", "/admin/servers/" + alpha},
		{admin, "/admin/servers/1/edit", "/admin/servers/" + alpha},
		{admin, "/admin/users/view/2", "/admin/users/" + w.owner.ID},
	} {
		res := w.visit(c.cookie, c.path)
		if got := res.Header.Get("Location"); res.Status != http.StatusFound || got != c.want || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q %q, want %s", c.path, res.Status, got, res.Header.Get("Cache-Control"), c.want)
		}
		path, _, _ := strings.Cut(c.path, "?")
		res = w.visit("", c.path)
		if got, want := res.Header.Get("Location"), "/login?next="+url.QueryEscape(path); res.Status != http.StatusFound || got != want {
			t.Errorf("%s without a session: %d %q, want %s", c.path, res.Status, got, want)
		}
	}
	// Who still has to show or to set up a second factor does it at the login,
	// and learns nothing about the object before.
	for _, state := range []string{auth.StateMfaPending, auth.StateMfaSetupRequired} {
		half := w.Login(w.owner)
		w.exec(`UPDATE auth.sessions SET state = $2 WHERE id = (SELECT max(id) FROM auth.sessions WHERE user_id = $1)`, w.owner.ID, state)
		for _, reference := range []string{short, "00000000"} {
			if got := w.visit(half, "/server/"+reference).Header.Get("Location"); got != "/login?next=%2Fserver%2F"+reference {
				t.Errorf("%s with a session in the state %s: %q", reference, state, got)
			}
		}
	}
	// A session that has ended and one of a suspended user are none.
	w.exec(`UPDATE auth.users SET suspended_at = now(), suspended_by = 'system' WHERE id = $1`, w.owner.ID)
	for name, cookie := range map[string]string{"unknown": "x", "suspended": owner} {
		if got := w.visit(cookie, "/server/"+short).Header.Get("Location"); got != "/login?next=%2Fserver%2F"+short {
			t.Errorf("%s session: %q", name, got)
		}
	}
}

// When a new policy asks the visitor for a second factor, the next request moves
// the session to a new ID. A link can be that request: the browser gets the
// cookie, whether the link leads anywhere or not, and stays signed in.
//
// Task: TASK-0530 AC-04
func TestLinksKeepTheSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pterodactyl, paneltest.Options{})
	short := strings.TrimPrefix(w.path("Alpha"), "/api/client/servers/")
	owner := w.Login(w.owner)
	if got := w.visit(owner, "/server/"+short).Header.Get("Set-Cookie"); got != "" {
		t.Errorf("a link gave a cookie to a session that did not move")
	}
	resolved, unknown := owner, w.Login(w.owner)
	w.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAll, PasswordLogin: true}, nil
	})
	for path, cookie := range map[string]string{"/server/" + short: resolved, "/server/00000000": unknown} {
		res := w.visit(cookie, path)
		if want := "/login?next=" + url.QueryEscape(path); res.Status != http.StatusFound || res.Header.Get("Location") != want {
			t.Errorf("%s: %d %q, want %q", path, res.Status, res.Header.Get("Location"), want)
		}
		set, err := http.ParseSetCookie(res.Header.Get("Set-Cookie"))
		if err != nil {
			t.Fatalf("%s: no new cookie: %v", path, err)
		}
		if set.Name != authhttp.CookieName || !set.HttpOnly || !set.Secure || set.SameSite != http.SameSiteLaxMode || set.Value == cookie {
			t.Errorf("%s: the cookie %s has other attributes than at the login", path, set.Name)
		}
		// 403: signed in, and the second factor is still missing.
		for value, status := range map[string]int{cookie: http.StatusUnauthorized, set.Value: http.StatusForbidden} {
			if got := w.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: value}); got.Status != status {
				t.Errorf("%s: %d %s, want %d", path, got.Status, got.Body, status)
			}
		}
	}
}

// A link never says whether an object exists that the visitor may not see:
// the answer is the page of the web interface that an unknown path has, byte
// for byte, and without a session the login.
//
// Task: TASK-0530 AC-04 (T-A07)
func TestAttackLinksShowNoObjectOfOthers(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pelican, paneltest.Options{})
	gamma := w.servers["Gamma"]
	short := strings.TrimPrefix(w.path("Gamma"), "/api/client/servers/")
	owner, admin := w.Login(w.owner), w.Login(w.admin)
	unknown := w.visit(owner, "/no/such/page")
	same := func(cookie, path string) {
		t.Helper()
		res := w.visit(cookie, path)
		if res.Status != unknown.Status || string(res.Body) != string(unknown.Body) || res.Header.Get("Location") != "" || strings.Contains(string(res.Body), gamma) {
			t.Errorf("%s: %d %q", path, res.Status, res.Header.Get("Location"))
		}
		for name := range res.Header {
			if _, ok := unknown.Header[name]; !ok {
				t.Errorf("%s: the header %s shows that something is there", path, name)
			}
		}
	}
	for _, path := range []string{
		"/server/" + short, "/server/" + w.uuid(gamma), "/server/" + short + "/files", // of another user
		"/server/00000000", "/server/" + w.uuid(ids.New(ids.Server)), "/server/" + gamma, "/server/3", // of nobody
		"/admin/servers/view/1", "/admin/servers/view/3", "/admin/servers/1/edit", "/admin/users/view/1", "/admin/users/view/2", // for admins
		"/admin/servers/view/999", "/admin/users/view/999", "/admin/servers/view/0", "/admin/servers/view/-1", "/admin/servers/view/" + strings.Repeat("9", 40), "/admin/users/view/x",
	} {
		same(owner, path)
	}
	for _, path := range []string{"/admin/servers/view/999", "/admin/users/view/999", "/server/00000000"} {
		same(admin, path)
	}
	// Being deleted is being gone.
	w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, w.servers["Alpha"])
	same(owner, w.path("Alpha")[len("/api/client"):]) // no link at all
	same(owner, "/server/"+strings.TrimPrefix(w.path("Alpha"), "/api/client/servers/"))

	// Without a session, an unknown object has the answer of a known one.
	for _, path := range []string{"/server/" + short, "/server/00000000", "/admin/users/view/1", "/admin/users/view/999"} {
		res := w.visit("", path)
		if got := res.Header.Get("Location"); res.Status != http.StatusFound || got != "/login?next="+url.QueryEscape(path) || len(res.Body) != 0 {
			t.Errorf("%s without a session: %d %q %q", path, res.Status, got, res.Body)
		}
	}

	// The links are a part of the compatible API and end with it.
	w.exec(`INSERT INTO platform.settings (key, value, updated_at) VALUES ('compat.enabled', 'false', now()) ON CONFLICT (key) DO UPDATE SET value = 'false'`)
	same("", "/server/00000000")
}

// The target of a link is a page of this panel, whatever the path looks like.
//
// Task: TASK-0530 AC-04 (SPEC-0016 AC-16)
func TestAttackLinksLeadNowhereElse(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pelican, paneltest.Options{})
	owner := w.Login(w.owner)
	short := strings.TrimPrefix(w.path("Alpha"), "/api/client/servers/")
	for _, path := range []string{
		"/server//evil.example", "/server/%2F%2Fevil.example", "/server/" + short + "/%2F%2Fevil.example", "/server/" + short + "//evil.example/", "/server/..%2F..%2Fevil",
		"/server/" + short + "/%0d%0aLocation:%20https:%2F%2Fevil.example", "/server/https:%2F%2Fevil.example", "/server/%5Cevil.example", "/server/" + short + "?next=https://evil.example",
		"/server/" + short + "/;@evil.example", "//server/evil.example", "/server/%2e%2e/%2e%2e/evil", "/admin/servers/view/%2F%2Fevil.example", "/admin/servers/%2F%2Fevil.example/edit",
	} {
		for name, cookie := range map[string]string{"with": owner, "without": ""} {
			res := w.visit(cookie, path)
			if len(res.Header.Values("Location")) > 1 {
				t.Errorf("%s: %v", path, res.Header.Values("Location"))
			}
			location := res.Header.Get("Location")
			if location == "" {
				continue // a page of the web interface, or no page
			}
			target, err := url.Parse(location)
			if err != nil || target.Host != "" || target.Scheme != "" || strings.HasPrefix(location, "//") || strings.ContainsAny(location, "\\\r\n") {
				t.Errorf("%s %s a session: %q", path, name, location)
				continue
			}
			// The login leads only to a path of this panel.
			next, err := url.Parse(target.Query().Get("next"))
			if err != nil || next.Host != "" || next.Scheme != "" || target.Path != "/login" && target.Path != "/servers/"+w.servers["Alpha"] && !strings.HasPrefix(target.Path, "/server") {
				t.Errorf("%s %s a session: %q", path, name, location)
			}
		}
	}
}

// While the panel updates itself a link has the answer of every other route of
// the module. The session of the visitor stays as it is, also one that the next
// request would move to a new ID.
//
// Task: TASK-0530 AC-04
func TestLinksWhileThePanelUpdates(t *testing.T) {
	t.Parallel()
	w := newWorld(t, compat.Pterodactyl, paneltest.Options{})
	owner := w.Login(w.owner)
	sessions := func() (rows string) {
		t.Helper()
		w.must(w.Pool.QueryRow(t.Context(), `SELECT json_agg(s ORDER BY s.id)::text FROM auth.sessions s`).Scan(&rows))
		return rows
	}
	w.App.Auth.SetPolicy(func(context.Context, db.DBTX) (auth.Policy, error) {
		return auth.Policy{MfaRequired: auth.MfaRequiredAll, PasswordLogin: true}, nil
	})
	w.Clock.Advance(time.Minute)
	before := sessions()
	updating := filepath.Join(w.App.Updates.Paths.PublicDir, updates.MaintenanceFile)
	w.must(os.WriteFile(updating, nil, 0o600))
	link := "/server/" + strings.TrimPrefix(w.path("Alpha"), "/api/client/servers/")
	for _, path := range []string{link, "/server/00000000", "/admin/servers/view/1", "/admin/users/view/2"} {
		for name, cookie := range map[string]string{"a session": owner, "no session": ""} {
			res := w.visit(cookie, path)
			if h := res.Header; res.Status != http.StatusServiceUnavailable || h.Get("Retry-After") != "30" || h.Get("Location") != "" || h.Get("Set-Cookie") != "" {
				t.Errorf("%s with %s: %d, Retry-After %q, Location %q", path, name, res.Status, h.Get("Retry-After"), h.Get("Location"))
			}
		}
	}
	if sessions() != before {
		t.Error("a link changed a session")
	}
	// The pages of Halvo itself go on.
	if res := w.visit(owner, "/admin/servers/"+w.servers["Alpha"]); res.Status != http.StatusOK {
		t.Errorf("a page of Halvo: %d", res.Status)
	}
	w.must(os.Remove(updating))
	if got := w.visit(owner, link); got.Status != http.StatusFound || sessions() == before {
		t.Errorf("after the update: %d", got.Status)
	}
}
