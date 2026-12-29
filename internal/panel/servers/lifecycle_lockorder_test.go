package servers_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// lockOrderIterations is the number of concurrent pairs per scenario
// (SPEC-0005 AC-23, regression_lockorder style).
const lockOrderIterations = 200

// concurrently runs a and b at the same time and returns both responses.
func concurrently(a, b func() paneltest.Response) (ra, rb paneltest.Response) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Go(func() { <-start; ra = a() })
	wg.Go(func() { <-start; rb = b() })
	close(start)
	wg.Wait()
	return ra, rb
}

func noDeadlock(t *testing.T, what string, w *lw, rs ...paneltest.Response) {
	t.Helper()
	for _, r := range rs {
		if r.Status >= 500 {
			t.Fatalf("%s: %d %s (deadlock logged: %t)", what, r.Status, r.Body, strings.Contains(w.p.Logs.String(), "deadlock detected"))
		}
	}
}

// SPEC-0005 AC-23 (D37): an admin build and a delete (normal and force) of
// the same server run concurrently 200 times without a deadlock, and every
// outcome is consistent: a build after the delete is 409 server_deleting; a
// forced tombstone never keeps a desired allocation.
// AC: SPEC-0005 AC-23
func TestLockOrderBuildVersusDelete(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("203.0.113.9", "26000-26001")
	free := []string{w.alloc("203.0.113.9", 26000), w.alloc("203.0.113.9", 26001)}
	srv := w.ownedServer(nil)
	for i := range lockOrderIterations {
		force := i%2 == 1
		add := free[i%2]
		gen := w.config(srv)
		build, del := concurrently(
			func() paneltest.Response {
				return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/allocations"),
					map[string]any{"expected_generation": gen, "add_ids": []string{add}, "remove_ids": []string{}, "primary_id": add})
			},
			func() paneltest.Response { return w.del(srv, force) },
		)
		what := fmt.Sprintf("iteration %d force=%v", i, force)
		noDeadlock(t, what, w, build, del)
		if del.Status != http.StatusAccepted {
			t.Fatalf("%s: delete %d %s", what, del.Status, del.Body)
		}
		switch build.Status {
		case http.StatusOK:
		case http.StatusConflict:
			if build.Code() != "server_deleting" {
				t.Fatalf("%s: build %s", what, build.Body)
			}
		default:
			t.Fatalf("%s: build %d %s", what, build.Status, build.Body)
		}
		if force {
			if n := w.count("SELECT count(*) FROM infra.allocations WHERE server_id = $1", srv); n != 0 {
				t.Fatalf("%s: a tombstone keeps %d desired allocations", what, n)
			}
		}
		// Revive: no deletion, no allocation, no open delete.
		w.exec(`UPDATE servers.servers SET deletion_state = NULL, deletion_error_code = NULL, primary_allocation_id = NULL WHERE id = $1`, srv)
		w.exec(`UPDATE infra.allocations SET server_id = NULL, notes = NULL, hold_server_id = NULL, hold_state = NULL, hold_command_id = NULL,
			hold_container_id = NULL, hold_generation = NULL WHERE server_id = $1 OR hold_server_id = $1`, srv)
		w.exec(`UPDATE servers.commands SET status = 'failed', error_code = 'command_expired' WHERE server_id = $1 AND status IN ('pending', 'sent', 'accepted')`, srv)
	}
}

// SPEC-0005 AC-23 (D37): a subuser create for user X and an owner change to
// X run concurrently 200 times without a deadlock; the owner is never left
// as a subuser of their own server.
// AC: SPEC-0005 AC-23
func TestLockOrderSubuserCreateVersusOwnerChange(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	users := []paneltest.User{w.owner, w.p.CreateUser("second", false)}
	for i := range lockOrderIterations {
		target := users[(i+1)%2]
		w.exec("DELETE FROM platform.rate_buckets")
		w.exec("DELETE FROM authz.subusers WHERE server_id = $1", srv)
		create, change := concurrently(
			func() paneltest.Response {
				return w.do(w.admin, http.MethodPost, w.clientPath(srv, "/subusers"),
					map[string]any{"email": target.Email, "permissions": []string{"server.console.read"}})
			},
			func() paneltest.Response {
				return w.do(w.admin, http.MethodPatch, w.adminPath(srv, "/details"), map[string]any{"owner_id": target.ID})
			},
		)
		what := fmt.Sprintf("iteration %d", i)
		noDeadlock(t, what, w, create, change)
		if change.Status != http.StatusOK {
			t.Fatalf("%s: owner change %d %s", what, change.Status, change.Body)
		}
		if create.Status != http.StatusCreated && create.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: create %d %s", what, create.Status, create.Body)
		}
		if n := w.count(`SELECT count(*) FROM authz.subusers u JOIN servers.servers s ON s.id = u.server_id
			WHERE s.id = $1 AND u.user_id = s.owner_id`, srv); n != 0 {
			t.Fatalf("%s: the owner is a subuser of their own server", what)
		}
	}
}
