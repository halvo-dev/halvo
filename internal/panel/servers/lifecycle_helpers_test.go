package servers_test

import (
	"context"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// lw is the SPEC-0005 lifecycle test world (TASK-0048): an allocation world
// with an owner, its session and helpers for the lifecycle operations.
type lw struct {
	*aw
	owner        paneltest.User
	ownerSession string
}

func newLW(t *testing.T) *lw {
	t.Helper()
	w := &lw{aw: newAW(t, nil)}
	w.owner, w.ownerSession = w.user("owner")
	return w
}

// ownedServer creates a ready, offline server of the owner (test-server
// egg, 512 MiB) and returns its ID.
func (w *lw) ownedServer(extra map[string]any) string {
	w.t.Helper()
	body := map[string]any{"owner_id": w.owner.ID}
	for k, v := range extra {
		body[k] = v
	}
	return w.mustCreateWith(nil, body)
}

// do sends a request with a session.
func (w *lw) do(cookie, method, path string, body any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
}

func (w *lw) adminPath(serverID, suffix string) string {
	return "/api/application/servers/" + serverID + suffix
}

func (w *lw) clientPath(serverID, suffix string) string {
	return "/api/client/servers/" + serverID + suffix
}

// member adds user as a subuser of serverID with the given keys (directly,
// the HTTP add has its own tests) and returns the membership ID.
func (w *lw) member(serverID string, user paneltest.User, perms ...string) string {
	w.t.Helper()
	id := ids.New(ids.Subuser)
	if perms == nil {
		perms = []string{}
	}
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		id, serverID, user.ID, perms)
	return id
}

// grantGeneration reads the server's grant generation and the number of
// revocation log entries of the server (S-03).
func (w *lw) grantGeneration(serverID string) (gg, entries int64) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT grant_generation,
		(SELECT count(*) FROM authz.revocation_log WHERE server_id = $1) FROM servers.servers WHERE id = $1`, serverID).Scan(&gg, &entries); err != nil {
		w.t.Fatal(err)
	}
	return gg, entries
}

func (w *lw) count(sql string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *lw) text(sql string, args ...any) *string {
	w.t.Helper()
	var s *string
	if err := w.p.Pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// commands lists the actions of the server's commands in creation order.
func (w *lw) commands(serverID string) []string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(context.Background(), "SELECT action FROM servers.commands WHERE server_id = $1 ORDER BY created_at, id", serverID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// lastCommand returns the ID of the server's newest command of action.
func (w *lw) lastCommand(serverID, action string) string {
	w.t.Helper()
	id := w.text("SELECT id FROM servers.commands WHERE server_id = $1 AND action = $2 ORDER BY created_at DESC, id DESC LIMIT 1", serverID, action)
	if id == nil {
		w.t.Fatalf("no %s command of %s", action, serverID)
	}
	return *id
}

// wantJSONKeys asserts that a JSON object response has exactly the keys.
func wantJSONKeys(t *testing.T, what string, res paneltest.Response, keys ...string) {
	t.Helper()
	var m map[string]any
	res.JSON(t, &m)
	if len(m) != len(keys) {
		t.Fatalf("%s: keys %v, want %v", what, mapKeys(m), keys)
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Fatalf("%s: key %s missing in %s", what, k, res.Body)
		}
	}
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// noHidden fails if a response body contains a hidden value.
func noHidden(t *testing.T, what string, res paneltest.Response, hidden ...string) {
	t.Helper()
	for _, h := range hidden {
		if strings.Contains(string(res.Body), h) {
			t.Fatalf("%s: hidden value %q in %s", what, h, res.Body)
		}
	}
}

func okStatus(t *testing.T, what string, res paneltest.Response, status int) {
	t.Helper()
	if res.Status != status {
		t.Fatalf("%s: %d %s, want %d", what, res.Status, res.Body, status)
	}
}
