package http_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font/gofont/gomono"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/panel/profile"
	"github.com/halvo/halvo/internal/panel/settings"
)

// Task: TASK-0546 AC-01
func TestAccountDisplayPreferencesHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	cookie := p.Login(p.CreateUser("display-prefs", false))
	const path = "/api/client/account"
	type displayPreferences struct {
		Navigation      string  `json:"navigation"`
		ContentWidth    string  `json:"content_width"`
		DashboardLayout string  `json:"dashboard_layout"`
		ButtonStyle     *string `json:"button_style"`
		RedirectToAdmin bool    `json:"redirect_to_admin"`
		ServersPerPage  int     `json:"servers_per_page"`
	}
	read := func(res paneltest.Response) displayPreferences {
		t.Helper()
		if res.Status != http.StatusOK {
			t.Fatalf("account: %d %s", res.Status, res.Body)
		}
		var a struct {
			Preferences displayPreferences `json:"preferences"`
		}
		res.JSON(t, &a)
		return a.Preferences
	}
	request := func(method string, body any) paneltest.Response {
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	}
	got := read(request(http.MethodGet, nil))
	if got != (displayPreferences{Navigation: "sidebar", ContentWidth: "default", DashboardLayout: "table", ServersPerPage: 25}) {
		t.Fatalf("default display preferences: %+v", got)
	}
	update := map[string]any{"navigation": "mixed", "content_width": "full", "dashboard_layout": "grid",
		"button_style": "icon_button", "redirect_to_admin": true, "servers_per_page": 100}
	for _, res := range []paneltest.Response{
		request(http.MethodPatch, map[string]any{"preferences": update}),
		request(http.MethodGet, nil),
	} {
		got = read(res)
		if got.Navigation != "mixed" || got.ContentWidth != "full" || got.DashboardLayout != "grid" ||
			got.ButtonStyle == nil || *got.ButtonStyle != "icon_button" || !got.RedirectToAdmin || got.ServersPerPage != 100 {
			t.Fatalf("stored display preferences: %+v", got)
		}
	}
	for _, bad := range []struct {
		field string
		value any
	}{
		{"navigation", "left"}, {"content_width", "huge"}, {"dashboard_layout", "list"},
		{"button_style", "label"}, {"redirect_to_admin", "true"}, {"servers_per_page", 0},
		{"servers_per_page", 101}, {"servers_per_page", 1.5},
		{"has_custom_console_font", true}, {"use_custom_console_font", true},
	} {
		res := request(http.MethodPatch, map[string]any{"preferences": map[string]any{bad.field: bad.value}})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" ||
			!strings.Contains(string(res.Body), `"pointer":"/preferences/`+bad.field+`"`) {
			t.Errorf("%s=%v: %d %s", bad.field, bad.value, res.Status, res.Body)
		}
	}
	got = read(request(http.MethodPatch, map[string]any{"preferences": map[string]any{"redirect_to_admin": false}}))
	if got.RedirectToAdmin || got.Navigation != "mixed" || got.ServersPerPage != 100 {
		t.Fatalf("partial update: %+v", got)
	}
}

// Task: TASK-0546 AC-02
func TestAccountConsoleFontHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	owner := p.Login(p.CreateUser("font-owner", false))
	other := p.Login(p.CreateUser("font-other", true))
	const account = "/api/client/account"
	const fontPath = account + "/console-font"

	do := func(method, path, cookie string, body any) paneltest.Response {
		req := paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body}
		if _, ok := body.([]byte); ok {
			req.Headers = map[string]string{"Content-Type": "application/octet-stream"}
		}
		return p.Do(req)
	}
	check := func(res paneltest.Response, status int, code string) {
		t.Helper()
		if res.Status != status || (code != "" && res.Code() != code) {
			t.Fatalf("got %d %s, want %d %s", res.Status, res.Body, status, code)
		}
	}
	checkPreferences := func(res paneltest.Response, hasFont, useFont bool, fallback string) {
		t.Helper()
		check(res, http.StatusOK, "")
		var a struct {
			Preferences struct {
				Has    *bool  `json:"has_custom_console_font"`
				Use    *bool  `json:"use_custom_console_font"`
				Family string `json:"console_font_family"`
			} `json:"preferences"`
		}
		res.JSON(t, &a)
		prefs := a.Preferences
		if prefs.Has == nil || *prefs.Has != hasFont || prefs.Use == nil || *prefs.Use != useFont || prefs.Family != fallback {
			t.Fatalf("font preferences: %s", res.Body)
		}
	}
	checkFont := func(res paneltest.Response, contentType string, want []byte) {
		t.Helper()
		check(res, http.StatusOK, "")
		if !bytes.Equal(res.Body, want) || res.Header.Get("Content-Type") != contentType ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("font response: %v, %d bytes", res.Header, len(res.Body))
		}
	}
	woff2, err := os.ReadFile("../../../../web/app/src/assets/fonts/overpass-mono-latin.woff2")
	if err != nil {
		t.Fatal(err)
	}
	check(do(http.MethodGet, fontPath, "", nil), http.StatusUnauthorized, "unauthorized")
	check(do(http.MethodGet, fontPath, owner, nil), http.StatusNotFound, "not_found")
	checkPreferences(do(http.MethodGet, account, owner, nil), false, false, "system")
	check(do(http.MethodPut, fontPath, owner, gomono.TTF), http.StatusNoContent, "")
	checkFont(do(http.MethodGet, fontPath, owner, nil), "font/ttf", gomono.TTF)
	checkPreferences(do(http.MethodGet, account, owner, nil), true, false, "system")
	checkPreferences(do(http.MethodPatch, account, owner, map[string]any{
		"preferences": map[string]any{"use_custom_console_font": true, "console_font_family": "fira_code"},
	}), true, true, "fira_code")
	for _, selected := range []bool{false, true} {
		checkPreferences(do(http.MethodPatch, account, owner, map[string]any{
			"preferences": map[string]bool{"use_custom_console_font": selected},
		}), true, selected, "fira_code")
	}
	for _, invalid := range [][]byte{
		[]byte("plain text"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"><font/></svg>`),
		make([]byte, (1<<20)+1),
	} {
		check(do(http.MethodPut, fontPath, owner, invalid), http.StatusUnprocessableEntity, "validation_failed")
	}
	checkFont(do(http.MethodGet, fontPath, owner, nil), "font/ttf", gomono.TTF)
	check(do(http.MethodPut, fontPath, owner, woff2), http.StatusNoContent, "")
	checkFont(do(http.MethodGet, fontPath, owner, nil), "font/woff2", woff2)
	checkPreferences(do(http.MethodGet, account, owner, nil), true, true, "fira_code")
	check(do(http.MethodGet, fontPath, other, nil), http.StatusNotFound, "not_found")
	check(do(http.MethodPut, fontPath, other, gomono.TTF), http.StatusNoContent, "")
	check(do(http.MethodDelete, fontPath, owner, nil), http.StatusNoContent, "")
	check(do(http.MethodDelete, fontPath, owner, nil), http.StatusNoContent, "")
	check(do(http.MethodGet, fontPath, owner, nil), http.StatusNotFound, "not_found")
	checkPreferences(do(http.MethodGet, account, owner, nil), false, false, "fira_code")
	checkFont(do(http.MethodGet, fontPath, other, nil), "font/ttf", gomono.TTF)
}

// The upload of a font takes a place like a picture: a stored one gives it back,
// and of five that stop before their last byte, one is told at once to come
// back. Another user can still upload.
//
// Task: TASK-0751 AC-06 (S-07, S-09)
func TestAttackSlowFonts(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	const path = "/api/client/account/console-font"
	owner, other := p.Login(p.CreateUser("font-owner", false)), p.Login(p.CreateUser("font-other", false))
	store := func(cookie string) {
		t.Helper()
		if res := p.Do(paneltest.Request{Method: http.MethodPut, Path: path, Cookie: cookie, Body: gomono.TTF}); res.Status != http.StatusNoContent {
			t.Errorf("%d %s", res.Status, res.Body)
		}
	}
	for range 3 {
		store(owner)
	}
	// Of a body that is nearly there, the server would read the rest before it
	// answers, so these are as large as a font may be.
	part := make([]byte, profile.ConsoleFontLimit-1)
	const slow = upload.PerUser + upload.Queue + 1
	first := make(chan *http.Response, slow)
	for range slow {
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "tcp", strings.TrimPrefix(p.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		go func() { // the panel may answer before it has read all of it
			_, _ = fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: panel\r\nCookie: __Host-halvo_session=%s\r\nContent-Length: %d\r\n\r\n", path, owner, profile.ConsoleFontLimit)
			_, _ = conn.Write(part)
		}()
		go func() {
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				res = &http.Response{Status: err.Error(), Body: http.NoBody}
			}
			_ = res.Body.Close()
			first <- res
		}()
	}
	if res := <-first; res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Errorf("one more: %s, Retry-After %q", res.Status, res.Header.Get("Retry-After"))
	}
	store(other)
}

// SPEC-0009 AC-11, AC-25, D25, D26, D33, D34, D46, D63, D80 over HTTP
// (TASK-0085).

type accountBody struct {
	ID              string `json:"id"`
	Username        string `json:"username"`
	Email           string `json:"email"`
	EmailVerified   bool   `json:"email_verified"`
	HasPassword     bool   `json:"has_password"`
	Timezone        string `json:"timezone"`
	Language        string `json:"language"`
	SecurityNotices bool   `json:"security_notices"`
	Preferences     struct {
		Navigation         string  `json:"navigation"`
		ConsoleFontFamily  string  `json:"console_font_family"`
		ConsoleFontSize    int     `json:"console_font_size"`
		ConsoleScrollback  int     `json:"console_scrollback"`
		GraphPeriodMinutes int     `json:"graph_period_minutes"`
		Units              *string `json:"units"`
		InstanceUnits      string  `json:"instance_units"`
	} `json:"preferences"`
	Sftp struct {
		PasswordLogin bool `json:"password_login"`
	} `json:"sftp"`
}

// SPEC-0009 AC-11, D25: GET answers the Account schema (no-store);
// PATCH reads its body strictly (empty object, unknown members, wrong
// types, out-of-range values, unknown zones and enum values are 422 with
// a pointer), changes preferences without sudo and the username only with
// sudo, and answers the updated account.
// AC: SPEC-0009 AC-11
func TestAccountHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	u := p.CreateUser("http-ada", false)
	c := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: c})
	var a accountBody
	res.JSON(t, &a)
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" || a.ID != u.ID || a.Timezone != "UTC" ||
		a.Language != "en" || a.Preferences.Navigation != "sidebar" || a.Preferences.ConsoleFontFamily != "system" ||
		a.Preferences.Units != nil || !a.SecurityNotices || !a.Sftp.PasswordLogin || !a.HasPassword {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if !strings.Contains(string(res.Body), `"units":null`) || a.Preferences.InstanceUnits != "binary" {
		t.Fatalf("units not null or instance units not binary: %s", res.Body)
	}
	for _, bad := range []struct {
		body    any
		pointer string
	}{
		{map[string]any{}, ""},
		{map[string]any{"display_name": "x"}, "/display_name"},
		{map[string]any{"timezone": "Mars/Olympus"}, "/timezone"},
		{map[string]any{"timezone": 5}, "/timezone"},
		{map[string]any{"language": "xx"}, "/language"},
		{map[string]any{"security_notices": "yes"}, "/security_notices"},
		{map[string]any{"username": "Not Valid"}, "/username"},
		{map[string]any{"preferences": map[string]any{"console_font_size": 9}}, "/preferences/console_font_size"},
		{map[string]any{"preferences": map[string]any{"console_scrollback": 100001}}, "/preferences/console_scrollback"},
		{map[string]any{"preferences": map[string]any{"graph_period_minutes": 1.5}}, "/preferences/graph_period_minutes"},
		{map[string]any{"preferences": map[string]any{"navigation": "left"}}, "/preferences/navigation"},
		{map[string]any{"preferences": map[string]any{"units": "metric"}}, "/preferences/units"},
		{map[string]any{"preferences": map[string]any{"font": "x"}}, "/preferences/font"},
		{map[string]any{"preferences": "dark"}, "/preferences"},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: bad.body})
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" || !strings.Contains(string(res.Body), `"pointer":"`+bad.pointer+`"`) {
			t.Errorf("%v: %d %s", bad.body, res.Status, res.Body)
		}
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: map[string]any{
		"timezone": "America/New_York", "language": "de", "security_notices": false,
		"preferences": map[string]any{"navigation": "top", "console_font_size": 20, "units": "decimal"},
	}})
	res.JSON(t, &a)
	if res.Status != http.StatusOK || a.Timezone != "America/New_York" || a.Language != "de" || a.SecurityNotices ||
		a.Preferences.Navigation != "top" || a.Preferences.ConsoleFontSize != 20 || a.Preferences.Units == nil || *a.Preferences.Units != "decimal" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: map[string]any{"preferences": map[string]any{"units": nil}}})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"units":null`) {
		t.Fatalf("units null: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: map[string]any{"username": "http-ada-new"}})
	if res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("username without sudo: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: sudo(t, p, c, u.Password), Body: map[string]any{"username": "http-ada-new"}})
	res.JSON(t, &a)
	if res.Status != http.StatusOK || a.Username != "http-ada-new" {
		t.Fatalf("username with sudo: %d %s", res.Status, res.Body)
	}
}

// SPEC-0014 D40: an account without admin.settings.read cannot read the
// instance settings, so its account carries app.units as
// preferences.instance_units; the account's own choice stays in units.
func TestAccountInstanceUnitsHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	u := p.CreateUser("http-units", false)
	c := p.Login(u)
	if _, err := p.App.Settings.Update(context.Background(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}},
		map[string]settings.Change{"app.units": {Value: "decimal"}}); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: c})
	if res.Status != http.StatusForbidden {
		t.Fatalf("settings read by a non-admin: %d %s", res.Status, res.Body)
	}
	var a accountBody
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: c})
	res.JSON(t, &a)
	if res.Status != http.StatusOK || a.Preferences.InstanceUnits != "decimal" || a.Preferences.Units != nil {
		t.Fatalf("follows the instance: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: map[string]any{"preferences": map[string]any{"units": "binary"}}})
	res.JSON(t, &a)
	if res.Status != http.StatusOK || a.Preferences.Units == nil || *a.Preferences.Units != "binary" || a.Preferences.InstanceUnits != "decimal" {
		t.Fatalf("own choice: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account", Cookie: c, Body: map[string]any{"preferences": map[string]any{"instance_units": "binary"}}})
	if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"pointer":"/preferences/instance_units"`) {
		t.Fatalf("instance_units is read-only: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 AC-25, D46, D63, D80: the change request needs sudo and
// answers 202; the confirmation carries the token in the body only (a
// ?token= query is 400), works without a session, sets no cookie and
// ends every session of the user, the presenting one included.
// AC: SPEC-0009 AC-25
func TestEmailChangeHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	u := p.CreateUser("http-bea", false)
	c := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email", Cookie: c, Body: map[string]string{"email": "bea@new.test"}})
	if res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	for _, bad := range []any{map[string]any{"email": 5}, map[string]any{"email": "x@y.test", "extra": 1}, map[string]any{}} {
		c = sudo(t, p, c, u.Password)
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email", Cookie: c, Body: bad})
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
	sc := sudo(t, p, c, u.Password)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email", Cookie: sc, Body: map[string]string{"email": "bea@new.test"}})
	if res.Status != http.StatusAccepted || len(res.Body) != 0 {
		t.Fatalf("request: %d %s", res.Status, res.Body)
	}
	tok := m.Last(t, auth.TemplateEmailChangeConfirm, u.ID).Token.Reveal()
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email/confirm?token=" + tok, Body: map[string]string{"token": tok}})
	if res.Status != http.StatusBadRequest {
		t.Fatalf("query token: %d %s", res.Status, res.Body)
	}
	for _, bad := range []any{map[string]any{"token": strings.Repeat("a", 129)}, map[string]any{"token": strings.Repeat("!", 5)}, map[string]any{}} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email/confirm", Body: bad})
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email/confirm", Body: map[string]string{"token": strings.Repeat("A", 43)}})
	if res.Status != http.StatusUnauthorized || res.Code() != "token_invalid" {
		t.Fatalf("unknown token: %d %s", res.Status, res.Body)
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email/confirm", Cookie: sc, Body: map[string]string{"token": tok}})
	if res.Status != http.StatusNoContent || res.Header.Get("Set-Cookie") != "" {
		t.Fatalf("confirm: %d %s %v", res.Status, res.Body, res.Header)
	}
	if getSession(p, sc) != http.StatusUnauthorized {
		t.Fatal("the presenting session survived the email change")
	}
	var a accountBody
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account", Cookie: p.Login(u)}).JSON(t, &a)
	if a.Email != "bea@new.test" || !a.EmailVerified {
		t.Fatalf("account %+v", a)
	}
}

// SPEC-0009 D98 (G1 walk-through T-B06): POST /api/client/account/email
// answers a taken address exactly like a free one: status, body and
// headers (the work is compared in auth's TestAttackEmailChangeTakenIdentical).
func TestEmailChangeTakenAnswersLikeFree(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	u := p.CreateUser("http-cid", false)
	other := p.CreateUser("http-cid-other", false)
	c := p.Login(u)
	answer := func(address string) paneltest.Response {
		t.Helper()
		c = sudo(t, p, c, u.Password)
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/email", Cookie: c, Body: map[string]string{"email": address}})
	}
	free, taken := answer("cid@free.test"), answer(other.Email)
	if free.Status != http.StatusAccepted || taken.Status != free.Status || string(taken.Body) != string(free.Body) {
		t.Fatalf("free %d %q, taken %d %q", free.Status, free.Body, taken.Status, taken.Body)
	}
	strip := func(h http.Header) http.Header {
		h = h.Clone()
		h.Del("Date")
		return h
	}
	if fh, th := strip(free.Header), strip(taken.Header); !maps.EqualFunc(fh, th, slices.Equal) {
		t.Fatalf("headers differ: free %v, taken %v", fh, th)
	}
	for _, ml := range m.Mails(t, auth.TemplateEmailChangeConfirm) {
		if ml.Address == other.Email {
			t.Fatal("a confirmation mail went to the taken address")
		}
	}
}

// SPEC-0009 AC-11, D26: DELETE /api/client/account needs sudo, reads its
// body strictly (password and a passkey assertion together are 422),
// answers 204 and clears the session cookie; the account is gone.
// AC: SPEC-0009 AC-11
func TestDeleteAccountHTTP(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	authfake.Install(p)
	p.CreateUser("http-root", true)
	u := p.CreateUser("http-cid", false)
	c := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account", Cookie: c, Body: map[string]string{"password": u.Password}})
	if res.Status != http.StatusForbidden || res.Code() != "sudo_required" {
		t.Fatalf("without sudo: %d %s", res.Status, res.Body)
	}
	sc := sudo(t, p, c, u.Password)
	for _, bad := range []any{
		map[string]any{"password": u.Password, "challenge_id": "wac_00000000000000000000000000", "credential": map[string]any{}},
		map[string]any{"password": 7}, map[string]any{"pin": "1"}, map[string]any{"password": ""},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account", Cookie: sc, Body: bad})
		if res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%v: %d %s", bad, res.Status, res.Body)
		}
	}
	res = p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account", Cookie: sc, Body: map[string]string{"password": u.Password}})
	if res.Status != http.StatusNoContent || !strings.Contains(res.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("delete: %d %s %v", res.Status, res.Body, res.Header)
	}
	if getSession(p, sc) != http.StatusUnauthorized {
		t.Fatal("the session survived the deletion")
	}
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": u.Username, "password": u.Password}})
	if res.Status != http.StatusUnauthorized || res.Code() != "invalid_credentials" {
		t.Fatalf("login after deletion: %d %s", res.Status, res.Body)
	}
}

// SPEC-0009 AC-11, D34, S-09 / T-B06 (timing seam): a login with an
// unknown identifier, a known one with a wrong password, a passwordless
// account and a malformed body answer after the same 300 ms floor (the
// recorded wait, no work on the injected clock), and the three refusals
// are byte-identical; a successful login waits for the floor too. The
// email MFA code request answers its identical 202 after the floor whether
// or not a code was sent.
// AC: SPEC-0009 AC-11
func TestAttackLoginIdentical(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	known := p.CreateUser("http-known", false)
	pending := pendingUser(t, p, "http-pending")
	var want string
	for _, ident := range []string{known.Username, known.Email, "nobody", "nobody@example.test", pending.Username, pending.Email} {
		_ = p.Waits.Take()
		res := post(p, "/api/client/auth/login", map[string]string{"identifier": ident, "password": "a wrong passphrase here"}, "")
		if res.Status != http.StatusUnauthorized || res.Code() != "invalid_credentials" {
			t.Fatalf("%s: %d %s", ident, res.Status, res.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
			t.Fatalf("%s: floor waits %v", ident, waits)
		}
		if want == "" {
			want = shape(res)
		} else if got := shape(res); got != want {
			t.Fatalf("%s answers %q, want %q", ident, got, want)
		}
	}
	_ = p.Waits.Take()
	if res := post(p, "/api/client/auth/login", "{", ""); res.Status != http.StatusBadRequest {
		t.Fatalf("malformed: %d", res.Status)
	}
	if waits := p.Waits.Take(); len(waits) != 1 {
		t.Fatalf("malformed body: floor waits %v", waits)
	}
	p.Login(known)
	if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
		t.Fatalf("success: floor waits %v", waits)
	}
	// Email MFA: a verified address gets a code, an unverified one none;
	// both answer the same 202 after the floor.
	want = ""
	for _, verified := range []bool{true, false} {
		u := p.CreateUser(map[bool]string{true: "http-mail-yes", false: "http-mail-no"}[verified], false)
		if _, err := p.Pool.Exec(context.Background(), "INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())", u.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(context.Background(), "UPDATE auth.users SET email_verified = $2 WHERE id = $1", u.ID, verified); err != nil {
			t.Fatal(err)
		}
		pendingCookie := p.Login(u)
		_ = p.Waits.Take()
		res := post(p, "/api/client/auth/mfa/email/request", nil, pendingCookie)
		if res.Status != http.StatusAccepted {
			t.Fatalf("email code request (verified %v): %d %s", verified, res.Status, res.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
			t.Fatalf("email code request (verified %v): floor waits %v", verified, waits)
		}
		if want == "" {
			want = shape(res)
		} else if got := shape(res); got != want {
			t.Fatalf("email code request answers %q, want %q", got, want)
		}
	}
	if n := len(m.Mails(t, auth.TemplateEmailMfaCode)); n != 1 {
		t.Fatalf("%d email codes sent, want 1 (the verified address)", n)
	}
}

// Review rv0085 F1, SPEC-0009 D34, SPEC-0008 D61 precedent: a failing
// enqueue of the email MFA code mail for a verified address answers the
// same empty 202 after the same floor as an unverified address (no code
// due), is logged without its message, and leaves no code, send or mail
// row behind; the next request works.
func TestAttackMfaEmailEnqueueFailureIdentical(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	_, m := authfake.Install(p)
	m.SetConfigured(true)
	ctx := context.Background()
	var want string
	var verifiedUser paneltest.User
	var verifiedCookie string
	for _, verified := range []bool{false, true} {
		u := p.CreateUser(map[bool]string{true: "enqueue-verified", false: "enqueue-unverified"}[verified], false)
		if _, err := p.Pool.Exec(ctx, "INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, now())", u.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(ctx, "UPDATE auth.users SET email_verified = $2 WHERE id = $1", u.ID, verified); err != nil {
			t.Fatal(err)
		}
		cookie := p.Login(u)
		_ = p.Waits.Take()
		mails := len(m.Mails(t, ""))
		if verified {
			m.FailNext()
		}
		res := post(p, "/api/client/auth/mfa/email/request", nil, cookie)
		if res.Status != http.StatusAccepted {
			t.Fatalf("verified=%v: %d %s", verified, res.Status, res.Body)
		}
		if waits := p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
			t.Fatalf("verified=%v: floor waits %v", verified, waits)
		}
		if want == "" {
			want = shape(res)
		} else if got := shape(res); got != want {
			t.Fatalf("a failing enqueue answers %q, the unverified address %q", got, want)
		}
		var rows int
		if err := p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth.email_codes WHERE user_id = $1)
			+ (SELECT count(*) FROM auth.email_code_sends WHERE user_id = $1)`, u.ID).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("verified=%v: %d code or send rows left (%v)", verified, rows, err)
		}
		if n := len(m.Mails(t, "")); n != mails {
			t.Fatalf("verified=%v: %d mails queued", verified, n-mails)
		}
		if verified {
			verifiedUser, verifiedCookie = u, cookie
		}
	}
	logs := p.Logs.String()
	if !strings.Contains(logs, "email code mail could not be queued and was rolled back") || strings.Contains(logs, authfake.ErrInjected.Error()) {
		t.Fatalf("the failure was not logged, or logged with its message: %s", logs)
	}
	// The next request sends a code.
	if res := post(p, "/api/client/auth/mfa/email/request", nil, verifiedCookie); res.Status != http.StatusAccepted {
		t.Fatalf("retry: %d %s", res.Status, res.Body)
	}
	m.Last(t, auth.TemplateEmailMfaCode, verifiedUser.ID)
}
