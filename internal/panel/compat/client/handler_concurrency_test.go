package client_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// call is a request about Alpha.
type call struct {
	method, path string
	body         any
}

// together sends requests of the owner that all have passed their first checks
// before one of them writes: another transaction holds the server until every
// one of them waits for it, in this order.
func (w *world) together(t *testing.T, calls ...call) []paneltest.Response {
	t.Helper()
	w.exec(`DELETE FROM platform.rate_buckets`)
	tx, err := w.Pool.Begin(t.Context())
	w.must(err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	_, err = tx.Exec(t.Context(), `SELECT FROM servers.servers WHERE id = $1 FOR UPDATE`, w.servers["Alpha"])
	w.must(err)
	out := make([]paneltest.Response, len(calls))
	var wg sync.WaitGroup
	path := w.path("Alpha")
	for i, c := range calls {
		wg.Go(func() { out[i] = w.send(t, w.owner, c.method, path+c.path, c.body) })
		paneltest.Eventually(t, 15*time.Second, "the request waits for the server", func() bool {
			return w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == i+1
		})
	}
	w.must(tx.Rollback(t.Context()))
	wg.Wait()
	return out
}

// statuses are those of the answers, sorted.
func statuses(list []paneltest.Response) []int {
	out := []int{}
	for _, r := range list {
		out = append(out, r.Status)
	}
	slices.Sort(out)
	return out
}

func expect(t *testing.T, what string, list []paneltest.Response, want ...int) {
	t.Helper()
	if got := statuses(list); !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
		for _, r := range list {
			t.Logf("%d %s", r.Status, r.Body)
		}
	}
}

// Requests at the same time never both take what only one can have, and none
// of them says that it did something that another one undid unseen.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-03 (S-11)
func TestAttackSubusersAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		invite := call{http.MethodPost, "/users", map[string]any{"email": "New@example.com", "permissions": []string{"file.read"}}}
		expect(t, "the same invitation", w.together(t, invite, invite), http.StatusOK, http.StatusBadRequest)
		if n := w.count(`SELECT count(*) FROM authz.subusers s JOIN auth.users u ON u.id = s.user_id WHERE u.email = 'new@example.com'`); n != 1 {
			t.Errorf("%d memberships", n)
		}

		// The grant that the client cannot see stays, and the set is one of the two.
		w.grant("Alpha", w.member, "server.files.read", "server.webhooks.read")
		path := strings.TrimPrefix(w.membership("Alpha", w.member), w.path("Alpha"))
		set := func(names ...string) call {
			return call{http.MethodPost, path, map[string]any{"permissions": names}}
		}
		expect(t, "two updates", w.together(t, set("control.start"), set("control.stop")), http.StatusOK, http.StatusOK)
		if got := w.granted("Alpha", w.member); !slices.Equal(got, []string{"server.power.start", "server.webhooks.read"}) && !slices.Equal(got, []string{"server.power.stop", "server.webhooks.read"}) {
			t.Errorf("grants: %v", got)
		}

		got := w.together(t, set("control.start"), call{http.MethodDelete, path, nil})
		if got[1].Status != http.StatusNoContent || got[0].Status != http.StatusOK && got[0].Status != http.StatusNotFound || w.count(`SELECT count(*) FROM authz.subusers WHERE user_id = $1`, w.member.ID) != 0 {
			t.Errorf("an update and a removal: %v", statuses(got))
		}

		// One place is left.
		w.exec(`INSERT INTO auth.users (id, username, email, root_admin, created_at) SELECT 'usr_' || lpad(n::text, 26, '0'), 'many' || n, 'many' || n || '@example.com', false, now() FROM generate_series(1, 48) n`)
		w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) SELECT 'sub_' || lpad(n::text, 26, '0'), $1, 'usr_' || lpad(n::text, 26, '0'), '{server.files.read}', now(), now() FROM generate_series(1, 48) n`, w.servers["Alpha"])
		one := func(name string) call {
			return call{http.MethodPost, "/users", map[string]any{"email": name + "@example.com", "permissions": []string{"file.read"}}}
		}
		expect(t, "the last place", w.together(t, one("first"), one("second")), http.StatusOK, http.StatusBadRequest)
		if n := w.count(`SELECT count(*) FROM authz.subusers WHERE server_id = $1`, w.servers["Alpha"]); n != 50 {
			t.Errorf("%d subusers", n)
		}
	})
}

// Task: TASK-0531 AC-01 (S-11)
func TestAttackAllocationsAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		ip := w.get(t, w.owner, w.path("Alpha")+"/network/allocations").list()[0].text("ip")
		w.exec(`UPDATE servers.servers SET allocation_limit = 3 WHERE id = $1`, w.servers["Alpha"])
		w.exec(`UPDATE infra.nodes SET auto_allocation_enabled = true, auto_allocation_port_start = 25600, auto_allocation_port_end = 25609 WHERE id = $1`, w.nodes[0].NodeID)
		_, err := w.App.Servers.CreateNodeAllocations(t.Context(), paneltest.Subject(w.admin), w.nodes[0].NodeID, servers.NodeAllocationInput{IP: ip, Ports: []string{"25600-25609"}}, nil)
		w.must(err)
		add := call{http.MethodPost, "/network/allocations", nil}
		expect(t, "the last address of the limit", w.together(t, add, add), http.StatusOK, http.StatusBadRequest)
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE server_id = $1`, w.servers["Alpha"]); n != 3 {
			t.Errorf("%d addresses", n)
		}

		// An address cannot become the primary one and go away: whichever
		// comes second is refused, and says why.
		primary := func(id string) call {
			return call{http.MethodPost, "/network/allocations/" + id + "/primary", nil}
		}
		remove := func(id string) call {
			return call{http.MethodDelete, "/network/allocations/" + id, nil}
		}
		got := w.together(t, primary("2"), remove("2"))
		if got[0].Status != http.StatusOK || got[1].Status != http.StatusBadRequest {
			t.Errorf("primary: %d %s\nremove: %d %s", got[0].Status, got[0].Body, got[1].Status, got[1].Body)
		}
		got = w.together(t, remove("1"), primary("1"))
		if got[0].Status != http.StatusNoContent || got[1].Status != http.StatusNotFound {
			t.Errorf("remove: %d %s\nprimary: %d %s", got[0].Status, got[0].Body, got[1].Status, got[1].Body)
		}
		if n := w.count(`SELECT count(*) FROM servers.servers s JOIN infra.allocations a ON a.id = s.primary_allocation_id AND a.server_id = s.id WHERE s.id = $1`, w.servers["Alpha"]); n != 1 {
			t.Error("the primary address is none of the server")
		}
	})
}

// Task: TASK-0531 AC-01 (S-11)
func TestAttackTasksAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules", nightly("Nightly", nil)); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		add := func(sequence int) call {
			body := map[string]any{"action": "command", "payload": "x", "time_offset": 0}
			if sequence > 0 {
				body["sequence_id"] = sequence
			}
			return call{http.MethodPost, "/schedules/1/tasks", body}
		}
		order := func() (out []int) {
			t.Helper()
			w.must(w.Pool.QueryRow(t.Context(), `SELECT array_agg(sequence ORDER BY sequence) FROM schedules.tasks`).Scan(&out))
			return out
		}
		expect(t, "two tasks for the end", w.together(t, add(0), add(0)), http.StatusOK, http.StatusOK)
		if got := order(); !slices.Equal(got, []int{1, 2}) {
			t.Errorf("order: %v", got)
		}
		expect(t, "two tasks for one place", w.together(t, add(5), add(5)), http.StatusOK, http.StatusConflict)
		if got := order(); !slices.Equal(got, []int{1, 2, 5}) {
			t.Errorf("order: %v", got)
		}
		for range 6 {
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/schedules/1/tasks", add(0).body); res.Status != http.StatusOK {
				t.Fatalf("%d %s", res.Status, res.Body)
			}
		}
		expect(t, "the last task of the limit", w.together(t, add(0), add(0), add(0)), http.StatusOK, http.StatusBadRequest, http.StatusBadRequest)
		if got := order(); !slices.Equal(got, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
			t.Errorf("order: %v", got)
		}

		// One removes the schedule that the other one adds to.
		got := w.together(t, call{http.MethodPost, "/schedules/1", nightly("Renamed", nil)}, call{http.MethodDelete, "/schedules/1", nil})
		if got[1].Status != http.StatusNoContent || got[0].Status != http.StatusOK && got[0].Status != http.StatusNotFound || w.count(`SELECT count(*) FROM schedules.schedules`)+w.count(`SELECT count(*) FROM schedules.tasks`) != 0 {
			t.Errorf("an update and a removal: %v", statuses(got))
		}
	})
}

// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-04 (S-11)
func TestAttackDatabasesAndBackupsAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		b := w.withBackups()
		w.exec(`UPDATE servers.servers SET database_limit = 1, backup_limit = 1`)
		add := func(name string) call {
			return call{http.MethodPost, "/databases", map[string]string{"database": name, "remote": "%"}}
		}
		// Nothing ends the operation, so the answer to the one that was started
		// is that it goes on.
		got := w.together(t, add("first"), add("second"), add("third"))
		if n := w.count(`SELECT count(*) FROM databases.databases`); n != 1 || w.count(`SELECT count(*) FROM databases.operations`) != 1 {
			t.Errorf("%d databases", n)
		}
		pending := 0
		for _, res := range got {
			if strings.Contains(string(res.Body), "operation_pending") {
				pending++
			} else if res.Status != http.StatusBadRequest || !strings.Contains(string(res.Body), "database_limit_reached") {
				t.Errorf("%d %s", res.Status, res.Body)
			}
		}
		if pending != 1 {
			t.Errorf("%d requests started one", pending)
		}
		w.succeed("password")()
		var id string
		w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM databases.databases`).Scan(&id))
		path := "/databases/" + w.reference(id)
		rotate := call{http.MethodPost, path + "/rotate-password", nil}
		w.together(t, rotate, rotate)
		if n := w.count(`SELECT count(*) FROM databases.operations WHERE kind = 'rotate'`); n != 1 {
			t.Errorf("%d rotations", n)
		}

		backup := call{http.MethodPost, "/backups", map[string]string{"name": "x"}}
		expect(t, "the last backup of the limit", w.together(t, backup, backup), http.StatusOK, http.StatusBadRequest)
		w.exec(`DELETE FROM river_job`)
		w.exec(`DELETE FROM backups.backups`)
		_, uuid := b.done("Alpha", "one")
		lock := call{http.MethodPost, "/backups/" + uuid + "/lock", nil}
		expect(t, "lock and unlock", w.together(t, lock, lock), http.StatusOK, http.StatusOK)
		if w.count(`SELECT count(*) FROM backups.backups WHERE locked`) != 0 {
			t.Error("two changes of the lock leave it locked")
		}
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"])}
		activitytest.AssertOne(t, w.Pool, genactivity.ServerBackupLock, by...)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerBackupUnlock, by...)
		got = w.together(t, lock, call{http.MethodDelete, "/backups/" + uuid, nil})
		gone := w.count(`SELECT count(*) FROM backups.backups WHERE deletion_state IS NOT NULL`) == 1
		if locked := w.count(`SELECT count(*) FROM backups.backups WHERE locked`) == 1; gone == locked || gone != (got[1].Status == http.StatusNoContent) {
			t.Errorf("lock and delete: %d %s and %d %s", got[0].Status, got[0].Body, got[1].Status, got[1].Body)
		}
	})
}

// Two changes of a server keep each other's part, and one of them is whole.
//
// Task: TASK-0531 AC-01
func TestAttackSettingsAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		expect(t, "a variable and the image", w.together(t, call{http.MethodPut, "/startup/variable", map[string]string{"key": "GREETING", "value": "both"}},
			call{http.MethodPut, "/settings/docker-image", map[string]string{"docker_image": "ghcr.io/pterodactyl/yolks:debian"}}), http.StatusOK, http.StatusNoContent)
		startup := string(w.send(t, w.owner, http.MethodGet, w.path("Alpha")+"/startup", nil).Body)
		if image := w.get(t, w.owner, w.path("Alpha")).attributes()["docker_image"]; !strings.Contains(startup, `"server_value":"both"`) || image != "ghcr.io/pterodactyl/yolks:debian" {
			t.Errorf("%v, %s", image, startup)
		}
		name := func(v string) call {
			return call{http.MethodPost, "/settings/rename", map[string]string{"name": v, "description": "of " + v}}
		}
		expect(t, "two names", w.together(t, name("One"), name("Two")), http.StatusNoContent, http.StatusNoContent)
		if w.count(`SELECT count(*) FROM servers.servers WHERE id = $1 AND name IN ('One', 'Two') AND description = 'of ' || name`, w.servers["Alpha"]) != 1 {
			t.Error("the name of one request with the description of the other")
		}
	})
}

// The first requests that name something new give it one number.
//
// Task: TASK-0531 AC-01
func TestNumbersAtTheSameTime(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{})
		w.exec(`DELETE FROM compat.legacy_ids WHERE kind = $1`, string(identity.Allocation))
		path := w.path("Alpha") + "/network/allocations"
		out := make([]string, 8)
		var wg sync.WaitGroup
		for i := range out {
			wg.Go(func() { out[i] = string(w.send(t, w.owner, http.MethodGet, path, nil).Body) })
		}
		wg.Wait()
		if got := slices.Compact(out); len(got) != 1 || !strings.Contains(got[0], `"id":`) {
			t.Errorf("answers: %q", got)
		}
	})
}
