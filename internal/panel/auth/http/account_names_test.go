package http_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// accountNames returns the names an account answer carries.
func accountNames(t *testing.T, res paneltest.Response) [2]string {
	t.Helper()
	var a openapi.Account
	res.JSON(t, &a)
	if res.Status != http.StatusOK || a.FirstName == nil || a.LastName == nil {
		t.Fatalf("account without names: %d %s", res.Status, res.Body)
	}
	return [2]string{*a.FirstName, *a.LastName}
}

// A user stores and clears the own names in an ordinary session. Absent names
// stay, a refused request stores nothing, and account:profile.update lists
// only the keys that changed.
// Task: TASK-0639 AC-01
func TestAccountOwnNames(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	u, other := p.CreateUser("own-names", false), p.CreateUser("other-names", false)
	cookie, otherCookie := p.Login(u), p.Login(other)
	do := func(cookie, method string, body any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: method, Path: "/api/client/account", Cookie: cookie, Body: body})
	}
	longest := strings.Repeat("綾", 64)
	for _, step := range []struct {
		name    string
		body    map[string]any
		want    [2]string
		changed []string
	}{
		{"both", map[string]any{"first_name": longest, "last_name": "Dvořák"}, [2]string{longest, "Dvořák"}, []string{"first_name", "last_name"}},
		{"same values", map[string]any{"first_name": longest, "last_name": "Dvořák"}, [2]string{longest, "Dvořák"}, nil},
		{"one of both is new", map[string]any{"first_name": "Ayşe", "last_name": "Dvořák"}, [2]string{"Ayşe", "Dvořák"}, []string{"first_name"}},
		{"with a preference", map[string]any{"last_name": "نیما\u200cپور", "timezone": "Europe/Berlin"}, [2]string{"Ayşe", "نیما\u200cپور"}, []string{"last_name", "timezone"}},
		{"absent stays", map[string]any{"timezone": "UTC"}, [2]string{"Ayşe", "نیما\u200cپور"}, []string{"timezone"}},
		{"empty clears", map[string]any{"last_name": ""}, [2]string{"Ayşe", ""}, []string{"last_name"}},
	} {
		t.Run(step.name, func(t *testing.T) {
			before := activitytest.LastID(t, p.Pool)
			if got := accountNames(t, do(cookie, http.MethodPatch, step.body)); got != step.want {
				t.Fatalf("answer: %q, want %q", got, step.want)
			}
			if got := accountNames(t, do(cookie, http.MethodGet, nil)); got != step.want {
				t.Fatalf("stored: %q, want %q", got, step.want)
			}
			if step.changed == nil {
				activitytest.AssertNotRecorded(t, p.Pool, activity.AccountProfileUpdate, activitytest.After(before))
				return
			}
			activitytest.AssertOne(t, p.Pool, activity.AccountProfileUpdate, activitytest.After(before),
				activitytest.HasSubject("user", u.ID), activitytest.Props(map[string]any{"changed": step.changed}))
		})
	}

	before := activitytest.LastID(t, p.Pool)
	for _, field := range []string{"first_name", "last_name"} {
		for name, value := range map[string]any{
			"65 characters": strings.Repeat("綾", 65), "line break": "line\nbreak", "C1 control": "control\u0085",
			"right-to-left override": "Ad\u202ea", "isolate": "Ad\u2066a", "right-to-left mark": "Ad\u200fa", "Arabic letter mark": "Ad\u061ca",
			"line separator": "Ad\u2028a", "paragraph separator": "Ad\u2029a",
			"null": nil, "number": 7,
		} {
			t.Run(field+" "+name, func(t *testing.T) {
				// The valid members of a refused request are not stored either.
				res := do(cookie, http.MethodPatch, map[string]any{"first_name": "Valid", "last_name": "Valid", "timezone": "Europe/Paris", field: value})
				if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" ||
					!strings.Contains(string(res.Body), `"pointer":"/`+field+`"`) {
					t.Fatalf("%d %s", res.Status, res.Body)
				}
			})
		}
	}
	if res := do(cookie, http.MethodPatch, `{"first_name":"\ud800"}`); res.Status != http.StatusBadRequest || res.Code() != "bad_request" {
		t.Fatalf("invalid Unicode: %d %s", res.Status, res.Body)
	}
	// The names share the transaction of the other members.
	for _, row := range []struct {
		body   map[string]any
		status int
	}{
		{map[string]any{"first_name": "Valid", "preferences": map[string]any{"use_custom_console_font": true}}, http.StatusUnprocessableEntity},
		{map[string]any{"first_name": "Valid", "username": "own-names-new"}, http.StatusForbidden}, // no sudo
	} {
		if res := do(cookie, http.MethodPatch, row.body); res.Status != row.status {
			t.Fatalf("%v: %d %s, want %d", row.body, res.Status, res.Body, row.status)
		}
	}
	var a openapi.Account
	res := do(cookie, http.MethodGet, nil)
	res.JSON(t, &a)
	if got := accountNames(t, res); got != [2]string{"Ayşe", ""} || a.Timezone != "UTC" {
		t.Fatalf("a refused request stored something: %s", res.Body)
	}
	activitytest.AssertNotRecorded(t, p.Pool, activity.AccountProfileUpdate, activitytest.After(before))
	if got := accountNames(t, do(otherCookie, http.MethodGet, nil)); got != [2]string{} {
		t.Fatalf("another account got names: %q", got)
	}
}

// The other system owns the names of an externally managed account: 409, and
// no member of the request is stored. No request reaches another account.
// Task: TASK-0639 AC-02
func TestAccountOwnNamesManagedExternally(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root, u, other := p.CreateUser("names-root", true), p.CreateUser("managed-names", false), p.CreateUser("other-names", false)
	rootCookie, cookie := p.SudoLogin(root), p.SudoLogin(u)
	admin := func(user string, body map[string]any) {
		t.Helper()
		if res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/users/" + user, Cookie: rootCookie, Body: body}); res.Status != http.StatusOK {
			t.Fatalf("admin update: %d %s", res.Status, res.Body)
		}
	}
	patch := func(cookie string, body map[string]any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: cookie, Body: body})
	}
	admin(other.ID, map[string]any{"first_name": "Other", "last_name": "Person"})
	admin(u.ID, map[string]any{"is_managed_externally": true, "first_name": "Ayşe", "last_name": "Dvořák"})

	before := activitytest.LastID(t, p.Pool)
	for name, body := range map[string]map[string]any{
		"first name":           {"first_name": "Eve"},
		"last name":            {"last_name": "Eve"},
		"cleared":              {"first_name": "", "last_name": ""},
		"unchanged":            {"first_name": "Ayşe"},
		"with other fields":    {"first_name": "Eve", "timezone": "Europe/Berlin", "language": "de", "security_notices": false, "preferences": map[string]any{"navigation": "top"}},
		"with a new username":  {"last_name": "Eve", "username": "managed-names-new"},
		"username with others": {"username": "managed-names-new", "timezone": "Europe/Berlin"},
	} {
		t.Run(name, func(t *testing.T) {
			if res := patch(cookie, body); res.Status != http.StatusConflict || res.Code() != "conflict" {
				t.Fatalf("%d %s, want 409 conflict", res.Status, res.Body)
			}
		})
	}
	var a openapi.Account
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: cookie})
	res.JSON(t, &a)
	if got := accountNames(t, res); got != [2]string{"Ayşe", "Dvořák"} || a.Username != "managed-names" || a.Timezone != "UTC" ||
		a.Language != "en" || !a.SecurityNotices || a.Preferences.Navigation != "sidebar" {
		t.Fatalf("a refused request stored something: %s", res.Body)
	}
	activitytest.AssertNotRecorded(t, p.Pool, activity.AccountProfileUpdate, activitytest.After(before))
	activitytest.AssertNotRecorded(t, p.Pool, activity.AccountUsernameChange, activitytest.After(before))

	// A request cannot name an account; the session decides.
	for _, member := range []string{"id", "user_id"} {
		if res := patch(cookie, map[string]any{member: other.ID, "first_name": "Eve"}); res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %s", member, res.Status, res.Body)
		}
	}
	// Released again, the names are the user's own and still nobody else's.
	admin(u.ID, map[string]any{"is_managed_externally": false})
	if got := accountNames(t, patch(cookie, map[string]any{"first_name": "Ada"})); got != [2]string{"Ada", "Dvořák"} {
		t.Fatalf("released account: %q", got)
	}
	if got := accountNames(t, p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: p.Login(other)})); got != [2]string{"Other", "Person"} {
		t.Fatalf("the names of another account changed: %q", got)
	}
}

// The admin API and the own account share one rule for direction characters and
// line separators: a new name with one is refused before anything of the
// request is stored, and a name that was stored before the rule never blocks a
// change of other fields.
// Task: TASK-0639 AC-01
func TestNamesWithDirectionCharacters(t *testing.T) {
	t.Run("direction", func(t *testing.T) { testStoredUnsafeName(t, "Ad\u202ea") })
	t.Run("line separator", func(t *testing.T) { testStoredUnsafeName(t, "Ad\u2028a") })
}

func testStoredUnsafeName(t *testing.T, stored string) {
	p := paneltest.New(t, paneltest.Options{})
	root, u := p.CreateUser("direction-root", true), p.CreateUser("direction-user", false)
	rootCookie, cookie := p.SudoLogin(root), p.Login(u)
	const account = "/api/client/account"
	admin := "/api/application/users/" + u.ID
	do := func(cookie, method, path string, body any) paneltest.Response {
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	}
	refused := func(res paneltest.Response, field string) {
		t.Helper()
		if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/`+field+`"`) {
			t.Errorf("%s: %d %s, want 422", field, res.Status, res.Body)
		}
	}
	for _, field := range []string{"first_name", "last_name"} {
		refused(do(rootCookie, http.MethodPatch, admin, map[string]any{"username": "direction-new", field: stored}), field)
		refused(do(rootCookie, http.MethodPost, "/api/application/users", map[string]any{
			"username": "direction-created", "email": "direction-created@example.test", "password": "test account password for names", field: stored,
		}), field)
	}
	var n int
	if err := p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM auth.users WHERE username IN ('direction-new', 'direction-created')").Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused admin request stored a username: %d, %v", n, err)
	}

	if _, err := p.Pool.Exec(t.Context(), "UPDATE auth.users SET first_name = $2 WHERE id = $1", u.ID, stored); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, cookie, path string
		body               map[string]any
		want               [2]string
	}{
		{"admin, unchanged name", rootCookie, admin, map[string]any{"first_name": stored, "last_name": "One"}, [2]string{stored, "One"}},
		{"admin, other field", rootCookie, admin, map[string]any{"last_name": "نیما\u200cپور"}, [2]string{stored, "نیما\u200cپور"}},
		{"own account, unchanged name", cookie, account, map[string]any{"first_name": stored, "last_name": "Two"}, [2]string{stored, "Two"}},
		{"own account, other field", cookie, account, map[string]any{"timezone": "Europe/Berlin"}, [2]string{stored, "Two"}},
	} {
		if res := do(step.cookie, http.MethodPatch, step.path, step.body); res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", step.name, res.Status, res.Body)
		}
		if got := accountNames(t, do(cookie, http.MethodGet, account, nil)); got != step.want {
			t.Fatalf("%s: %q, want %q", step.name, got, step.want)
		}
	}
	refused(do(rootCookie, http.MethodPatch, admin, map[string]any{"first_name": stored + "m"}), "first_name")
	refused(do(cookie, http.MethodPatch, account, map[string]any{"first_name": stored + "m"}), "first_name")
	refused(do(cookie, http.MethodPatch, account, map[string]any{"last_name": stored}), "last_name")
	if got := accountNames(t, do(cookie, http.MethodPatch, account, map[string]any{"first_name": ""})); got != [2]string{"", "Two"} {
		t.Fatalf("cleared: %q", got)
	}
}
