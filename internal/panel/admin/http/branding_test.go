package http_test

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	adminhttp "github.com/halvo/halvo/internal/panel/admin/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// SPEC-0010 AC-03, D17, D32, D50 (S-07): the branding routes. A PNG with
// appended script data is stored re-encoded (the payload is gone) and
// served with the fixed Content-Type, nosniff and CSP default-src 'none';
// SVG, oversize and oversized dimensions are 422 branding_invalid; the
// changes record admin:settings.update with app.logo or app.favicon;
// removal is idempotent; the routes need admin.settings.manage.
// AC: SPEC-0010 AC-03
func TestAttackBrandingRoutes(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	put := func(c, asset string, body []byte) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/settings/branding/" + asset, Cookie: c, Body: body,
			Headers: map[string]string{"Content-Type": "application/octet-stream"}})
	}
	payload := []byte("<script>alert('x')</script>")
	before := activitytest.LastID(t, p.Pool)
	res := put(cookie, "logo", append(testPNG(t, 40, 20), payload...))
	var info struct {
		Asset       string `json:"asset"`
		ContentType string `json:"content_type"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
		SizeBytes   int64  `json:"size_bytes"`
	}
	res.JSON(t, &info)
	if res.Status != http.StatusOK || info.Asset != "logo" || info.ContentType != "image/png" || info.Width != 40 || info.Height != 20 || info.SizeBytes <= 0 {
		t.Fatalf("upload: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminSettingsUpdate, activitytest.After(before), activitytest.Prop("changed", []any{"app.logo"}))
	for _, c := range []string{"", cookie} {
		res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/branding/logo.png", Cookie: c})
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "image/png" || res.Header.Get("Content-Security-Policy") != adminhttp.BrandingCSP ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" || bytes.Contains(res.Body, payload) || !bytes.HasPrefix(res.Body, []byte("\x89PNG")) ||
			int64(len(res.Body)) != info.SizeBytes {
			t.Fatalf("serve (cookie %t): %d %v", c != "", res.Status, res.Header)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/branding/favicon.png"}); res.Status != http.StatusNotFound {
		t.Fatalf("unset favicon: %d %s", res.Status, res.Body)
	}
	for name, c := range map[string]struct {
		asset string
		body  []byte
	}{
		"svg":              {"logo", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`)},
		"oversize logo":    {"logo", append(testPNG(t, 4, 4), bytes.Repeat([]byte{0}, 512<<10)...)},
		"oversize favicon": {"favicon", append(testPNG(t, 4, 4), bytes.Repeat([]byte{0}, 64<<10)...)},
		"favicon too big":  {"favicon", testPNG(t, 257, 1)},
		"empty":            {"logo", nil},
	} {
		res := put(cookie, c.asset, c.body)
		if name == "oversize logo" && res.Status == http.StatusRequestEntityTooLarge {
			continue // the route limit (512 KiB) refuses it before the handler
		}
		if res.Status != http.StatusUnprocessableEntity || res.Code() != "branding_invalid" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if res := put(cookie, "banner", testPNG(t, 4, 4)); res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusNotFound {
		t.Fatalf("unknown asset: %d %s", res.Status, res.Body)
	}
	// admin.settings.manage is needed; the public read is not.
	plain := p.Login(p.CreateUser("plain", false))
	if res := put(plain, "favicon", testPNG(t, 4, 4)); res.Status != http.StatusForbidden {
		t.Fatalf("upload without permission: %d %s", res.Status, res.Body)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/settings/branding/logo", Cookie: plain}); res.Status != http.StatusForbidden {
		t.Fatalf("delete without permission: %d %s", res.Status, res.Body)
	}
	before = activitytest.LastID(t, p.Pool)
	for range 2 {
		if res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/application/settings/branding/logo", Cookie: cookie}); res.Status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
	}
	if n := activitytest.Count(t, p.Pool, genactivity.AdminSettingsUpdate, activitytest.After(before)); n != 1 {
		t.Fatalf("%d admin:settings.update events for two removals, want 1 (idempotent)", n)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/branding/logo.png"}); res.Status != http.StatusNotFound || !strings.Contains(res.Header.Get("Content-Type"), "problem") {
		t.Fatalf("removed logo: %d %s", res.Status, res.Body)
	}
}
