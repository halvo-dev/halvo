package http_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// row reads a database's state, error type, server binding and current
// operation (kind, state, attempt).
type dbRow struct {
	State, ErrorType, Server, Op, OpKind, OpState string
	Attempt, CleanupAttempts                      int
}

func (w *world) row(id string) dbRow {
	w.t.Helper()
	var r dbRow
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT d.state,coalesce(d.error_type,''),coalesce(d.server_id,''),coalesce(o.id,''),coalesce(o.kind,''),coalesce(o.state,''),coalesce(o.attempt,0),d.cleanup_attempts
		FROM databases.databases d LEFT JOIN databases.operations o ON o.id=d.current_operation_id WHERE d.id=$1`, id).Scan(&r.State, &r.ErrorType, &r.Server, &r.Op, &r.OpKind, &r.OpState, &r.Attempt, &r.CleanupAttempts); err != nil {
		w.t.Fatal(err)
	}
	return r
}

// unreachableHost makes every host connection fail before any SQL; calls
// counts the attempts to contact the host.
func (w *world) unreachableHost(calls *atomic.Int32, before func()) {
	w.p.App.Databases.Client.Protection = func(context.Context) (databases.Protection, error) {
		calls.Add(1)
		if before != nil {
			before()
		}
		return databases.Protection{}, errors.New("host unavailable")
	}
}

// SPEC-0007 D77 (review F1, the reviewer's probe): a drop that was never
// attempted when the daemon's success is applied leaves a detached row in
// deleting without an error; only a failed drop attempt makes it an orphan
// with database_cleanup_failed.
func TestUnattemptedDropStaysDeletingUntilAttemptFails(t *testing.T) {
	w := setup(t)
	victim := w.createServer(1)
	d := w.create(w.ownerC, victim, "pending")
	w.settle(d.ID, *d.Operation, "PendingDropPassword123456789abcd")
	w.deleteServer(victim, false)
	w.confirmDeletion(victim)
	r := w.row(d.ID)
	if r.Server != "" || r.State != "deleting" || r.ErrorType != "" || r.OpKind != "delete" || r.OpState != "pending" || r.Attempt != 0 {
		t.Fatalf("after purge with an unattempted drop: %+v", r)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	w.want(w.rootC, http.MethodGet, "/api/application/databases/orphaned", nil, 200, "").JSON(t, &list)
	if len(list.Data) != 1 || list.Data[0].ID != d.ID {
		t.Fatalf("detached database not listed: %+v", list)
	}
	var calls atomic.Int32
	w.unreachableHost(&calls, nil)
	if wait, err := w.p.App.Databases.Advance(context.Background(), r.Op); err != nil || wait <= 0 {
		t.Fatalf("failed drop attempt: %v %v", wait, err)
	}
	r = w.row(d.ID)
	if calls.Load() != 1 || r.State != "orphaned" || r.ErrorType != "urn:halvo:problem:database_cleanup_failed" || r.OpState != "unknown" || r.Attempt != 1 || r.CleanupAttempts != 1 {
		t.Fatalf("after a failed drop attempt (%d host calls): %+v", calls.Load(), r)
	}
}

// SPEC-0007 D77 (review F2): a create that is running when its server is
// deleted is superseded by a drop as soon as it settles, also when it
// settles unknown, and never runs again for the deleted server.
func TestRunningCreateAtDeletionIsSuperseded(t *testing.T) {
	t.Run("settles unknown after the purge", func(t *testing.T) {
		w := setup(t)
		victim := w.createServer(1)
		d := w.create(w.ownerC, victim, "running")
		var calls atomic.Int32
		// The server is deleted and purged while the create runs (between
		// its claim and its host connection), then the host is unreachable.
		w.unreachableHost(&calls, func() {
			if calls.Load() == 1 {
				w.deleteServer(victim, false)
				if n := w.text(`SELECT count(*)::text FROM databases.operations WHERE database_id=$1 AND kind='delete'`, d.ID); n != "0" {
					t.Errorf("a drop was queued beside the running create: %s", n)
				}
				w.confirmDeletion(victim)
				if r := w.row(d.ID); r.Server != "" || r.OpKind != "create" || r.OpState != "running" {
					t.Errorf("purge during the running create: %+v", r)
				}
			}
		})
		if _, err := w.p.App.Databases.Advance(context.Background(), *d.Operation); err != nil {
			t.Fatal(err)
		}
		r := w.row(d.ID)
		if r.OpKind != "delete" || r.OpState != "pending" || r.State != "deleting" || r.ErrorType != "" || r.Server != "" {
			t.Fatalf("after the create settled unknown: %+v", r)
		}
		if n := w.text(`SELECT state FROM databases.operations WHERE id=$1 AND pending_password IS NULL`, *d.Operation); n != "canceled" {
			t.Fatalf("superseded create is %q", n)
		}
		// The create's snoozed job ends without contacting the host again.
		if _, err := w.p.App.Databases.Advance(context.Background(), *d.Operation); err != nil || calls.Load() != 1 {
			t.Fatalf("superseded create ran again: %v, %d host calls", err, calls.Load())
		}
		if n := w.text(`SELECT count(*)::text FROM river_job WHERE kind='databases.operation' AND args->>'operation_id'=$1`, r.Op); n != "1" {
			t.Fatalf("drop has %s outbox jobs", n)
		}
	})
	t.Run("settled unknown before the purge", func(t *testing.T) {
		w := setup(t)
		victim := w.createServer(1)
		d := w.create(w.ownerC, victim, "unknown")
		w.exec(`UPDATE databases.operations SET state='running',attempt=1 WHERE id=$1`, *d.Operation)
		w.deleteServer(victim, false)
		if r := w.row(d.ID); r.OpKind != "create" {
			t.Fatalf("running create replaced at deletion: %+v", r)
		}
		w.exec(`UPDATE databases.operations SET state='unknown',error_type='urn:halvo:problem:database_host_unreachable' WHERE id=$1`, *d.Operation)
		w.confirmDeletion(victim)
		r := w.row(d.ID)
		if r.OpKind != "delete" || r.OpState != "pending" || r.State != "deleting" || r.Server != "" {
			t.Fatalf("after purge: %+v", r)
		}
		if n := w.text(`SELECT state FROM databases.operations WHERE id=$1`, *d.Operation); n != "canceled" {
			t.Fatalf("create is %q", n)
		}
	})
	t.Run("pending create on a detached row", func(t *testing.T) {
		w := setup(t)
		d := w.create(w.ownerC, w.server, "detached")
		w.exec(`UPDATE databases.databases SET server_id=NULL,former_server_id=$2,former_server_name='gone',orphaned_at=now() WHERE id=$1`, d.ID, w.server)
		var calls atomic.Int32
		w.unreachableHost(&calls, nil)
		if wait, err := w.p.App.Databases.Advance(context.Background(), *d.Operation); err != nil || wait != 0 || calls.Load() != 0 {
			t.Fatalf("advance: %v %v, %d host calls", wait, err, calls.Load())
		}
		if r := w.row(d.ID); r.OpKind != "delete" || r.OpState != "pending" || r.State != "deleting" {
			t.Fatalf("detached pending create: %+v", r)
		}
	})
}

// Review F3: a PATCH that keeps losing the revision race answers the
// declared 409 database_host_in_use (never the undeclared conflict) and
// saves nothing.
func TestPatchHostRevisionRaceIsDeclared(t *testing.T) {
	w := setup(t)
	var probes atomic.Int32
	w.p.App.Databases.TestConnection = func(ctx context.Context, _ databases.HostInput, _ databases.Credential) (databases.Fingerprint, error) {
		probes.Add(1)
		// Another save commits between this PATCH's read and its commit.
		if _, err := w.p.Pool.Exec(ctx, `UPDATE databases.hosts SET revision=revision+1 WHERE id=$1`, w.host); err != nil {
			return databases.Fingerprint{}, err
		}
		return databases.Fingerprint{Engine: "mariadb", Version: "10.11.19", GrantEscape: "escaped"}, nil
	}
	w.want(w.rootC, http.MethodPatch, "/api/application/database-hosts/"+w.host, map[string]any{"name": "Racing"}, 409, "database_host_in_use")
	if probes.Load() != 3 || w.text(`SELECT name FROM databases.hosts WHERE id=$1`, w.host) != "Games" {
		t.Fatalf("%d probes, name %q", probes.Load(), w.text(`SELECT name FROM databases.hosts WHERE id=$1`, w.host))
	}
}

// Review F4 (S-01): subusers with one server.databases.* permission each
// reach exactly the client operations of that permission (403 otherwise);
// a non-member gets 404.
func TestSubuserDatabasePermissions(t *testing.T) {
	w := setup(t)
	w.exec(`UPDATE servers.servers SET database_limit=100 WHERE id=$1`, w.server)
	srv := "/api/client/servers/" + w.server + "/databases"
	shared := w.create(w.ownerC, w.server, "shared")
	w.settle(shared.ID, *shared.Operation, "SharedPassword123456789abcdefABCD")
	n := 0
	fresh := func() string {
		w.exec(`DELETE FROM platform.rate_counters`)
		n++
		d := w.create(w.ownerC, w.server, fmt.Sprintf("f%d", n))
		w.settle(d.ID, *d.Operation, "FreshPassword123456789abcdefABCDE")
		return d.ID
	}
	type op struct {
		perm   string
		method string
		path   func() string
		body   any
	}
	ops := map[string]op{
		"list":   {"server.databases.read", http.MethodGet, func() string { return srv }, nil},
		"poll":   {"server.databases.read", http.MethodGet, func() string { return srv + "/" + shared.ID + "/operations/" + *shared.Operation }, nil},
		"create": {"server.databases.create", http.MethodPost, func() string { w.exec(`DELETE FROM platform.rate_counters`); return srv }, map[string]any{"name": "sub"}},
		"rotate": {"server.databases.update", http.MethodPost, func() string { return srv + "/" + fresh() + "/password" }, nil},
		"view":   {"server.databases.view_password", http.MethodGet, func() string { return srv + "/" + shared.ID + "/password" }, nil},
		"delete": {"server.databases.delete", http.MethodDelete, func() string { return srv + "/" + fresh() }, nil},
	}
	perms := []string{"server.databases.read", "server.databases.create", "server.databases.update", "server.databases.delete", "server.databases.view_password"}
	for _, held := range append(perms, "server.console.read") {
		cookie := w.member(w.server, held)
		for name, o := range ops {
			res := w.do(cookie, o.method, o.path(), o.body)
			if o.perm == held {
				if res.Status >= 300 {
					t.Errorf("%s with %s: %d %s", name, held, res.Status, res.Body)
				}
				if name == "create" {
					w.exec(`DELETE FROM databases.databases WHERE schema LIKE '%\_sub'`)
				}
				continue
			}
			if res.Status != 403 || res.Code() != "forbidden" {
				t.Errorf("%s with only %s: %d %s, want 403", name, held, res.Status, res.Body)
			}
		}
	}
	stranger := w.p.Login(w.p.CreateUser("stranger", false))
	for name, o := range ops {
		if res := w.do(stranger, o.method, o.path(), o.body); res.Status != 404 {
			t.Errorf("%s as a non-member: %d %s", name, res.Status, res.Body)
		}
	}
	w.noPasswordsLeaked()
}

// Review F4 (S-11, D18): concurrent client creates at the limit admit
// exactly one (server row lock), the other is database_limit_reached.
func TestConcurrentCreatesAtTheLimit(t *testing.T) {
	w := setup(t)
	w.want(w.rootC, http.MethodPatch, "/api/application/servers/"+w.server+"/feature-limits", map[string]any{"backup_limit": 0, "database_limit": 1}, 200, "")
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	codes := make([]string, 2)
	for i := range 2 {
		wg.Go(func() {
			res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.server + "/databases", Cookie: w.ownerC,
				Body: map[string]any{"name": []string{"one", "two"}[i]}})
			statuses[i], codes[i] = res.Status, res.Code()
		})
	}
	wg.Wait()
	ok, refused := 0, 0
	for i := range 2 {
		switch {
		case statuses[i] == 202:
			ok++
		case statuses[i] == 409 && codes[i] == "database_limit_reached":
			refused++
		}
	}
	if ok != 1 || refused != 1 || w.text(`SELECT count(*)::text FROM databases.databases WHERE server_id=$1`, w.server) != "1" {
		t.Fatalf("concurrent creates: %v %v", statuses, codes)
	}
}
