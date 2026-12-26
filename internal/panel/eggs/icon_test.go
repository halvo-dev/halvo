package eggs_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
)

type iconInfo struct {
	ContentType string    `json:"content_type"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	SizeBytes   int       `json:"size_bytes"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func iconPath(eggID string) string { return "/api/application/eggs/" + eggID + "/icon" }

// setIcon uploads a picture and returns its description.
func (e *env) setIcon(eggID string, body []byte) iconInfo {
	e.t.Helper()
	res := e.do(http.MethodPut, iconPath(eggID), body)
	if res.Status != http.StatusOK {
		e.t.Fatalf("upload: %d %s", res.Status, res.Body)
	}
	var i iconInfo
	res.JSON(e.t, &i)
	return i
}

// iconTime is icon_updated_at in the record of an egg.
func (e *env) iconTime(eggID string) *time.Time {
	e.t.Helper()
	var r struct {
		IconUpdatedAt *time.Time `json:"icon_updated_at"`
	}
	res := e.do(http.MethodGet, "/api/application/eggs/"+eggID, nil)
	res.JSON(e.t, &r)
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"icon_updated_at":`) {
		e.t.Fatalf("egg: %d %s", res.Status, res.Body)
	}
	return r.IconUpdatedAt
}

// Every format becomes a PNG of at most 512 × 512 that keeps its shape, and
// a picture over the 64 KiB of a JSON body passes the router.
//
// Task: TASK-0571
func TestEggIconUpload(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	large := icontest.PNG(t, icontest.Noise(500, 400))
	if len(large) <= 64<<10 || len(large) >= icon.MaxSourceBytes {
		t.Fatalf("the fixture has %d bytes", len(large))
	}
	for name, c := range map[string]struct {
		in   []byte
		w, h int
	}{
		"png":                {icontest.PNG(t, icontest.Solid(600, 900, icontest.Red)), 341, 512},
		"jpeg":               {icontest.JPEG(t, icontest.Solid(100, 60, icontest.Red)), 100, 60},
		"gif":                {icontest.GIF(t, 64, 48, image.Rect(0, 0, 64, 48)), 64, 48},
		"webp":               {icontest.WebP(700, 350), 512, 256},
		"64 KiB up to 1 MiB": {large, 500, 400},
	} {
		i := e.setIcon(egg.ID, c.in)
		res := e.do(http.MethodGet, iconPath(egg.ID), nil)
		img, err := png.Decode(bytes.NewReader(res.Body))
		if err != nil {
			t.Fatalf("%s: stored as no PNG: %v", name, err)
		}
		if i.Width != c.w || i.Height != c.h || img.Bounds().Dx() != c.w || img.Bounds().Dy() != c.h || i.ContentType != "image/png" || i.SizeBytes != len(res.Body) {
			t.Errorf("%s: %+v, picture %v with %d bytes, want %d × %d", name, i, img.Bounds(), len(res.Body), c.w, c.h)
		}
		if at := e.iconTime(egg.ID); at == nil || !at.Equal(i.UpdatedAt) {
			t.Errorf("%s: icon_updated_at %v, uploaded at %v", name, at, i.UpdatedAt)
		}
	}
}

// S-07: a refused upload is 422 icon_invalid and leaves the icon.
//
// Task: TASK-0571
func TestAttackEggIconUploadRefused(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	valid := icontest.PNG(t, icontest.Solid(32, 32, icontest.Red))
	e.setIcon(egg.ID, valid)
	before := string(e.do(http.MethodGet, iconPath(egg.ID), nil).Body)
	last := activitytest.LastID(t, e.p.Pool)
	for name, body := range map[string][]byte{
		"empty": {}, "svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"/>`), "truncated": valid[:50],
		"bomb": icontest.Bomb(100000, 100000), "too small": icontest.PNG(t, icontest.Solid(15, 16, icontest.Red)),
		"too wide": icontest.PNG(t, icontest.Solid(4097, 16, icontest.Red)), "too many pixels": icontest.Bomb(2049, 2048),
		"over 1 MiB": append(bytes.Clone(valid), make([]byte, icon.MaxSourceBytes)...),
	} {
		if res := e.do(http.MethodPut, iconPath(egg.ID), body); res.Status != http.StatusUnprocessableEntity || res.Code() != "icon_invalid" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if after := string(e.do(http.MethodGet, iconPath(egg.ID), nil).Body); after != before {
		t.Error("a refused upload changed the icon")
	}
	activitytest.AssertNotRecorded(t, e.p.Pool, genactivity.AdminEggIconUpdate, activitytest.After(last))
}

// The icon has the headers of an untrusted picture and an ETag; the UI's ?v=
// changes nothing.
//
// Task: TASK-0571
func TestEggIconGet(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	if res := e.do(http.MethodGet, iconPath(egg.ID), nil); res.Status != http.StatusNotFound || res.Code() != "not_found" {
		t.Errorf("without an icon: %d %s", res.Status, res.Body)
	}
	e.setIcon(egg.ID, icontest.PNG(t, icontest.Solid(32, 32, icontest.Red)))
	first := e.do(http.MethodGet, iconPath(egg.ID), nil)
	for name, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'", "Cache-Control": "private, no-cache"} {
		if got := first.Header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	etag := first.Header.Get("ETag")
	if first.Status != http.StatusOK || etag == "" {
		t.Fatalf("%d with ETag %q", first.Status, etag)
	}
	for _, query := range []string{"", "?v=2026-12-26T12:00:00.123456Z", "?v=", "?v=x&v=y"} {
		if res := e.do(http.MethodGet, iconPath(egg.ID)+query, nil); res.Status != http.StatusOK || !bytes.Equal(res.Body, first.Body) {
			t.Errorf("%q: %d", query, res.Status)
		}
		res := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: iconPath(egg.ID) + query, Cookie: e.admin, Headers: map[string]string{"If-None-Match": etag}})
		if res.Status != http.StatusNotModified || len(res.Body) != 0 {
			t.Errorf("%q with the ETag: %d with %d bytes", query, res.Status, len(res.Body))
		}
	}
	e.setIcon(egg.ID, icontest.PNG(t, icontest.Solid(33, 33, icontest.Red)))
	res := e.p.Do(paneltest.Request{Method: http.MethodGet, Path: iconPath(egg.ID), Cookie: e.admin, Headers: map[string]string{"If-None-Match": etag}})
	if res.Status != http.StatusOK || res.Header.Get("ETag") == etag {
		t.Errorf("another icon with the old ETag: %d", res.Status)
	}
}

// Setting and removing an icon record one event each and leave the egg's
// version and updated_at; removing none records nothing.
//
// Task: TASK-0571
func TestEggIconEvents(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	row := func() (s string) {
		if err := e.p.Pool.QueryRow(context.Background(), "SELECT to_jsonb(g)::text FROM eggs.eggs g WHERE id = $1", egg.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := row()
	root, subject := activitytest.Actor(genactivity.UserActor, e.root.ID), activitytest.HasSubject("egg", egg.ID)

	e.setIcon(egg.ID, icontest.PNG(t, icontest.Solid(32, 32, icontest.Red)))
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggIconUpdate, root, subject, activitytest.Props(map[string]any{"source": "upload"}))
	last := activitytest.LastID(t, e.p.Pool)
	res := e.do(http.MethodPost, iconPath(egg.ID)+"/fetch", map[string]any{"url": "https://example.com/icon.png"})
	if res.Status != http.StatusOK {
		t.Fatalf("fetch: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggIconUpdate, activitytest.After(last), root, subject, activitytest.Props(map[string]any{"source": "url"}))
	for range 2 {
		if res := e.do(http.MethodDelete, iconPath(egg.ID), nil); res.Status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
	}
	activitytest.AssertOne(t, e.p.Pool, genactivity.AdminEggIconDelete, root, subject)
	if at := e.iconTime(egg.ID); at != nil {
		t.Errorf("icon_updated_at %v after the delete", at)
	}
	if after := row(); after != before {
		t.Errorf("the icon changed the egg:\n%s\n%s", before, after)
	}
	unknown := "egg_01m82v7m00ee9a1gxjf9j38rc6"
	for _, r := range []paneltest.Request{{Method: http.MethodGet, Path: iconPath(unknown)}, {Method: http.MethodDelete, Path: iconPath(unknown)},
		{Method: http.MethodPut, Path: iconPath(unknown), Body: icontest.WebP(32, 32)},
		{Method: http.MethodPost, Path: iconPath(unknown) + "/fetch", Body: map[string]any{"url": "https://example.com/icon.png"}}} {
		if res := e.do(r.Method, r.Path, r.Body); res.Status != http.StatusNotFound || res.Code() != "not_found" {
			t.Errorf("%s of an unknown egg: %d %s", r.Method, res.Status, res.Body)
		}
	}
}

// A fetch answers like an upload. A refused one says nothing about the
// target, the URL is in no answer, log line or event, and the eleventh in
// ten minutes is 429.
//
// Task: TASK-0571
func TestAttackEggIconFetch(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	fetch := func(url string) paneltest.Response {
		return e.do(http.MethodPost, iconPath(egg.ID)+"/fetch", map[string]any{"url": url})
	}
	const marker = "FETCH-CANARY"
	res := fetch("https://example.com/icon.png?t=" + marker)
	var i iconInfo
	res.JSON(t, &i)
	if res.Status != http.StatusOK || i.Width != 40 || i.Height != 60 || strings.Contains(string(res.Body), marker) {
		t.Fatalf("fetch: %d %s", res.Status, res.Body)
	}
	e.web.Resolve("inside.example", "10.0.0.7")
	for _, url := range []string{"https://127.0.0.1/" + marker, "https://169.254.169.254/" + marker, "https://inside.example/" + marker,
		"https://example.com/to/10.0.0.7?t=" + marker, "https://example.com/missing?t=" + marker} {
		if res := fetch(url); res.Status != http.StatusBadGateway || res.Code() != "icon_fetch_failed" || strings.Contains(string(res.Body), marker) {
			t.Errorf("%s: %d %s", url, res.Status, res.Body)
		}
	}
	if res := fetch("http://example.com/icon.png"); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
		t.Errorf("http: %d %s", res.Status, res.Body)
	}
	for n := 6; n < icon.FetchLimit; n++ { // the malformed URL is no fetch
		if res := fetch("https://example.com/icon.png"); res.Status != http.StatusOK {
			t.Fatalf("fetch %d: %d %s", n+1, res.Status, res.Body)
		}
	}
	if res := fetch("https://example.com/icon.png"); res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
		t.Errorf("over the limit: %d %s", res.Status, res.Body)
	}
	if strings.Contains(e.p.Logs.String(), marker) {
		t.Error("the log holds the URL")
	}
	var events int
	if err := e.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM activity.events x WHERE to_jsonb(x)::text LIKE '%' || $1 || '%'", marker).Scan(&events); err != nil || events != 0 {
		t.Errorf("%d events hold the URL: %v", events, err)
	}
}

// S-01: reading an icon needs admin.eggs.read, changing it
// admin.eggs.manage.
//
// Task: TASK-0571
func TestEggIconPermissions(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	pic := icontest.PNG(t, icontest.Solid(32, 32, icontest.Red))
	delegate := func(name string, keys ...string) string {
		res := e.do(http.MethodPost, "/api/application/roles", map[string]any{"name": name, "permissions": keys})
		var role struct {
			ID string `json:"id"`
		}
		res.JSON(t, &role)
		u := e.p.CreateUser(name, false)
		if _, err := e.p.App.Roles.AssignRoles(context.Background(), paneltest.Subject(e.root), u.ID, []string{role.ID}); err != nil {
			t.Fatal(err)
		}
		return e.p.Login(u)
	}
	for _, c := range []struct {
		name, cookie string
		read, change int
	}{
		{"user", e.p.Login(e.p.CreateUser("user", false)), http.StatusForbidden, http.StatusForbidden},
		{"other role", delegate("nodes", "admin.nodes.read"), http.StatusForbidden, http.StatusForbidden},
		{"egg reader", delegate("reader", "admin.eggs.read"), http.StatusOK, http.StatusForbidden},
		{"egg manager", delegate("manager", "admin.eggs.read", "admin.eggs.manage"), http.StatusOK, http.StatusOK},
		{"no session", "", http.StatusUnauthorized, http.StatusUnauthorized},
	} {
		e.setIcon(egg.ID, pic)
		deleted := c.change
		if deleted == http.StatusOK {
			deleted = http.StatusNoContent
		}
		for _, r := range []struct {
			method, path string
			body         any
			want         int
		}{
			{http.MethodGet, "", nil, c.read},
			{http.MethodPut, "", pic, c.change},
			{http.MethodPost, "/fetch", map[string]any{"url": "https://example.com/icon.png"}, c.change},
			{http.MethodDelete, "", nil, deleted},
		} {
			if res := e.p.Do(paneltest.Request{Method: r.method, Path: iconPath(egg.ID) + r.path, Cookie: c.cookie, Body: r.body}); res.Status != r.want {
				t.Errorf("%s %s%s: %d %s, want %d", c.name, r.method, r.path, res.Status, res.Body, r.want)
			}
		}
	}
}

// The list names the time of each icon, a copy keeps the picture, and
// deleting an egg removes its own only.
//
// Task: TASK-0571
func TestEggIconListDuplicateDelete(t *testing.T) {
	e := newEnv(t)
	egg, plain := e.p.CreateEgg(e.root, format.TestServer()), e.p.CreateEgg(e.root, paneltest.EggDefinition())
	set := e.setIcon(egg.ID, icontest.PNG(t, icontest.Solid(32, 32, icontest.Red)))
	var list struct {
		Data []struct {
			ID            string     `json:"id"`
			IconUpdatedAt *time.Time `json:"icon_updated_at"`
		} `json:"data"`
	}
	res := e.do(http.MethodGet, "/api/application/eggs", nil)
	res.JSON(t, &list)
	seen := 0
	for _, it := range list.Data {
		switch it.ID {
		case egg.ID:
			seen++
			if it.IconUpdatedAt == nil || !it.IconUpdatedAt.Equal(set.UpdatedAt) {
				t.Errorf("the list has icon time %v, want %v", it.IconUpdatedAt, set.UpdatedAt)
			}
		case plain.ID:
			seen++
			if it.IconUpdatedAt != nil {
				t.Errorf("an egg without an icon has the time %v", it.IconUpdatedAt)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("list: %s", res.Body)
	}

	picture := e.do(http.MethodGet, iconPath(egg.ID), nil).Body
	var dup struct {
		ID            string     `json:"id"`
		IconUpdatedAt *time.Time `json:"icon_updated_at"`
	}
	e.do(http.MethodPost, "/api/application/eggs/"+egg.ID+"/duplicate", map[string]any{"name": "Copy"}).JSON(t, &dup)
	if at := e.iconTime(dup.ID); at == nil || dup.IconUpdatedAt == nil || !at.Equal(*dup.IconUpdatedAt) {
		t.Errorf("the copy answers icon time %v, later %v", dup.IconUpdatedAt, at)
	}
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+egg.ID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	if got := e.do(http.MethodGet, iconPath(dup.ID), nil); !bytes.Equal(got.Body, picture) {
		t.Errorf("the copy's icon after the delete of the original: %d", got.Status)
	}
	var left int
	if err := e.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM eggs.egg_icons").Scan(&left); err != nil || left != 1 {
		t.Errorf("%d icons stored, want the copy's: %v", left, err)
	}
}

// ADR-0048 §1: a halvo and a PLCN_v3 file hold the icon as a data URI, a
// PTDL_v2 file cannot and its report says so. An import takes no icon.
//
// Task: TASK-0571
func TestEggIconExportImport(t *testing.T) {
	e := newEnv(t)
	egg := e.p.CreateEgg(e.root, format.TestServer())
	lost := func(query string) bool {
		return strings.Contains(string(e.do(http.MethodGet, "/api/application/eggs/"+egg.ID+"/export/report"+query, nil).Body), `"pointer":"/icon"`)
	}
	if lost("?format=ptdl_v2") {
		t.Error("an egg without an icon loses one")
	}
	e.setIcon(egg.ID, icontest.PNG(t, icontest.Solid(32, 32, icontest.Red)))
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(e.do(http.MethodGet, iconPath(egg.ID), nil).Body)
	for query, member := range map[string]string{"": "icon", "?format=plcn_v3": "image", "?format=ptdl_v2": ""} {
		body := e.export(egg.ID, query).Body
		var file map[string]any
		if err := json.Unmarshal(body, &file); err != nil {
			t.Fatal(err)
		}
		if member != "" && file[member] != uri {
			t.Errorf("%q: %s is %v", query, member, file[member])
		}
		if got := strings.Contains(string(body), "data:image"); got != (member != "") {
			t.Errorf("%q holds an icon: %v", query, got)
		}
		if got := lost(query); got != (member == "") {
			t.Errorf("%q: the report names a lost icon: %v", query, got)
		}
	}

	// The same egg from its own file: an update leaves the icon, and a new egg
	// gets none.
	before, content := e.iconTime(egg.ID), string(e.export(egg.ID, "").Body)
	p := e.previewOf(e.importContent(content))
	if p.Match == nil || p.Match.EggID != egg.ID {
		t.Fatalf("match %+v", p.Match)
	}
	if res := e.confirm(p.ID, map[string]any{"expected_version": p.Match.Version}); res.Status >= 300 {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	if at := e.iconTime(egg.ID); at == nil || !at.Equal(*before) {
		t.Errorf("icon time %v after the import, %v before", at, before)
	}
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+egg.ID, nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	res := e.confirm(e.previewOf(e.importContent(content)).ID, nil)
	var created record
	res.JSON(t, &created)
	if res.Status >= 300 || created.ID == "" {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	if at := e.iconTime(created.ID); at != nil {
		t.Errorf("the imported egg has an icon from %v", at)
	}
}
