package client_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// databaseWorld is a world with a database host. Its operations end in the
// pause between two looks at them, as the background job would end them.
type databaseWorld struct {
	*world
	hold  func(ctx context.Context) // where a request stays first; nil: nowhere
	pause func()                    // what happens in the next pause; nil: nothing
	mu    sync.Mutex
	waits []time.Duration
}

func newDatabaseWorld(t *testing.T, d compat.Dialect) *databaseWorld {
	t.Helper()
	w := &databaseWorld{}
	w.world = newWorld(t, d, paneltest.Options{Wait: func(ctx context.Context, d time.Duration) error {
		if w.hold != nil {
			w.hold(ctx)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.waits = append(w.waits, d)
		if w.pause != nil {
			w.pause()
		}
		return nil
	}})
	s := w.App.Databases
	s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}}
	s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	_, err := s.SaveHost(t.Context(), paneltest.Subject(w.admin), "", databases.HostInput{Name: "db", Host: "127.0.0.1", DisplayAddress: "db.example.com", Port: 3306, AdminUser: "root", Password: secret.New("FixturePassword"), AllowPrivate: true})
	w.must(err)
	return w
}

// succeed ends every running operation with a password, fail with a problem.
func (w *databaseWorld) succeed(password string) func() {
	return func() {
		rows, err := w.Pool.Query(w.t.Context(), `SELECT id FROM databases.databases WHERE state IN ('creating', 'rotating')`)
		w.must(err)
		var list []string
		for rows.Next() {
			var id string
			w.must(rows.Scan(&id))
			list = append(list, id)
		}
		w.must(rows.Err())
		for _, id := range list {
			sealed, err := keys.Seal(w.App.Databases.Master, "database/"+id, secret.New(password))
			w.must(err)
			w.exec(`UPDATE databases.operations SET state = 'succeeded', phase = 'verified', finished_at = $2 WHERE database_id = $1 AND finished_at IS NULL`, id, w.Clock.Now())
			w.exec(`UPDATE databases.databases SET state = 'ready', password = $2, user_owned = true, schema_owned = true WHERE id = $1`, id, sealed)
		}
	}
}

func (w *databaseWorld) fail() {
	w.exec(`UPDATE databases.operations SET state = 'failed', error_type = 'urn:halvo:problem:database_host_unavailable', finished_at = $1 WHERE finished_at IS NULL`, w.Clock.Now())
	w.exec(`UPDATE databases.databases SET state = 'failed' WHERE state = 'creating'`)
}

// named puts what this panel generates in the place of the recorded values.
func (w *databaseWorld) named(password string) func(want object) {
	return func(want object) {
		list := []any{map[string]any(want)}
		if data, ok := want["data"].([]any); ok {
			list = data
		}
		for _, item := range list {
			a := object(item.(map[string]any)).attributes()
			a["name"], a["username"] = regexpOf(`^s[a-z0-9]+_world$`), regexpOf(`^u[a-z0-9]+_[A-Za-z0-9]+$`)
			if w.dialect == compat.Pterodactyl {
				a["id"] = regexpOf(`^[0-9A-Za-z]{8}$`)
			}
			if a["relationships"] != nil {
				a.relation("password")["password"] = password
			}
		}
	}
}

// databasePath is the path of the first database for the clients.
func (w *databaseWorld) databasePath() string {
	w.t.Helper()
	id, ok, err := w.ids.NativeID(w.t.Context(), identity.Database, 1)
	if err != nil || !ok {
		w.t.Fatalf("the first database: %v, %v", ok, err)
	}
	return w.path("Alpha") + "/databases/" + w.reference(id)
}

func (w *databaseWorld) reference(id string) string {
	n := w.number(identity.Database, id)
	if w.dialect == compat.Pelican {
		return strconv.FormatInt(n.Number, 10)
	}
	return n.Short
}

// The databases of a server answer as recorded: an answer to a creation and to
// a rotation waits for the operation and has the new password.
//
// Task: TASK-0531 AC-01
func TestDatabasesAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		by := []activitytest.Want{activitytest.Server(w.servers["Alpha"]), activitytest.Actor(genactivity.APIKeyActor, w.keyIDs["owner"])}
		w.replay(t, "C24/empty", w.owner, nil)
		w.pause = w.succeed("first-password")
		w.replay(t, "C25/create", w.owner, w.named("first-password"))
		activitytest.AssertOne(t, w.Pool, genactivity.ServerDatabaseCreate, by...)
		w.replay(t, "C24/list", w.owner, w.named(""))
		w.replay(t, "C24/include-password", w.owner, w.named("first-password"))
		w.replay(t, "C25/subuser-without-permission", w.member, nil)
		w.exec(`UPDATE servers.servers SET database_limit = 1 WHERE id = $1`, w.servers["Alpha"])
		w.replay(t, "C25/limit", w.owner, nil)

		w.pause = w.succeed("second-password")
		path := w.databasePath()
		var rotated object
		res := w.send(t, w.owner, http.MethodPost, path+"/rotate-password", nil)
		if res.Status != http.StatusOK {
			t.Fatalf("rotate: %d %s", res.Status, res.Body)
		}
		res.JSON(t, &rotated)
		want := w.recorded("C26/rotate")
		w.named("second-password")(want)
		compare(t, "C26/rotate", "", map[string]any(rotated), map[string]any(want))
		activitytest.AssertOne(t, w.Pool, genactivity.ServerDatabaseRotatePassword, by...)

		w.pause = nil
		if res := w.send(t, w.owner, http.MethodDelete, path, nil); res.Status != http.StatusNoContent || len(res.Body) > 0 {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
		activitytest.AssertOne(t, w.Pool, genactivity.ServerDatabaseDelete, by...)
		w.replay(t, "C24/empty", w.owner, nil) // the deletion is still running
	})
}

// A request for the passwords leaves one event when it is answered, and none
// when it is refused because its user reads nothing of two large answers.
//
// Task: TASK-0733 AC-01, TASK-0740 AC-01 (S-07)
func TestAttackPasswordEventsWithoutAPlace(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		w.pause = w.succeed("first-password")
		databases := w.path("Alpha") + "/databases"
		if res := w.send(t, w.owner, http.MethodPost, databases, map[string]string{"database": "world", "remote": "%"}); res.Status != http.StatusOK {
			t.Fatalf("create: %d %s", res.Status, res.Body)
		}
		// 34 MiB: the kernel takes some MiB of an answer (Linux up to 4, more on a
		// tuned host) also when its client does not read, and an answer that is
		// written holds no place.
		for range 40 {
			w.large(`(SELECT array_agg(repeat(chr(1), 500)) FROM generate_series(1, 30))`)
		}
		var slow []net.Conn
		for range 2 {
			var dialer net.Dialer
			c, err := dialer.DialContext(t.Context(), "tcp", strings.TrimPrefix(w.URL, "http://"))
			w.must(err)
			defer func() { _ = c.Close() }()
			w.must(c.(*net.TCPConn).SetReadBuffer(4 << 10)) //nolint:forcetypeassert // dialed as TCP
			w.must(c.SetReadDeadline(time.Now().Add(20 * time.Second)))
			_, err = fmt.Fprintf(c, "GET %s/schedules HTTP/1.1\r\nHost: panel\r\nAuthorization: Bearer %s\r\n\r\n", w.path("Alpha"), w.keys["owner"])
			w.must(err)
			status := make([]byte, len("HTTP/1.1 200"))
			if _, err := io.ReadFull(c, status); err != nil || string(status) != "HTTP/1.1 200" {
				t.Fatalf("schedules: %s, %v", status, err)
			}
			slow = append(slow, c)
		}
		before := activitytest.Count(t, w.Pool, genactivity.ServerDatabaseViewPassword)
		for i, want := range []int{http.StatusTooManyRequests, http.StatusOK} {
			res := w.send(t, w.owner, http.MethodGet, databases+"?include=password", nil)
			if n := activitytest.Count(t, w.Pool, genactivity.ServerDatabaseViewPassword) - before; res.Status != want || n != i {
				t.Errorf("%d with %d events, want %d with %d", res.Status, n, want, i)
			}
			for _, c := range slow {
				_ = c.Close()
			}
		}
	})
}

// The password is only for a key that may read it: not in the list, not after
// a creation and not after a rotation.
//
// Task: TASK-0531 AC-03 (S-01, S-13)
func TestAttackDatabasePassword(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		w.pause = w.succeed("hidden-password")
		w.grant("Alpha", w.member, "server.databases.read", "server.databases.create", "server.databases.update")
		withheld := func(name string, res paneltest.Response) {
			t.Helper()
			if res.Status != http.StatusOK || strings.Contains(string(res.Body), "hidden-password") || !strings.Contains(string(res.Body), `"password":{"object":"null_resource","attributes":null}`) {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
		withheld("create", w.send(t, w.member, http.MethodPost, w.path("Alpha")+"/databases", map[string]string{"database": "world", "remote": "%"}))
		path := w.databasePath()
		withheld("rotate", w.send(t, w.member, http.MethodPost, path+"/rotate-password", nil))
		withheld("list", w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/databases?include=password", nil))
		if res := w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/databases", nil); res.Status != http.StatusOK || strings.Contains(string(res.Body), "password") {
			t.Errorf("not asked for: %d %s", res.Status, res.Body)
		}

		w.exec(`UPDATE servers.servers SET database_limit = 2 WHERE id = $1`, w.servers["Alpha"])
		// Whoever may only start an operation gets the fields of the recording
		// and nothing else that the panel knows about the database.
		for _, c := range [][2]string{{"server.databases.create", w.path("Alpha") + "/databases"}, {"server.databases.update", path + "/rotate-password"}} {
			permission, path := c[0], c[1]
			w.grant("Alpha", w.member, permission)
			res := w.send(t, w.member, http.MethodPost, path, map[string]string{"database": "nether", "remote": "%"})
			withheld(permission+" alone", res)
			var answer object
			res.JSON(t, &answer)
			if got, want := slices.Sorted(maps.Keys(answer.attributes())), []string{"connections_from", "host", "id", "max_connections", "name", "relationships", "username"}; !slices.Equal(got, want) {
				t.Errorf("%s alone: %v, want %v", permission, got, want)
			}
			if res := w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/databases", nil); res.Status != http.StatusForbidden {
				t.Errorf("%s alone lists the databases: %d %s", permission, res.Status, res.Body)
			}
		}

		w.grant("Alpha", w.member, "server.databases.read", "server.databases.view_password")
		if res := w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/databases?include=password", nil); !strings.Contains(string(res.Body), "hidden-password") {
			t.Errorf("with the permission: %d %s", res.Status, res.Body)
		}
		// A database without a usable password is no error of the whole list.
		w.exec(`UPDATE databases.databases SET state = 'rotating'`)
		withheld("rotating", w.send(t, w.member, http.MethodGet, w.path("Alpha")+"/databases?include=password", nil))
	})
}

// An operation that fails answers with its native problem, and one that takes
// too long with operation_pending after 30 seconds. It goes on, and a second
// request does not start it again.
//
// Task: TASK-0531 AC-01
func TestDatabaseOperationWait(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		create := func(name string) paneltest.Response {
			w.waits = nil
			return w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/databases", map[string]string{"database": name, "remote": "%"})
		}
		w.pause = w.fail
		if res := create("broken"); res.Status != http.StatusConflict && res.Status < 500 || !strings.Contains(string(res.Body), "database_host_unavailable") {
			t.Errorf("failed: %d %s", res.Status, res.Body)
		}
		w.pause = nil
		res := create("slow")
		var waited time.Duration
		for _, d := range w.waits {
			waited += d
		}
		if res.Status != http.StatusGatewayTimeout || !strings.Contains(string(res.Body), "operation_pending") || waited != 30*time.Second {
			t.Errorf("slow: %d %s after %s", res.Status, res.Body, waited)
		}
		// The clock counts too: a slow database of the panel makes the wait no longer.
		w.pause = func() { w.Clock.Advance(20 * time.Second) }
		w.exec(`UPDATE servers.servers SET database_limit = 5 WHERE id = $1`, w.servers["Alpha"])
		w.exec(`DELETE FROM platform.rate_counters`)
		if res := create("clock"); res.Status != http.StatusGatewayTimeout || len(w.waits) != 2 {
			t.Errorf("by the clock: %d %s after %d pauses", res.Status, res.Body, len(w.waits))
		}
		if n := w.count(`SELECT count(*) FROM databases.databases`); n != 3 {
			t.Errorf("%d databases", n)
		}
	})
}

// A database is one of the server in the path, and what the panel does not
// accept as a name names the field of the request.
//
// Task: TASK-0531 AC-01 (S-01, S-12, T-A07)
func TestAttackDatabaseOfAnotherServer(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newDatabaseWorld(t, d)
		w.pause = w.succeed("password-of-gamma")
		if res := w.send(t, w.stranger, http.MethodPost, w.path("Gamma")+"/databases", map[string]string{"database": "world", "remote": "%"}); res.Status != http.StatusOK {
			t.Fatalf("%d %s", res.Status, res.Body)
		}
		w.pause = nil
		foreign := w.path("Alpha") + strings.TrimPrefix(w.databasePath(), w.path("Alpha"))
		for name, path := range map[string]string{"of a stranger": foreign, "of nobody": w.path("Alpha") + "/databases/12345678"} {
			for route, res := range map[string]paneltest.Response{
				"rotate": w.send(t, w.owner, http.MethodPost, path+"/rotate-password", nil), "delete": w.send(t, w.owner, http.MethodDelete, path, nil),
			} {
				if res.Status != http.StatusNotFound {
					t.Errorf("%s, a database %s: %d %s", route, name, res.Status, res.Body)
				}
			}
		}
		if n := w.count(`SELECT count(*) FROM databases.operations`); n != 1 {
			t.Errorf("%d operations", n)
		}
		for name, body := range map[string]map[string]string{"database": {"database": "a`; DROP", "remote": "%"}, "remote": {"database": "world", "remote": "'; --"}} {
			if res := w.send(t, w.owner, http.MethodPost, w.path("Alpha")+"/databases", body); res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"`+name+`"`) {
				t.Errorf("%s: %d %s", name, res.Status, res.Body)
			}
		}
	})
}
