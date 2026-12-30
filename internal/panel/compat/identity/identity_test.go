package identity_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/ids"
)

type world struct {
	*identity.Service
	t       *testing.T
	pool    *pgxpool.Pool
	clock   *clock.Manual
	enabled bool
}

func newWorld(t *testing.T, pool *pgxpool.Pool) *world {
	t.Helper()
	w := &world{t: t, pool: pool, clock: clock.NewManual(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)), enabled: true}
	s, err := identity.New(pool, w.clock, func(context.Context) (bool, error) { return w.enabled, nil })
	if err != nil {
		t.Fatal(err)
	}
	w.Service = s
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

func (w *world) sync() {
	w.t.Helper()
	if err := w.Sync(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// numbers are the numbers of a kind that count, by native ID.
func (w *world) numbers(kind identity.Kind) map[string]int64 {
	w.t.Helper()
	export, err := w.Export(w.t.Context(), w.pool)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]int64{}
	for _, e := range export.Entries {
		if e.Kind == kind && e.RetiredAt == nil {
			out[e.NativeID] = e.Number
		}
	}
	return out
}

func (w *world) assign(kind identity.Kind, native string) identity.ID {
	w.t.Helper()
	got, err := w.Assign(w.t.Context(), kind, native)
	if err != nil {
		w.t.Fatal(err)
	}
	return got[native]
}

func (w *world) gone(kind identity.Kind, number int64) {
	w.t.Helper()
	if id, ok, err := w.NativeID(w.t.Context(), kind, number); ok || err != nil {
		w.t.Errorf("%s %d is still %q (%v)", kind, number, id, err)
	}
}

// id is the native ID of the n-th entity of a kind, created n milliseconds
// after the example of RFC 9562.
func id(p ids.Prefix, n int) string {
	native, ok := identity.Native(p, fmt.Sprintf("017f22e2-%04x-7000-8000-000000000000", n))
	if !ok {
		panic("not a native ID")
	}
	return native
}

// entities creates the entities 3, 1 and 2 of every kind, in this order.
func (w *world) entities() {
	w.t.Helper()
	for _, n := range []int{3, 1, 2} {
		w.user(n)
		w.node(n, fmt.Sprintf("zone-%d", n))
		w.egg(n, fmt.Sprintf(`["game-%d"]`, n))
		w.exec("INSERT INTO eggs.egg_variables (egg_id, env_name) VALUES ($1, 'JAR')", id(ids.Egg, n))
		w.exec(`INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning, runtime_state, observed_generation, created_at)
			VALUES ($1, 's', $2, $3, 'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now())`, id(ids.Server, n), id(ids.Node, n), id(ids.User, n))
		w.exec("INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ($1, $2, '10.0.0.1', 25565, now())", id(ids.Alloc, n), id(ids.Node, n))
		w.exec(`WITH credential AS (INSERT INTO databases.host_credentials (host_id, version, admin_user, password, created_at) VALUES ($1, 1, 'halvo', '\x00', now()))
			INSERT INTO databases.hosts (id, name, host, port, display_address, admin_user, credential_version, tls_mode, engine, version, grant_escape, created_at)
			VALUES ($1, $1, $2, 3306, 'db.example.test', 'halvo', 1, 'required', 'mariadb', '11.4', 'escaped', now())`, id(ids.DatabaseHost, n), fmt.Sprintf("db%d.example.test", n))
		w.exec(`INSERT INTO databases.databases (id, host_id, schema, username, state, host_credential_version, created_at)
			VALUES ($1, $2, $3, $4, 'orphaned', 1, now())`, id(ids.Database, n), id(ids.DatabaseHost, n), fmt.Sprintf("sabcdefg%d_game", n), fmt.Sprintf("uabcdefg%d_test", n))
		w.exec(`INSERT INTO schedules.schedules (id, server_id, name, cron, timezone, active, only_when_online, authority_user_id, version, created_at, updated_at)
			VALUES ($1, $2, 's', '0 4 * * *', 'UTC', true, false, $3, 1, now(), now())`, id(ids.Schedule, n), id(ids.Server, n), id(ids.User, n))
		w.exec(`INSERT INTO schedules.tasks (id, schedule_id, sequence, action, payload, offset_seconds, continue_on_failure)
			VALUES ($1, $2, 1, 'power', '{"power":"stop"}', 0, false)`, id(ids.Task, n), id(ids.Schedule, n))
		w.exec("INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, '{server.files.read}', now(), now())",
			id(ids.Subuser, n), id(ids.Server, n), id(ids.User, n))
		w.exec("INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ($1, $1, '/srv' || $2, '/mnt' || $2, now())", id(ids.Mount, n), fmt.Sprintf("/maps-%d", n))
		w.exec("INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ($1, $1, '{admin.health.read}', now(), now())", id(ids.Role, n))
		w.exec(`INSERT INTO webhooks.webhooks (id, scope, name, description, type, endpoint, endpoint_display, events, headers, active, created_at, updated_at)
			VALUES ($1, 'global', 'w', '', 'regular', '\x00', 'https://example.test', '{}', '[]', true, now(), now())`, id(ids.Webhook, n))
	}
}

func (w *world) user(n int) {
	w.t.Helper()
	w.exec("INSERT INTO auth.users (id, username, email, root_admin, created_at) VALUES ($1, $2, $2 || '@example.test', false, now())", id(ids.User, n), fmt.Sprintf("user-%d", n))
}

func (w *world) node(n int, tags ...string) {
	w.t.Helper()
	w.exec("INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at) VALUES ($1, $1, $2, 0, 0, now())", id(ids.Node, n), fmt.Sprintf("https://node%d.example.test", n))
	for _, tag := range tags {
		w.exec("INSERT INTO infra.node_tags (node_id, tag) VALUES ($1, $2)", id(ids.Node, n), tag)
	}
}

func (w *world) egg(n int, tags string) {
	w.t.Helper()
	w.exec("INSERT INTO eggs.eggs (id, version, definition, created_at, updated_at) VALUES ($1, 1, jsonb_build_object('name', $1::text, 'tags', $2::jsonb), now(), now())", id(ids.Egg, n), tags)
}

// prefixes are the native IDs of the kinds that are not a text.
var prefixes = map[identity.Kind]ids.Prefix{
	identity.User: ids.User, identity.Server: ids.Server, identity.Node: ids.Node, identity.Allocation: ids.Alloc, identity.Egg: ids.Egg,
	identity.Database: ids.Database, identity.DatabaseHost: ids.DatabaseHost, identity.Schedule: ids.Schedule, identity.Task: ids.Task,
	identity.Subuser: ids.Subuser, identity.Mount: ids.Mount, identity.Role: ids.Role, identity.Webhook: ids.Webhook,
}

func native(kind identity.Kind, n int) string {
	switch kind {
	case identity.Location:
		return fmt.Sprintf("zone-%d", n)
	case identity.Nest:
		return fmt.Sprintf("game-%d", n)
	case identity.EggVariable:
		return id(ids.Egg, n) + "/JAR"
	default:
		return id(prefixes[kind], n)
	}
}

// The job numbers what exists in the order of creation, more than one batch
// of it, and leaves the numbers alone afterwards. The number of a deleted
// entity is found no longer and never comes back, also when it was the last
// one. Nothing happens while the API is switched off.
//
// Task: TASK-0527 AC-03, AC-06 (SPEC-0016 AC-03, D14)
func TestSync(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	w.enabled = false
	w.entities()
	w.sync()
	for _, kind := range identity.Kinds() {
		if got := w.numbers(kind); len(got) != 0 {
			t.Errorf("%s while the API is switched off: %v", kind, got)
		}
	}
	w.enabled = true
	w.sync()
	first := map[identity.Kind]map[string]int64{}
	for _, kind := range identity.Kinds() {
		got := w.numbers(kind)
		first[kind] = got
		order := slices.Sorted(maps.Keys(got))
		for i, native := range order {
			if got[native] != int64(i+1) {
				t.Errorf("%s %s is number %d, want %d", kind, native, got[native], i+1)
			}
		}
		for n := 1; n <= 3; n++ {
			if _, ok := got[native(kind, n)]; !ok {
				t.Errorf("%s %s has no number: %v", kind, native(kind, n), got)
			}
		}
	}

	const many = identity.Batch*2 + 7
	w.exec("INSERT INTO infra.allocations (id, node_id, ip, port, created_at) SELECT 'alloc_1' || lpad(n::text, 25, '0'), $1, '10.0.0.2', 1024 + n, now() FROM generate_series(1, $2::int) n ORDER BY random()", id(ids.Node, 1), many)
	w.sync()
	if got := w.numbers(identity.Allocation); len(got) != 3+many {
		t.Fatalf("%d allocations have a number", len(got))
	} else {
		for i, native := range slices.Sorted(maps.Keys(got)) {
			if got[native] != int64(i+1) {
				t.Fatalf("allocation %s is number %d, want %d", native, got[native], i+1)
			}
		}
	}

	// Server 3 goes with all that belongs to it, and so does egg 3.
	last := first[identity.Server][native(identity.Server, 3)]
	w.exec("DELETE FROM servers.servers WHERE id = $1", id(ids.Server, 3))
	w.exec("DELETE FROM eggs.eggs WHERE id = $1", id(ids.Egg, 3))
	w.clock.Advance(time.Hour)
	w.sync()
	for _, kind := range []identity.Kind{identity.Server, identity.Schedule, identity.Task, identity.Subuser, identity.Egg, identity.EggVariable, identity.Nest} {
		w.gone(kind, first[kind][native(kind, 3)])
	}
	w.exec(`INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning, runtime_state, observed_generation, created_at)
		VALUES ($1, 's', $2, $3, 'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now())`, id(ids.Server, 4), id(ids.Node, 3), id(ids.User, 3))
	w.sync()
	if got := w.assign(identity.Server, id(ids.Server, 4)); got.Number != last+1 {
		t.Errorf("the server after number %d has number %d", last, got.Number)
	}
	w.gone(identity.Server, last)
	for _, kind := range identity.Kinds() {
		now := w.numbers(kind)
		for n := 1; n <= 2; n++ {
			if native := native(kind, n); now[native] != first[kind][native] {
				t.Errorf("%s %s had the number %d and has %d", kind, native, first[kind][native], now[native])
			}
		}
	}
}

// Fifty first reads at the same time give an entity one number and one
// identifier, also when they read several entities in different orders.
//
// Task: TASK-0527 AC-03 (SPEC-0016 AC-03)
func TestAssignConcurrently(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	servers := make([]string, 20)
	for i := range servers {
		servers[i] = id(ids.Server, i+1)
	}
	results := make([]map[string]identity.ID, 50)
	start := make(chan struct{})
	var readers sync.WaitGroup
	for i := range results {
		readers.Go(func() {
			order := slices.Clone(servers)
			if i%2 == 1 {
				slices.Reverse(order)
			}
			<-start
			got, err := w.Assign(t.Context(), identity.Server, slices.Concat(order[i%7:], order)...)
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		})
	}
	close(start)
	readers.Wait()
	numbers, shorts := map[int64]bool{}, map[string]bool{}
	for _, got := range results[0] {
		numbers[got.Number], shorts[got.Short] = true, true
	}
	if len(results[0]) != len(servers) || len(numbers) != len(servers) || len(shorts) != len(servers) {
		t.Fatalf("%d servers have %d numbers and %d identifiers", len(results[0]), len(numbers), len(shorts))
	}
	for i, got := range results {
		if !maps.EqualFunc(got, results[0], func(a, b identity.ID) bool { return a.Number == b.Number && a.Short == b.Short }) {
			t.Errorf("reader %d got %v, reader 0 got %v", i, got, results[0])
		}
	}
	for native, got := range results[0] {
		for _, reference := range []string{got.Short, uuid(t, native)} {
			if found, ok, err := w.ServerID(t.Context(), reference); found != native || !ok || err != nil {
				t.Errorf("{server} %s is %s (%v)", reference, found, err)
			}
		}
	}
	// One order for all of them, whatever the order of the input: that of the
	// creation. Two readers with different ones could wait for each other.
	reversed, err := w.Assign(t.Context(), identity.User, id(ids.User, 3), id(ids.User, 2), id(ids.User, 1), id(ids.User, 2))
	if err != nil || len(reversed) != 3 {
		t.Fatalf("three users: %v (%v)", reversed, err)
	}
	for n := 1; n <= 3; n++ {
		if got := reversed[id(ids.User, n)].Number; got != int64(n) {
			t.Errorf("user %d has the number %d", n, got)
		}
	}
	if got, err := w.Assign(t.Context(), identity.User); len(got) != 0 || err != nil {
		t.Errorf("no user: %v (%v)", got, err)
	}
}

func uuid(t *testing.T, native string) string {
	t.Helper()
	u, err := identity.UUID(native)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// An identifier that is taken is drawn again, five times at the most.
//
// Task: TASK-0527 AC-06 (D15)
func TestShortIdentifiers(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	for range 200 {
		server, database := w.assign(identity.Server, ids.New(ids.Server)).Short, w.assign(identity.Database, ids.New(ids.Database)).Short
		if len(server) != 8 || strings.Trim(server, "0123456789abcdef") != "" || len(database) != 8 || strings.Trim(database, "0123456789abcdefghijklmnopqrstuvwxyz") != "" {
			t.Fatalf("identifiers %q and %q", server, database)
		}
	}
	drawn, free := 0, 6
	w.SetDraw(func(identity.Kind) string {
		if drawn++; drawn == free {
			return "0000000f"
		}
		return "00000000"
	})
	taken := id(ids.Server, 1)
	free = 0
	if got := w.assign(identity.Server, taken); got.Short != "00000000" {
		t.Fatalf("the first server has %q", got.Short)
	}
	drawn, free = 0, 6
	if got := w.assign(identity.Server, id(ids.Server, 2)); got.Short != "0000000f" || drawn != 6 {
		t.Errorf("%q after %d draws", got.Short, drawn)
	}
	drawn, free = 0, 0
	if got, err := w.Assign(t.Context(), identity.Server, id(ids.Server, 3)); err == nil || drawn != 6 {
		t.Errorf("%v after %d draws", got, drawn)
	}
	// A server and a database may have the same one.
	if got := w.assign(identity.Database, id(ids.Database, 1)); got.Short != "00000000" {
		t.Errorf("the database has %q", got.Short)
	}
	for _, reference := range []string{"", "0000000", "000000000", "0000000F", "0000000e", "../../..", "%30000000", taken, uuid(t, taken)[:35]} {
		if got, ok, err := w.ServerID(t.Context(), reference); ok || err != nil {
			t.Errorf("{server} %q is %s (%v)", reference, got, err)
		}
	}
	// The identifier of a deleted server ends with its number.
	if err := w.Retire(t.Context(), identity.Server, taken); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := w.ServerID(t.Context(), "00000000"); ok || err != nil {
		t.Errorf("a deleted server is still %s (%v)", got, err)
	}
}

// A location is a tag: it keeps its number while no node has it and gets it
// back, it can be there before a node, and a new name takes the number along.
// Nodes without a tag are in the location untagged.
//
// Task: TASK-0527 AC-06 (D16)
func TestLocations(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	ctx, long := t.Context(), "Falkenstein, DE"
	w.node(1, "eu", "fast")
	w.sync()
	numbers := w.numbers(identity.Location)
	if len(numbers) != 2 {
		t.Fatalf("locations: %v", numbers)
	}
	known, err := w.Assign(ctx, identity.Location, "fast", "eu")
	if err != nil {
		t.Fatal(err)
	}
	if tag, got, ok := identity.Lowest(known, []string{"fast", "eu"}); !ok || tag != "eu" || got.Number != numbers["eu"] {
		t.Errorf("the location of the node is %s, number %d", tag, got.Number)
	}
	if tag, _, ok := identity.Lowest(known, nil); ok {
		t.Errorf("no tag has the location %s", tag)
	}

	w.exec("DELETE FROM infra.node_tags")
	w.sync()
	w.gone(identity.Location, numbers["eu"])
	if got, ok, err := w.NativeID(ctx, identity.Location, 3); !ok || got != identity.Untagged || err != nil {
		t.Errorf("location 3 is %q, %v (%v)", got, ok, err)
	}
	w.exec("INSERT INTO infra.node_tags (node_id, tag) VALUES ($1, 'eu')", id(ids.Node, 1))
	if got := w.assign(identity.Location, "eu"); got.Number != numbers["eu"] {
		t.Errorf("eu came back as number %d", got.Number)
	}
	w.sync()
	w.gone(identity.Location, 3)
	if got, ok, _ := w.NativeID(ctx, identity.Location, numbers["eu"]); !ok || got != "eu" {
		t.Errorf("location %d is %q", numbers["eu"], got)
	}

	in := func(fn func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, w.pool, fn); err != nil {
			t.Fatal(err)
		}
	}
	in(func(tx pgx.Tx) error { return w.SaveLocation(ctx, tx, "us", nil) })
	w.sync()
	us := w.numbers(identity.Location)["us"]
	in(func(tx pgx.Tx) error { return w.SaveLocation(ctx, tx, "us", &long) })
	if got, err := w.Locations(ctx); err != nil || len(got) != 1 || got[0].Tag != "us" || *got[0].Long != long || !got[0].CreatedAt.Equal(w.clock.Now()) || us != 4 {
		t.Errorf("locations: %+v, number %d (%v)", got, us, err)
	}
	// fast was once number 2, so 2 stays retired when us takes its name.
	in(func(tx pgx.Tx) error { return w.RenameLocation(ctx, tx, "us", "fast", &long) })
	w.sync()
	w.gone(identity.Location, numbers["fast"])
	if got := w.numbers(identity.Location); got["fast"] != us || len(got) != 2 {
		t.Errorf("after the new name: %v", got)
	}
	if got := w.assign(identity.Location, "us"); got.Number != 5 {
		t.Errorf("a new location us has the number %d", got.Number)
	}
	in(func(tx pgx.Tx) error { return w.DeleteLocation(ctx, tx, "fast") })
	w.gone(identity.Location, us)
	if got, err := w.Locations(ctx); err != nil || len(got) != 0 {
		t.Errorf("locations: %+v (%v)", got, err)
	}
}

// Eggs without a tag are in one nest too, and an egg is in every nest of its
// tags.
//
// Task: TASK-0527 AC-06 (D16)
func TestNests(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	w.egg(1, `["proxy", "Minecraft: Java"]`)
	w.egg(2, `["proxy"]`)
	w.sync()
	want := map[string]int64{"Minecraft: Java": 1, "proxy": 2}
	if got := w.numbers(identity.Nest); !maps.Equal(got, want) {
		t.Fatalf("nests: %v", got)
	}
	w.egg(3, `[]`)
	w.egg(4, `null`)
	w.sync()
	want[identity.Untagged] = 3
	if got := w.numbers(identity.Nest); !maps.Equal(got, want) {
		t.Errorf("nests: %v", got)
	}
}

// The native ID of a variable of an egg is the name of the variable, so one
// that is removed and added again is the same one and has its number back,
// whether the job or a request sees it first.
//
// Task: TASK-0527 AC-02 (D14)
func TestReturnedVariables(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	w.egg(1, `[]`)
	jar := id(ids.Egg, 1) + "/JAR"
	add := func() { w.exec("INSERT INTO eggs.egg_variables (egg_id, env_name) VALUES ($1, 'JAR')", id(ids.Egg, 1)) }
	add()
	w.sync()
	number := w.numbers(identity.EggVariable)[jar]
	for who, back := range map[string]func(){"the job": w.sync, "a request": func() { w.assign(identity.EggVariable, jar) }} {
		w.exec("DELETE FROM eggs.egg_variables WHERE egg_id = $1", id(ids.Egg, 1))
		w.sync()
		w.gone(identity.EggVariable, number)
		add()
		back()
		if got, ok, err := w.NativeID(t.Context(), identity.EggVariable, number); err != nil || !ok || got != jar || number == 0 {
			t.Errorf("%s: number %d leads to %q, %v (%v)", who, number, got, ok, err)
		}
	}
}

// The vectors come from Python's uuid, base64 and hashlib.
//
// Task: TASK-0527 AC-06 (D15)
func TestDerivedIdentifiers(t *testing.T) {
	if got, err := identity.ServerIdentifier("srv_01fwhe4ydgfk1shh6w1g60eecf"); err != nil || got != "serv_af7sfytzwb6mhgge3qgaybzzr4" {
		t.Errorf("server identifier %s (%v)", got, err)
	}
	if got, err := identity.ServerIdentifier("srv_"); err == nil {
		t.Errorf("no server has the identifier %s", got)
	}
	if got := identity.ActivityID("act_01fwhe4ydgfk1shh6w1g60eecf"); got != "1bbf57817ba1b71402600f70d64570f7848f09ed" {
		t.Errorf("activity ID %s", got)
	}
	for tag, want := range map[string]string{
		"minecraft": "e46bcd93-c8de-5506-89f1-6b2f3fd4e220", identity.Untagged: "67e0f931-1450-51e6-b9ba-3fd7055dceea", "Süß & groß": "39180d35-714c-5e95-aaab-cceef3ca51ab",
	} {
		if got := identity.NestUUID(tag); got != want {
			t.Errorf("nest %q has the UUID %s, want %s", tag, got, want)
		}
	}
}

// An export, written as JSON and imported into an empty panel, keeps every
// number, identifier, time and location, and the next numbers are above all
// of them, also above a retired one. A second import changes nothing.
//
// Task: TASK-0527 AC-06 (SPEC-0016 AC-03, D17)
func TestExportImport(t *testing.T) {
	t.Parallel()
	source := newWorld(t, paneltest.Pool(t))
	source.entities()
	source.sync()
	long := "Falkenstein, DE"
	if err := pgx.BeginFunc(t.Context(), source.pool, func(tx pgx.Tx) error { return source.SaveLocation(t.Context(), tx, "eu", &long) }); err != nil {
		t.Fatal(err)
	}
	source.clock.Advance(time.Hour)
	source.exec("DELETE FROM servers.servers WHERE id = $1", id(ids.Server, 3))
	source.sync()
	export, err := source.Export(t.Context(), source.pool)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	decode := func() (out identity.Export) {
		t.Helper()
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	target := newWorld(t, paneltest.Pool(t))
	imported := func(e identity.Export) error {
		return pgx.BeginFunc(t.Context(), target.pool, func(tx pgx.Tx) error { return target.Import(t.Context(), tx, e) })
	}
	dump := func() string {
		t.Helper()
		e, err := target.Export(t.Context(), target.pool)
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for range 2 {
		if err := imported(decode()); err != nil {
			t.Fatal(err)
		}
		if got := dump(); got != string(encoded) {
			t.Fatalf("the export came back as\n%s\nwant\n%s", got, encoded)
		}
	}
	renamed := "Helsinki, FI"
	if err := pgx.BeginFunc(t.Context(), target.pool, func(tx pgx.Tx) error { return target.SaveLocation(t.Context(), tx, "eu", &renamed) }); err != nil {
		t.Fatal(err)
	}
	if err := imported(decode()); err != nil {
		t.Fatal(err)
	}
	if got, err := target.Locations(t.Context()); err != nil || len(got) != 1 || got[0].Long == nil || *got[0].Long != renamed {
		t.Errorf("an import over the location eu with another name: %+v (%v)", got, err)
	}
	target.gone(identity.Server, 3)
	highest := map[identity.Kind]int64{}
	for _, e := range export.Entries {
		highest[e.Kind] = max(highest[e.Kind], e.Number)
	}
	for _, kind := range identity.Kinds() {
		var next int64
		if err := target.pool.QueryRow(t.Context(), "SELECT last_value FROM compat.legacy_ids_"+string(kind)).Scan(&next); err != nil || next != highest[kind]+1 {
			t.Errorf("the sequence of %s is at %d (%v), the highest number was %d", kind, next, err, highest[kind])
		}
		if got := target.assign(kind, "new"); got.Number != highest[kind]+1 || highest[kind] < 3 {
			t.Errorf("the next %s has the number %d, the highest was %d", kind, got.Number, highest[kind])
		}
	}

	before := dump()
	change := func(fn func(*identity.Entry)) identity.Export {
		e := decode()
		fn(&e.Entries[slices.IndexFunc(e.Entries, func(e identity.Entry) bool { return e.Kind == identity.Server && e.Number == 1 })])
		return e
	}
	twice := decode()
	twice.Entries = append(twice.Entries, twice.Entries[0])
	alive := decode()
	for i := range alive.Entries {
		alive.Entries[i].RetiredAt = nil
	}
	short := func(s string) *string { return &s }
	for what, e := range map[string]identity.Export{
		"an entry twice":                twice,
		"a retired number that counts":  alive,
		"the number of another entity":  change(func(e *identity.Entry) { e.NativeID = "srv_other" }),
		"an entity with another number": change(func(e *identity.Entry) { e.Number = 100 }),
		"a server with another short":   change(func(e *identity.Entry) { e.Short = short("ffffffff") }),
		"a taken short identifier": change(func(e *identity.Entry) {
			e.Number, e.NativeID = 100, "srv_other"
		}),
		"an unknown kind": change(func(e *identity.Entry) { e.Kind = "backup" }),
		"the number 0":    change(func(e *identity.Entry) { e.Number = 0 }),
		"a number that no client reads": change(func(e *identity.Entry) {
			e.Number, e.NativeID, e.Short = 1<<53, "srv_other", short("ffffffff")
		}),
	} {
		if err := imported(e); !errors.Is(err, identity.ErrImport) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := dump(); got != before {
		t.Errorf("a refused import changed the numbers:\n%s\nwant\n%s", got, before)
	}

	// Within an export alone.
	fresh := newWorld(t, paneltest.Pool(t))
	entry := identity.Entry{Kind: identity.Server, Number: 1, NativeID: "a", Short: short("00000000"), CreatedAt: fresh.clock.Now()}
	for what, other := range map[string]identity.Entry{
		"number": {Kind: identity.Server, Number: 1, NativeID: "b", Short: short("00000001")},
		"entity": {Kind: identity.Server, Number: 2, NativeID: "a", Short: short("00000001")},
		"short":  {Kind: identity.Server, Number: 2, NativeID: "b", Short: short("00000000")},
	} {
		err := pgx.BeginFunc(t.Context(), fresh.pool, func(tx pgx.Tx) error {
			return fresh.Import(t.Context(), tx, identity.Export{Entries: []identity.Entry{entry, other}})
		})
		if !errors.Is(err, identity.ErrImport) {
			t.Errorf("the same %s twice: %v", what, err)
		}
	}
}

// The runtime login of an installation with two logins owns nothing and still
// numbers, exports and imports.
//
// Task: TASK-0527 AC-06 (SPEC-0008 D62)
func TestRuntimeLogin(t *testing.T) {
	t.Parallel()
	runtime, _ := paneltest.TwoLoginDatabaseURL(t)
	w := newWorld(t, paneltest.PoolFor(t, runtime))
	w.user(1)
	w.sync()
	if got := w.numbers(identity.User); got[id(ids.User, 1)] != 1 {
		t.Errorf("users: %v", got)
	}
	err := pgx.BeginFunc(t.Context(), w.pool, func(tx pgx.Tx) error {
		e, err := w.Export(t.Context(), tx)
		if err != nil {
			return err
		}
		return w.Import(t.Context(), tx, e)
	})
	if err != nil {
		t.Error(err)
	}
}

// A link into the web interface of the other panels leads to the page of the
// same entity; every other path, and an entity that is gone, leads nowhere.
//
// Task: TASK-0527 AC-06 (D36)
func TestLink(t *testing.T) {
	t.Parallel()
	w := newWorld(t, paneltest.Pool(t))
	server, user := id(ids.Server, 1), id(ids.User, 1)
	short := w.assign(identity.Server, server).Short
	w.assign(identity.User, user)
	w.assign(identity.Server, id(ids.Server, 2))
	if err := w.Retire(t.Context(), identity.Server, id(ids.Server, 2)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/server/" + short: "/servers/" + server, "/server/" + short + "/": "/servers/" + server, "/server/" + short + "/files/edit": "/servers/" + server,
		"/server/" + uuid(t, server): "/servers/" + server, "/admin/servers/view/1": "/admin/servers/" + server, "/admin/servers/1/edit": "/admin/servers/" + server,
		"/admin/users/view/1": "/admin/users/" + user,
		// Everything else.
		"/": "", "/server": "", "/server/": "", "/server/ffffffff0": "", "/server/" + server: "", "/admin/servers/view/2": "", "/admin/servers/view/3": "", "/admin/users/view/2": "",
		"/admin/servers/view/01": "", "/admin/servers/view/+1": "", "/admin/servers/view/-1": "", "/admin/servers/view/99999999999999999999": "", "/admin/servers/view/1/details": "",
		"/admin/servers/" + server: "", "/admin/servers/" + server + "/edit": "", "/admin/users/1/edit": "", "/admin/servers/view/": "", "/admin/nodes/view/1": "",
	} {
		page, ok, err := w.Link(t.Context(), path)
		if err != nil || ok != (want != "") || ok && page != want {
			t.Errorf("%s leads to %q, %v (%v), want %q", path, page, ok, err, want)
		}
	}
}
