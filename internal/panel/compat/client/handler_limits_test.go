package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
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

// small checks the answer to the largest list that is within the bound: it has
// at least size bytes and is made with little memory.
func (w *world) small(t *testing.T, what, path string, size int64) {
	t.Helper()
	status, got, grown := w.HeapOf(paneltest.Request{Method: http.MethodGet, Path: path, Headers: map[string]string{"Authorization": "Bearer " + w.keys["owner"]}})
	t.Logf("%s: %d MiB answered with %d MiB", what, got>>20, grown>>20)
	if status != http.StatusOK || got < size || grown > 64<<20 {
		t.Errorf("%s: %d with %d bytes needed %d MiB", what, status, got, grown>>20)
	}
}

// large stores a schedule in Alpha with ten tasks that have these patterns.
func (w *world) large(patterns string) string {
	w.t.Helper()
	id := ids.New(ids.Schedule)
	w.exec(`INSERT INTO schedules.schedules (id, server_id, name, cron, timezone, active, only_when_online, authority_user_id, created_at, updated_at)
		VALUES ($1, $2, 'Large', '0 0 * * *', 'UTC', true, false, $3, now(), now())`, id, w.servers["Alpha"], w.owner.ID)
	w.exec(`INSERT INTO schedules.tasks (id, schedule_id, sequence, action, payload, offset_seconds, continue_on_failure)
		SELECT 'tsk_' || lpad(((SELECT count(*) FROM schedules.tasks) + n)::text, 26, '0'), $1, n, 'backup', jsonb_build_object('backup', jsonb_build_object('ignored', to_jsonb(`+patterns+`))), 0, false
		FROM generate_series(1, 10) n`, id)
	return id
}

// The largest lists within the bounds need little memory. Not in parallel:
// the heap is the one of all tests that run.
//
// Task: TASK-0733 AC-01 (S-07)
func TestLargestListsNeedLittleMemory(t *testing.T) {
	for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		t.Run(d.String(), func(t *testing.T) {
			w := newWorld(t, d, paneltest.Options{}).withBackups()
			for range 20 {
				w.large(`(SELECT array_agg(repeat('/', 512)) FROM generate_series(1, 200))`)
			}
			w.small(t, "twenty large schedules", w.path("Alpha")+"/schedules", 20*10*200*512)
			w.exec(`DELETE FROM backups.backups`)
			for range 5 {
				w.done("Alpha", "Large")
			}
			w.exec(`UPDATE backups.backups SET ignored = ` + ignored)
			w.small(t, "four backups", w.path("Alpha")+"/backups?per_page=4", 11<<20)
		})
	}
}

// The answers that one key asks for and never reads are in memory twice at
// most, however many they are: a page of backups, one backup after a change of
// its name, and the list of schedules. Not in parallel, as above.
//
// Task: TASK-0733 AC-01 (S-07, S-09)
func TestAttackAnswersThatNobodyReads(t *testing.T) {
	for _, d := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		t.Run(d.String(), func(t *testing.T) {
			w := newWorld(t, d, paneltest.Options{}).withBackups()
			w.exec(`DELETE FROM backups.backups`)
			for range 4 {
				w.done("Alpha", "Large")
				w.large(`(SELECT array_agg(repeat(chr(1), 500)) FROM generate_series(1, 30))`)
			}
			w.exec(`UPDATE backups.backups SET ignored = ` + ignored)
			var one string
			w.must(w.Pool.QueryRow(t.Context(), `SELECT id FROM backups.backups LIMIT 1`).Scan(&one))
			uuid, err := identity.UUID(one)
			w.must(err)
			for what, line := range map[string]string{
				"a page of backups": "GET " + w.path("Alpha") + "/backups?per_page=4",
				"a changed backup":  "POST " + w.path("Alpha") + "/backups/" + uuid + "/lock",
				"schedules":         "GET " + w.path("Alpha") + "/schedules",
			} {
				w.unread(t, what, line)
			}
		})
	}
}

// unread sends the request many times, reads none of the answers and checks
// how much memory they take.
func (w *world) unread(t *testing.T, what, line string) {
	t.Helper()
	heap := func() int64 {
		runtime.GC()
		live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}} // as HeapOf
		metrics.Read(live)
		return int64(live[0].Value.Uint64()) //nolint:gosec // far below the limit of int64
	}
	const n = 30
	host := strings.TrimPrefix(w.URL, "http://")
	before := heap()
	status := make(chan string, n)
	for range n {
		var dialer net.Dialer
		c, err := dialer.DialContext(t.Context(), "tcp", host)
		w.must(err)
		defer func() { _ = c.Close() }()
		w.must(c.(*net.TCPConn).SetReadBuffer(4 << 10)) //nolint:forcetypeassert // dialed as TCP
		_, err = fmt.Fprintf(c, "%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Length: 0\r\n\r\n", line, host, w.keys["owner"])
		w.must(err)
		go func() {
			first := make([]byte, len("HTTP/1.1 200"))
			_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
			_, _ = io.ReadFull(c, first)
			status <- strings.TrimPrefix(string(first), "HTTP/1.1 ")
		}()
	}
	got := map[string]int{}
	for i := range n {
		got[<-status]++
		if i%5 == 4 {
			if held := heap() - before; held > 64<<20 {
				t.Errorf("%s: %d MiB after %d answers", what, held>>20, i+1)
			}
		}
	}
	t.Logf("%s: %v, %d MiB at the end", what, got, (heap()-before)>>20)
	if got["429"] == 0 || got["200"] < 2 || got["200"]+got["429"] != n {
		t.Errorf("%s: %v", what, got)
	}
}

// One page has at most 2 MiB of patterns, and one answer 32 MiB. The list of
// schedules has no pages and no such bound: it is written as it is read.
//
// Task: TASK-0531 AC-01 (S-07)
// Task: TASK-0733 AC-01 (S-07)
func TestAttackListsAreBounded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d, paneltest.Options{}).withBackups()
		path := w.path("Alpha")
		// Four within the native limits, and one from before them that is
		// almost an answer alone.
		for range 4 {
			w.large(`(SELECT array_agg(repeat(chr(1), 500)) FROM generate_series(1, 30))`)
		}
		large := w.large(ignored)
		var list struct {
			Data []struct {
				Attributes struct {
					Relationships struct{ Tasks struct{ Data []struct{} } }
				}
			}
		}
		if res := w.send(t, w.owner, http.MethodGet, path+"/schedules", nil); res.Status != http.StatusOK || len(res.Body) < 32<<20 || json.Unmarshal(res.Body, &list) != nil || len(list.Data) != 5 || len(list.Data[4].Attributes.Relationships.Tasks.Data) != 10 {
			t.Errorf("five large schedules: %d with %d bytes and %d schedules", res.Status, len(res.Body), len(list.Data))
		}
		schedule := path + "/schedules/" + strconv.FormatInt(w.number(identity.Schedule, large).Number, 10)
		if res := w.send(t, w.owner, http.MethodGet, schedule, nil); res.Status != http.StatusOK || len(res.Body) < 29<<20 {
			t.Errorf("the larger schedule: %d with %d bytes", res.Status, len(res.Body))
		}

		// A change that was carried out is no request to send again: its answer
		// is whole, also over the bound, which the limits of its fields keep it from.
		w.exec(`UPDATE schedules.tasks SET payload = jsonb_build_object('backup', jsonb_build_object('ignored', (payload->'backup'->'ignored') || (payload->'backup'->'ignored'))) WHERE sequence < 3 AND schedule_id = $1`, large)
		tooLarge(t, "one schedule over the bound", w.send(t, w.owner, http.MethodGet, schedule, nil))
		if res := w.send(t, w.owner, http.MethodPost, schedule, nightly("Changed", nil)); res.Status != http.StatusOK || len(res.Body) < 32<<20 || !bytes.Contains(res.Body, []byte(`"Changed"`)) {
			t.Errorf("a change of it: %d with %d bytes\n%.2000s", res.Status, len(res.Body), w.Logs.String()[max(0, len(w.Logs.String())-2000):])
		}
		w.exec(`DELETE FROM schedules.schedules`)

		w.exec(`DELETE FROM backups.backups`)
		for range 20 {
			w.done("Alpha", "Large")
		}
		w.exec(`UPDATE backups.backups SET ignored = ` + ignored)
		tooLarge(t, "twenty of the largest backups", w.send(t, w.owner, http.MethodGet, path+"/backups", nil))
		// Their answer would have 24 MiB, so only the bound of the patterns counts.
		tooLarge(t, "eight of them", w.send(t, w.owner, http.MethodGet, path+"/backups?per_page=8", nil))
		if res := w.send(t, w.owner, http.MethodGet, path+"/backups?per_page=4&page=5", nil); res.Status != http.StatusOK || len(res.Body) < 11<<20 || len(res.Body) > 13<<20 || !bytes.Contains(res.Body, []byte(`"count":4`)) {
			t.Errorf("the last four of them: %d with %d bytes", res.Status, len(res.Body))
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
