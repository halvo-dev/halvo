package activity_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0009 D18 (review rv0086 F2, the reviewer's reproducer): a settings
// change through an application key records admin:settings.update with
// actor_kind api_key and the key's ID, not the key's user.
func TestSettingsUpdateKeyActor(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("review-root", true)
	r := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.SudoLogin(root),
		Body: map[string]any{"description": "review", "scopes": []string{"admin.settings.manage"}}})
	if r.Status != http.StatusCreated {
		t.Fatalf("create key: %d %s", r.Status, r.Body)
	}
	var key struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	r.JSON(t, &key)
	r = p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Headers: map[string]string{"Authorization": "Bearer " + key.Key},
		Body: map[string]any{"values": map[string]any{"activity.retention_days": 120}}})
	if r.Status != http.StatusOK {
		t.Fatalf("settings: %d %s", r.Status, r.Body)
	}
	var kind, actor string
	if err := p.Pool.QueryRow(context.Background(), `SELECT actor_kind, actor_id FROM activity.events WHERE event = $1 ORDER BY id DESC LIMIT 1`,
		"admin:settings.update").Scan(&kind, &actor); err != nil {
		t.Fatal(err)
	}
	if kind != "api_key" || actor != key.ID {
		t.Fatalf("actor=%s %s; want api_key %s", kind, actor, key.ID)
	}
}
