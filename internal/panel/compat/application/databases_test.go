package application_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// databaseHost creates the host of the recording on a MariaDB that is not
// there: the connection test of the native service has a seam for it.
func (w *world) databaseHost() databases.Host {
	w.t.Helper()
	s := w.App.Databases
	s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}}
	s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mariadb", Version: "11.8.10", GrantEscape: "escaped"}, nil
	}
	h, err := s.SaveHost(w.t.Context(), w.admin, "", databases.HostInput{Name: "Main", Host: "db.example.com", Port: 3306, AdminUser: "dbhost", Password: secret.New("HostPassword1")})
	w.must(err)
	w.number(identity.DatabaseHost, h.ID)
	return h
}

// jobs plays the worker of the database operations: end is called when the
// API looks at an operation for the first time. The query of the API waits
// meanwhile with its connection, so an error of end does not stop the test: the
// connection would never come back.
func (w *world) jobs(end func() error) {
	w.t.Helper()
	ended := false
	w.App.Databases.Pool = w.TracedPool(func(sql string) {
		if !ended && strings.Contains(sql, "FROM databases.operations WHERE id=$1 AND server_id") {
			ended = true
			if err := end(); err != nil {
				w.t.Errorf("end of the job: %v", err)
			}
		}
	})
}

// succeed ends every operation that waits.
func (w *world) succeed() error {
	var id string
	if err := w.Pool.QueryRow(context.Background(), `SELECT database_id FROM databases.operations WHERE state = 'pending'`).Scan(&id); err != nil {
		return err
	}
	sealed, err := keys.Seal(w.App.Databases.Master, "database/"+id, secret.New(databasePassword))
	if err != nil {
		return err
	}
	if _, err := w.Pool.Exec(context.Background(), `UPDATE databases.operations SET state = 'succeeded', phase = 'verified', finished_at = now(), next_attempt_at = NULL, pending_password = NULL WHERE database_id = $1 AND state = 'pending'`, id); err != nil {
		return err
	}
	_, err = w.Pool.Exec(context.Background(), `UPDATE databases.databases SET state = 'ready', password = $2, user_owned = true, schema_owned = true WHERE id = $1`, id, sealed)
	return err
}

// AC: SPEC-0016 AC-06 (A38 to A42), D30
func TestReplayDatabases(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "world", "remote": "%", "host": 1}), http.StatusCreated)
		w.jobs(w.succeed)
		w.replay("A40/create")
		for _, name := range []string{"A38/list", "A38/include", "A39/one", "A39/include"} {
			w.replay(name)
		}
		if d == compat.Pelican {
			w.replay("A53/with-databases")
		}
		w.jobs(w.succeed)
		w.replay("A41/reset")
		// The database of another server.
		refused(t, w.call("A39", http.MethodGet, "/servers/1/databases/2", nil), http.StatusNotFound, "NotFoundHttpException", "")
		refused(t, w.call("A42", http.MethodDelete, "/servers/1/databases/2", nil), http.StatusNotFound, "NotFoundHttpException", "")
		// The host removes it later; for the API it is gone.
		w.replay("A42/delete")
		refused(t, w.send("A39/one", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
		if got := answer(t, w.send("A38/list", w.root, nil), http.StatusOK).list(); len(got) != 0 {
			t.Errorf("a deleted database: %v", got)
		}

		in := map[string]any{"database": "more", "remote": "%", "host": 9}
		refused(t, w.call("A40", http.MethodPost, "/servers/2/databases", in), http.StatusUnprocessableEntity, "ValidationException", "host")
		in["host"], in["database"] = 1, "not a name"
		refused(t, w.call("A40", http.MethodPost, "/servers/2/databases", in), http.StatusUnprocessableEntity, "ValidationException", "database")
	})
}

// A job that fails is an error of the request, and one that takes longer than
// 30 seconds answers 504 while it goes on (D30).
func TestDatabaseJobs(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		in := map[string]any{"database": "shop", "remote": "%", "host": 1}
		w.jobs(func() error {
			if _, err := w.Pool.Exec(context.Background(), `UPDATE databases.operations SET state = 'failed', finished_at = now(), next_attempt_at = NULL, error_type = $1`,
				"urn:halvo:problem:"+string(apierrors.DatabaseHostUnreachable)); err != nil {
				return err
			}
			_, err := w.Pool.Exec(context.Background(), `UPDATE databases.databases SET state = 'failed'`)
			return err
		})
		refused(t, w.call("A40", http.MethodPost, "/servers/1/databases", in), http.StatusUnprocessableEntity, "ValidationException", "host")

		w.jobs(func() error { w.Clock.Advance(31 * time.Second); return nil })
		start := time.Now()
		if res := w.call("A40", http.MethodPost, "/servers/2/databases", in); res.Code != http.StatusGatewayTimeout {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		if spent := time.Since(start); spent > 15*time.Second {
			t.Errorf("waited %s of real time", spent)
		}
		if n := w.count(`SELECT count(*) FROM databases.operations WHERE state = 'pending'`); n != 1 {
			t.Errorf("%d operations go on", n)
		}
		// Without its password yet.
		got := answer(t, w.call("A38", http.MethodGet, "/servers/2/databases?include=password", nil), http.StatusOK).list()
		if len(got) != 1 {
			t.Fatalf("databases %v", got)
		}
		if password := got[0]["relationships"].(map[string]any)["password"].(map[string]any); password["object"] != "null_resource" { //nolint:forcetypeassert // of an answer
			t.Errorf("password of a database without one: %v", password)
		}
	})
}

// failingRecorder is an activity log that stores nothing.
type failingRecorder struct{}

func (failingRecorder) Record(context.Context, pgx.Tx, genactivity.Event, ...genactivity.RecordOption) error {
	return errors.New("the activity log is full")
}

// An answer with passwords leaves one event with the key, the server and the
// names of the databases, and one without passwords leaves none. Without the
// event there is no password.
//
// Task: TASK-0740 AC-01, AC-02, AC-03
func TestAttackPasswordsWithoutAnEvent(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		server := func(number int64) string {
			t.Helper()
			id, ok, err := w.ids.NativeID(t.Context(), identity.Server, number)
			if err != nil || !ok {
				t.Fatalf("server %d: %v", number, err)
			}
			return id
		}
		// The key belongs to the owner of server 1, but not of server 2.
		w.exec(`UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, server(2), w.CreateUser("customer", false).ID)
		// viewed sends a request and returns the events that it left.
		viewed := func(status int, passwords int, route, method, path string, body any) []activitytest.Event {
			t.Helper()
			before := activitytest.LastID(t, w.Pool)
			res := w.call(route, method, path, body)
			answer(t, res, status)
			if n := strings.Count(res.Body.String(), databasePassword); n != passwords {
				t.Errorf("%s %s: %d passwords, want %d", method, path, n, passwords)
			}
			return slices.DeleteFunc(activitytest.Events(t, w.Pool, genactivity.ServerDatabaseViewPassword), func(e activitytest.Event) bool { return e.ID <= before })
		}
		left := func(events []activitytest.Event, number int64, names ...string) {
			t.Helper()
			if len(events) != 1 {
				t.Fatalf("%d events, want one: %v", len(events), events)
			}
			e := events[0]
			if e.ServerID != server(number) || e.ActorKind != string(genactivity.APIKeyActor) || e.ActorID != w.keyID || e.ActorIsAdmin != (number == 2) {
				t.Errorf("the event is %s", e)
			}
			got, _ := e.Properties["schemas"].([]any)
			if fmt.Sprint(e.Properties["count"]) != strconv.Itoa(len(names)) || len(got) != len(names) {
				t.Fatalf("the event is %s, want the databases %v", e, names)
			}
			for i, name := range names {
				if schema, _ := got[i].(string); !strings.HasSuffix(schema, "_"+name) {
					t.Errorf("the event names %v, want %v", got, names)
				}
			}
		}
		create := func(number int64, name, query string, passwords int) []activitytest.Event {
			t.Helper()
			w.jobs(w.succeed)
			return viewed(http.StatusCreated, passwords, "A40", http.MethodPost, fmt.Sprintf("/servers/%d/databases%s", number, query), map[string]any{"database": name, "remote": "%", "host": 1})
		}

		if got := create(1, "shop", "", 0); len(got) != 0 {
			t.Errorf("a new database without its password: %v", got)
		}
		left(create(1, "world", "?include=password", 1), 1, "world")
		create(2, "lobby", "", 0)

		for _, path := range []string{"/servers/1/databases", "/servers/1/databases?include=host", "/servers/3/databases?include=password"} {
			if got := viewed(http.StatusOK, 0, "A38", http.MethodGet, path, nil); len(got) != 0 {
				t.Errorf("%s: %v", path, got)
			}
		}
		if got := viewed(http.StatusOK, 0, "A39", http.MethodGet, "/servers/1/databases/1", nil); len(got) != 0 {
			t.Errorf("one database without its password: %v", got)
		}
		// The schemas have a random part, so their order is not that of the names.
		list := viewed(http.StatusOK, 2, "A38", http.MethodGet, "/servers/1/databases?include=password,host", nil)
		var names []string
		for _, e := range list {
			schemas, _ := e.Properties["schemas"].([]any)
			for _, schema := range schemas {
				_, name, _ := strings.Cut(fmt.Sprint(schema), "_")
				names = append(names, name)
			}
		}
		if slices.Sort(names); !slices.Equal(names, []string{"shop", "world"}) {
			t.Errorf("the events of the list name %v", names)
		}
		if len(list) != 1 || list[0].ServerID != server(1) || fmt.Sprint(list[0].Properties["count"]) != "2" {
			t.Errorf("the events of the list: %v", list)
		}
		left(viewed(http.StatusOK, 1, "A39", http.MethodGet, "/servers/2/databases/3?include=password", nil), 2, "lobby")
		if d == compat.Pelican {
			// The databases of a host can belong to several servers.
			if got := viewed(http.StatusOK, 3, "A53", http.MethodGet, "/database-hosts?include=databases.password", nil); len(got) != 2 || got[0].ServerID == got[1].ServerID {
				t.Errorf("the events of the hosts: %v", got)
			}
			if got := viewed(http.StatusOK, 0, "A53", http.MethodGet, "/database-hosts?include=databases", nil); len(got) != 0 {
				t.Errorf("hosts without passwords: %v", got)
			}
		}

		before := activitytest.LastID(t, w.Pool)
		w.App.Databases.Recorder = failingRecorder{}
		for route, path := range map[string]string{"A38": "/servers/1/databases?include=password", "A39": "/servers/1/databases/1?include=password"} {
			if res := w.call(route, http.MethodGet, path, nil); res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), databasePassword) {
				t.Errorf("%s without an activity log: %d %s", route, res.Code, res.Body)
			}
			answer(t, w.call(route, http.MethodGet, strings.TrimSuffix(path, "?include=password"), nil), http.StatusOK)
		}
		if last := activitytest.LastID(t, w.Pool); last != before {
			t.Errorf("events after %d: %d", before, last)
		}
		for _, e := range activitytest.Events(t, w.Pool, "") {
			if strings.Contains(e.String(), databasePassword) {
				t.Errorf("a password in %s", e)
			}
		}
		if strings.Contains(w.Logs.String(), databasePassword) {
			t.Error("a password in the log of the panel")
		}
	})
}

// AC: SPEC-0016 AC-06 (A53 to A57)
func TestReplayDatabaseHosts(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedNodes()
	first := w.databaseHost()
	for _, name := range []string{"A53/list", "A53/include", "A54/one", "A55/create", "A56/update"} {
		w.replay(name)
	}
	if n := w.count(`SELECT count(*) FROM databases.hosts WHERE tls_mode = 'verify_identity' AND NOT allow_private_network`); n != 2 {
		t.Errorf("%d hosts with the native defaults", n)
	}
	// The nodes of a host, and an update without a password.
	got := answer(t, w.send("A56/update", w.root, body(t, map[string]any{"node_ids": []int{2, 1, 2}, "password": nil})), http.StatusOK)
	if got.attributes().int("id") != 2 || w.count(`SELECT count(*) FROM databases.host_nodes`) != 2 {
		t.Errorf("the nodes of the host: %v", got)
	}
	if nodes := answer(t, w.call("A54", http.MethodGet, "/database-hosts/2?include=nodes", nil), http.StatusOK).attributes().list("relationships", "nodes"); len(nodes) != 2 || nodes[0].int("id") != 1 {
		t.Errorf("the included nodes: %v", nodes)
	}
	refused(t, w.send("A56/update", w.root, body(t, map[string]any{"node_ids": []int{1, 77}})), http.StatusUnprocessableEntity, "ValidationException", "node_ids.1")
	refused(t, w.send("A56/update", w.root, body(t, map[string]any{"host": "other.example.com", "password": nil})), http.StatusUnprocessableEntity, "ValidationException", "password")
	refused(t, w.send("A55/create", w.root, body(t, map[string]any{"password": nil})), http.StatusUnprocessableEntity, "ValidationException", "password")
	if text := w.send("A54/one", w.root, nil).Body.String(); strings.Contains(text, "assword") {
		t.Errorf("a host with a password: %s", text)
	}

	w.replay("A57/delete")
	refused(t, w.send("A57/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
	w.exec(`INSERT INTO databases.databases (id, host_id, schema, username, state, host_credential_version, created_at)
		VALUES ('db_01hzzzzzzzzzzzzzzzzzzzzzzz', $1, 'sabcdefgh_shop', 'uabcdefgh_shop', 'orphaned', 1, now())`, first.ID)
	refused(t, w.send("A57/delete", w.root, func(f *coretest.Fixture) { f.Request.Path = "/api/application/database-hosts/1" }), http.StatusBadRequest, "DisplayException", "")
}

// unread is a client that takes nothing of its answer until read is closed.
type unread struct {
	*httptest.ResponseRecorder
	started, read chan struct{}
	once          sync.Once
}

func (u *unread) SetReadDeadline(time.Time) error  { return nil }
func (u *unread) SetWriteDeadline(time.Time) error { return nil }

func (u *unread) Write(p []byte) (int, error) {
	u.once.Do(func() { close(u.started) })
	<-u.read
	return u.ResponseRecorder.Write(p)
}

// An answer with passwords leaves one event, also if its request had to wait
// for a place, and a request that got no place leaves none. So it is for every
// list that can have the passwords, however large it is.
//
// Task: TASK-0733 AC-01, TASK-0740 AC-01 (S-07)
func TestAttackPasswordEventsWithoutAPlace(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "shop", "remote": "%", "host": 1}), http.StatusCreated)
		// The others have no password yet. They make the answers large, but not
		// so large that a read ends before its passwords. The list of one server
		// has the oldest 100.
		w.exec(`INSERT INTO databases.databases (id, host_id, server_id, schema, username, remote, state, host_credential_version, created_at)
			SELECT left(id, length(id) - 4) || lpad(i::text, 4, '0'), host_id, server_id, schema || i, username || i, remote, 'creating', host_credential_version, created_at + interval '1 hour'
			FROM databases.databases, generate_series(1, 215) i`)
		const large = "/servers?include=databases.password"
		lists := []string{large, "/servers/1/databases?include=password"}
		if d == compat.Pelican {
			lists = append(lists, "/database-hosts?include=databases.password")
		}
		for _, path := range lists {
			before := activitytest.Count(t, w.Pool, genactivity.ServerDatabaseViewPassword)
			events := func(when string, want int) {
				t.Helper()
				if n := activitytest.Count(t, w.Pool, genactivity.ServerDatabaseViewPassword) - before; n != want {
					t.Errorf("%s: %d events %s, want %d", path, n, when, want)
				}
			}
			ran := make(chan struct{}, 10)
			c := coretest.NewWorld()
			w.hold(c, w.root, permissions.All())
			for route, handler := range application.New(w.services).Routes() {
				c.Config.Handlers[route] = func(ctx context.Context, call *core.Call) (core.Reply, error) {
					defer func() { ran <- struct{}{} }()
					return handler(ctx, call)
				}
			}
			inner, err := core.New(c.Config)
			w.must(err)
			api := inner.Wrap(http.NotFoundHandler())
			// send returns when the handler has run once.
			send := func(path string, res http.ResponseWriter) (done chan struct{}) {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/application"+path, nil)
				r.Header.Set("Authorization", "Bearer "+coretest.Fixture{Panel: d.String()}.Key())
				done = make(chan struct{})
				go func() { defer close(done); api.ServeHTTP(res, r) }()
				<-ran
				return done
			}
			var slow [2]*unread
			for i := range slow {
				slow[i] = &unread{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), read: make(chan struct{})}
				done := send(large, slow[i])
				select {
				case <-slow[i].started:
				case <-done:
					t.Fatalf("%s: %d %.300s", large, slow[i].Code, slow[i].Body)
				}
			}
			events("for two answers", 2)

			third := coretest.NewRecorder()
			<-send(path, third)
			if third.Code != http.StatusTooManyRequests {
				t.Errorf("%s without a place: %d with %d bytes", path, third.Code, third.Body.Len())
			}
			events("for two answers and a refusal", 2)

			fourth := coretest.NewRecorder()
			done := send(path, fourth)
			close(slow[0].read)
			if <-done; fourth.Code != http.StatusOK || strings.Count(fourth.Body.String(), databasePassword) != 1 {
				t.Errorf("%s with a place at last: %d with %d bytes", path, fourth.Code, fourth.Body.Len())
			}
			events("for three answers and a refusal", 3)
			close(slow[1].read)
		}
	})
}

// A database, a server or a host that the key may not see looks like none,
// also while the requests of its user already take every place.
//
// Task: TASK-0529 (S-01), D30
func TestAttackHiddenDatabasesLookMissing(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		host := w.databaseHost()
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "world", "remote": "%", "host": 1}), http.StatusCreated)
		w.exec(`INSERT INTO databases.host_nodes (host_id, node_id) VALUES ($1, $2)`, host.ID, w.nodes[0])
		all := coretest.Without(permissions.AdminScope)
		u := w.role("one-node", authz.NodeScope{NodeIDs: []string{w.nodes[1]}}, all...)
		create := func(host int) any { return map[string]any{"database": "shop", "remote": "%", "host": host} }
		same := func(when string) {
			t.Helper()
			for _, tc := range []struct {
				route, hidden, missing string
				a, b                   any
				status                 int
			}{
				{"A41", "/servers/1/databases/1/reset-password", "/servers/99/databases/1/reset-password", nil, nil, http.StatusNotFound},
				{"A41", "/servers/1/databases/1/reset-password", "/servers/1/databases/99/reset-password", nil, nil, http.StatusNotFound},
				{"A41", "/servers/4/databases/1/reset-password", "/servers/4/databases/99/reset-password", nil, nil, http.StatusNotFound},
				{"A40", "/servers/1/databases", "/servers/99/databases", create(1), create(1), http.StatusNotFound},
				{"A40", "/servers/4/databases", "/servers/4/databases", create(1), create(99), http.StatusUnprocessableEntity},
			} {
				a, b := w.callAs(u, tc.route, http.MethodPost, tc.hidden, tc.a, all...), w.callAs(u, tc.route, http.MethodPost, tc.missing, tc.b, all...)
				if a.Code != tc.status || a.Code != b.Code || a.Body.String() != b.Body.String() {
					t.Errorf("%s: %s: %d %s; %s: %d %s", when, tc.hidden, a.Code, a.Body, tc.missing, b.Code, b.Body)
				}
			}
		}
		same("with free places")
		call := &core.Call{Subject: paneltest.Subject(u)}
		for range 16 {
			done, err := w.services.Wait(t.Context(), call)
			w.must(err)
			defer done()
		}
		same("without a free place")
	})
}

// A request keeps its place until its job has ended.
//
// Task: TASK-0529 (S-09), D30
func TestAttackPlaceOfAWaitingRequest(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		send := func(route, path string, in any, status int) {
			t.Helper()
			others := 0
			w.jobs(func() error {
				call := &core.Call{Subject: w.admin}
				for {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					done, err := w.services.Wait(ctx, call)
					cancel()
					if err != nil {
						break
					}
					defer done()
					others++
				}
				return w.succeed()
			})
			answer(t, w.call(route, http.MethodPost, path, in), status)
			if others != 15 {
				t.Errorf("%s: %d places for other requests while it waits, want 15", route, others)
			}
		}
		send("A40", "/servers/1/databases", map[string]any{"database": "shop", "remote": "%", "host": 1}, http.StatusCreated)
		send("A41", "/servers/1/databases/1/reset-password", nil, http.StatusNoContent)
	})
}
