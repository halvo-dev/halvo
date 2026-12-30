package client_test

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// ignored is the most patterns that a backup or a task has, each of the
// longest and of characters that take six bytes in JSON.
const ignored = `(SELECT array_agg(repeat(chr(1), 512)) FROM generate_series(1, 1000))`

// tooLarge checks the answer to a list that is over the bound.
func tooLarge(t *testing.T, what string, res paneltest.Response) {
	t.Helper()
	if res.Status != http.StatusBadRequest || !bytes.Contains(res.Body, []byte(`"BadRequestHttpException"`)) {
		t.Errorf("%s: %d with %d bytes, want 400", what, res.Status, len(res.Body))
	}
}

// One answer has at most 32 MiB. The largest schedule and a page of backups
// that is small enough still answer.
//
// Task: TASK-0531 AC-01 (S-07)
func TestAttackListsAreBounded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{}).withBackups()
		alpha := w.servers["Alpha"]
		large := []string{ids.New(ids.Schedule), ids.New(ids.Schedule)}
		for i, id := range large {
			w.exec(`INSERT INTO schedules.schedules (id, server_id, name, cron, timezone, active, only_when_online, authority_user_id, created_at, updated_at)
				VALUES ($1, $2, 'Large', '0 0 * * *', 'UTC', true, false, $3, now(), now())`, id, alpha, w.owner.ID)
			w.exec(`INSERT INTO schedules.tasks (id, schedule_id, sequence, action, payload, offset_seconds, continue_on_failure)
				SELECT 'tsk_' || lpad(($2 * 100 + n)::text, 26, '0'), $1, n, 'backup', jsonb_build_object('backup', jsonb_build_object('ignored', to_jsonb(`+ignored+`))), 0, false
				FROM generate_series(1, 10) n`, id, i)
		}
		path := w.path("Alpha")
		tooLarge(t, "two of the largest schedules", w.send(t, w.owner, http.MethodGet, path+"/schedules", nil))
		if n := w.count(`SELECT count(*) FROM compat.legacy_ids WHERE kind = 'task'`); n != 0 {
			t.Errorf("%d tasks got a number for an answer that nobody gets", n)
		}
		w.exec(`DELETE FROM schedules.schedules WHERE id = $1`, large[1])
		if res := w.send(t, w.owner, http.MethodGet, path+"/schedules", nil); res.Status != http.StatusOK || len(res.Body) < 29<<20 {
			t.Errorf("the largest schedule: %d with %d bytes", res.Status, len(res.Body))
		}

		// A change that was carried out is no request to send again: its answer
		// is whole, also over the bound, which the limits of its fields keep it from.
		w.exec(`UPDATE schedules.tasks SET payload = jsonb_build_object('backup', jsonb_build_object('ignored', (payload->'backup'->'ignored') || (payload->'backup'->'ignored'))) WHERE sequence < 3`)
		schedule := path + "/schedules/" + strconv.FormatInt(w.number(identity.Schedule, large[0]).Number, 10)
		tooLarge(t, "one schedule over the bound", w.send(t, w.owner, http.MethodGet, schedule, nil))
		if res := w.send(t, w.owner, http.MethodPost, schedule, nightly("Changed", nil)); res.Status != http.StatusOK || len(res.Body) < 32<<20 || !bytes.Contains(res.Body, []byte(`"Changed"`)) {
			t.Errorf("a change of it: %d with %d bytes\n%.2000s", res.Status, len(res.Body), w.Logs.String()[max(0, len(w.Logs.String())-2000):])
		}

		w.exec(`DELETE FROM backups.backups`)
		for range 11 {
			w.done("Alpha", "Large")
		}
		w.exec(`UPDATE backups.backups SET ignored = ` + ignored)
		tooLarge(t, "eleven of the largest backups", w.send(t, w.owner, http.MethodGet, path+"/backups", nil))
		if res := w.send(t, w.owner, http.MethodGet, path+"/backups?per_page=10", nil); res.Status != http.StatusOK || len(res.Body) < 29<<20 {
			t.Errorf("ten of the largest backups: %d with %d bytes", res.Status, len(res.Body))
		}
	})
}

// A user waits for 16 operations of databases at the same time. The next
// request changes nothing and does not hold back another user.
//
// Task: TASK-0531 AC-01 (S-08, S-09)
func TestAttackWaitingRequestsOfOneUser(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		w.exec(`UPDATE servers.servers SET database_limit = 100`)
		create := func(u paneltest.User, name string) paneltest.Response {
			w.exec(`DELETE FROM platform.rate_buckets`)
			w.exec(`DELETE FROM platform.rate_counters`)
			return w.send(t, u, http.MethodPost, w.path("Alpha")+"/databases", map[string]string{"database": name, "remote": "%"})
		}
		w.pause = w.succeed("password")
		if res := create(w.owner, "ready"); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		rotate := w.databasePath() + "/rotate-password"
		if res := w.send(t, w.stranger, http.MethodPost, w.path("Gamma")+"/databases", map[string]string{"database": "hidden", "remote": "%"}); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		var hidden string
		w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM databases.databases WHERE server_id = $1`, w.servers["Gamma"]).Scan(&hidden))
		hidden = w.path("Alpha") + "/databases/" + w.reference(hidden) + "/rotate-password"

		// Every request stays in its first pause until they all may go on.
		var waiting atomic.Int32
		goOn := make(chan struct{})
		w.hold = func(ctx context.Context) {
			waiting.Add(1)
			select {
			case <-goOn:
			case <-ctx.Done():
			}
		}
		var wg sync.WaitGroup
		defer wg.Wait()
		letGo := sync.OnceFunc(func() { close(goOn) })
		defer letGo()
		defer time.AfterFunc(20*time.Second, letGo).Stop() // also when no request is refused
		start := func(u paneltest.User, name string, n int32) {
			t.Helper()
			wg.Go(func() {
				if res := create(u, name); res.Status != http.StatusOK {
					t.Errorf("%s: %d %s", name, res.Status, res.Body)
				}
			})
			paneltest.Eventually(t, 15*time.Second, "the request waits", func() bool { return waiting.Load() == n })
		}
		for n := range int32(16) {
			start(w.owner, "of_the_owner_"+string('a'+n), n+1)
		}
		w.only(w.member, "server.databases.read", "server.databases.create")
		databases := w.count(`SELECT count(*) FROM databases.databases`)
		// Without a place, a database of another server still looks missing.
		for what, path := range map[string]string{"hidden": hidden, "missing": w.path("Alpha") + "/databases/999/rotate-password"} {
			if res := w.send(t, w.owner, http.MethodPost, path, nil); res.Status != http.StatusNotFound {
				t.Errorf("a %s database without a place: %d %s", what, res.Status, res.Body)
			}
		}
		var more sync.WaitGroup
		for what, send := range map[string]func() paneltest.Response{
			"a creation":     func() paneltest.Response { return create(w.owner, "more") },
			"a new password": func() paneltest.Response { return w.send(t, w.owner, http.MethodPost, rotate, nil) },
		} {
			more.Go(func() {
				if res := send(); res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
					t.Errorf("%s as the 17th: %d %s", what, res.Status, res.Body)
				}
			})
		}
		more.Wait()
		if n := w.count(`SELECT count(*) FROM databases.databases`); n != databases || w.count(`SELECT count(*) FROM databases.operations WHERE kind = 'rotate'`) != 0 {
			t.Errorf("a refused request changed something: %d databases, want %d", n, databases)
		}
		start(w.member, "of_the_member", 17)
		letGo()
		wg.Wait()
		if res := create(w.owner, "after"); res.Status != http.StatusOK { // every request gave its place back
			t.Errorf("after them: %d %s", res.Status, res.Body)
		}
	})
}
