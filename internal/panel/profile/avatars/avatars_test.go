package avatars_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the test looks for it in what leaves the panel
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/panel/profile/avatars"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
	"github.com/halvo/halvo/internal/shared/secret"
)

const ownPath = "/api/client/account/avatar"

// countingDialer counts every connection the panel opens to the outside.
type countingDialer struct {
	next safehttp.Dialer
	n    *atomic.Int32
}

func (d countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.n.Add(1)
	return d.next.DialContext(ctx, network, address)
}

// world is a panel with one server: its owner, two subusers, a stranger and
// three admins. Gravatar and UI Avatars are fakes that have a picture of
// everybody.
type world struct {
	t       *testing.T
	p       *paneltest.Panel
	hosts   *safehttptest.Hosts
	dials   *atomic.Int32
	users   map[string]paneltest.User
	cookies map[string]string
	server  string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dials: &atomic.Int32{}, users: map[string]paneltest.User{}, cookies: map[string]string{}}
	picture := icontest.PNG(t, icontest.Solid(256, 256, icontest.Red))
	h := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write(picture) })
	w.hosts = safehttptest.New(t, map[string]http.Handler{"gravatar.com": h, "ui-avatars.com": h})
	fetch := w.hosts.Config()
	fetch.Dialer = countingDialer{next: fetch.Dialer, n: w.dials}
	w.p = paneltest.New(t, paneltest.Options{EggFetch: fetch})
	for _, name := range []string{"root", "owner", "member.one", "member.two", "stranger", "reader", "manager"} {
		w.users[name] = w.p.CreateUser(name, name == "root")
	}
	w.role("reader", "admin.users.read")
	w.role("manager", "admin.audit.read")
	for name, u := range w.users {
		w.cookies[name] = w.p.Login(u)
	}
	w.server, _ = w.p.CreateServer(w.cookies["root"], w.p.EnrollNode("n").NodeID, w.users["owner"].ID)
	for _, name := range []string{"member.one", "member.two"} {
		w.add(w.server, name)
	}
	return w
}

// add makes the user a subuser of the server, now.
func (w *world) add(server, user string) {
	w.t.Helper()
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.details.read,server.activity.read,server.subusers.read}', $4, $4)`, ids.New(ids.Subuser), server, w.users[user].ID, w.p.Clock.Now())
}

// signIn signs the user in again, a minute after everything before.
func (w *world) signIn(user string) {
	w.t.Helper()
	w.p.Clock.Advance(time.Minute)
	w.cookies[user] = w.p.Login(w.users[user])
}

// role gives the user a role with one admin permission.
func (w *world) role(user, permission string) {
	w.t.Helper()
	root, keys := authz.Subject{UserID: w.users["root"].ID, RootAdmin: true}, []string{permission}
	r, err := w.p.App.Roles.Create(w.t.Context(), root, authz.RoleInput{Name: &user, Permissions: &keys})
	if err == nil {
		_, err = w.p.App.Roles.AssignRoles(w.t.Context(), root, w.users[user].ID, []string{r.ID})
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) text(sql string, args ...any) string {
	w.t.Helper()
	var v string
	if err := w.p.Pool.QueryRow(w.t.Context(), sql, args...).Scan(&v); err != nil {
		w.t.Fatal(err)
	}
	return v
}

// set changes the two avatar settings.
func (w *world) set(provider string, uploads bool) {
	w.t.Helper()
	w.settings(map[string]settings.Change{"app.avatars.provider": {Value: provider}, "app.avatars.upload": {Value: uploads}})
}

func (w *world) settings(changes map[string]settings.Change) {
	w.t.Helper()
	if _, err := w.p.App.Settings.Update(w.t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) do(user, method, path string, body any) paneltest.Response {
	w.t.Helper()
	return w.p.Do(paneltest.Request{Method: method, Path: path, Cookie: w.cookies[user], Body: body})
}

func (w *world) want(what string, res paneltest.Response, status int, code string) {
	w.t.Helper()
	if res.Status != status || res.Code() != code {
		w.t.Fatalf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

// account is what the avatar fields of getAccount say.
type account struct {
	URL      *string `json:"avatar_url"`
	Uploads  *bool   `json:"avatar_upload_enabled"`
	Uploaded *bool   `json:"has_uploaded_avatar"`
}

func (w *world) account(user string) (a account) {
	w.t.Helper()
	res := w.do(user, http.MethodGet, "/api/client/account", nil)
	w.want("the account of "+user, res, http.StatusOK, "")
	res.JSON(w.t, &a)
	if a.Uploads == nil || a.Uploaded == nil {
		w.t.Fatalf("the account of %s says nothing about uploads: %s", user, res.Body)
	}
	return a
}

var addressPattern = regexp.MustCompile(`^/api/client/avatars/avt_[0-9a-z]{26}\?v=[0-9a-f]{8}$`)

func (w *world) upload(user string, body []byte) string {
	w.t.Helper()
	res := w.do(user, http.MethodPut, ownPath, body)
	w.want("upload of "+user, res, http.StatusOK, "")
	var a account
	res.JSON(w.t, &a)
	if a.URL == nil || !addressPattern.MatchString(*a.URL) {
		w.t.Fatalf("upload of %s: %s", user, res.Body)
	}
	return *a.URL
}

// address is where the user's picture is, for whoever may see it.
func (w *world) address(user string) string {
	w.t.Helper()
	return "/api/client/avatars/" + w.text("SELECT avatar_id FROM auth.users WHERE id = $1", w.users[user].ID)
}

// side returns the width of the picture in res.
func side(t *testing.T, res paneltest.Response) int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(res.Body))
	if err != nil {
		t.Fatalf("%d %v: %v", res.Status, res.Header, err)
	}
	return img.Bounds().Dx()
}

// Out of the box nobody has a picture and nothing leaves the panel, whatever is
// read. That stays so with uploads: a picture comes from the panel alone.
//
// Task: TASK-0548 AC-03
func TestNoProviderNoRequest(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	reads := func() (bodies string) {
		for _, path := range []string{
			"/api/client/account", "/api/client/account/activity", "/api/application/activity", "/api/application/users",
			"/api/application/users/" + w.users["owner"].ID, "/api/client/servers/" + w.server + "/subusers", "/api/client/servers/" + w.server + "/activity",
		} {
			res := w.do("root", http.MethodGet, path, nil)
			w.want(path, res, http.StatusOK, "")
			bodies += string(res.Body)
		}
		return bodies
	}
	if all := reads(); strings.Contains(all, "avatar_url") {
		t.Errorf("an address without a picture: %s", all)
	}
	for user := range w.users {
		w.want("the picture of "+user, w.do("root", http.MethodGet, w.address(user), nil), http.StatusNotFound, "not_found")
	}
	if a := w.account("owner"); a.URL != nil || *a.Uploads || *a.Uploaded {
		t.Errorf("the account says %+v", a)
	}

	w.set(avatars.Initials, true)
	address := w.upload("owner", icontest.WebP(32, 32))
	w.want("the uploaded picture", w.do("root", http.MethodGet, address, nil), http.StatusOK, "")
	w.want("nobody else's", w.do("root", http.MethodGet, w.address("stranger"), nil), http.StatusNotFound, "not_found")
	if n := strings.Count(reads(), address); n == 0 {
		t.Error("no answer names the uploaded picture")
	}
	if a := w.account("stranger"); a.URL != nil || !*a.Uploads || *a.Uploaded {
		t.Errorf("the account without a picture says %+v", a)
	}
	if n := w.dials.Load(); n != 0 {
		t.Errorf("%d connections to the outside", n)
	}
}

// Gravatar learns the SHA-256 of the email address, UI Avatars two letters and
// a color: never the address, its MD5 or the name. The panel asks once and
// serves its own encoding of the picture from its own origin.
//
// Task: TASK-0548 AC-02 AC-03
func TestProviders(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u := w.users["member.one"]
	w.exec("UPDATE auth.users SET email = 'member.one@example.org' WHERE id = $1", u.ID)
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	want := map[string]string{
		avatars.Gravatar:  "https://gravatar.com/avatar/" + sum("member.one@example.org") + "?s=256&d=404",
		avatars.UIAvatars: "https://ui-avatars.com/api/?background=" + sum(u.ID)[:6] + "&color=ffffff&format=png&name=MO&size=256",
	}
	versions := map[string]string{}
	for _, provider := range []string{avatars.Gravatar, avatars.UIAvatars} {
		w.set(provider, false)
		a := w.account("member.one")
		if a.URL == nil || !addressPattern.MatchString(*a.URL) || *a.Uploads || *a.Uploaded {
			t.Fatalf("%s: the account says %+v", provider, a)
		}
		_, versions[provider], _ = strings.Cut(*a.URL, "?v=")
		before := len(w.hosts.Requests())
		for range 2 {
			res := w.do("member.one", http.MethodGet, *a.URL, nil)
			w.want(provider, res, http.StatusOK, "")
			if side(t, res) != 256 || bytes.Equal(res.Body, icontest.PNG(t, icontest.Solid(256, 256, icontest.Red))) {
				t.Errorf("%s: the picture of the service was passed on", provider)
			}
			for name, value := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
				"Content-Security-Policy": "default-src 'none'", "Cache-Control": "private, max-age=86400"} {
				if got := res.Header.Get(name); got != value {
					t.Errorf("%s: %s is %q, want %q", provider, name, got, value)
				}
			}
		}
		if got := w.hosts.Requests()[before:]; !slices.Equal(got, []string{want[provider]}) {
			t.Errorf("%s was asked for %v, want %s once", provider, got, want[provider])
		}
	}
	if versions[avatars.Gravatar] == versions[avatars.UIAvatars] {
		t.Error("a change of the provider keeps the address, so browsers show the old picture")
	}
	weak := md5.Sum([]byte("member.one@example.org")) //nolint:gosec // see the import
	for _, sent := range w.hosts.Requests() {
		for _, private := range []string{"member", "example.", hex.EncodeToString(weak[:]), u.ID} {
			if strings.Contains(strings.ToLower(sent), strings.ToLower(private)) {
				t.Errorf("%s holds %q", sent, private)
			}
		}
	}
	if logs := w.p.Logs.String(); strings.Contains(logs, sum("member.one@example.org")) {
		t.Error("the log holds the hash of the address")
	}
	w.set(avatars.Initials, false)
	before := w.dials.Load()
	w.want("after the provider was turned off", w.do("member.one", http.MethodGet, w.address("member.one"), nil), http.StatusNotFound, "not_found")
	if w.dials.Load() != before {
		t.Error("a provider that is off was asked")
	}
}

// An upload follows the picture rules of the server icons: the format comes
// from the bytes, the picture is encoded again and nothing else of the upload
// is kept. It replaces the one before under a new address and is recorded.
//
// Task: TASK-0548 AC-02
func TestUpload(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Initials, true)
	script := []byte("<script>alert(document.domain)</script>")
	addresses := map[string]bool{}
	for name, c := range map[string]struct {
		body []byte
		side int
	}{
		"PNG":                        {icontest.PNG(t, icontest.Solid(40, 40, icontest.Red)), 40},
		"JPEG":                       {icontest.JPEG(t, icontest.Solid(64, 64, icontest.Red)), 64},
		"GIF":                        {icontest.GIF(t, 48, 48, image.Rect(0, 0, 48, 48)), 48},
		"WebP":                       {icontest.WebP(32, 32), 32},
		"too large a side is scaled": {icontest.PNG(t, icontest.Solid(1024, 64, icontest.Red)), 512}, // few pixels: the race detector makes the decoding slow
		"PNG with a script behind":   {append(icontest.PNG(t, icontest.Solid(40, 40, icontest.Red)), script...), 40},
	} {
		address := w.upload("owner", c.body)
		addresses[address] = true
		if a := w.account("owner"); a.URL == nil || *a.URL != address || !*a.Uploaded || !*a.Uploads {
			t.Errorf("%s: the account says %+v, want %s", name, a, address)
		}
		res := w.do("owner", http.MethodGet, address, nil)
		w.want(name, res, http.StatusOK, "")
		if got := side(t, res); got != c.side || bytes.Contains(res.Body, script) || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
			res.Header.Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d pixels wide with %v", name, got, res.Header)
		}
	}
	if len(addresses) != 6 {
		t.Errorf("%d addresses for 6 pictures", len(addresses))
	}
	events := activitytest.AssertRecorded(t, w.p.Pool, genactivity.AccountAvatarUpdate, activitytest.Actor(genactivity.UserActor, w.users["owner"].ID),
		activitytest.HasSubject("user", w.users["owner"].ID), activitytest.Props(map[string]any{}))
	if len(events) != 6 {
		t.Errorf("%d events for 6 uploads", len(events))
	}
}

// Nothing but a picture within the bounds is stored, and a refusal keeps the
// picture before.
//
// Task: TASK-0548 AC-02
func TestAttackUploadRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Initials, true)
	address := w.upload("owner", icontest.WebP(32, 32))
	kept := w.do("owner", http.MethodGet, address, nil)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><script>alert(1)</script></svg>`)
	for name, body := range map[string][]byte{
		"empty":                      {},
		"SVG":                        svg,
		"SVG with an XML header":     append([]byte(`<?xml version="1.0"?>`), svg...),
		"SVG behind a GIF signature": append([]byte("GIF89a"), svg...),
		"HTML behind a PNG":          append([]byte("\x89PNG\r\n\x1a\n"), "<html><script>alert(1)</script>"...),
		"a decompression bomb":       icontest.Bomb(60000, 60000),
		"too many pixels":            icontest.Bomb(4096, 4096),
		"too small":                  icontest.PNG(t, icontest.Solid(15, 15, icontest.Red)),
		"too wide":                   icontest.WebP(4097, 16),
		"over 1 MiB":                 append(icontest.WebP(32, 32), make([]byte, icon.MaxSourceBytes)...),
		"a cut PNG":                  icontest.PNG(t, icontest.Solid(64, 64, icontest.Red))[:60],
	} {
		w.want(name, w.do("owner", http.MethodPut, ownPath, body), http.StatusUnprocessableEntity, "avatar_invalid")
	}
	if a := w.account("owner"); a.URL == nil || *a.URL != address {
		t.Errorf("a refused upload changed the address: %+v", a)
	}
	if now := w.do("owner", http.MethodGet, address, nil); !bytes.Equal(now.Body, kept.Body) {
		t.Error("a refused upload changed the picture")
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AccountAvatarUpdate); n != 1 {
		t.Errorf("%d events for one stored picture", n)
	}
}

// One user uploads at most 30 pictures in 10 minutes, icons of servers and eggs
// included; another user is not affected (S-09).
//
// Task: TASK-0548 AC-02
func TestAttackUploadLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Initials, true)
	icons := "/api/client/servers/" + w.server + "/icon"
	for i := range icon.UploadLimit {
		path := ownPath
		if i%10 == 9 {
			path = icons
		}
		if res := w.do("owner", http.MethodPut, path, icontest.WebP(16, 16)); res.Status != http.StatusOK {
			t.Fatalf("upload %d: %d %s", i+1, res.Status, res.Body)
		}
	}
	res := w.do("owner", http.MethodPut, ownPath, icontest.WebP(16, 16))
	w.want("one more", res, http.StatusTooManyRequests, "rate_limited")
	if res.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	w.upload("stranger", icontest.WebP(16, 16))
	w.p.Clock.Advance(icon.UploadWindow)
	w.upload("owner", icontest.WebP(16, 16))
}

// An avatar has one of the places of the pictures while it is read and stored.
// Of the uploads of one user that stop before their last byte, two have a place,
// two wait for one, and the next one is told at once to come back. They count
// together with the icons of servers. Another user can still upload.
//
// Task: TASK-0751 AC-02 (S-07, S-09)
func TestAttackSlowAvatars(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Initials, true)
	picture := icontest.PNG(t, icontest.Noise(300, 200))
	for range upload.PerUser + 1 {
		w.upload("owner", picture)
	}
	icons := "/api/client/servers/" + w.server + "/icon"
	const slow = upload.PerUser + upload.Queue + 1
	part := make([]byte, icon.MaxSourceBytes-1)
	type answer struct {
		status int
		retry  string
	}
	answers := map[string]chan answer{}
	for user, paths := range map[string][slow]string{"stranger": {ownPath, ownPath, ownPath, ownPath, ownPath}, "owner": {icons, ownPath, icons, ownPath, ownPath}} {
		answers[user] = make(chan answer, slow)
		for _, path := range paths {
			var dialer net.Dialer
			conn, err := dialer.DialContext(t.Context(), "tcp", strings.TrimPrefix(w.p.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
			go func() { // the panel may answer before it has read all of it
				_, _ = fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: panel\r\nCookie: __Host-halvo_session=%s\r\nContent-Length: %d\r\n\r\n", path, w.cookies[user], icon.MaxSourceBytes)
				_, _ = conn.Write(part)
			}()
			go func() {
				res, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					answers[user] <- answer{retry: err.Error()}
					return
				}
				_ = res.Body.Close()
				answers[user] <- answer{res.StatusCode, res.Header.Get("Retry-After")}
			}()
		}
	}
	for user, got := range answers {
		for i := range slow - upload.PerUser {
			if a := <-got; a.status != http.StatusTooManyRequests || a.retry == "" {
				t.Errorf("%s, answer %d: %+v", user, i+1, a)
			}
		}
		if len(got) != 0 {
			t.Errorf("%s: an upload that has a place was answered: %+v", user, <-got)
		}
	}
	w.upload("member.one", picture)
}

// While uploads are off nobody uploads, and nobody sees an uploaded picture; it
// stays stored, can be removed and shows again once uploads are on. An uploaded
// picture wins over the one of the service.
//
// Task: TASK-0548 AC-02
func TestUploadsOff(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, true)
	uploaded := w.upload("owner", icontest.WebP(32, 32))
	if got := side(t, w.do("owner", http.MethodGet, uploaded, nil)); got != 32 {
		t.Errorf("the service wins over the uploaded picture: %d pixels wide", got)
	}
	if n := w.dials.Load(); n != 0 {
		t.Errorf("%d connections for a user with an uploaded picture", n)
	}

	w.set(avatars.Gravatar, false)
	// Not a picture: the setting is checked before the body.
	w.want("an upload", w.do("owner", http.MethodPut, ownPath, []byte("no picture")), http.StatusForbidden, "integration_disabled")
	a := w.account("owner")
	if a.URL == nil || *a.URL == uploaded || !*a.Uploaded || *a.Uploads {
		t.Errorf("the account says %+v", a)
	}
	if got := side(t, w.do("owner", http.MethodGet, uploaded, nil)); got != 256 {
		t.Errorf("the uploaded picture still shows: %d pixels wide", got)
	}

	w.set(avatars.Initials, false)
	w.want("without a service", w.do("owner", http.MethodGet, uploaded, nil), http.StatusNotFound, "not_found")
	w.set(avatars.Initials, true)
	if a := w.account("owner"); a.URL == nil || *a.URL != uploaded {
		t.Errorf("turned on again, the account says %+v, want %s", a, uploaded)
	}

	w.set(avatars.Initials, false)
	for range 2 {
		w.want("removal", w.do("owner", http.MethodDelete, ownPath, nil), http.StatusNoContent, "")
	}
	if a := w.account("owner"); *a.Uploaded {
		t.Error("the picture is still there")
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AccountAvatarDelete, activitytest.Actor(genactivity.UserActor, w.users["owner"].ID),
		activitytest.HasSubject("user", w.users["owner"].ID), activitytest.Props(map[string]any{}))
}

// Who sees whose picture (SPEC-0009 D104), with every source of pictures: the
// picture itself, the subusers and the activity of the server answer alike. The
// owner and the other subusers see a subuser's only after that user signed in
// since they were added: before, it would tell that the added email address
// already had an account (SPEC-0005 D17, D52). The user and an admin who may
// read users see it at once.
//
// Task: TASK-0548 AC-02
func TestAttackVisibility(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	everybody := slices.Sorted(maps.Keys(w.users))
	sees := map[string][]string{
		"root":       everybody,
		"reader":     everybody, // admin.users.read
		"manager":    {"manager"},
		"owner":      {"owner"},
		"member.one": {"member.one", "owner"},
		"member.two": {"member.two", "owner"},
		"stranger":   {"stranger"},
	}
	w.set(avatars.Initials, true)
	for _, user := range everybody {
		w.upload(user, icontest.WebP(32, 32))
	}
	unknown := "/api/client/avatars/avt_" + strings.Repeat("0", 26)
	for _, step := range []struct {
		name string
		do   func()
	}{
		{"upload", func() { w.set(avatars.Initials, true) }},
		{"gravatar", func() { w.set(avatars.Gravatar, false) }},
		{"uiavatars", func() { w.set(avatars.UIAvatars, false) }},
		{"uiavatars, member.one signed in", func() {
			w.signIn("member.one")
			sees["owner"] = append(sees["owner"], "member.one")
			sees["member.two"] = append(sees["member.two"], "member.one")
		}},
		{"gravatar, member.one signed in", func() { w.set(avatars.Gravatar, false) }},
		{"upload, member.one signed in", func() { w.set(avatars.Initials, true) }},
	} {
		name := step.name
		step.do()
		for _, viewer := range everybody {
			hidden := w.do(viewer, http.MethodGet, unknown, nil)
			w.want(name+": an unknown ID", hidden, http.StatusNotFound, "not_found")
			for _, user := range everybody {
				res := w.do(viewer, http.MethodGet, w.address(user), nil)
				if want := slices.Contains(sees[viewer], user); (res.Status == http.StatusOK) != want {
					t.Errorf("%s: %s gets %d for the picture of %s", name, viewer, res.Status, user)
				} else if !want && !sameProblem(t, res, hidden) {
					t.Errorf("%s: %s learns that %s exists: %s, unknown: %s", name, viewer, user, res.Body, hidden.Body)
				}
			}
			w.checkLists(name, viewer, sees[viewer])
		}
	}
	for _, id := range []string{"usr_" + strings.Repeat("0", 26), w.users["owner"].ID, "avt_", "avt_" + strings.Repeat("0", 25) + "!"} {
		w.want(id, w.do("root", http.MethodGet, "/api/client/avatars/"+id, nil), http.StatusNotFound, "not_found")
	}
	if res := w.do("", http.MethodGet, w.address("owner"), nil); res.Status != http.StatusUnauthorized {
		t.Errorf("without a session: %d", res.Status)
	}
}

// sameProblem compares two answers but for the request they name.
func sameProblem(t *testing.T, a, b paneltest.Response) bool {
	t.Helper()
	var x, y map[string]any
	a.JSON(t, &x)
	b.JSON(t, &y)
	for _, m := range []map[string]any{x, y} {
		delete(m, "instance")
		delete(m, "request_id")
	}
	return a.Status == b.Status && fmt.Sprint(x) == fmt.Sprint(y)
}

func deref(url *string) string {
	if url == nil {
		return ""
	}
	return *url
}

// checkLists checks that the lists name the picture of exactly the users viewer
// sees: the subusers, the actors on the server, and the admin's lists.
func (w *world) checkLists(source, viewer string, sees []string) {
	w.t.Helper()
	type item struct {
		Email string  `json:"email"`
		URL   *string `json:"avatar_url"`
		Actor struct {
			Name *string `json:"name"`
			URL  *string `json:"avatar_url"`
		} `json:"actor"`
	}
	read := func(path string) (list struct {
		Data []item `json:"data"`
	},
	) {
		res := w.do(viewer, http.MethodGet, path, nil)
		if res.Status == http.StatusOK {
			res.JSON(w.t, &list)
		}
		return list
	}
	check := func(list, name string, url *string) {
		w.t.Helper()
		want := slices.Contains(sees, name)
		if (url != nil) != want || (want && !strings.HasPrefix(*url, w.address(name)+"?v=")) {
			w.t.Errorf("%s: %s of %s names %q as the picture of %s, want one: %v", source, list, viewer, deref(url), name, want)
		}
	}
	base := "/api/client/servers/" + w.server
	subusers := read(base + "/subusers").Data
	if inside := viewer == "root" || viewer == "owner" || strings.HasPrefix(viewer, "member"); inside != (len(subusers) == 2) {
		w.t.Fatalf("%s sees %d subusers", viewer, len(subusers))
	}
	for _, s := range subusers {
		check("the subusers", strings.TrimSuffix(s.Email, "@example.test"), s.URL)
	}
	for _, s := range read("/api/application/users?limit=100").Data {
		check("the users", strings.TrimSuffix(s.Email, "@example.test"), s.URL)
	}
	for _, path := range []string{"/api/client/account/activity?limit=100", "/api/application/activity?limit=100"} {
		for _, e := range read(path).Data {
			if e.Actor.Name != nil {
				check("the activity", *e.Actor.Name, e.Actor.URL)
			}
		}
	}
}

// The activity of a server names the picture of the owner and of current
// subusers, never the one of anybody else, an admin without a membership
// included, not even to an admin who may read users.
//
// Task: TASK-0548 AC-02
func TestAttackServerActivityActors(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, false)
	w.settings(map[string]settings.Change{"activity.show_admin_on_servers": {Value: true}})
	for _, name := range []string{"root", "owner", "member.one", "stranger"} {
		w.record(name)
	}
	check := func(viewer string, want ...string) {
		t.Helper()
		res := w.do(viewer, http.MethodGet, "/api/client/servers/"+w.server+"/activity?limit=100", nil)
		w.want("the activity for "+viewer, res, http.StatusOK, "")
		var list struct {
			Data []struct {
				Actor struct {
					Name *string `json:"name"`
					URL  *string `json:"avatar_url"`
				} `json:"actor"`
			} `json:"data"`
		}
		res.JSON(t, &list)
		seen := map[string]bool{}
		for _, e := range list.Data {
			if e.Actor.Name == nil {
				continue
			}
			name := *e.Actor.Name
			seen[name] = true
			if shown := slices.Contains(want, name); (e.Actor.URL != nil) != shown || (shown && !strings.HasPrefix(*e.Actor.URL, w.address(name)+"?v=")) {
				t.Errorf("%s: the picture of %s is %q, want one: %v", viewer, name, deref(e.Actor.URL), shown)
			}
		}
		if len(seen) != 4 {
			t.Errorf("%s: actors %v, want all four", viewer, seen)
		}
		if bytes.Contains(res.Body, []byte("usr_")) {
			t.Errorf("%s: a user ID in %s", viewer, res.Body)
		}
	}
	check("root", "owner", "member.one")
	check("owner", "owner")
	check("member.one", "owner", "member.one")
	check("member.two", "owner")
	w.signIn("member.one")
	check("root", "owner", "member.one")
	check("owner", "owner", "member.one")
	check("member.two", "owner", "member.one")
	w.exec("DELETE FROM authz.subusers WHERE user_id = $1", w.users["member.one"].ID)
	check("root", "owner")
	check("owner", "owner")
}

// The export of an account has the picture the user uploaded and says when, also
// while uploads are off. Without an upload the field is missing: the picture of
// an outside service is not stored, and the export does not fetch it. An admin's
// export of the same user says the same.
//
// Task: TASK-0548 AC-02
func TestAccountExportHasTheUpload(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, true)
	uploaded := w.p.Clock.Now()
	stored := w.do("owner", http.MethodGet, w.upload("owner", icontest.WebP(40, 24)), nil).Body
	w.p.Clock.Advance(time.Minute)
	type export struct {
		Avatar *struct {
			ContentType string    `json:"content_type"`
			Width       int       `json:"width"`
			Height      int       `json:"height"`
			UpdatedAt   time.Time `json:"updated_at"`
			Data        []byte    `json:"data"`
		} `json:"avatar"`
	}
	read := func(viewer, path string) (e export) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.p.SudoLogin(w.users[viewer])})
		w.want("the export for "+viewer, res, http.StatusOK, "")
		if hasField := bytes.Contains(res.Body, []byte(`"avatar":`)); hasField != bytes.Contains(res.Body, []byte(`"avatar":{`)) {
			t.Errorf("an empty avatar in the export for %s", viewer)
		}
		res.JSON(t, &e)
		return e
	}
	for _, uploads := range []bool{true, false} {
		w.set(avatars.Gravatar, uploads)
		for viewer, path := range map[string]string{"owner": "/api/client/account/export", "root": "/api/application/users/" + w.users["owner"].ID + "/export"} {
			a := read(viewer, path).Avatar
			if a == nil || a.ContentType != "image/png" || a.Width != 40 || a.Height != 24 || !a.UpdatedAt.Equal(uploaded) || !bytes.Equal(a.Data, stored) {
				t.Errorf("uploads %v, the export for %s: %+v", uploads, viewer, a)
			}
		}
	}
	before := w.dials.Load()
	for viewer, path := range map[string]string{"stranger": "/api/client/account/export", "root": "/api/application/users/" + w.users["stranger"].ID + "/export"} {
		if a := read(viewer, path).Avatar; a != nil {
			t.Errorf("without an upload the export for %s has %+v", viewer, a)
		}
	}
	if n := w.dials.Load(); n != before {
		t.Errorf("the export made %d requests to the outside", n-before)
	}
}

// Two people on one server do not learn there that they also meet on another
// one: its lists show only whom the membership of that server shows.
//
// Task: TASK-0548 AC-02
func TestAttackMembershipElsewhere(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, false)
	first := w.server
	other, _ := w.p.CreateServer(w.cookies["root"], w.text("SELECT node_id FROM servers.servers WHERE id = $1", first), w.users["member.two"].ID)
	w.add(other, "member.one")
	w.record("member.two")
	w.server = other
	w.record("member.two")
	w.want("the picture itself", w.do("member.one", http.MethodGet, w.address("member.two"), nil), http.StatusOK, "")
	for path, shown := range map[string]bool{
		"/api/client/servers/" + first + "/subusers": false, "/api/client/servers/" + first + "/activity": false, "/api/client/servers/" + other + "/activity": true,
	} {
		res := w.do("member.one", http.MethodGet, path, nil)
		w.want(path, res, http.StatusOK, "")
		if got := bytes.Contains(res.Body, []byte(w.address("member.two"))); got != shown || !bytes.Contains(res.Body, []byte("member.two")) {
			t.Errorf("%s: the picture of member.two is there: %v, want %v in %s", path, got, shown, res.Body)
		}
	}
}

// The sign-in counts per membership: somebody who is known on one server stays
// unknown on the next one until they sign in again, and so does a subuser who
// was removed and added again. When a sign-in counts is TestLastSignIn of
// package auth.
//
// Task: TASK-0548 AC-02
func TestAttackPictureNeedsASignInSinceTheMembership(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, false)
	node := w.text("SELECT node_id FROM servers.servers WHERE id = $1", w.server)
	first, member := w.server, w.address("member.one")
	second, _ := w.p.CreateServer(w.cookies["root"], node, w.users["owner"].ID)
	check := func(what, viewer string, inFirst, inSecond bool) {
		t.Helper()
		for server, want := range map[string]bool{first: inFirst, second: inSecond} {
			res := w.do(viewer, http.MethodGet, "/api/client/servers/"+server+"/subusers", nil)
			w.want(what, res, http.StatusOK, "")
			if got := bytes.Contains(res.Body, []byte(member)); got != want {
				t.Errorf("%s: %s sees the picture on the first server (%v): %v, want %v", what, viewer, server == first, got, want)
			}
		}
		want := http.StatusNotFound
		if inFirst || inSecond {
			want = http.StatusOK
		}
		if res := w.do(viewer, http.MethodGet, member, nil); res.Status != want {
			t.Errorf("%s: %s gets %d for the picture, want %d", what, viewer, res.Status, want)
		}
	}
	w.add(second, "member.two")
	check("added", "owner", false, false)
	w.signIn("member.one")
	check("signed in", "owner", true, false)
	check("signed in", "member.two", true, false)
	w.p.Clock.Advance(time.Minute)
	w.add(second, "member.one")
	check("added to the second server", "owner", true, false)
	check("added to the second server", "member.two", true, false)
	w.exec("DELETE FROM authz.subusers WHERE server_id = $1 AND user_id = $2", first, w.users["member.one"].ID)
	check("removed from the first server", "owner", false, false)
	w.add(first, "member.one")
	check("added to the first server again", "owner", false, false)
	w.signIn("member.one")
	check("signed in again", "owner", true, true)
	check("signed in again", "member.two", true, true)
	check("signed in again, for themselves", "member.one", true, true)
	w.want("a stranger", w.do("stranger", http.MethodGet, member, nil), http.StatusNotFound, "not_found")
}

// Adding a subuser answers the same for a new and for an existing account,
// also to an admin who sees everybody's picture.
//
// Task: TASK-0548 AC-02
func TestAttackAddedSubuserHasNoPicture(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Gravatar, true)
	w.upload("stranger", icontest.WebP(32, 32))
	for _, viewer := range []string{"owner", "root"} {
		for _, email := range []string{w.users["stranger"].Email, "nobody." + viewer + "@example.test"} {
			res := w.do(viewer, http.MethodPost, "/api/client/servers/"+w.server+"/subusers", map[string]any{"email": email, "permissions": []string{"server.activity.read"}})
			w.want(viewer+" adds "+email, res, http.StatusCreated, "")
			if bytes.Contains(res.Body, []byte("avatar")) {
				t.Errorf("%s adds %s: %s", viewer, email, res.Body)
			}
			var s struct {
				ID string `json:"id"`
			}
			res.JSON(t, &s)
			if viewer == "owner" {
				if got := w.do(viewer, http.MethodGet, "/api/client/servers/"+w.server+"/subusers/"+s.ID, nil); bytes.Contains(got.Body, []byte("avatar")) {
					t.Errorf("the owner reads %s", got.Body)
				}
			}
			w.want("removal", w.do(viewer, http.MethodDelete, "/api/client/servers/"+w.server+"/subusers/"+s.ID, nil), http.StatusNoContent, "")
		}
	}
}

// A session that ended while its picture was decoded changes nothing.
//
// Task: TASK-0548 AC-02
func TestAttackUploadOfAnEndedSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(avatars.Initials, true)
	sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.cookies["owner"]))
	if err != nil {
		t.Fatal(err)
	}
	w.upload("owner", icontest.WebP(32, 32))
	w.exec("DELETE FROM auth.sessions WHERE user_id = $1", w.users["owner"].ID)
	before := w.text("SELECT version FROM profile.avatars WHERE user_id = $1", w.users["owner"].ID)
	if _, err := w.p.App.Avatars.Upload(t.Context(), sess, auth.Client{}, icontest.WebP(32, 32)); !errors.Is(err, auth.ErrUnauthorized) {
		t.Errorf("upload: %v", err)
	}
	if err := w.p.App.Avatars.Delete(t.Context(), sess, auth.Client{}); !errors.Is(err, auth.ErrUnauthorized) {
		t.Errorf("removal: %v", err)
	}
	if after := w.text("SELECT version FROM profile.avatars WHERE user_id = $1", w.users["owner"].ID); after != before {
		t.Error("the picture changed")
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AccountAvatarUpdate) + activitytest.Count(t, w.p.Pool, genactivity.AccountAvatarDelete); n != 1 {
		t.Errorf("%d events", n)
	}
}

// record writes one event of the user on the server.
func (w *world) record(name string) {
	w.t.Helper()
	props, err := genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"}.Build()
	if err != nil {
		w.t.Fatal(err)
	}
	u := w.users[name]
	w.p.Clock.Advance(time.Second)
	if err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		return w.p.App.Recorder.Record(w.t.Context(), tx, genactivity.Event{Name: genactivity.ServerSettingsRename, ServerID: w.server,
			Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: u.ID, IsAdmin: u.Root}, Properties: props})
	}); err != nil {
		w.t.Fatal(err)
	}
}
