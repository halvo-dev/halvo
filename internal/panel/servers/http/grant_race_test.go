package http_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/ids"
)

// grantRaceWorld is a server with a subuser on the real grant model
// (authz.NewGrants), so token issuance re-checks against stored grants.
type grantRaceWorld struct {
	p                   *paneltest.Panel
	serverID, subuserID string
	ownerCookie         string
	memberCookie        string
}

func newGrantRaceWorld(t *testing.T) *grantRaceWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	owner, member := p.CreateUser("owner", false), p.CreateUser("member", false)
	d := p.EnrollNode("race")
	w := &grantRaceWorld{p: p, ownerCookie: p.Login(owner), memberCookie: p.Login(member), subuserID: ids.New(ids.Subuser)}
	w.serverID, _ = p.CreateServer(admin, d.NodeID, owner.ID)
	ctx := context.Background()
	if _, err := p.Pool.Exec(ctx, "UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", w.serverID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, '{server.files.read,server.files.update,server.console.read,server.console.command}', now(), now())`,
		w.subuserID, w.serverID, member.ID); err != nil {
		t.Fatal(err)
	}
	d.MustHello(t)
	return w
}

// SPEC-0005 S-01/S-03 (cross-review blocker): a permission reduction or a
// subuser removal that commits while a files or console token request is
// paused after its pre-lock checks (hook TokenChecked) is seen by the
// re-check under the server lock: the request's grant cache is not reused,
// so no token is signed with the new grant_generation for revoked rights.
func TestTokenIssuanceAfterConcurrentRevocation(t *testing.T) {
	issue := map[string]func(w *grantRaceWorld) paneltest.Response{
		"files": func(w *grantRaceWorld) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/files-token",
				Cookie: w.memberCookie, Body: map[string]string{"access": "write"}})
		},
		"console": func(w *grantRaceWorld) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.serverID + "/console-token", Cookie: w.memberCookie})
		},
	}
	change := map[string]func(w *grantRaceWorld) paneltest.Response{
		"reduction": func(w *grantRaceWorld) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + w.serverID + "/subusers/" + w.subuserID,
				Cookie: w.ownerCookie, Body: map[string]any{"permissions": []string{}}})
		},
		"removal": func(w *grantRaceWorld) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/servers/" + w.serverID + "/subusers/" + w.subuserID,
				Cookie: w.ownerCookie})
		},
	}
	for in, call := range issue {
		for cn, ch := range change {
			t.Run(in+"/"+cn, func(t *testing.T) {
				w := newGrantRaceWorld(t)
				if res := call(w); res.Status != http.StatusOK {
					t.Fatalf("before the change: %d %s", res.Status, res.Body)
				}
				fn, ready, release := pauseOnce(hook.TokenChecked)
				w.p.App.Servers.Hooks.Set(fn)
				done := make(chan paneltest.Response, 1)
				go func() { done <- call(w) }()
				paneltest.Wait(t, ready)
				if res := ch(w); res.Status >= 300 {
					t.Fatalf("%s: %d %s", cn, res.Status, res.Body)
				}
				close(release)
				res := <-done
				if res.Status == http.StatusOK {
					t.Fatalf("a token was signed after the %s: %s", cn, res.Body)
				}
				if res.Status != http.StatusForbidden && res.Status != http.StatusNotFound {
					t.Fatalf("after the %s: %d %s", cn, res.Status, res.Body)
				}
			})
		}
	}
}
