package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// world is one panel with a node, a server of owner and a fake database
// host (no MySQL server: the saga's real-engine evidence is the
// halvo_dbhost suite; here the saga's effects are settled through SQL).
type world struct {
	t                     *testing.T
	p                     *paneltest.Panel
	root, owner           paneltest.User
	rootC, ownerC         string
	node                  *paneltest.Daemon
	server, host          string
	probeErr              error
	responses             []paneltest.Response
	passwords             []string
	passwordEndpointCalls int
	members               int
}

func setup(t *testing.T) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	w := &world{t: t, p: p}
	s := p.App.Databases
	s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}}
	s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		if w.probeErr != nil {
			return databases.Fingerprint{}, w.probeErr
		}
		return databases.Fingerprint{Engine: "mariadb", Version: "10.11.19", GrantEscape: "escaped"}, nil
	}
	w.root, w.owner = p.CreateUser("root", true), p.CreateUser("owner", false)
	w.rootC, w.ownerC = p.Login(w.root), p.Login(w.owner)
	w.node = p.EnrollNode("databases")
	w.node.MustHello(t)
	w.server = w.createServer(3)
	var host struct {
		ID string `json:"id"`
	}
	w.want(w.rootC, http.MethodPost, "/api/application/database-hosts", map[string]any{"name": "Games", "host": "127.0.0.1", "port": 3306,
		"admin_user": "root", "admin_password": "HostAdminPassword", "allow_private_network": true}, http.StatusCreated, "").JSON(t, &host)
	w.host = host.ID
	return w
}

func (w *world) do(cookie, method, path string, body any) paneltest.Response {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body})
	if !strings.HasSuffix(path, "/password") || method != http.MethodGet {
		w.responses = append(w.responses, res)
	} else {
		w.passwordEndpointCalls++
	}
	return res
}

func (w *world) want(cookie, method, path string, body any, status int, code string) paneltest.Response {
	w.t.Helper()
	res := w.do(cookie, method, path, body)
	if res.Status != status || (code != "" && res.Code() != code) {
		w.t.Fatalf("%s %s: %d %s, want %d %s", method, path, res.Status, res.Body, status, code)
	}
	return res
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) text(q string, args ...any) string {
	w.t.Helper()
	var s *string
	if err := w.p.Pool.QueryRow(context.Background(), q, args...).Scan(&s); err != nil {
		w.t.Fatal(err)
	}
	if s == nil {
		return ""
	}
	return *s
}

// createServer creates a server of owner with a database limit (D18).
func (w *world) createServer(limit int) string {
	w.t.Helper()
	var srv struct {
		ID            string `json:"id"`
		DatabaseLimit *int   `json:"database_limit"`
	}
	w.want(w.rootC, http.MethodPost, "/api/application/servers", map[string]any{"name": "db", "node_id": w.node.NodeID, "egg": "halvo-test-server",
		"owner_id": w.owner.ID, "database_limit": limit, "limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}, http.StatusCreated, "").JSON(w.t, &srv)
	if srv.DatabaseLimit == nil || *srv.DatabaseLimit != limit {
		w.t.Fatalf("created database_limit %v, want %d", srv.DatabaseLimit, limit)
	}
	return srv.ID
}

type database struct {
	ID        string  `json:"id"`
	State     string  `json:"state"`
	Operation *string `json:"current_operation_id"`
	ErrorType *string `json:"error_type"`
	Schema    string  `json:"schema"`
}

type operation struct {
	ID         string  `json:"id"`
	DatabaseID string  `json:"database_id"`
	Kind       string  `json:"kind"`
	State      string  `json:"state"`
	Phase      string  `json:"phase"`
	ErrorType  *string `json:"error_type"`
	NextAt     *string `json:"next_attempt_at"`
}

func (w *world) create(cookie, server, name string) database {
	w.t.Helper()
	var d database
	w.want(cookie, http.MethodPost, "/api/client/servers/"+server+"/databases", map[string]any{"name": name, "host_id": w.host}, http.StatusAccepted, "").JSON(w.t, &d)
	if d.State != "creating" || d.Operation == nil || !ids.Valid(ids.DatabaseOperation, *d.Operation) {
		w.t.Fatalf("created %+v", d)
	}
	return d
}

// settle records what a successful saga commits (TASK-0099 finish): the
// operation succeeded and the database is ready with the new password.
func (w *world) settle(d, op, password string) {
	w.t.Helper()
	sealed, err := keys.Seal(w.p.App.Databases.Master, "database/"+d, secret.New(password))
	if err != nil {
		w.t.Fatal(err)
	}
	w.exec(`UPDATE databases.operations SET state='succeeded',finished_at=now(),pending_password=NULL WHERE id=$1`, op)
	w.exec(`UPDATE databases.databases SET state='ready',password=$2,error_type=NULL WHERE id=$1`, d, sealed)
	w.passwords = append(w.passwords, password)
}

func (w *world) member(server string, perms ...string) string {
	w.t.Helper()
	w.members++
	u := w.p.CreateUser(fmt.Sprintf("member%d", w.members), false)
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), server, u.ID, perms)
	return w.p.Login(u)
}

// S-13: no response but GET …/password carries a database password, and
// none ever carries the host's admin password.
func (w *world) noPasswordsLeaked() {
	w.t.Helper()
	for _, res := range w.responses {
		body := string(res.Body)
		for _, pw := range append(w.passwords, "HostAdminPassword") {
			if strings.Contains(body, pw) {
				w.t.Fatalf("a response other than getDatabasePassword contains a password: %s", body)
			}
		}
		if strings.Contains(body, `"password"`) || strings.Contains(body, `"admin_password"`) {
			w.t.Fatalf("a response has a password member: %s", body)
		}
	}
}

// SPEC-0007 AC-24 (D20, D40, D53, D54), S-01, S-13: rotate needs update
// only and never answers a password; view needs view_password only and
// only on a ready database; operations are polled on both routes.
// AC: SPEC-0007 AC-24
func TestRotateViewAndOperationPolling(t *testing.T) {
	w := setup(t)
	srv := "/api/client/servers/" + w.server + "/databases"
	d := w.create(w.ownerC, w.server, "main")
	other := w.create(w.ownerC, w.server, "other")
	w.settle(d.ID, *d.Operation, "FirstPassword0123456789abcdefABCD")
	w.settle(other.ID, *other.Operation, "OtherPassword0123456789abcdefABC")

	updater := w.member(w.server, "server.databases.read", "server.databases.update")
	viewer := w.member(w.server, "server.databases.read", "server.databases.view_password")

	// Polling the finished create operation (client and admin route).
	var op operation
	w.want(w.ownerC, http.MethodGet, srv+"/"+d.ID+"/operations/"+*d.Operation, nil, 200, "").JSON(t, &op)
	if op.Kind != "create" || op.State != "succeeded" || op.DatabaseID != d.ID {
		t.Fatalf("create operation %+v", op)
	}
	w.want(w.rootC, http.MethodGet, "/api/application/servers/"+w.server+"/databases/"+d.ID+"/operations/"+*d.Operation, nil, 200, "")
	// Another database's operation and an unknown one are 404 (D54).
	w.want(w.ownerC, http.MethodGet, srv+"/"+d.ID+"/operations/"+*other.Operation, nil, 404, "not_found")
	w.want(w.ownerC, http.MethodGet, srv+"/"+d.ID+"/operations/"+ids.New(ids.DatabaseOperation), nil, 404, "not_found")
	w.want(w.ownerC, http.MethodGet, srv+"/"+d.ID+"/operations/not-an-id", nil, 404, "not_found")

	// View without update; update without view.
	w.want(viewer, http.MethodPost, srv+"/"+d.ID+"/password", nil, 403, "forbidden")
	w.want(updater, http.MethodGet, srv+"/"+d.ID+"/password", nil, 403, "forbidden")
	var pw struct {
		Password string `json:"password"`
	}
	w.want(viewer, http.MethodGet, srv+"/"+d.ID+"/password", nil, 200, "").JSON(t, &pw)
	if pw.Password != "FirstPassword0123456789abcdefABCD" {
		t.Fatalf("view password %q", pw.Password)
	}

	// Rotate: 202 DatabaseOperation, never a password (D40).
	res := w.want(updater, http.MethodPost, srv+"/"+d.ID+"/password", nil, 202, "")
	res.JSON(t, &op)
	if op.Kind != "rotate" || op.State != "pending" || op.Phase != "none" || op.DatabaseID != d.ID {
		t.Fatalf("rotate operation %+v", op)
	}
	var members map[string]json.RawMessage
	res.JSON(t, &members)
	for _, k := range []string{"id", "database_id", "kind", "state", "phase", "attempt", "error_type", "next_attempt_at", "created_at", "finished_at"} {
		if _, ok := members[k]; !ok {
			t.Fatalf("operation lacks %s: %s", k, res.Body)
		}
	}
	if len(members) != 10 {
		t.Fatalf("operation has extra members: %s", res.Body)
	}
	// While rotating: view, a second rotate and delete-of-running are busy.
	w.want(viewer, http.MethodGet, srv+"/"+d.ID+"/password", nil, 409, "database_busy")
	w.want(updater, http.MethodPost, srv+"/"+d.ID+"/password", nil, 409, "database_busy")
	var listed struct {
		Data []database `json:"data"`
	}
	w.want(w.ownerC, http.MethodGet, srv, nil, 200, "").JSON(t, &listed)
	if len(listed.Data) != 2 || listed.Data[0].ID != d.ID || listed.Data[0].State != "rotating" || *listed.Data[0].Operation != op.ID {
		t.Fatalf("list %+v", listed.Data)
	}
	w.want(w.ownerC, http.MethodGet, srv+"/"+d.ID+"/operations/"+op.ID, nil, 200, "")
	w.settle(d.ID, op.ID, "SecondPassword123456789abcdefABCD")
	w.want(viewer, http.MethodGet, srv+"/"+d.ID+"/password", nil, 200, "").JSON(t, &pw)
	if pw.Password != "SecondPassword123456789abcdefABCD" {
		t.Fatalf("rotated password %q", pw.Password)
	}

	// Admin rotate and delete (202 DatabaseOperation).
	w.want(w.rootC, http.MethodPost, "/api/application/servers/"+w.server+"/databases/"+other.ID+"/password", nil, 202, "")
	// A pending rotate is superseded by delete (D53); a second delete is busy.
	w.want(w.ownerC, http.MethodDelete, srv+"/"+other.ID, nil, 202, "").JSON(t, &op)
	if op.Kind != "delete" || op.State != "pending" {
		t.Fatalf("delete operation %+v", op)
	}
	w.want(w.rootC, http.MethodDelete, "/api/application/servers/"+w.server+"/databases/"+other.ID, nil, 409, "database_busy")
	if n := w.text(`SELECT count(*)::text FROM databases.operations WHERE database_id=$1 AND kind='rotate' AND state='canceled' AND pending_password IS NULL`, other.ID); n != "1" {
		t.Fatalf("superseded rotations %s", n)
	}
	// Admin create needs a host; validation pointers.
	w.want(w.rootC, http.MethodPost, "/api/application/servers/"+w.server+"/databases", map[string]any{"name": "x"}, 422, "validation_failed")
	for name, body := range map[string]map[string]any{
		"/name":            {"name": "Bad-Name"},
		"/remote":          {"name": "ok", "remote": "db.example.com"},
		"/max_connections": {"name": "ok", "max_connections": 1001},
		"/host_id":         {"name": "ok", "host_id": "dbh_nope"},
		"/surprise":        {"name": "ok", "surprise": true},
	} {
		res := w.want(w.ownerC, http.MethodPost, srv, body, 422, "validation_failed")
		if !strings.Contains(string(res.Body), `"pointer":"`+name+`"`) {
			t.Fatalf("%s: %s", name, res.Body)
		}
	}
	// The limit of 3 (create request) holds: the third database fits, the
	// fourth is refused.
	w.exec(`DELETE FROM platform.rate_counters`)
	w.create(w.ownerC, w.server, "third")
	w.exec(`DELETE FROM platform.rate_counters`)
	w.want(w.ownerC, http.MethodPost, srv, map[string]any{"name": "fourth"}, 409, "database_limit_reached")
	if w.passwordEndpointCalls == 0 {
		t.Fatal("password endpoint not exercised")
	}
	w.noPasswordsLeaked()
}

// SPEC-0007 D18, AC-12: database_limit through feature limits (absent keeps,
// null and out-of-range values are refused) and in the server views.
// AC: SPEC-0007 AC-12
func TestDatabaseLimitFeatureLimits(t *testing.T) {
	w := setup(t)
	path := "/api/application/servers/" + w.server + "/feature-limits"
	var limits struct {
		Backup   int  `json:"backup_limit"`
		Database *int `json:"database_limit"`
	}
	w.want(w.rootC, http.MethodPatch, path, map[string]any{"backup_limit": 2, "database_limit": 7}, 200, "").JSON(t, &limits)
	if limits.Backup != 2 || limits.Database == nil || *limits.Database != 7 {
		t.Fatalf("limits %+v", limits)
	}
	w.want(w.rootC, http.MethodPatch, path, map[string]any{"backup_limit": 1}, 200, "").JSON(t, &limits)
	if limits.Database == nil || *limits.Database != 7 {
		t.Fatalf("absent database_limit changed it: %+v", limits)
	}
	for _, v := range []any{nil, -1, 101, "5", 1.5} {
		res := w.want(w.rootC, http.MethodPatch, path, map[string]any{"backup_limit": 1, "database_limit": v}, 422, "validation_failed")
		if !strings.Contains(string(res.Body), `"pointer":"/database_limit"`) {
			t.Fatalf("%v: %s", v, res.Body)
		}
	}
	var srv struct {
		DatabaseLimit *int `json:"database_limit"`
	}
	w.want(w.ownerC, http.MethodGet, "/api/client/servers/"+w.server, nil, 200, "").JSON(t, &srv)
	if srv.DatabaseLimit == nil || *srv.DatabaseLimit != 7 {
		t.Fatalf("client server database_limit %v", srv.DatabaseLimit)
	}
	// Zero disables creation.
	w.want(w.rootC, http.MethodPatch, path, map[string]any{"backup_limit": 1, "database_limit": 0}, 200, "")
	w.want(w.ownerC, http.MethodPost, "/api/client/servers/"+w.server+"/databases", map[string]any{"name": "none"}, 409, "database_limit_reached")
	// Without a create field the limit is 0.
	var plain struct {
		ID            string `json:"id"`
		DatabaseLimit *int   `json:"database_limit"`
	}
	w.want(w.rootC, http.MethodPost, "/api/application/servers", map[string]any{"name": "plain", "node_id": w.node.NodeID, "egg": "halvo-test-server",
		"limits": map[string]int{"memory_mib": 128, "cpu_percent": 10, "disk_mib": 256}}, 201, "").JSON(t, &plain)
	if plain.DatabaseLimit == nil || *plain.DatabaseLimit != 0 {
		t.Fatalf("default database_limit %v", plain.DatabaseLimit)
	}
	w.want(w.ownerC, http.MethodPatch, path, map[string]any{"backup_limit": 1, "database_limit": 5}, 403, "forbidden")
}

// SPEC-0007 AC-08/AC-12 (D15, D43, D70) through the HTTP adapter: create,
// read, page, patch semantics, test results and deletion in use.
// AC: SPEC-0007 AC-08
// AC: SPEC-0007 AC-12
func TestDatabaseHostRoutes(t *testing.T) {
	w := setup(t)
	hosts := "/api/application/database-hosts"
	w.want(w.rootC, http.MethodPost, hosts, map[string]any{"name": "x", "host": "127.0.0.1", "port": 3306, "admin_user": "root"}, 422, "validation_failed")
	w.want(w.rootC, http.MethodPost, hosts, map[string]any{"name": "x", "host": "127.0.0.1", "port": 0, "admin_user": "root", "admin_password": "p"}, 422, "validation_failed")
	w.want(w.rootC, http.MethodPost, hosts, map[string]any{"name": "x", "host": "127.0.0.1", "port": 3306, "admin_user": "root", "admin_password": "p", "tls_mode": "preferred"}, 422, "validation_failed")
	w.want(w.ownerC, http.MethodPost, hosts, map[string]any{"name": "x"}, 403, "forbidden")
	var second struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		TLS         string `json:"tls_mode"`
		HasPassword bool   `json:"has_password"`
		Engine      string `json:"engine"`
		Escape      string `json:"grant_escape"`
		Display     string `json:"display_address"`
		Max         *int   `json:"max_databases"`
	}
	w.want(w.rootC, http.MethodPost, hosts, map[string]any{"name": "Second", "host": "127.0.0.2", "port": 3307, "admin_user": "root",
		"admin_password": "HostAdminPassword", "allow_private_network": true, "max_databases": 4, "node_ids": []string{w.node.NodeID}}, 201, "").JSON(t, &second)
	if second.TLS != "verify_identity" || !second.HasPassword || second.Engine != "mariadb" || second.Escape != "escaped" || second.Display != "127.0.0.2" || second.Max == nil || *second.Max != 4 {
		t.Fatalf("created host %+v", second)
	}
	// Paging: limit 1 gives a cursor to the second host.
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Next *string `json:"next_cursor"`
	}
	w.want(w.rootC, http.MethodGet, hosts+"?limit=1", nil, 200, "").JSON(t, &page)
	if len(page.Data) != 1 || page.Next == nil {
		t.Fatalf("page 1 %+v", page)
	}
	first := page.Data[0].ID
	w.want(w.rootC, http.MethodGet, hosts+"?limit=1&cursor="+*page.Next, nil, 200, "").JSON(t, &page)
	if len(page.Data) != 1 || page.Data[0].ID == first || page.Next != nil {
		t.Fatalf("page 2 %+v", page)
	}
	w.want(w.rootC, http.MethodGet, hosts+"?limit=101", nil, 422, "validation_failed")
	w.want(w.rootC, http.MethodGet, hosts+"?cursor=bogus", nil, 422, "validation_failed")

	// PATCH keeps absent fields; null clears max_databases; empty CA refused.
	w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"name": "Renamed"}, 200, "").JSON(t, &second)
	if second.Name != "Renamed" || second.Max == nil || *second.Max != 4 || second.Display != "127.0.0.2" {
		t.Fatalf("patched host %+v", second)
	}
	w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"max_databases": nil}, 200, "").JSON(t, &second)
	if second.Max != nil {
		t.Fatalf("max_databases not cleared: %+v", second)
	}
	w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"ca_pem": ""}, 422, "validation_failed")
	// D70: a new destination needs a newly entered password.
	res := w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"port": 3308}, 422, "validation_failed")
	if !strings.Contains(string(res.Body), `"pointer":"/admin_password"`) {
		t.Fatalf("destination change without password: %s", res.Body)
	}
	w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"port": 3308, "admin_password": "NewHostAdminPassword"}, 200, "")
	w.passwords = append(w.passwords, "NewHostAdminPassword")
	w.want(w.rootC, http.MethodPatch, hosts+"/"+ids.New(ids.DatabaseHost), map[string]any{"name": "ghost"}, 404, "not_found")

	// Test: ok with the fingerprint; a refused probe is ok=false with the URN.
	var result struct {
		OK        bool    `json:"ok"`
		Engine    *string `json:"engine"`
		ErrorType *string `json:"error_type"`
	}
	w.want(w.rootC, http.MethodPost, hosts+"/"+second.ID+"/test", nil, 200, "").JSON(t, &result)
	if !result.OK || result.Engine == nil || *result.Engine != "mariadb" || result.ErrorType != nil {
		t.Fatalf("test %+v", result)
	}
	w.probeErr = problem.New(apierrors.DatabaseHostUnreachable, "unreachable")
	w.want(w.rootC, http.MethodPost, hosts+"/"+second.ID+"/test", nil, 200, "").JSON(t, &result)
	if result.OK || result.ErrorType == nil || *result.ErrorType != "urn:halvo:problem:database_host_unreachable" || result.Engine != nil {
		t.Fatalf("refused test %+v", result)
	}
	w.want(w.rootC, http.MethodPatch, hosts+"/"+second.ID, map[string]any{"name": "Down"}, 422, "database_host_unreachable")
	w.probeErr = nil

	// In use: 409; after the database is gone the host can be deleted.
	d := w.create(w.ownerC, w.server, "pinned")
	w.want(w.rootC, http.MethodDelete, hosts+"/"+w.host, nil, 409, "database_host_in_use")
	w.exec(`DELETE FROM databases.databases WHERE id=$1`, d.ID)
	w.want(w.rootC, http.MethodDelete, hosts+"/"+w.host, nil, 204, "")
	w.want(w.rootC, http.MethodGet, hosts+"/"+w.host, nil, 404, "not_found")
	w.want(w.rootC, http.MethodDelete, hosts+"/"+second.ID, nil, 204, "")
	w.noPasswordsLeaked()
}

// deleteServer deletes a server through the admin API and applies the
// daemon's success (the NodeLink result), as SPEC-0005 D32 does.
func (w *world) deleteServer(server string, force bool) {
	w.t.Helper()
	q := "?force=false"
	if force {
		q = "?force=true"
	}
	w.want(w.rootC, http.MethodDelete, "/api/application/servers/"+server+q, nil, 202, "")
}

func (w *world) confirmDeletion(server string) {
	w.t.Helper()
	cmd := w.text(`SELECT id FROM servers.commands WHERE server_id=$1 AND action='delete' ORDER BY created_at DESC, id DESC LIMIT 1`, server)
	w.p.App.Servers.SetSender(discard{})
	if _, err := w.p.App.Servers.Deliver(context.Background(), cmd); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.p.App.NodeLink.Process(context.Background(), w.node.NodeID, int64(w.node.Epoch), paneltest.Result(cmd, "")); err != nil { //nolint:gosec // epoch ≥ 1
		w.t.Fatal(err)
	}
	if n := w.text(`SELECT count(*)::text FROM servers.servers WHERE id=$1`, server); n != "0" {
		w.t.Fatalf("server %s still exists after the daemon's success", server)
	}
}

type discard struct{}

func (discard) Send(context.Context, string, *daemonv1.Command) error { return nil }

// SPEC-0007 AC-11/AC-24 (D23, D54, D55): server deletion queues the drops;
// a verified drop leaves nothing, an unverified one becomes an orphan with
// database_cleanup_failed and the deletion completes; orphans are listed,
// retried and forgotten (schema and user stay on the host) with
// admin.database_hosts.manage; the sweep adopts a detached database
// without a cleanup.
// AC: SPEC-0007 AC-11
// AC: SPEC-0007 AC-24
func TestServerDeletionAndOrphans(t *testing.T) {
	w := setup(t)
	victim := w.createServer(3)
	dropped := w.create(w.ownerC, victim, "dropped")
	w.settle(dropped.ID, *dropped.Operation, "DroppedPassword123456789abcdefAB")
	w.exec(`DELETE FROM platform.rate_counters`)
	unreachable := w.create(w.ownerC, victim, "unreachable") // still creating: its create is superseded

	w.deleteServer(victim, false)
	ops := map[string]string{}
	for _, d := range []database{dropped, unreachable} {
		var o operation
		var state string
		if err := w.p.Pool.QueryRow(context.Background(), `SELECT d.state,o.id,o.kind,o.state FROM databases.databases d JOIN databases.operations o ON o.id=d.current_operation_id WHERE d.id=$1`, d.ID).Scan(&state, &o.ID, &o.Kind, &o.State); err != nil {
			t.Fatal(err)
		}
		if state != "deleting" || o.Kind != "delete" || o.State != "pending" {
			t.Fatalf("%s after the server delete: %s %+v", d.ID, state, o)
		}
		if n := w.text(`SELECT count(*)::text FROM river_job WHERE kind='databases.operation' AND args->>'operation_id'=$1`, o.ID); n != "1" {
			t.Fatalf("delete of %s has %s outbox jobs", d.ID, n)
		}
		ops[d.ID] = o.ID
	}
	if n := w.text(`SELECT count(*)::text FROM databases.operations WHERE id=$1 AND state='canceled'`, *unreachable.Operation); n != "1" {
		t.Fatal("the pending create was not superseded by the server delete")
	}
	// A repeated delete queues no second drop.
	w.deleteServer(victim, false)
	if n := w.text(`SELECT count(*)::text FROM databases.operations WHERE server_id=$1 AND kind='delete'`, victim); n != "2" {
		t.Fatalf("delete operations after a repeat: %s", n)
	}
	// The saga verified one drop (row removed); the other host is unreachable.
	w.exec(`UPDATE databases.operations SET state='succeeded',finished_at=now() WHERE id=$1`, ops[dropped.ID])
	w.exec(`DELETE FROM databases.databases WHERE id=$1`, dropped.ID)
	w.exec(`UPDATE databases.operations SET state='unknown',attempt=1,error_type='urn:halvo:problem:database_host_unreachable',next_attempt_at=now()+interval '1 minute' WHERE id=$1`, ops[unreachable.ID])
	credential := w.text(`SELECT host_credential_version::text FROM databases.databases WHERE id=$1`, unreachable.ID)
	w.confirmDeletion(victim)

	var orphanState, formerID, formerName, errorType, current, credentialAfter string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT state,coalesce(former_server_id,''),coalesce(former_server_name,''),coalesce(error_type,''),coalesce(current_operation_id,''),host_credential_version::text
		FROM databases.databases WHERE id=$1 AND server_id IS NULL AND orphaned_at IS NOT NULL`, unreachable.ID).Scan(&orphanState, &formerID, &formerName, &errorType, &current, &credentialAfter); err != nil {
		t.Fatalf("orphan row: %v", err)
	}
	if orphanState != "orphaned" || formerID != victim || formerName != "db" || errorType != "urn:halvo:problem:database_cleanup_failed" || current != ops[unreachable.ID] || credentialAfter != credential {
		t.Fatalf("orphan %s %s %s %s %s %s", orphanState, formerID, formerName, errorType, current, credentialAfter)
	}

	orphans := "/api/application/databases/orphaned"
	var list struct {
		Data []struct {
			ID           string  `json:"id"`
			HostID       string  `json:"host_id"`
			FormerServer string  `json:"former_server_id"`
			FormerName   string  `json:"former_server_name"`
			LastError    *string `json:"last_error_type"`
			Operation    *string `json:"current_operation_id"`
			Schema       string  `json:"schema"`
		} `json:"data"`
		Next *string `json:"next_cursor"`
	}
	w.want(w.rootC, http.MethodGet, orphans+"?host_id="+w.host, nil, 200, "").JSON(t, &list)
	if len(list.Data) != 1 || list.Data[0].ID != unreachable.ID || list.Data[0].FormerServer != victim || list.Data[0].FormerName != "db" ||
		list.Data[0].LastError == nil || *list.Data[0].Operation != ops[unreachable.ID] || list.Data[0].Schema != unreachable.Schema || list.Next != nil {
		t.Fatalf("orphan list %+v", list)
	}
	w.want(w.rootC, http.MethodGet, orphans+"?host_id="+ids.New(ids.DatabaseHost), nil, 200, "").JSON(t, &list)
	if len(list.Data) != 0 {
		t.Fatalf("other host's orphans %+v", list)
	}
	w.want(w.rootC, http.MethodGet, orphans+"?host_id=nope", nil, 422, "validation_failed")
	w.want(w.ownerC, http.MethodGet, orphans, nil, 403, "forbidden")
	// The server-bound routes no longer reach it.
	w.want(w.ownerC, http.MethodGet, "/api/client/servers/"+victim+"/databases", nil, 404, "not_found")

	// Cleanup retries the pinned delete now (no second operation).
	var op operation
	w.want(w.rootC, http.MethodPost, orphans+"/"+unreachable.ID+"/cleanup", nil, 202, "").JSON(t, &op)
	if op.ID != ops[unreachable.ID] || op.Kind != "delete" || op.NextAt != nil {
		t.Fatalf("cleanup %+v", op)
	}
	// SPEC-0008 D56: admin:database.cleanup with the orphan and its host.
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseCleanup, activitytest.HasSubject("database", unreachable.ID), activitytest.HasSubject("database_host", w.host),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"schema": unreachable.Schema}))
	// A running operation makes both actions busy.
	w.exec(`UPDATE databases.operations SET state='running' WHERE id=$1`, op.ID)
	w.want(w.rootC, http.MethodPost, orphans+"/"+unreachable.ID+"/cleanup", nil, 409, "database_busy")
	w.want(w.rootC, http.MethodDelete, orphans+"/"+unreachable.ID, nil, 409, "database_busy")
	w.exec(`UPDATE databases.operations SET state='unknown' WHERE id=$1`, op.ID)
	// A live database is not an orphan.
	live := w.create(w.ownerC, w.server, "live")
	w.want(w.rootC, http.MethodDelete, orphans+"/"+live.ID, nil, 404, "not_found")
	w.want(w.rootC, http.MethodPost, orphans+"/"+live.ID+"/cleanup", nil, 404, "not_found")
	w.want(w.ownerC, http.MethodDelete, orphans+"/"+unreachable.ID, nil, 403, "forbidden")

	// Forget: the row and every cleanup secret go; nothing touches the host.
	w.want(w.rootC, http.MethodDelete, orphans+"/"+unreachable.ID, nil, 204, "")
	if n := w.text(`SELECT count(*)::text FROM databases.databases WHERE id=$1`, unreachable.ID); n != "0" {
		t.Fatal("forget kept the row")
	}
	if n := w.text(`SELECT count(*)::text FROM databases.operations WHERE database_id=$1 AND (pending_password IS NOT NULL OR state IN ('pending','running','unknown'))`, unreachable.ID); n != "0" {
		t.Fatal("forget kept an active operation or a pending secret")
	}
	// SPEC-0007 D55, SPEC-0008 D5: the forget is audited in its transaction.
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminDatabaseForget, activitytest.HasSubject("database", unreachable.ID), activitytest.HasSubject("database_host", w.host),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"schema": unreachable.Schema, "former_server_id": victim}))
	// A job queued before the forget finds the canceled operation terminal
	// and ends without contacting the host (the fake client has no dialer).
	if wait, err := w.p.App.Databases.Advance(context.Background(), op.ID); err != nil || wait != 0 {
		t.Fatalf("advance of a forgotten operation: %v %v", wait, err)
	}

	// The sweep adopts a detached database without a cleanup (a create that
	// was still running when its server went).
	w.exec(`DELETE FROM platform.rate_counters`)
	stray := w.create(w.ownerC, w.server, "stray")
	w.exec(`UPDATE databases.operations SET state='succeeded',finished_at=now(),pending_password=NULL WHERE id=$1`, *stray.Operation)
	w.exec(`UPDATE databases.databases SET server_id=NULL,state='ready',former_server_id=$2,former_server_name='gone' WHERE id=$1`, stray.ID, w.server)
	if err := w.p.App.Databases.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	var strayState, strayKind string
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT d.state,o.kind FROM databases.databases d JOIN databases.operations o ON o.id=d.current_operation_id AND o.state='pending' WHERE d.id=$1`, stray.ID).Scan(&strayState, &strayKind); err != nil || strayState != "deleting" || strayKind != "delete" {
		t.Fatalf("sweep adoption: %v %s %s", err, strayState, strayKind)
	}

	// Force delete queues the drops as well (best effort).
	forced := w.createServer(1)
	f := w.create(w.ownerC, forced, "forced")
	w.settle(f.ID, *f.Operation, "ForcedPassword123456789abcdefABCD")
	w.deleteServer(forced, true)
	if n := w.text(`SELECT count(*)::text FROM databases.operations o JOIN databases.databases d ON d.current_operation_id=o.id WHERE d.id=$1 AND o.kind='delete' AND o.state='pending'`, f.ID); n != "1" {
		t.Fatal("force delete queued no drop")
	}
	w.noPasswordsLeaked()
}
