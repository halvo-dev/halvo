package client_test

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// backupWorld is a world whose nodes can store backups.
type backupWorld struct{ *world }

func newBackupWorld(t *testing.T, d compat.Dialect, o paneltest.Options) *backupWorld {
	t.Helper()
	return newWorld(t, d, o).withBackups()
}

// withBackups gives Alpha and Gamma a place for their backups.
func (world *world) withBackups() *backupWorld {
	w := &backupWorld{world}
	t, s := w.t, w.App.Backups
	t.Helper()
	w.must(s.ConfigureThrottle(2, 10*time.Minute))
	_, err := s.SaveTarget(t.Context(), paneltest.Subject(w.admin), "", backups.TargetInput{Name: "local", Kind: openapi.NodeLocal, IsDefault: true})
	w.must(err)
	for _, server := range []string{"Alpha", "Gamma"} {
		w.must(db.InTx(t.Context(), w.Pool, func(tx pgx.Tx) error {
			r, err := s.EnsureRepositoryTx(t.Context(), tx, w.servers[server])
			if err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `UPDATE backups.repositories SET state = 'ready', credential_ready = true WHERE id = $1`, r.ID); err != nil {
				return err
			}
			// It counts as created: the job that creates it would hold it.
			_, err = tx.Exec(t.Context(), `DELETE FROM river_job WHERE args->>'repository_id' = $1`, r.ID)
			return err
		}))
	}
	return w
}

// done is a finished backup of a server.
func (w *backupWorld) done(server, name string) (nativeID, uuid string) {
	w.t.Helper()
	id := ids.New(ids.Backup)
	w.Clock.Advance(time.Second)
	w.exec(`INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, description, created_at)
		SELECT $1, id, $2, $3, 'succeeded', $4, $5, $6 FROM backups.repositories WHERE server_id = $2`,
		id, w.servers[server], name, fmt.Sprintf("%x", sha256.Sum256([]byte(id))), []byte(`{"format":"halvo.server-description/v1"}`), w.Clock.Now())
	uuid, err := identity.UUID(id)
	w.must(err)
	return id, uuid
}

func (w *backupWorld) backups(server string) string { return w.path(server) + "/backups" }

// The backups of a server answer as recorded, one request after the other as
// the recording made them.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-04
func TestBackupsAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newBackupWorld(t, d, paneltest.Options{})
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		one := func(name genactivity.Name) {
			t.Helper()
			activitytest.AssertOne(t, w.Pool, name, by...)
		}
		w.replay(t, "C60/empty", w.owner, nil)
		w.replay(t, "C61/create", w.owner, func(want object) { want.attributes()["uuid"] = uuidForm })
		one(genactivity.ServerBackupStart)

		// The node has finished it, with the sizes of the recording.
		first := w.recorded("C60/list").list()[0]
		uuid := w.get(t, w.owner, w.backups("Alpha")).list()[0].text("uuid")
		w.alsoOwn(first.text("uuid"), uuid)
		finished := w.Clock.Now()
		w.exec(`UPDATE backups.backups SET state = 'succeeded', snapshot_id = $1, total_bytes = $2, archive_sha256 = $3, archive_sha256_at = $4, finished_at = $4`,
			strings.Repeat("a", 64), int64(first["bytes"].(float64)), strings.Repeat("b", 64), finished)
		ours := func(want object) {
			items := []object{}
			if want["data"] != nil {
				items = want.list()
			} else {
				items = append(items, want.attributes())
			}
			for _, item := range items {
				item["checksum"] = "sha256:" + strings.Repeat("b", 64) // upstream: SHA-1
				item["completed_at"] = finished.UTC().Format("2006-01-02T15:04:05-07:00")
			}
		}
		w.replay(t, "C60/list", w.owner, ours)
		w.replay(t, "C62/completed", w.owner, ours)
		if d == compat.Pelican {
			w.replay(t, "C64/rename", w.owner, ours)
			one(genactivity.ServerBackupRename)
		} else if res := w.send(t, w.owner, http.MethodPut, w.backups("Alpha")+"/"+uuid+"/rename", map[string]string{"name": "Renamed"}); res.Status != http.StatusNotFound {
			t.Errorf("Pterodactyl renames a backup: %d %s", res.Status, res.Body)
		}
		w.replay(t, "C65/lock", w.owner, ours)
		one(genactivity.ServerBackupLock)
		w.replay(t, "C67/locked", w.owner, nil)
		w.replay(t, "C65/unlock", w.owner, ours)
		one(genactivity.ServerBackupUnlock)

		if res := w.send(t, w.owner, http.MethodPost, w.backups("Alpha"), map[string]string{"name": "Second"}); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		if d == compat.Pterodactyl {
			w.replay(t, "C61/throttled", w.owner, nil)
		} else {
			refused(t, "throttled", w.send(t, w.owner, http.MethodPost, w.backups("Alpha"), map[string]string{"name": "Too soon"}), http.StatusTooManyRequests, "ThrottleRequestsException", "Too Many Attempts.")
		}
		w.Clock.Advance(11 * time.Minute)
		w.exec(`UPDATE servers.servers SET backup_limit = 1 WHERE id = $1`, w.servers["Alpha"])
		w.replay(t, "C61/limit", w.owner, nil)

		w.replay(t, "C66/restore", w.owner, nil)
		activitytest.AssertOne(t, w.Pool, genactivity.ServerBackupRestore, append(by, activitytest.Props(map[string]any{"truncate": false}))...)
		w.exec(`UPDATE servers.servers SET restore_state = NULL, restore_id = NULL WHERE id = $1`, w.servers["Alpha"])
		w.exec(`UPDATE backups.restores SET state = 'succeeded'`)
		w.replay(t, "C67/delete", w.owner, nil)
		one(genactivity.ServerBackupDelete)
		// Its deletion is still running; for the clients it is gone.
		if got := w.get(t, w.owner, w.backups("Alpha")).list(); len(got) != 1 || got[0]["name"] != "Second" {
			t.Errorf("list: %v", got)
		}
		if res := w.send(t, w.owner, http.MethodGet, w.backups("Alpha")+"/"+uuid, nil); res.Status != http.StatusNotFound {
			t.Errorf("a deleted backup: %d %s", res.Status, res.Body)
		}
	})
}

// What the clients say about a backup arrives natively, and the list is the
// native one in pages.
//
// Task: TASK-0531 AC-01
func TestBackupValues(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newBackupWorld(t, d, paneltest.Options{})
		w.must(w.App.Backups.ConfigureThrottle(100, 10*time.Minute))
		post := func(path string, body any) paneltest.Response { return w.send(t, w.owner, http.MethodPost, path, body) }
		res := post(w.backups("Alpha"), map[string]any{"ignored": "logs/\r\n\n  \n!logs/keep me.txt\n", "is_locked": true})
		if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"ignored_files":["logs/","!logs/keep me.txt"]`) || !strings.Contains(string(res.Body), `"is_locked":true`) || !strings.Contains(string(res.Body), `"name":"Backup at `) {
			t.Errorf("create: %d %s", res.Status, res.Body)
		}
		for name, ignored := range map[string]string{"too long": strings.Repeat("x", 513), "too many": strings.Repeat("a\n", 1001)} {
			if res := post(w.backups("Alpha"), map[string]any{"ignored": ignored}); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"ignored"`) {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
		if d == compat.Pelican {
			if res := post(w.backups("Alpha"), map[string]any{"name": "With", "include_config": true}); res.Status != http.StatusOK {
				t.Errorf("include_config: %d %s", res.Status, res.Body)
			}
		}
		w.exec(`DELETE FROM river_job`)
		w.exec(`DELETE FROM backups.backups`)

		oldest, _ := w.done("Alpha", "one")
		w.done("Alpha", "two")
		failed, _ := w.done("Alpha", "three")
		_, newest := w.done("Alpha", "four")
		w.exec(`UPDATE backups.backups SET state = 'failed', snapshot_id = NULL, error_code = 'backup_failed' WHERE id = $1`, failed)
		w.exec(`UPDATE backups.backups SET content_digest = 'restic-tree:' || repeat('c', 64), scheduled = true WHERE id = $1`, oldest)
		names := func(query string) (out []string, meta map[string]any) {
			t.Helper()
			body := w.get(t, w.owner, w.backups("Alpha")+query)
			for _, b := range body.list() {
				out = append(out, b.text("name"))
			}
			return out, body["meta"].(map[string]any)
		}
		list, meta := names("?per_page=3")
		if !slices.Equal(list, []string{"four", "three", "two"}) || meta["backup_count"] != 3.0 || meta["pagination"].(map[string]any)["total"] != 4.0 {
			t.Errorf("page 1: %v %v", list, meta)
		}
		if list, _ := names("?per_page=3&page=2"); !slices.Equal(list, []string{"one"}) {
			t.Errorf("page 2: %v", list)
		}
		last := w.get(t, w.owner, w.backups("Alpha")).list()[3]
		if last["checksum"] != "restic-tree:"+strings.Repeat("c", 64) || (d == compat.Pelican) != (last["is_scheduled"] == true) {
			t.Errorf("the oldest: %v", last)
		}

		restore := w.backups("Alpha") + "/" + newest + "/restore"
		if res := post(restore, nil); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"truncate"`) {
			t.Errorf("restore without truncate: %d %s", res.Status, res.Body)
		}
		if res := post(restore, map[string]any{"truncate": true}); res.Status != http.StatusNoContent {
			t.Errorf("restore: %d %s", res.Status, res.Body)
		}
		if n := w.count(`SELECT count(*) FROM backups.restores WHERE mode = 'replace'`); n != 1 {
			t.Errorf("%d restores that empty the server", n)
		}
	})
}

// A backup is one of the server in the path, each route needs its own
// permission, and a locked backup needs the one to delete.
//
// Task: TASK-0531 AC-01 (S-01, T-A07)
func TestAttackBackups(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newBackupWorld(t, d, paneltest.Options{})
		own, _ := w.done("Alpha", "own")
		foreign, foreignUUID := w.done("Gamma", "foreign")
		uuid, err := identity.UUID(own)
		w.must(err)
		type request struct {
			method, path string
			body         any
		}
		routes := func(uuid string) map[string]request {
			base := w.backups("Alpha") + "/" + uuid
			out := map[string]request{"read": {http.MethodGet, base, nil}, "download": {http.MethodGet, base + "/download", nil}, "lock": {http.MethodPost, base + "/lock", nil},
				"restore": {http.MethodPost, base + "/restore", map[string]bool{"truncate": true}}, "delete": {http.MethodDelete, base, nil}}
			if d == compat.Pelican {
				out["rename"] = request{http.MethodPut, base + "/rename", map[string]string{"name": "taken"}}
			}
			return out
		}
		state := func() int {
			return w.count(`SELECT count(*) FROM backups.backups WHERE NOT locked AND deletion_state IS NULL AND name IN ('own', 'foreign') AND NOT EXISTS (SELECT FROM backups.restores)`)
		}
		for name, id := range map[string]string{"of a stranger": foreignUUID, "of nobody": "00000000-0000-7000-8000-000000000000", "that is no UUID": "x", "with a native ID": foreign} {
			for route, r := range routes(id) {
				if res := w.send(t, w.owner, r.method, r.path, r.body); res.Status != http.StatusNotFound {
					t.Errorf("%s a backup %s: %d %s", route, name, res.Status, res.Body)
				}
			}
		}
		// Every permission but the one that the route needs.
		needs := map[string]string{"read": "read", "download": "download", "lock": "delete", "rename": "delete", "restore": "restore", "delete": "delete"}
		for route, r := range routes(uuid) {
			var rest []string
			for _, p := range []string{"read", "create", "delete", "download", "restore"} {
				if p != needs[route] {
					rest = append(rest, "server.backups."+p)
				}
			}
			w.grant("Alpha", w.member, rest...)
			refused(t, route, w.send(t, w.member, r.method, r.path, r.body), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		}
		if n := state(); n != 2 {
			t.Errorf("%d backups as before", n)
		}

		w.grant("Alpha", w.member, "server.backups.create")
		refused(t, "a locked backup", w.send(t, w.member, http.MethodPost, w.backups("Alpha"), map[string]any{"is_locked": true}), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		if n := w.count(`SELECT count(*) FROM backups.backups`); n != 2 {
			t.Errorf("%d backups", n)
		}
		// The permission to delete alone is enough for the lock, and the lock
		// holds for its own subject too.
		w.grant("Alpha", w.member, "server.backups.delete")
		lock := routes(uuid)["lock"]
		if res := w.send(t, w.member, lock.method, lock.path, nil); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"is_locked":true`) {
			t.Errorf("lock: %d %s", res.Status, res.Body)
		}
		if res := w.send(t, w.member, http.MethodDelete, w.backups("Alpha")+"/"+uuid, nil); res.Status != http.StatusBadRequest || !strings.Contains(string(res.Body), "BackupLockedException") {
			t.Errorf("delete a locked backup: %d %s", res.Status, res.Body)
		}
	})
}
