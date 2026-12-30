package backups_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// backupOf is a server on the node of the world with a succeeded backup.
type backupOf struct {
	server string
	backup openapi.Backup
}

func (w *world) serverOf(t *testing.T, owner string) backupOf {
	t.Helper()
	v := *w
	v.server, _ = w.p.CreateServer(w.cookie, w.node, owner)
	v.exec(t, `UPDATE servers.servers SET provisioning='ready',install_state='skipped',runtime_state='offline',backup_limit=5 WHERE id=$1`, v.server)
	b := v.createBackup(t, false)
	v.succeedBackup(t, b, v.deliverBackup(t, b), false)
	return backupOf{v.server, b}
}

// startDownload asks for a download with the given credential and returns
// whether it was admitted. The only refusal it accepts is the one of a limit.
func (w *world) startDownload(t *testing.T, of backupOf, credential paneltest.Request) bool {
	t.Helper()
	credential.Method, credential.Path = http.MethodPost, "/api/client/servers/"+of.server+"/backups/"+of.backup.Id+"/download"
	res := w.p.Do(credential)
	switch {
	case res.Status == http.StatusAccepted:
		return true
	case res.Status == http.StatusTooManyRequests && res.Code() == string(apierrors.RateLimited) && res.Header.Get("Retry-After") == "1":
		return false
	}
	t.Fatalf("download: %d %q %s", res.Status, res.Header.Get("Retry-After"), res.Body)
	return false
}

// One user has at most half of the backup downloads of a node, over all the
// servers they can use, their sessions and their API keys. The other half is
// there for everybody else, also on a server that both of them use.
//
// Task: TASK-0750 AC-01 (S-08, S-09, S-11)
func TestBackupDownloadsOfOneUser(t *testing.T) {
	w := opsWorld(t, 5)
	one, other := w.p.CreateUser("one", false), w.p.CreateUser("other", false)
	first, second := w.serverOf(t, one.ID), w.serverOf(t, one.ID)
	shared, own := w.serverOf(t, other.ID), w.serverOf(t, other.ID)
	w.exec(t, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), shared.server, one.ID, []string{"server.backups.read", "server.backups.download"})
	session := func(u paneltest.User) paneltest.Request { return paneltest.Request{Cookie: w.p.Login(u)} }
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: w.p.SudoLogin(one), Body: map[string]any{"description": "downloads"}})
	var key struct{ Key string }
	if res.JSON(t, &key); res.Status != http.StatusCreated {
		t.Fatalf("API key: %d %s", res.Status, res.Body)
	}
	browser, client := session(one), paneltest.Request{Headers: map[string]string{"Authorization": "Bearer " + key.Key}}

	admitted := 0
	for _, try := range []struct {
		of backupOf
		as paneltest.Request
	}{{first, browser}, {shared, client}, {second, session(one)}, {second, client}, {first, browser}} {
		if w.startDownload(t, try.of, try.as) {
			admitted++
		}
	}
	if admitted != 2 {
		t.Errorf("one user has %d of the 4 backup downloads of the node, want 2", admitted)
	}
	for _, of := range []backupOf{shared, own} {
		if !w.startDownload(t, of, session(other)) {
			t.Error("one user keeps another one from the download of a backup")
		}
	}
	if w.startDownload(t, second, paneltest.Request{Cookie: w.cookie}) {
		t.Error("the node has a fifth download")
	}
}

// What takes a place of the user is what takes one of the node: a build for a
// digest and a canceled build do not, a canceled stream does until it ends.
//
// Task: TASK-0750 AC-02 (S-09, S-11)
func TestBackupDownloadsThatCountForAUser(t *testing.T) {
	w := newDigestWorld(t)
	user := w.p.CreateUser("one", false)
	w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='on_download' WHERE id=$1`, w.node)
	digest := w.serverOf(t, user.ID)
	servers := []backupOf{w.serverOf(t, user.ID), w.serverOf(t, user.ID), w.serverOf(t, user.ID), w.serverOf(t, user.ID)}
	w.exec(t, `UPDATE infra.nodes SET backup_archive_digest='after_backup' WHERE id=$1`, w.node)
	w.server = digest.server
	w.started(t, w.succeed(t))

	w.cookie = w.p.Login(user)
	on := func(of backupOf) { w.server, w.backup = of.server, of.backup }
	admitted := func(of backupOf) bool {
		t.Helper()
		return w.startDownload(t, of, paneltest.Request{Cookie: w.cookie})
	}
	cancel := func(id string) {
		t.Helper()
		if res := w.p.Do(paneltest.Request{Method: http.MethodDelete, Path: w.path(id), Cookie: w.cookie}); res.Status != http.StatusNoContent {
			t.Fatalf("cancel: %d %s", res.Status, res.Body)
		}
	}
	on(servers[0])
	build, _ := w.building(t)
	on(servers[1])
	w.building(t) // both beside the build for the digest
	if admitted(servers[2]) {
		t.Fatal("two builds of the user take no place")
	}
	on(servers[0])
	cancel(build)
	on(servers[2])
	stream := w.create(t) // the node still works on the canceled build
	prepare := w.deliver(t, stream)
	w.lease(t, prepare, leaseStarted)
	w.result(t, prepare.CommandId, "")
	w.wantState(t, "stream", stream, "ready", "")
	cancel(stream)
	if admitted(servers[3]) {
		t.Fatal("a canceled stream takes no place")
	}
	w.failed(t, stream, "")
	w.lease(t, prepare, leaseEnded)
	if !admitted(servers[3]) {
		t.Fatal("the place of the stream did not come back")
	}
}

// Downloads of one user that arrive together, each for another server, are
// counted one after the other.
//
// Task: TASK-0750 AC-03 (S-11)
func TestConcurrentBackupDownloadsOfOneUser(t *testing.T) {
	w := opsWorld(t, 5)
	user := w.p.CreateUser("one", false)
	var servers []backupOf
	for range 5 {
		servers = append(servers, w.serverOf(t, user.ID))
	}
	session, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.p.Login(user)))
	if err != nil {
		t.Fatal(err)
	}
	// Whoever holds the node keeps them all from counting, or from adding
	// what they counted for.
	ctx := context.Background()
	hold, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // rolled back below
	if _, err := hold.Exec(ctx, `SELECT 1 FROM infra.nodes WHERE id=$1 FOR UPDATE`, w.node); err != nil {
		t.Fatal(err)
	}
	outcomes := make(chan error, len(servers))
	for _, of := range servers {
		go func() {
			_, err := w.s.CreateDownload(auth.WithSession(ctx, session), authz.Subject{UserID: user.ID}, of.server, of.backup.Id)
			outcomes <- err
		}()
	}
	paneltest.Eventually(t, 10*time.Second, "all downloads wait", func() bool {
		if len(outcomes) > 0 {
			t.Fatalf("a download did not wait: %v", <-outcomes)
		}
		var waiting int
		if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting >= len(servers)
	})
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	admitted := 0
	for range servers {
		switch err := paneltest.Outcome(t, outcomes); {
		case err == nil:
			admitted++
		case problem.CodeOf(err) != apierrors.RateLimited:
			t.Error(err)
		}
	}
	if admitted != 2 {
		t.Errorf("%d of %d downloads were admitted, want 2", admitted, len(servers))
	}
}
