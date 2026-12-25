package httpapi_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/databases"
	databaseshttp "github.com/halvo/halvo/internal/panel/databases/http"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// fakeDatabaseHosts replaces the network probe and protection discovery of
// the databases service (no MySQL server in the matrix; the real engines
// are covered by the halvo_dbhost suites).
func fakeDatabaseHosts(s *databases.Service) {
	s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}}
	s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
}

// databaseRequests builds the SPEC-0007 database operations of the matrix
// (TASK-0063 replaced the stubs). Mutating operations get a fresh fixture
// per call, so every allowed call can succeed.
func (w *world) databaseRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	svc := w.p.App.Databases
	fakeDatabaseHosts(svc)
	exec := func(q string, args ...any) {
		w.p.T.Helper()
		if _, err := w.p.Pool.Exec(ctx, q, args...); err != nil {
			w.p.T.Fatal(err)
		}
	}
	exec(`UPDATE servers.servers SET database_limit=100 WHERE id=$1`, w.serverID)
	root := paneltest.Subject(w.root)
	n := 0
	freshHost := func() string {
		var id string
		w.fixture(func() {
			n++
			h, err := svc.SaveHost(ctx, root, "", databases.HostInput{Name: fmt.Sprintf("matrix-%d", n), Host: "127.0.0.1", Port: 3306,
				AdminUser: "root", Password: secret.New("MatrixHostPassword"), AllowPrivate: true})
			if err != nil {
				w.p.T.Fatal(err)
			}
			id = h.ID
		})
		return id
	}
	host := freshHost()
	var keep []string
	fresh := func(ready bool) databases.Database {
		// Stay below the server's limit: only the shared fixtures remain.
		exec(`DELETE FROM databases.databases WHERE server_id=$1 AND NOT id=ANY($2)`, w.serverID, keep)
		var d databases.Database
		w.fixture(func() {
			n++
			var err error
			if d, err = svc.CreateDatabase(ctx, root, w.serverID, databases.CreateInput{HostID: host, Name: fmt.Sprintf("m%d", n)}, true); err != nil {
				w.p.T.Fatal(err)
			}
		})
		if ready {
			sealed, err := keys.Seal(svc.Master, "database/"+d.ID, secret.New("MatrixDatabasePassword1"))
			if err != nil {
				w.p.T.Fatal(err)
			}
			exec(`UPDATE databases.operations SET state='succeeded',finished_at=now(),pending_password=NULL WHERE id=$1`, *d.CurrentOperationID)
			exec(`UPDATE databases.databases SET state='ready',password=$2 WHERE id=$1`, d.ID, sealed)
		}
		return d
	}
	shared := fresh(true)
	keep = append(keep, shared.ID)
	orphan := func() string {
		d := fresh(true)
		exec(`UPDATE databases.databases SET server_id=NULL,former_server_id=$2,former_server_name='gone',state='orphaned',orphaned_at=now() WHERE id=$1`, d.ID, w.serverID)
		return d.ID
	}
	srv := "/api/client/servers/" + w.serverID + "/databases"
	admin := "/api/application/servers/" + w.serverID + "/databases"
	hosts := "/api/application/database-hosts"
	orphans := "/api/application/databases/orphaned"
	req := func(method, path string, body any) func(string, paneltest.User) paneltest.Request {
		return func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: method, Path: path, Cookie: c, Body: body}
		}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listDatabases": req(http.MethodGet, srv, nil),
		"createDatabase": func(c string, _ paneltest.User) paneltest.Request {
			exec(`DELETE FROM databases.databases WHERE server_id=$1 AND NOT id=ANY($2)`, w.serverID, keep)
			w.resetRates()
			n++
			return paneltest.Request{Method: http.MethodPost, Path: srv, Cookie: c, Body: map[string]any{"name": fmt.Sprintf("c%d", n), "host_id": host}}
		},
		"rotateDatabasePassword": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: srv + "/" + fresh(true).ID + "/password", Cookie: c}
		},
		"getDatabase":          req(http.MethodGet, srv+"/"+shared.ID, nil),
		"getDatabasePassword":  req(http.MethodGet, srv+"/"+shared.ID+"/password", nil),
		"getDatabaseOperation": req(http.MethodGet, srv+"/"+shared.ID+"/operations/"+*shared.CurrentOperationID, nil),
		"deleteDatabase": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: srv + "/" + fresh(true).ID, Cookie: c}
		},
		"listAdminDatabases": req(http.MethodGet, admin, nil),
		"createAdminDatabase": func(c string, _ paneltest.User) paneltest.Request {
			exec(`DELETE FROM databases.databases WHERE server_id=$1 AND NOT id=ANY($2)`, w.serverID, keep)
			n++
			return paneltest.Request{Method: http.MethodPost, Path: admin, Cookie: c, Body: map[string]any{"name": fmt.Sprintf("a%d", n), "host_id": host}}
		},
		"deleteAdminDatabase": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: admin + "/" + fresh(true).ID, Cookie: c}
		},
		"rotateAdminDatabasePassword": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: admin + "/" + fresh(true).ID + "/password", Cookie: c}
		},
		"getAdminDatabaseOperation": req(http.MethodGet, admin+"/"+shared.ID+"/operations/"+*shared.CurrentOperationID, nil),
		"listDatabaseHosts":         req(http.MethodGet, hosts+"?limit=100", nil),
		"createDatabaseHost": req(http.MethodPost, hosts, map[string]any{"name": "created", "host": "127.0.0.1", "port": 3306,
			"admin_user": "root", "admin_password": "MatrixHostPassword", "allow_private_network": true}),
		"getDatabaseHost":    req(http.MethodGet, hosts+"/"+host, nil),
		"updateDatabaseHost": req(http.MethodPatch, hosts+"/"+host, map[string]any{"name": "renamed"}),
		"deleteDatabaseHost": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: hosts + "/" + freshHost(), Cookie: c}
		},
		"testDatabaseHost":      req(http.MethodPost, hosts+"/"+host+"/test", nil),
		"listOrphanedDatabases": req(http.MethodGet, orphans+"?limit=100", nil),
		"cleanupOrphanedDatabase": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: orphans + "/" + orphan() + "/cleanup", Cookie: c}
		},
		"forgetOrphanedDatabase": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodDelete, Path: orphans + "/" + orphan(), Cookie: c}
		},

		"listDatabaseHostDatabases": req(http.MethodGet, hosts+"/"+host+"/databases", nil),
	}
}

// databaseOperations are the SPEC-0007 database operations (D28: the
// former stub set).
var databaseOperations = []string{
	"listDatabases", "getDatabase", "createDatabase", "rotateDatabasePassword", "getDatabasePassword", "getDatabaseOperation", "deleteDatabase",
	"listDatabaseHosts", "listDatabaseHostDatabases", "createDatabaseHost", "getDatabaseHost", "updateDatabaseHost", "deleteDatabaseHost", "testDatabaseHost",
	"listAdminDatabases", "createAdminDatabase", "deleteAdminDatabase", "rotateAdminDatabasePassword", "getAdminDatabaseOperation",
	"listOrphanedDatabases", "cleanupOrphanedDatabase", "forgetOrphanedDatabase",
}

// S-01: every database handler authorizes before it reads a body: an
// anonymous subject gets 403 or 404 and the unreadable body is never read.
func TestDatabaseHandlersAuthorizeBeforeReadingBody(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	owner := p.CreateUser("owner", false)
	d := p.EnrollNode("authorize-first")
	serverID, _ := p.CreateServer(p.Login(p.CreateUser("root", true)), d.NodeID, owner.ID)
	h := reflect.ValueOf(databaseshttp.New(slog.Default()).WithService(p.App.Databases))
	ops := map[string]bool{}
	for _, r := range permissions.Rules() {
		if strings.Contains(r.Path, "database") {
			ops[r.OperationID] = true
		}
	}
	if len(ops) != len(databaseOperations) {
		t.Fatalf("database operations %v, want %v", ops, databaseOperations)
	}
	for _, id := range databaseOperations {
		if !ops[id] {
			t.Fatalf("%s is not a generated operation", id)
		}
		t.Run(id, func(t *testing.T) {
			m := h.MethodByName(strings.ToUpper(id[:1]) + id[1:])
			if !m.IsValid() {
				t.Fatal("missing handler")
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
			r.Header.Set("Content-Type", "application/json")
			r.Body = backupUnreadBody{t}
			args := []reflect.Value{reflect.ValueOf(w), reflect.ValueOf(r)}
			for i := 2; i < m.Type().NumIn(); i++ {
				arg := reflect.New(m.Type().In(i)).Elem()
				if arg.Kind() == reflect.String {
					arg.SetString(serverID) // a real server: authorization, not existence, refuses
				}
				args = append(args, arg)
			}
			m.Call(args)
			if (w.Code != 403 && w.Code != 404) || w.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// SPEC-0007 AC-12 (D28): the stub file and the matrix stub set are gone.
// AC: SPEC-0007 AC-12
func TestNoSPEC0007StubsLeft(t *testing.T) {
	t.Parallel()
	set := "spec0007" + "StubbedOperations"
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		if strings.HasPrefix(filepath.Base(path), "spec0007_") {
			t.Errorf("stub file %s is still there", path)
		}
		data, err := os.ReadFile(path) //nolint:gosec // paths from walking the panel source tree
		if err != nil {
			return err
		}
		if strings.Contains(string(data), set) {
			t.Errorf("%s still names %s", path, set)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
