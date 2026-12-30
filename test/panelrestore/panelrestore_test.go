// Package panelrestore_test joins the handlers of the panel to the link, the
// store and the revocations of the daemon, and restores the database of the
// panel in between.
package panelrestore_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const (
	snapshotRPC = daemonv1connect.NodeLinkGetRevocationSnapshotProcedure
	specRPC     = daemonv1connect.NodeLinkGetServerProcedure

	offline = daemonv1.ServerState_SERVER_STATE_OFFLINE
	running = daemonv1.ServerState_SERVER_STATE_RUNNING
)

// world is a panel with a server on a node. Its owner and the other user, an
// administrator, have access to it.
type world struct {
	t      *testing.T
	p      *paneltest.Panel
	admin  string
	owner  paneltest.User
	other  paneltest.User
	server string
	node   *node
}

func newWorld(t *testing.T) *world {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{Clock: clock.NewManual(time.Now()), Workers: 4})
	w := &world{t: t, p: p, admin: p.Login(p.CreateUser("admin", true)), owner: p.CreateUser("owner", false), other: p.CreateUser("other", true)}
	d := p.EnrollNode("node")
	w.server, _ = p.CreateServer(w.admin, d.NodeID, w.owner.ID)
	w.node = newNode(t, p, d)
	return w
}

// newPassword revokes the credentials of the user.
func (w *world) newPassword(u paneltest.User) {
	w.t.Helper()
	if err := w.p.App.Auth.SetPassword(w.t.Context(), u.Email, secret.New(u.Password+" 2")); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) head() (head uint64) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(w.t.Context(), "SELECT head FROM authz.revocation_log_head").Scan(&head); err != nil {
		w.t.Fatal(err)
	}
	return head
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), query, args...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
}

// session is one of the user on the server, with the versions that the panel
// has now.
func (w *world) session(u paneltest.User) (s revocation.Session) {
	w.t.Helper()
	s.UserID, s.ServerID = u.ID, w.server
	if err := w.p.Pool.QueryRow(w.t.Context(), "SELECT u.auth_version, s.grant_generation FROM auth.users u, servers.servers s WHERE u.id = $1 AND s.id = $2", u.ID, w.server).
		Scan(&s.AuthVersion, &s.GrantGeneration); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// settled waits until the node has every revocation and the panel every event.
func (w *world) settled() {
	w.t.Helper()
	paneltest.Eventually(w.t, 20*time.Second, "the node and the panel have everything of each other", func() bool {
		last, acked, err := w.node.store.Cursor(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		_, confirmed := w.p.Cursor(w.node.d.NodeID)
		return w.node.authority.Cursor() == w.head() && last == acked && uint64(confirmed) == last //nolint:gosec // seq >= 0
	})
}

// stopQuiet stops the node when it has nothing left to tell the panel. After
// settled, one more event can come: the node stores the one of a revocation
// after its revocation cursor, and a command can arrive twice.
func (w *world) stopQuiet() {
	w.t.Helper()
	for range 20 {
		w.node.stop()
		last, acked, err := w.node.store.Cursor(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		if last == acked {
			return
		}
		w.node.connect()
		w.settled()
	}
	w.t.Fatal("the node always has one more event")
}

// answered waits until the node has answered every command of the panel.
func (w *world) answered() {
	w.t.Helper()
	paneltest.Eventually(w.t, 20*time.Second, "no command is open", func() (done bool) {
		if err := w.p.Pool.QueryRow(w.t.Context(), "SELECT NOT EXISTS (SELECT 1 FROM servers.commands WHERE completed_at IS NULL) AND NOT EXISTS (SELECT 1 FROM authz.revocation_commands WHERE completed_at IS NULL)").Scan(&done); err != nil {
			w.t.Fatal(err)
		}
		return done
	})
}

// stopJobs ends the periodic jobs of the panel, so that only the node causes
// writes. One that runs is cancelled. A job that a write puts in the queue stays
// there.
func (w *world) stopJobs() {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 20*time.Second)
	defer cancel()
	if err := w.p.App.Jobs.StopAndCancel(ctx); err != nil {
		w.t.Fatal(err)
	}
}

// tables are the tables of the panel, with the columns that a restore writes.
func (w *world) tables() map[string]string {
	w.t.Helper()
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT format('%I.%I', n.nspname, c.relname), string_agg(quote_ident(a.attname), ',' ORDER BY a.attnum)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = '' AND n.nspname !~ '^(pg_|information_schema$|dump$)'
		GROUP BY 1`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var name, columns string
		if err := rows.Scan(&name, &columns); err != nil {
			w.t.Fatal(err)
		}
		tables[name] = columns
	}
	if err := rows.Err(); err != nil || len(tables) < 50 {
		w.t.Fatal(len(tables), "tables", err)
	}
	return tables
}

func copyOf(table string) string {
	return "dump." + strings.NewReplacer(".", "__", `"`, "").Replace(table)
}

// dump keeps every row of the panel, and restore brings them back while no node
// is connected, as pg_restore does into the same database.
func (w *world) dump() {
	w.t.Helper()
	var all strings.Builder
	all.WriteString("BEGIN; SET TRANSACTION ISOLATION LEVEL REPEATABLE READ; CREATE SCHEMA dump;")
	for table, columns := range w.tables() {
		fmt.Fprintf(&all, "CREATE TABLE %s AS SELECT %s FROM %s;", copyOf(table), columns, table)
	}
	w.exec(all.String() + "COMMIT")
}

func (w *world) restore() {
	w.t.Helper()
	tables := w.tables()
	var all strings.Builder
	fmt.Fprintf(&all, "BEGIN; SET LOCAL session_replication_role = replica; SET LOCAL lock_timeout = '100ms'; TRUNCATE %s;", joined(tables))
	for table, columns := range tables {
		fmt.Fprintf(&all, "INSERT INTO %s (%s) OVERRIDING SYSTEM VALUE SELECT %s FROM %s;", table, columns, columns, copyOf(table))
	}
	all.WriteString("COMMIT")
	// The panel still runs, and a transaction of it can hold a table that the
	// restore waits for and need one that the restore has. The restore gives all
	// of them back long before PostgreSQL looks for a deadlock, and tries again.
	paneltest.Eventually(w.t, 20*time.Second, "the restore has every table", func() bool {
		_, err := w.p.Pool.Exec(w.t.Context(), all.String())
		var failed *pgconn.PgError
		if errors.As(err, &failed) && failed.Code == "55P03" { // lock_not_available
			return false
		}
		if err != nil {
			w.t.Fatal("restore:", err)
		}
		return true
	})
}

func joined(tables map[string]string) string {
	names := make([]string, 0, len(tables))
	for name := range maps.Keys(tables) {
		names = append(names, name)
	}
	return strings.Join(names, ",")
}

// rows is the content of every table but those of the job queue.
func (w *world) rows() map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for table := range w.tables() {
		if strings.Contains(table, "river_") && !strings.HasSuffix(table, "river_job") {
			continue
		}
		var content string
		if err := w.p.Pool.QueryRow(w.t.Context(), "SELECT coalesce(string_agg(r::text, chr(10) ORDER BY r::text), '') FROM "+table+" r").Scan(&content); err != nil {
			w.t.Fatal(table, err)
		}
		out[table] = content
	}
	return out
}

// node is a halvod without containers: its servers are only in the store.
type node struct {
	t         *testing.T
	p         *paneltest.Panel
	d         *paneltest.Daemon
	client    *link.Client
	store     *store.Store
	authority *revocation.Authority
	log       *paneltest.Logs
	connected chan struct{}
	stop      func()

	mu    sync.Mutex
	calls map[string]int
}

func newNode(t *testing.T, p *paneltest.Panel, d *paneltest.Daemon) *node {
	t.Helper()
	n := &node{t: t, p: p, d: d, log: paneltest.NewLogs(), connected: make(chan struct{}, 1), stop: func() {}, calls: map[string]int{}}
	log := n.log.Logger()
	var err error
	if n.store, err = store.OpenEnrolled(t.Context(), t.TempDir(), store.Enrollment{Epoch: d.Epoch, Key: d.Key.Public().(ed25519.PublicKey)}, log); err != nil { //nolint:forcetypeassert // ed25519 API
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.store.Close() })
	if n.authority, err = revocation.New(t.Context(), n.store, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.authority.Close)
	n.client, err = link.New(enroll.State{NodeID: d.NodeID, Epoch: d.Epoch, Panel: n.proxy(), PanelOrigin: p.URL, SigningKeys: tokens.KeySet{p.Signing.KID: p.Signing.Public}},
		secret.FromBytes(d.Key.Seed()), true, n.store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.client.Close)
	n.client.Backend, n.client.Revocations, n.client.Logger, n.client.System = backend{n.store, n.connected}, n.authority, log, paneltest.System
	n.client.Jitter = func(time.Duration) time.Duration { return time.Millisecond }
	n.client.HelloSettings = n.store.SetNodeSettings
	t.Cleanup(func() { n.stop() })
	return n
}

// proxy counts the calls of the node on their way to the panel.
func (n *node) proxy() string {
	panel, err := url.Parse(n.p.URL)
	if err != nil {
		n.t.Fatal(err)
	}
	forward := &httputil.ReverseProxy{Transport: n.p.H2C.Transport, FlushInterval: -1, ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(panel) }}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.calls[r.URL.Path]++
		n.mu.Unlock()
		forward.ServeHTTP(w, r)
	}))
	s.Config.Protocols = new(http.Protocols)
	s.Config.Protocols.SetHTTP1(true)
	s.Config.Protocols.SetUnencryptedHTTP2(true)
	s.Start()
	n.t.Cleanup(s.Close)
	return s.URL
}

func (n *node) count(rpc string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls[rpc]
}

// connect returns when the node has stored the event of the new connection.
func (n *node) connect() {
	n.t.Helper()
	n.p.Clock.Set(time.Now())
	select {
	case <-n.connected: // of the last connection
	default:
	}
	ctx, cancel := context.WithCancel(n.t.Context())
	done := make(chan error, 1)
	go func() { done <- n.client.Run(ctx) }()
	n.stop = func() {
		n.stop = func() {}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			n.t.Error("link:", err)
		}
	}
	select {
	case <-n.connected:
	case err := <-done:
		done <- err
		n.t.Fatal("link:", err)
	case <-time.After(20 * time.Second):
		n.t.Fatalf("the node does not connect:\n%s\nthe panel:\n%s", start(n.log), start(n.p.Logs))
	}
}

// start is the first part of a log: a node that is refused repeats itself.
func start(l *paneltest.Logs) string {
	s := l.String()
	return s[:min(len(s), 8000)]
}

func (n *node) lastEvent() uint64 {
	n.t.Helper()
	last, _, err := n.store.Cursor(n.t.Context())
	if err != nil {
		n.t.Fatal(err)
	}
	return last
}

// takeSpec does what a command of the panel does to a server of the node.
func (n *node) takeSpec(id string, state daemonv1.ServerState) *daemonv1.ServerSpec {
	n.t.Helper()
	restores := n.store.Restores()
	spec, err := n.client.GetSpec(n.t.Context(), id)
	if err != nil {
		n.t.Fatal(err)
	}
	data, err := proto.Marshal(spec)
	if err != nil {
		n.t.Fatal(err)
	}
	s := &store.Server{ID: id, State: state}
	s.Adopt(data, restores)
	if err = n.store.Commit(n.t.Context(), s, nil, &daemonv1.ServerStateChanged{ServerId: id, State: state, ObservedGeneration: spec.GetGeneration()}); err != nil {
		n.t.Fatal(err)
	}
	return spec
}

func (n *node) stale() bool {
	n.t.Helper()
	servers, err := n.store.Servers(n.t.Context())
	if err != nil || len(servers) != 1 {
		n.t.Fatal(servers, err)
	}
	return n.store.SpecStale(servers[0])
}

// backend has no containers: every command fails.
type backend struct {
	store     *store.Store
	connected chan<- struct{}
}

func (b backend) HelloSnapshot(ctx context.Context) (*daemonv1.HelloRequest, error) {
	servers, _, seq, err := b.store.Snapshot(ctx)
	hello := &daemonv1.HelloRequest{LastEventSeq: seq}
	for _, s := range servers {
		spec, err := s.ServerSpec()
		if err != nil {
			return nil, err
		}
		hello.Servers = append(hello.Servers, &daemonv1.ServerObservation{ServerId: s.ID, State: s.State, ObservedGeneration: spec.GetGeneration()})
		hello.AppliedResources = append(hello.AppliedResources, &daemonv1.AppliedResources{ServerId: s.ID, DiskBytes: 2 << 30, CpuMode: daemonv1.CpuMode_CPU_MODE_SHARED, DiskQuotaMode: daemonv1.DiskQuotaMode_DISK_QUOTA_MODE_PROJECT_QUOTA})
	}
	return hello, err
}

// Reports is called after the node has stored its event and sent what is open.
func (b backend) Reports(context.Context) ([]*daemonv1.ConnectRequest, error) {
	select {
	case b.connected <- struct{}{}:
	default:
	}
	return nil, nil
}

func (backend) Submit(_ context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	return nil, fmt.Errorf("no container for %v", c)
}

// The node was quiet since the dump but for a revocation and a suspension. The
// panel is restored, and its log reaches the cursor of the node again before the
// node is back. The node takes the versions of the restored panel and no longer
// trusts its spec, so a change after the restore applies although it has a lower
// generation.
//
// Task: TASK-0717 AC-01, AC-02, AC-04
func TestRestoredPanel(t *testing.T) {
	w := newWorld(t)
	w.node.connect()
	w.node.takeSpec(w.server, running)
	w.newPassword(w.owner)
	w.settled()
	w.dump()

	w.newPassword(w.owner)
	w.suspend()
	w.exec("UPDATE servers.servers SET generation = generation + 1 WHERE id = $1", w.server)
	held := w.node.takeSpec(w.server, offline)
	if !held.GetSuspended() {
		t.Fatal("setup: the spec is not suspended")
	}
	w.settled()
	w.node.stop()
	cursor := w.node.authority.Cursor()
	if w.node.stale() || w.node.count(snapshotRPC) != 0 {
		t.Fatal("before the restore")
	}

	w.restore()
	before := w.session(w.other)
	for w.head() < cursor {
		w.newPassword(w.other)
	}
	w.exec("UPDATE servers.servers SET name = 'renamed', generation = generation + 1 WHERE id = $1", w.server)
	w.node.connect()
	w.settled()

	if w.node.count(snapshotRPC) != 1 || !w.node.stale() {
		t.Errorf("%d snapshots; the spec is marked: %t", w.node.count(snapshotRPC), w.node.stale())
	}
	if w.node.authority.Check(before) == nil {
		t.Error("the node accepts a credential that the restored panel revoked")
	}
	for _, u := range []paneltest.User{w.owner, w.other} {
		if err := w.node.authority.Check(w.session(u)); err != nil {
			t.Errorf("%s is locked out: %v", u.Username, err)
		}
	}
	got := w.node.takeSpec(w.server, running)
	if got.GetSuspended() || got.GetGeneration() >= held.GetGeneration() || w.node.stale() {
		t.Errorf("suspended %t, generation %d after %d, marked %t", got.GetSuspended(), got.GetGeneration(), held.GetGeneration(), w.node.stale())
	}
	w.settled()
	w.node.stop()

	w.node.connect()
	w.settled()
	if w.node.count(snapshotRPC) != 1 || w.node.stale() {
		t.Errorf("one connection later: %d snapshots, marked %t", w.node.count(snapshotRPC), w.node.stale())
	}
}

func (w *world) suspend() {
	w.t.Helper()
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + w.server + "/suspension", Cookie: w.admin, Body: map[string]any{"suspended": true}}); res.Status != http.StatusOK {
		w.t.Fatal(res.Status, string(res.Body))
	}
}

// Without a restore a connection asks for nothing more than before, whatever the
// log of the panel still has: no snapshot, no spec, and no session ends. The
// node sends one event.
//
// Task: TASK-0717 AC-03
func TestNoRestore(t *testing.T) {
	w := newWorld(t)
	w.node.connect()
	w.node.takeSpec(w.server, running)
	w.settled()
	closed := make(chan error, 1)
	again := func(when string) {
		t.Helper()
		w.stopQuiet()
		specs, last := w.node.count(specRPC), w.node.lastEvent()
		w.node.connect()
		w.settled()
		if got := w.node.count(snapshotRPC); got != 0 {
			t.Errorf("%s: %d snapshots", when, got)
		}
		if got := w.node.count(specRPC) - specs; got != 0 || w.node.stale() {
			t.Errorf("%s: %d specs, marked %t", when, got, w.node.stale())
		}
		if got := w.node.lastEvent() - last; got != 1 {
			t.Errorf("%s: %d events", when, got)
		}
		select {
		case err := <-closed:
			t.Errorf("%s: a session ended: %v", when, err)
		default:
		}
	}
	again("empty log")
	w.newPassword(w.owner)
	w.newPassword(w.other)
	w.answered()
	w.settled()
	s := w.session(w.owner)
	s.Close = func(reason error) { closed <- reason }
	defer w.node.authority.Register(s)()
	again("two entries")
	w.p.Clock.Advance(8 * 24 * time.Hour)
	if err := w.p.App.Revoker.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	var entries int
	if err := w.p.Pool.QueryRow(t.Context(), "SELECT count(*) FROM authz.revocation_log").Scan(&entries); err != nil || entries != 0 {
		t.Fatal("setup: the log is not pruned", entries, err)
	}
	again("pruned log")
	w.node.stop()
	w.newPassword(w.other)
	again("an entry while the node was away")
}

// Only a setting of the node changed after the dump. The node notices the restore
// by the older revision and takes the settings of the restored panel.
//
// Task: TASK-0717 AC-01, AC-02, AC-04
func TestRestoredPanelWithOlderNodeSettings(t *testing.T) {
	w := newWorld(t)
	reserve := func(when string) uint32 {
		t.Helper()
		w.node.connect()
		w.settled()
		w.node.stop()
		s, err := w.node.store.NodeSettings(t.Context())
		if err != nil || s.GetSettingsRevision() == 0 {
			t.Fatalf("%s: %v %v", when, s, err)
		}
		return s.GetMemoryReserveMib()
	}
	w.exec("UPDATE infra.nodes SET memory_reserve_mib = 1500 WHERE id = $1", w.node.d.NodeID)
	if got := reserve("before the dump"); got != 1500 {
		t.Fatal("setup:", got)
	}
	w.node.connect()
	w.node.takeSpec(w.server, running)
	w.settled()
	w.node.stop()
	w.dump()
	w.exec("UPDATE infra.nodes SET memory_reserve_mib = 1700 WHERE id = $1", w.node.d.NodeID)
	if got := reserve("after the dump"); got != 1700 || w.node.stale() {
		t.Fatalf("setup: reserve %d, marked %t", got, w.node.stale())
	}
	w.restore()
	if got := reserve("after the restore"); got != 1500 || !w.node.stale() || w.node.count(snapshotRPC) != 1 {
		t.Errorf("reserve %d, marked %t, %d snapshots", got, w.node.stale(), w.node.count(snapshotRPC))
	}
	if reserve("one connection later"); w.node.count(snapshotRPC) != 1 {
		t.Errorf("%d snapshots", w.node.count(snapshotRPC))
	}
}

// The event with the present state writes nothing to the panel but its number:
// no activity, no job for a webhook or a mail, no time of a state change or of
// the last exit. That is also so for a server that is off.
//
// Task: TASK-0717 AC-03
func TestPresentStateHasNoSideEffect(t *testing.T) {
	for name, state := range map[string]daemonv1.ServerState{"running": running, "offline": offline} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.node.connect()
			w.node.takeSpec(w.server, state)
			w.settled()
			w.node.stop()
			w.node.connect()
			w.settled()
			w.answered()
			w.stopJobs()
			before := w.rows()
			if err := w.node.store.EventAfter(t.Context(), w.node.lastEvent()); err != nil {
				t.Fatal(err)
			}
			w.settled()
			after, changed := w.rows(), 0
			for table, content := range before {
				if after[table] != content {
					changed++
					if table != "nodelink.event_cursors" {
						t.Errorf("%s:\n%s\n%s", table, content, after[table])
					}
				}
			}
			if changed == 0 {
				t.Error("the event did not arrive")
			}
		})
	}
}
