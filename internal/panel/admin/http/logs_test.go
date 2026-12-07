package http_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

type logPage struct {
	Date       string   `json:"date"`
	Lines      []string `json:"lines"`
	NextCursor *string  `json:"next_cursor"`
}

// SPEC-0010 AC-04 (logs): list, page, level filter, cursor, download and
// delete through HTTP; date validation (../ and impossible dates → 422,
// S-12), today refused (409), unknown days 404 logs_not_found, the read
// permission and admin.settings.manage for delete, admin:logs.delete.
// AC: SPEC-0010 AC-04
func TestPanelLogHandlers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	do := func(c, method, path string) paneltest.Response {
		return p.Do(paneltest.Request{Method: method, Path: path, Cookie: c})
	}
	yesterday := p.Clock.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	today := p.Clock.Now().UTC().Format("2006-01-02")
	// A past day with three parts written directly (rotated files).
	for i, name := range []string{"panel-" + yesterday + ".jsonl", "panel-" + yesterday + ".jsonl.1", "panel-" + yesterday + ".jsonl.2"} {
		var b strings.Builder
		for j := range 5 {
			level := []string{"DEBUG", "INFO", "WARN", "ERROR", "INFO"}[j]
			fmt.Fprintf(&b, `{"level":"%s","msg":"part %d line %d"}`+"\n", level, i, j)
		}
		if err := os.WriteFile(filepath.Join(p.LogFiles.Dir(), name), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.Logger.Info("today's record")

	res := do(cookie, http.MethodGet, "/api/application/logs")
	var list struct {
		Data []struct {
			Date      string `json:"date"`
			SizeBytes int64  `json:"size_bytes"`
			Parts     int    `json:"parts"`
		} `json:"data"`
	}
	res.JSON(t, &list)
	if res.Status != http.StatusOK || len(list.Data) != 2 || list.Data[0].Date != today || list.Data[1].Date != yesterday || list.Data[1].Parts != 3 || list.Data[1].SizeBytes == 0 {
		t.Fatalf("list: %d %s", res.Status, res.Body)
	}
	var lines []string
	path := "/api/application/logs/" + yesterday + "?limit=4"
	for range 10 {
		res := do(cookie, http.MethodGet, path)
		var page logPage
		res.JSON(t, &page)
		if res.Status != http.StatusOK || page.Date != yesterday {
			t.Fatalf("page: %d %s", res.Status, res.Body)
		}
		lines = append(lines, page.Lines...)
		if page.NextCursor == nil {
			break
		}
		path = "/api/application/logs/" + yesterday + "?limit=4&cursor=" + *page.NextCursor
	}
	if len(lines) != 15 || !strings.Contains(lines[0], "part 0 line 0") || !strings.Contains(lines[14], "part 2 line 4") {
		t.Fatalf("pages in write order: %v", lines)
	}
	res = do(cookie, http.MethodGet, "/api/application/logs/"+yesterday+"?level=warn")
	var warn logPage
	res.JSON(t, &warn)
	if res.Status != http.StatusOK || len(warn.Lines) != 6 {
		t.Fatalf("level=warn: %d %s", res.Status, res.Body)
	}
	res = do(cookie, http.MethodGet, "/api/application/logs/"+yesterday+"/download")
	if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "application/x-ndjson" ||
		res.Header.Get("Content-Disposition") != `attachment; filename="panel-`+yesterday+`.jsonl"` || strings.Count(string(res.Body), "\n") != 15 {
		t.Fatalf("download: %d %v %q", res.Status, res.Header, res.Body)
	}
	// Validation: S-12, D34, contract 422/404/409.
	for _, bad := range []string{"2026-02-30", "2026-13-01", "26-11-01", "..%2F..%2Fetc", "2026-11-26%2F..", "%2E%2E"} {
		for _, suffix := range []string{"", "/download"} {
			res := do(cookie, http.MethodGet, "/api/application/logs/"+bad+suffix)
			if res.Status != http.StatusUnprocessableEntity && res.Status != http.StatusNotFound {
				t.Errorf("%s%s: %d %s", bad, suffix, res.Status, res.Body)
			}
			if res.Status == http.StatusNotFound && res.Code() == string(apierrors.LogsNotFound) {
				t.Errorf("%s%s reached the log directory", bad, suffix)
			}
		}
	}
	if res := do(cookie, http.MethodGet, "/api/application/logs/2026-02-30"); res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.ValidationFailed) {
		t.Fatalf("impossible date: %d %s", res.Status, res.Body)
	}
	for _, c := range []string{"9_0", "1_999999", "x", "0_-1"} {
		if res := do(cookie, http.MethodGet, "/api/application/logs/"+yesterday+"?cursor="+c); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("cursor %s: %d %s", c, res.Status, res.Body)
		}
	}
	if res := do(cookie, http.MethodGet, "/api/application/logs/2020-01-01"); res.Status != http.StatusNotFound || res.Code() != string(apierrors.LogsNotFound) {
		t.Fatalf("no files: %d %s", res.Status, res.Body)
	}
	if res := do(cookie, http.MethodDelete, "/api/application/logs/"+today); res.Status != http.StatusConflict || res.Code() != string(apierrors.Conflict) {
		t.Fatalf("delete today: %d %s", res.Status, res.Body)
	}
	if res := do(cookie, http.MethodDelete, "/api/application/logs/2020-01-01"); res.Status != http.StatusNotFound || res.Code() != string(apierrors.LogsNotFound) {
		t.Fatalf("delete unknown: %d %s", res.Status, res.Body)
	}
	// Permissions: admin.logs.read reads; delete needs admin.settings.manage.
	reader := p.CreateUser("reader", false)
	rootSubj := authz.Subject{UserID: root.ID, RootAdmin: true}
	role := createRole(t, p, cookie, "log readers", []string{"admin.logs.read"}, nil)
	if _, err := p.App.Roles.AssignRoles(context.Background(), rootSubj, reader.ID, []string{role}); err != nil {
		t.Fatal(err)
	}
	readerCookie := p.Login(reader)
	if res := do(readerCookie, http.MethodGet, "/api/application/logs/"+yesterday); res.Status != http.StatusOK {
		t.Fatalf("reader page: %d", res.Status)
	}
	if res := do(readerCookie, http.MethodDelete, "/api/application/logs/"+yesterday); res.Status != http.StatusForbidden {
		t.Fatalf("reader delete: %d", res.Status)
	}
	if res := do(p.Login(p.CreateUser("nobody", false)), http.MethodGet, "/api/application/logs"); res.Status != http.StatusForbidden {
		t.Fatalf("plain user list: %d", res.Status)
	}
	if res := do(cookie, http.MethodDelete, "/api/application/logs/"+yesterday); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminLogsDelete, activitytest.Actor(genactivity.UserActor, root.ID), activitytest.Props(map[string]any{"date": yesterday}))
	entries, _ := os.ReadDir(p.LogFiles.Dir())
	for _, e := range entries {
		if strings.Contains(e.Name(), yesterday) {
			t.Fatalf("%s survived the delete", e.Name())
		}
	}
	if res := do(cookie, http.MethodGet, "/api/application/logs/"+yesterday); res.Status != http.StatusNotFound {
		t.Fatalf("after delete: %d", res.Status)
	}
}

// SPEC-0010 AC-11, D34, S-13: after the panel logs untyped foreign errors
// that embed a DSN password, an SMTP AUTH echo, an OAuth code, a URL with a
// token query and a secret setting value, neither the raw daily files nor
// the page and download responses contain any of them.
// AC: SPEC-0010 AC-11
func TestLogsContainNoSecrets(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	const (
		leakDSN     = "Pg-ac11-Passw0rd-xyz"
		leakSMTP    = "smtp-ac11-hunter2"
		leakOAuth   = "4/0AX4Xf-ac11-oauth-code"
		leakQuery   = "ac11tok9f8e7d6c5b4a3"
		leakSetting = "0x4AAAAAAAac11turnstileSecretKey"
	)
	// A secret setting value: the store sees it on write and on read.
	base := activity.Origin(context.Background(), authz.Subject{UserID: root.ID, RootAdmin: true})
	if _, err := p.App.Settings.Update(context.Background(), base, map[string]settings.Change{string(gensettings.AuthTurnstileSecretKey): {Value: leakSetting}}); err != nil {
		t.Fatal(err)
	}
	plain := base64.StdEncoding.EncodeToString([]byte("\x00halvo@example.test\x00" + leakSMTP))
	foreign := []error{
		fmt.Errorf("failed to connect to `user=halvo password=%s host=db`: dial tcp: connection refused", leakDSN),
		fmt.Errorf("pgconn: postgres://halvo:%s@db.internal:5432/halvo: timeout", leakDSN),
		fmt.Errorf("smtp: 535 5.7.8 Authentication failed: AUTH PLAIN %s", plain),
		fmt.Errorf("oauth2: exchange failed for https://idp.example/cb?state=abc&code=%s", leakOAuth),
		fmt.Errorf(`Post "https://hooks.example/x?token=%s": EOF`, leakQuery),
		fmt.Errorf("turnstile: siteverify rejected secret %s", leakSetting),
	}
	for _, err := range foreign {
		p.Logger.Error("Foreign library failed", "error", err.Error())
		p.Logger.Warn("Wrapped: "+err.Error(), "cause", err)
	}
	p.Logger.Error("Bare", "err", errors.Join(foreign...))
	secrets := []string{leakDSN, leakSMTP, leakOAuth, leakQuery, leakSetting, plain}
	check := func(where, text string) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("%s contains %q", where, s)
			}
		}
	}
	var raw strings.Builder
	entries, _ := os.ReadDir(p.LogFiles.Dir())
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(p.LogFiles.Dir(), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		raw.Write(b)
	}
	if !strings.Contains(raw.String(), "Foreign library failed") || !strings.Contains(raw.String(), "[redacted]") {
		t.Fatalf("the records are missing: %s", raw.String())
	}
	check("the raw daily files", raw.String())
	today := p.Clock.Now().UTC().Format("2006-01-02")
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/logs/" + today + "?limit=1000", Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatal(res.Status)
	}
	var page logPage
	res.JSON(t, &page)
	for _, l := range page.Lines {
		if !json.Valid([]byte(l)) {
			t.Fatalf("not a JSON record: %s", l)
		}
	}
	check("the page response", string(res.Body))
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/logs/" + today + "/download", Cookie: cookie})
	check("the download response", string(res.Body))
	if res.Status != http.StatusOK || len(res.Body) == 0 {
		t.Fatalf("download: %d", res.Status)
	}
}
