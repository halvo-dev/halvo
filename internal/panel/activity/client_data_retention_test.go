package activity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0148 FT-P2 (PRIV-NC, §4.8): the daily retention job clears the IP
// and user agent of sessions created before activity.retention_days and
// the last-use IP of API keys last used before it; younger rows keep
// theirs, and a cleared session still authenticates and lists with a null
// IP.
func TestRetentionClearsClientData(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	if _, err := p.Pool.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at) VALUES ('activity.retention_days', '30', now())`); err != nil {
		t.Fatal(err)
	}
	oldUser, newUser := p.CreateUser("olduser", false), p.CreateUser("newuser", false)
	oldCk, newCk := p.SudoLogin(oldUser), p.SudoLogin(newUser)
	now := p.Clock.Now()
	// The old session was created 31 days ago, the new one 29 days ago.
	for user, days := range map[string]int{oldUser.ID: -31, newUser.ID: -29} {
		if _, err := p.Pool.Exec(ctx, `UPDATE auth.sessions SET created_at = $2, ip = '203.0.113.7', user_agent = 'Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0' WHERE user_id = $1`,
			user, now.AddDate(0, 0, days)); err != nil {
			t.Fatal(err)
		}
	}
	key := func(cookie string) string {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: cookie, Body: map[string]any{"description": "ci"}})
		var k struct {
			ID string `json:"id"`
		}
		res.JSON(t, &k)
		if res.Status != http.StatusCreated {
			t.Fatalf("create key: %d %s", res.Status, res.Body)
		}
		return k.ID
	}
	oldKey, newKey := key(oldCk), key(newCk)
	for id, days := range map[string]int{oldKey: -31, newKey: -29} {
		if _, err := p.Pool.Exec(ctx, `UPDATE auth.api_keys SET last_used_at = $2, last_used_ip = '198.51.100.9' WHERE id = $1`, id, now.AddDate(0, 0, days)); err != nil {
			t.Fatal(err)
		}
	}

	if err := p.App.ActivityMaintenance.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}

	session := func(user string) (ip, ua string) {
		if err := p.Pool.QueryRow(ctx, `SELECT ip, user_agent FROM auth.sessions WHERE user_id = $1`, user).Scan(&ip, &ua); err != nil {
			t.Fatal(err)
		}
		return ip, ua
	}
	if ip, ua := session(oldUser.ID); ip != "" || ua != "" {
		t.Fatalf("old session keeps client data: %q %q", ip, ua)
	}
	if ip, ua := session(newUser.ID); ip != "203.0.113.7" || ua == "" {
		t.Fatalf("young session lost client data: %q %q", ip, ua)
	}
	lastIP := func(id string) *string {
		var ip *string
		if err := p.Pool.QueryRow(ctx, `SELECT last_used_ip FROM auth.api_keys WHERE id = $1`, id).Scan(&ip); err != nil {
			t.Fatal(err)
		}
		return ip
	}
	if ip := lastIP(oldKey); ip != nil {
		t.Fatalf("old key keeps its last-use IP %q", *ip)
	}
	if ip := lastIP(newKey); ip == nil || *ip != "198.51.100.9" {
		t.Fatalf("young key lost its last-use IP: %v", ip)
	}

	// The cleared session still works and lists without IP.
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/sessions", Cookie: oldCk})
	var list struct {
		Data []struct {
			IP          *string `json:"ip"`
			DeviceLabel string  `json:"device_label"`
		} `json:"data"`
	}
	if res.Status != http.StatusOK {
		t.Fatalf("sessions: %d %s", res.Status, res.Body)
	}
	if err := json.Unmarshal(res.Body, &list); err != nil || len(list.Data) != 1 || list.Data[0].IP != nil || list.Data[0].DeviceLabel != "Unknown device" {
		t.Fatalf("sessions after retention: %s", res.Body)
	}
	// A second run changes nothing more.
	if err := p.App.ActivityMaintenance.RunRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if ip, _ := session(newUser.ID); ip != "203.0.113.7" {
		t.Fatalf("second run: %q", ip)
	}
}
