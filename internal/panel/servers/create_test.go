package servers_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

func createBody(nodeID, name string) map[string]any {
	return map[string]any{"name": name, "node_id": nodeID, "egg": "halvo-test-server",
		"limits": map[string]int{"memory_mib": 512, "cpu_percent": 50, "disk_mib": 1024}}
}

func counts(t *testing.T, pool *pgxpool.Pool) (srv, cmd, jobs int) {
	t.Helper()
	ctx := context.Background()
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM servers.servers").Scan(&srv)
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM servers.commands").Scan(&cmd)
	// Only delivery jobs: the RunOnStart periodic jobs are inserted whenever
	// River's leader election finishes, which made a total count flaky.
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM river_job WHERE kind = $1", servers.DeliverCommandArgs{}.Kind()).Scan(&jobs)
	return srv, cmd, jobs
}

// checkingRegistry fails the test if a command is sent while the creating
// transaction is still open or before its row is committed.
type checkingRegistry struct {
	*nodelink.MemRegistry
	pool  *pgxpool.Pool
	inTx  atomic.Bool
	sent  atomic.Int64
	viols atomic.Int64
}

func (r *checkingRegistry) Send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error {
	r.sent.Add(1)
	var n int
	err := r.pool.QueryRow(ctx, "SELECT count(*) FROM servers.commands WHERE id = $1", cmd.GetCommandId()).Scan(&n)
	if r.inTx.Load() || err != nil || n != 1 {
		r.viols.Add(1)
	}
	return r.MemRegistry.Send(ctx, nodeID, cmd)
}

// AC-24: server, command row and River job are written in one transaction;
// a forced rollback leaves none of them; no NodeLink call happens before
// commit.
// AC: SPEC-0001 AC-24
func TestCreateIsTransactional(t *testing.T) {
	t.Parallel()
	reg := &checkingRegistry{MemRegistry: nodelink.NewMemRegistry()}
	p := paneltest.New(t, paneltest.Options{Registry: reg, Workers: 2})
	reg.pool = p.Pool
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("tx")
	d.MustHello(t)
	stream := d.Connect(t)
	// With workers, River's node settings sweep (SPEC-0007 D67, D71) pushes
	// the new node's first revision whenever its periodic job runs, which
	// under load is after Connect. Force that push here so the interleaving
	// is deterministic: the settings command precedes the create command.
	paneltest.Eventually(t, 10*time.Second, "stream registration", func() bool { return reg.Connected(d.NodeID) })
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.node_settings_delivery SET next_attempt_at='epoch' WHERE node_id=$1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	if err := p.App.NodeSettings.Sync(t.Context()); err != nil {
		t.Fatalf("settings push: %v", err)
	}

	s0, c0, j0 := counts(t, p.Pool)
	boom := errors.New("forced rollback")
	p.App.Servers.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		reg.inTx.Store(true)
		var jobs int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM river_job WHERE kind = $1", servers.DeliverCommandArgs{}.Kind()).Scan(&jobs); err != nil || jobs != 1 {
			t.Errorf("job not in the transaction: %d %v", jobs, err)
		}
		return boom
	})
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: createBody(d.NodeID, "rolled-back")})
	reg.inTx.Store(false)
	if res.Status != http.StatusInternalServerError {
		t.Fatalf("forced rollback: %d %s", res.Status, res.Body)
	}
	if s, c, j := counts(t, p.Pool); s != s0 || c != c0 || j != j0 {
		t.Fatalf("rollback left rows: servers %d→%d commands %d→%d jobs %d→%d", s0, s, c0, c, j0, j)
	}

	// The same create commits: all three rows exist and the job delivers the
	// command only after commit.
	p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { reg.inTx.Store(true); return nil })
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: createBody(d.NodeID, "committed")})
	reg.inTx.Store(false)
	p.App.Servers.SetBeforeCommit(nil)
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	if s, c, j := counts(t, p.Pool); s != s0+1 || c != c0+1 || j != j0+1 {
		t.Fatalf("rows after commit: %d %d %d", s, c, j)
	}
	// The forced settings push is on the stream first; the create command
	// still follows, unchanged, as the next command after it.
	if m, err := stream.Next(t); err != nil || m.GetCommand().GetApplyNodeSettings() == nil {
		t.Fatalf("settings push not first: %v %v", m, err)
	}
	m, err := stream.NextIgnoringNodeSettings(t)
	if err != nil || m.GetCommand().GetCreateServer() == nil {
		t.Fatalf("delivered: %v %v", m, err)
	}
	if reg.viols.Load() != 0 || reg.sent.Load() == 0 {
		t.Fatalf("sends %d, violations %d", reg.sent.Load(), reg.viols.Load())
	}
	if exp := m.GetCommand().GetExpiresAt().AsTime(); !exp.Equal(p.Clock.Now().Add(servers.CreateExpiry)) {
		t.Fatalf("create expires_at %v", exp)
	}
}

// AC-25: the same Idempotency-Key and body return the first response
// without a second server; a different body returns 422
// idempotency_key_reused; keys are per caller.
// AC: SPEC-0001 AC-25
func TestIdempotencyKey(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	admin2 := p.Login(p.CreateUser("admin2", true))
	d := p.EnrollNode("idem")
	do := func(cookie, key string, body any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: cookie, Body: body,
			Headers: map[string]string{"Idempotency-Key": key}})
	}
	first := do(admin, "key-1", createBody(d.NodeID, "a"))
	if first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}
	p.Clock.Advance(time.Minute)
	again := do(admin, "key-1", createBody(d.NodeID, "a"))
	if again.Status != http.StatusCreated || !bytes.Equal(again.Body, first.Body) {
		t.Fatalf("replay: %d\n%s\n%s", again.Status, again.Body, first.Body)
	}
	if s, _, _ := counts(t, p.Pool); s != 1 {
		t.Fatalf("servers after replay: %d", s)
	}
	other := do(admin, "key-1", createBody(d.NodeID, "b"))
	if other.Status != http.StatusUnprocessableEntity || other.Code() != "idempotency_key_reused" {
		t.Fatalf("different body: %d %s", other.Status, other.Body)
	}
	// Another caller's key space is separate.
	if res := do(admin2, "key-1", createBody(d.NodeID, "b")); res.Status != http.StatusCreated {
		t.Fatalf("other caller: %d", res.Status)
	}
	// Invalid keys.
	if res := do(admin, "", createBody(d.NodeID, "c")); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("empty key: %d %s", res.Status, res.Body)
	}
	if res := do(admin, strings.Repeat("k", 129), createBody(d.NodeID, "c")); res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("129-byte key: %d", res.Status)
	}
	// Concurrent requests with one key and body create exactly one server.
	before, _, _ := counts(t, p.Pool)
	var wg sync.WaitGroup
	bodies := make([][]byte, 6)
	for i := range bodies {
		wg.Go(func() { bodies[i] = do(admin, "key-race", createBody(d.NodeID, "race")).Body })
	}
	wg.Wait()
	if after, _, _ := counts(t, p.Pool); after != before+1 {
		t.Fatalf("concurrent idempotent creates made %d servers", after-before)
	}
	for _, b := range bodies[1:] {
		if !bytes.Equal(b, bodies[0]) {
			t.Fatalf("concurrent replays differ:\n%s\n%s", b, bodies[0])
		}
	}
}

// An Idempotency-Key replays its response for seven days; the daily job then
// deletes it, and only then the same request creates a second server.
func TestIdempotencyKeyRetention(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("admin", true)
	d := p.EnrollNode("idem")
	create := func(key string) paneltest.Response {
		t.Helper()
		// The clock outlives the session.
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: p.Login(admin),
			Body: createBody(d.NodeID, "a"), Headers: map[string]string{"Idempotency-Key": key}})
		if res.Status != http.StatusCreated {
			t.Fatalf("%s: %d %s", key, res.Status, res.Body)
		}
		return res
	}
	prune := func() {
		t.Helper()
		if err := p.App.Servers.PruneIdempotencyKeys(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	old := create("old")
	p.Clock.Advance(servers.IdempotencyRetention)
	recent := create("recent")
	prune()
	if again := create("old"); !bytes.Equal(again.Body, old.Body) {
		t.Fatalf("the key was gone after exactly seven days:\n%s", again.Body)
	}
	p.Clock.Advance(time.Second)
	prune()
	if again := create("recent"); !bytes.Equal(again.Body, recent.Body) {
		t.Fatalf("a recent key was deleted:\n%s", again.Body)
	}
	if again := create("old"); bytes.Equal(again.Body, old.Body) {
		t.Fatal("an expired key still replays")
	}
	if s, _, _ := counts(t, p.Pool); s != 3 {
		t.Fatalf("%d servers, want 3", s)
	}
}

// AC-33, S-11, D26: a node with 100 servers answers 409 node_full; with 99,
// two parallel creates yield exactly one 201 and one 409.
// AC: SPEC-0001 AC-33
func TestNodeQuota(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("full")
	for i := range servers.MaxServersPerNode - 1 {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: createBody(d.NodeID, "s")})
		if res.Status != http.StatusCreated {
			t.Fatalf("server %d: %d %s", i, res.Status, res.Body)
		}
	}
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	codes := make([]string, 2)
	start := make(chan struct{})
	for i := range statuses {
		wg.Go(func() {
			<-start
			res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: createBody(d.NodeID, "last")})
			statuses[i], codes[i] = res.Status, res.Code()
		})
	}
	close(start)
	wg.Wait()
	created, full := 0, 0
	for i, s := range statuses {
		switch {
		case s == http.StatusCreated:
			created++
		case s == http.StatusConflict && codes[i] == "node_full":
			full++
		}
	}
	if created != 1 || full != 1 {
		t.Fatalf("parallel creates at 99: %v %v", statuses, codes)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: createBody(d.NodeID, "more")})
	if res.Status != http.StatusConflict || res.Code() != "node_full" {
		t.Fatalf("create at 100: %d %s", res.Status, res.Body)
	}
	if s, _, _ := counts(t, p.Pool); s != servers.MaxServersPerNode {
		t.Fatalf("servers %d", s)
	}
}
