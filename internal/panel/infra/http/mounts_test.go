package http_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

type mountBody struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	SourcePath    string   `json:"source_path"`
	TargetPath    string   `json:"target_path"`
	ReadOnly      bool     `json:"read_only"`
	UserMountable bool     `json:"user_mountable"`
	NodeIDs       []string `json:"node_ids"`
	EggIDs        []string `json:"egg_ids"`
}

func wantCode(t *testing.T, what string, res paneltest.Response, status int, code string) {
	t.Helper()
	if res.Status != status || (code != "" && res.Code() != code) {
		t.Fatalf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

// SPEC-0011 AC-04, D15, D42 (TASK-0106 AC-1, AC-4): mount CRUD with
// defaults, unique names, node and egg restrictions that must exist,
// paging by name, the update's changed fields and the three admin:mount.*
// events by the request's admin.
// AC: SPEC-0011 AC-04
func TestMountCRUD(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	adminUser := p.CreateUser("admin", true)
	admin := p.Login(adminUser)
	d := p.EnrollNode("mounts")
	egg := p.CreateEgg(adminUser, paneltest.EggDefinition()).ID
	do := func(method, path string, body any) paneltest.Response {
		return p.Do(paneltest.Request{Method: method, Path: "/api/application/mounts" + path, Cookie: admin, Body: body})
	}

	res := do(http.MethodPost, "", map[string]any{"name": "maps", "source_path": "/srv/halvo/mounts/maps", "target_path": "/mnt/maps"})
	wantCode(t, "create", res, http.StatusCreated, "")
	var m mountBody
	res.JSON(t, &m)
	if !ids.Valid(ids.Mount, m.ID) || !m.ReadOnly || m.UserMountable || m.Description != "" || m.NodeIDs == nil || m.EggIDs == nil ||
		len(m.NodeIDs)+len(m.EggIDs) != 0 {
		t.Fatalf("defaults: %s", res.Body)
	}
	mount := activitytest.HasSubject("mount", m.ID)
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMountCreate, mount, activitytest.Actor(genactivity.UserActor, adminUser.ID),
		activitytest.Props(map[string]any{"name": "maps", "read_only": true, "user_mountable": false}))

	wantCode(t, "duplicate name", do(http.MethodPost, "", map[string]any{"name": "maps", "source_path": "/srv/x", "target_path": "/mnt/x"}),
		http.StatusConflict, "conflict")
	wantCode(t, "unknown node", do(http.MethodPost, "", map[string]any{"name": "n", "source_path": "/srv/x", "target_path": "/mnt/x",
		"node_ids": []string{ids.New(ids.Node)}}), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "unknown egg", do(http.MethodPost, "", map[string]any{"name": "n", "source_path": "/srv/x", "target_path": "/mnt/x",
		"egg_ids": []string{ids.New(ids.Egg)}}), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "duplicate node", do(http.MethodPost, "", map[string]any{"name": "n", "source_path": "/srv/x", "target_path": "/mnt/x",
		"node_ids": []string{d.NodeID, d.NodeID}}), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "unknown member", do(http.MethodPost, "", map[string]any{"name": "n", "source_path": "/srv/x", "target_path": "/mnt/x", "exec": true}),
		http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "missing target", do(http.MethodPost, "", map[string]any{"name": "n", "source_path": "/srv/x"}),
		http.StatusUnprocessableEntity, "validation_failed")

	res = do(http.MethodPost, "", map[string]any{"name": "configs", "description": "Shared configs", "source_path": "/srv/halvo/mounts/configs",
		"target_path": "/mnt/configs", "read_only": false, "user_mountable": true, "node_ids": []string{d.NodeID}, "egg_ids": []string{egg}})
	wantCode(t, "create restricted", res, http.StatusCreated, "")
	var c mountBody
	res.JSON(t, &c)
	if c.ReadOnly || !c.UserMountable || len(c.NodeIDs) != 1 || c.NodeIDs[0] != d.NodeID || len(c.EggIDs) != 1 || c.EggIDs[0] != egg {
		t.Fatalf("restricted: %s", res.Body)
	}

	// Sorted by name, paged with the cursor.
	res = do(http.MethodGet, "?limit=1", nil)
	wantCode(t, "list", res, http.StatusOK, "")
	var page struct {
		Data       []mountBody `json:"data"`
		NextCursor *string     `json:"next_cursor"`
	}
	res.JSON(t, &page)
	if len(page.Data) != 1 || page.Data[0].Name != "configs" || page.NextCursor == nil {
		t.Fatalf("first page: %s", res.Body)
	}
	res = do(http.MethodGet, "?limit=1&cursor="+*page.NextCursor, nil)
	res.JSON(t, &page)
	if len(page.Data) != 1 || page.Data[0].Name != "maps" || page.NextCursor != nil {
		t.Fatalf("second page: %s", res.Body)
	}

	// Update: the changed names only; an unchanged update records nothing.
	res = do(http.MethodPatch, "/"+m.ID, map[string]any{"name": "world maps", "read_only": true, "egg_ids": []string{egg}})
	wantCode(t, "update", res, http.StatusOK, "")
	res.JSON(t, &m)
	if m.Name != "world maps" || len(m.EggIDs) != 1 {
		t.Fatalf("updated: %s", res.Body)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMountUpdate, mount, activitytest.Props(map[string]any{"changed": []string{"name", "egg_ids"}}))
	wantCode(t, "same update", do(http.MethodPatch, "/"+m.ID, map[string]any{"name": "world maps"}), http.StatusOK, "")
	if n := len(activitytest.Events(t, p.Pool, genactivity.AdminMountUpdate)); n != 1 {
		t.Fatalf("an unchanged update recorded: %d events", n)
	}
	wantCode(t, "empty update", do(http.MethodPatch, "/"+m.ID, map[string]any{}), http.StatusUnprocessableEntity, "validation_failed")
	wantCode(t, "rename to taken", do(http.MethodPatch, "/"+m.ID, map[string]any{"name": "configs"}), http.StatusConflict, "conflict")
	wantCode(t, "update target", do(http.MethodPatch, "/"+m.ID, map[string]any{"target_path": "/home/container"}),
		http.StatusUnprocessableEntity, "mount_invalid")
	wantCode(t, "get", do(http.MethodGet, "/"+m.ID, nil), http.StatusOK, "")

	// Delete: 204, then 404.
	wantCode(t, "delete", do(http.MethodDelete, "/"+m.ID, nil), http.StatusNoContent, "")
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMountDelete, mount, activitytest.Props(map[string]any{"name": "world maps"}))
	wantCode(t, "get deleted", do(http.MethodGet, "/"+m.ID, nil), http.StatusNotFound, "not_found")
	wantCode(t, "delete deleted", do(http.MethodDelete, "/"+m.ID, nil), http.StatusNotFound, "not_found")
	wantCode(t, "malformed id", do(http.MethodGet, "/mnt_x", nil), http.StatusNotFound, "not_found")

	// A deleted egg keeps the restriction: the mount fits no egg, never
	// every egg (no foreign key to eggs.eggs).
	if err := p.App.Eggs.Delete(context.Background(), paneltest.Subject(adminUser), egg); err != nil {
		t.Fatal(err)
	}
	res = do(http.MethodGet, "/"+c.ID, nil)
	res.JSON(t, &c)
	if len(c.EggIDs) != 1 || c.EggIDs[0] != egg {
		t.Fatalf("restriction after the egg deletion: %s", res.Body)
	}
	// Review F4: a full-object PATCH that keeps the deleted egg's ID is
	// accepted (no widening forced); a new unknown egg is still 422.
	res = do(http.MethodPatch, "/"+c.ID, map[string]any{"name": "configs v2", "egg_ids": []string{egg}, "node_ids": []string{d.NodeID}})
	wantCode(t, "keep deleted egg", res, http.StatusOK, "")
	res.JSON(t, &c)
	if c.Name != "configs v2" || len(c.EggIDs) != 1 || c.EggIDs[0] != egg {
		t.Fatalf("after keeping the deleted egg: %s", res.Body)
	}
	wantCode(t, "add unknown egg", do(http.MethodPatch, "/"+c.ID, map[string]any{"egg_ids": []string{egg, ids.New(ids.Egg)}}),
		http.StatusUnprocessableEntity, "validation_failed")
}

// SPEC-0011 D32, D47(5) (TASK-0106 AC-3): the HTTP rule table: a path that
// breaks a rule is 422 mount_invalid naming the member; source paths are
// stored as given and never resolved (S-12, D16).
func TestMountPathValidation(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	n := 0
	create := func(source, target string) paneltest.Response {
		n++
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: admin,
			Body: map[string]any{"name": fmt.Sprintf("m%d", n), "source_path": source, "target_path": target}})
	}
	for _, target := range []string{"/mnt/a", "/mnt/.cache", "/mnt/café", "/mnt/shared data", "/mnt/" + strings.Repeat("x", 255)} {
		wantCode(t, "target "+target, create("/srv/halvo/mounts/a", target), http.StatusCreated, "")
	}
	for _, target := range []string{"/mnt/", "/home/container", "/home", "/etc", "/proc/a", "//proc", "/etc/passwd", "/", "/tmp/a", "/mnt/../etc",
		"/mnt/./a", "/mnt//a", "/mnt/a/", "mnt/a", "/mnt/a\u0085", "/mnt/a\nb", "/mnt/" + strings.Repeat("é", 128)} {
		res := create("/srv/halvo/mounts/a", target)
		wantCode(t, "target "+target, res, http.StatusUnprocessableEntity, "mount_invalid")
		if !strings.Contains(string(res.Body), `target_path breaks`) {
			t.Fatalf("target %q: no pointer: %s", target, res.Body)
		}
	}
	for _, source := range []string{"relative", "/srv/../etc", "/srv/a/", "/", "/srv/a\x7f"} {
		wantCode(t, "source "+source, create(source, "/mnt/s"), http.StatusUnprocessableEntity, "mount_invalid")
	}
	// The panel stores any well-formed source; the daemon decides (D16, D33).
	res := create("/var/run/docker.sock", "/mnt/sock")
	wantCode(t, "stored source", res, http.StatusCreated, "")
	var m mountBody
	res.JSON(t, &m)
	if m.SourcePath != "/var/run/docker.sock" {
		t.Fatalf("source not stored as given: %s", res.Body)
	}
	// A wrong type stays validation_failed.
	wantCode(t, "number target", p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: admin,
		Body: map[string]any{"name": "t", "source_path": "/srv/a", "target_path": 5}}), http.StatusUnprocessableEntity, "validation_failed")
}

// SPEC-0011 D15 (S-11): at most 256 mounts per instance, also for
// concurrent creates at 255 (review F5): exactly one wins.
func TestMountQuota(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO infra.mounts (id, name, source_path, target_path, created_at)
		SELECT 'mnt_' || lpad(g::text, 26, '0'), 'quota ' || g, '/srv/q', '/mnt/q' || g, now() FROM generate_series(1, 255) g`); err != nil {
		t.Fatal(err)
	}
	body := func(name string) map[string]any {
		return map[string]any{"name": name, "source_path": "/srv/q", "target_path": "/mnt/q"}
	}
	var wg sync.WaitGroup
	res := make([]paneltest.Response, 8)
	for i := range res {
		wg.Go(func() {
			res[i] = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: admin, Body: body(fmt.Sprintf("last %d", i))})
		})
	}
	wg.Wait()
	created, refused := 0, 0
	for _, r := range res {
		switch {
		case r.Status == http.StatusCreated:
			created++
		case r.Status == http.StatusConflict && r.Code() == "conflict":
			refused++
		default:
			t.Fatalf("concurrent create: %d %s", r.Status, r.Body)
		}
	}
	var n int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM infra.mounts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if created != 1 || refused != 7 || n != 256 {
		t.Fatalf("concurrent creates at 255: %d created, %d refused, %d mounts", created, refused, n)
	}
	wantCode(t, "257th", p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/mounts", Cookie: admin, Body: body("over")}),
		http.StatusConflict, "conflict")
}
