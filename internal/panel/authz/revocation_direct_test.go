package authz_test

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	authzjobs "github.com/halvo/halvo/internal/panel/authz/jobs"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

type fixedNodes []string

func (n fixedNodes) EnrolledNodeIDs(context.Context, db.DBTX) ([]string, error) { return n, nil }
func (fixedNodes) LockNodesShare(context.Context, pgx.Tx, []string) error       { return nil }

type sent struct{ node, command string }

// nodeStreams stands in for the streams of the nodes. A node in stuck does not
// take a command until its attempt is given up.
type nodeStreams struct {
	got    chan sent
	before func(node string)
	stuck  map[string]bool
	// The nodes in offline are not connected, and with fail none is.
	offline map[string]bool
	fail    atomic.Bool

	open, most     atomic.Int32
	held, mostHeld atomic.Int32 // the same for the nodes in stuck
}

// count adds an open attempt and keeps the highest number of them.
func count(open, most *atomic.Int32) {
	n := open.Add(1)
	for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
	}
}

func (s *nodeStreams) Send(ctx context.Context, node string, cmd *daemonv1.Command) error {
	count(&s.open, &s.most)
	defer s.open.Add(-1)
	if s.before != nil {
		s.before(node)
	}
	if s.stuck[node] {
		count(&s.held, &s.mostHeld)
		defer s.held.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	}
	if s.fail.Load() || s.offline[node] {
		return nodelink.ErrNotConnected
	}
	s.got <- sent{node, cmd.GetCommandId()}
	return nil
}

func (s *nodeStreams) next(t *testing.T) sent {
	t.Helper()
	select {
	case x := <-s.got:
		return x
	case <-time.After(20 * time.Second):
		t.Fatal("no delivery within 20 s")
		return sent{}
	}
}

type jobInserter struct{ *river.Client[pgx.Tx] }

func (i jobInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	_, err := i.Client.InsertTx(ctx, tx, args, opts)
	return err
}

type directWorld struct {
	t       *testing.T
	p       *paneltest.Panel
	user    string
	version int64
	r       *authz.Revoker
	s       *nodeStreams
}

// newDirectWorld is a revoker with its own nodes on a panel that runs no jobs.
func newDirectWorld(t *testing.T, o paneltest.Options, nodes ...string) *directWorld {
	t.Helper()
	p := paneltest.New(t, o)
	jobs, err := river.NewClient(riverpgxv5.New(p.Pool), &river.Config{Logger: p.Logs.Logger()})
	if err != nil {
		t.Fatal(err)
	}
	s := &nodeStreams{got: make(chan sent, 4096)}
	r, err := authz.NewRevoker(authz.RevokerDeps{Pool: p.Pool, Clock: p.Clock, Logger: p.Logs.Logger(), Inserter: jobInserter{jobs}, Nodes: fixedNodes(nodes), Sender: s})
	if err != nil {
		t.Fatal(err)
	}
	return &directWorld{t: t, p: p, user: p.CreateUser("member", false).ID, version: 1, r: r, s: s}
}

// listen runs the direct delivery and returns once it listens, and a function
// that stops it.
func (w *directWorld) listen(change func(d *authz.DirectDelivery)) (stop func()) {
	w.t.Helper()
	stop = w.run(change)
	w.listening()
	return stop
}

func (w *directWorld) run(change func(d *authz.DirectDelivery)) (stop func()) {
	w.t.Helper()
	d := authz.NewDirectDelivery(w.r)
	if change != nil {
		change(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	stop = func() { cancel(); paneltest.Wait(w.t, done) }
	w.t.Cleanup(stop)
	return stop
}

func (w *directWorld) listening() {
	w.t.Helper()
	w.eventually("the listener is connected", func() bool { return w.listener() != 0 })
}

// listener is the backend of the listening connection, 0 without one.
func (w *directWorld) listener() (pid int) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT coalesce(max(pid), 0) FROM pg_stat_activity
 WHERE datname = current_database() AND state = 'idle' AND query = 'LISTEN `+authz.RevocationChannel+`'`).Scan(&pid); err != nil {
		w.t.Fatal(err)
	}
	return pid
}

func (w *directWorld) eventually(what string, ok func() bool) {
	w.t.Helper()
	paneltest.Eventually(w.t, 20*time.Second, what, ok)
}

func (w *directWorld) revoke() {
	w.t.Helper()
	w.version++
	if err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error { return w.r.RevokeUser(w.t.Context(), tx, w.user, w.version) }); err != nil {
		w.t.Fatal(err)
	}
}

// commands are the revocation commands in one of the states.
func (w *directWorld) commands(status ...string) (list []string) {
	w.t.Helper()
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT id FROM authz.revocation_commands WHERE status = ANY($1) ORDER BY seq, id`, status)
	if err != nil {
		w.t.Fatal(err)
	}
	if list, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		w.t.Fatal(err)
	}
	return list
}

func (w *directWorld) jobs(state string) (n int) {
	w.t.Helper()
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT count(*) FROM river_job WHERE kind = 'authz.deliver_revocation' AND state::text = $1 AND queue = $2`,
		state, authz.RevocationQueue).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

type blockerArgs struct {
	N int `json:"n"`
}

func (blockerArgs) Kind() string { return "test.blocker" }

type blocker struct {
	river.WorkerDefaults[blockerArgs]
	started chan struct{}
	release chan struct{}
}

func (b *blocker) Work(ctx context.Context, _ *river.Job[blockerArgs]) error {
	b.started <- struct{}{}
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// work runs the job queues, each of the busy ones full of other jobs.
func (w *directWorld) work(busy ...string) {
	w.t.Helper()
	b := &blocker{started: make(chan struct{}, 64), release: make(chan struct{})}
	workers := river.NewWorkers()
	river.AddWorker(workers, b)
	authzjobs.Register(workers, w.r)
	client, err := river.NewClient(riverpgxv5.New(w.p.Pool), &river.Config{Logger: w.p.Logs.Logger(), Workers: workers, TestOnly: true,
		Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 2}, authz.RevocationQueue: authz.RevocationQueueConfig()}})
	if err != nil {
		w.t.Fatal(err)
	}
	want := 0
	for _, queue := range busy {
		if queue == river.QueueDefault {
			want += 2
		} else {
			want += authz.RevocationQueueConfig().MaxWorkers
		}
		for i := range 20 {
			if _, err := client.Insert(w.t.Context(), blockerArgs{N: i}, &river.InsertOpts{Queue: queue}); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	if err := client.Start(context.Background()); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() {
		close(b.release)
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = client.StopAndCancel(stop)
	})
	for range want {
		paneltest.Wait(w.t, b.started)
	}
}

// Every worker is busy with other jobs and stays so: the node gets the
// revocation, and its job has not even started.
//
// Task: TASK-0659 AC-01
func TestRevocationIsDeliveredWithoutAJob(t *testing.T) {
	t.Parallel()
	node := ids.New(ids.Node)
	w := newDirectWorld(t, paneltest.Options{}, node)
	w.work(river.QueueDefault, authz.RevocationQueue)
	w.listen(nil)
	for range 3 {
		w.revoke()
		got := w.s.next(t)
		w.eventually("the command is marked sent", func() bool { return slices.Contains(w.commands("sent"), got.command) })
		if got.node != node {
			t.Fatalf("delivered to %s", got.node)
		}
	}
	if n := w.jobs("available"); n != 3 {
		t.Fatalf("%d of 3 jobs wait", n)
	}
}

// Without the direct attempt the job still has a queue of its own: a full
// default queue does not hold it up.
//
// Task: TASK-0659 AC-01
func TestRevocationJobHasItsOwnQueue(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	w.work(river.QueueDefault)
	w.revoke()
	if got := w.s.next(t); !slices.Equal([]string{got.command}, w.commands("pending", "sent")) {
		t.Fatalf("delivered %s", got.command)
	}
}

// Without the direct attempt the jobs of all nodes share the queue. Many
// nodes that are offline, whose jobs try again every second, and some that are
// slow to take their command do not hold up an online one.
//
// Task: TASK-0659 AC-01
func TestOfflineNodesDoNotHoldUpTheQueue(t *testing.T) {
	t.Parallel()
	const slow, offline = 3, 50
	nodes := make(fixedNodes, slow+offline)
	for i := range nodes {
		nodes[i] = ids.New(ids.Node)
	}
	w := newDirectWorld(t, paneltest.Options{}, nodes...)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	var held atomic.Int32
	w.s.offline = map[string]bool{}
	for _, id := range nodes[slow:] {
		w.s.offline[id] = true
	}
	w.s.before = func(node string) {
		if slices.Contains(nodes[:slow], node) {
			held.Add(1)
			<-hold
		}
	}
	w.work()
	w.revoke()
	w.eventually("the slow nodes hold their jobs", func() bool { return held.Load() == slow })
	online := ids.New(ids.Node)
	w.r.Nodes = fixedNodes{online}
	for range 3 {
		w.revoke()
		if got := w.s.next(t); got.node != online {
			t.Fatalf("delivered to %s", got.node)
		}
	}
}

// The job delivers what the direct attempt could not: the node was not
// connected, or the panel stopped right after the commit. A revocation that
// is rolled back is never announced.
//
// Task: TASK-0659 AC-02
func TestRevocationJobIsTheSafetyNet(t *testing.T) {
	t.Parallel()
	t.Run("the direct attempt fails", func(t *testing.T) {
		t.Parallel()
		w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
		tried := make(chan struct{}, 8)
		w.s.before = func(string) { tried <- struct{}{} }
		w.s.fail.Store(true)
		stop := w.listen(nil)
		w.revoke()
		paneltest.Wait(t, tried)
		stop()
		if open := w.commands("pending"); len(open) != 1 || w.jobs("available") != 1 {
			t.Fatalf("pending %v, %d jobs", open, w.jobs("available"))
		}
		w.s.fail.Store(false)
		w.work()
		w.s.next(t)
	})
	t.Run("the panel stops after the commit", func(t *testing.T) {
		t.Parallel()
		w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
		w.revoke()
		open := w.commands("pending")
		w.listen(nil) // the next start: nothing announces the old command
		w.work()
		if got := w.s.next(t); !slices.Equal(open, []string{got.command}) {
			t.Fatalf("delivered %s, want %v", got.command, open)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		t.Parallel()
		w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
		w.listen(nil)
		undo := errors.New("undo")
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return errors.Join(w.r.RevokeUser(t.Context(), tx, w.user, 9), undo)
		}); !errors.Is(err, undo) {
			t.Fatal(err)
		}
		w.revoke()
		if got := w.s.next(t); !slices.Equal([]string{got.command}, w.commands("pending", "sent")) || len(w.s.got) != 0 {
			t.Fatalf("delivered %s first", got.command)
		}
	})
}

// The direct attempt and the job hand over the same command at the same
// moment. Neither fails, the node gets one command ID twice, and after its two
// answers the command has succeeded once and is not sent again.
//
// Task: TASK-0659 AC-03
func TestRevocationDeliveredTwiceAtOnce(t *testing.T) {
	t.Parallel()
	node := ids.New(ids.Node)
	w := newDirectWorld(t, paneltest.Options{}, node)
	both := make(chan struct{})
	var in atomic.Int32
	w.s.before = func(string) {
		if in.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(20 * time.Second):
			t.Error("the two deliveries did not overlap")
		}
	}
	w.listen(nil)
	w.revoke()
	w.eventually("the direct attempt is sending", func() bool { return in.Load() == 1 })
	id := w.commands("pending")[0]
	if out, err := w.r.Deliver(t.Context(), id); err != nil || out.Done || out.Retry != authz.RevocationResendAfter {
		t.Fatalf("the job's delivery: %+v %v", out, err)
	}
	if a, b := w.s.next(t), w.s.next(t); a != b || a != (sent{node, id}) {
		t.Fatalf("delivered %v and %v", a, b)
	}
	// A third attempt leaves the node its time to answer.
	if out, err := w.r.Deliver(t.Context(), id); err != nil || out.Done || out.Retry <= 0 || in.Load() != 2 {
		t.Fatalf("right after: %+v %v, %d sent", out, err, in.Load())
	}
	for range 2 {
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			if found, err := w.r.ApplyAccepted(t.Context(), tx, node, id, nil); err != nil || !found {
				return errors.Join(err, errors.New("not accepted"))
			}
			found, err := w.r.ApplyResult(t.Context(), tx, node, id, nil)
			if !found {
				return errors.Join(err, errors.New("no result"))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	w.p.Clock.Advance(authz.RevocationResendAfter)
	if out, err := w.r.Deliver(t.Context(), id); err != nil || !out.Done || in.Load() != 2 || !slices.Equal(w.commands("succeeded"), []string{id}) {
		t.Fatalf("at the end: %+v %v, %d sent", out, err, in.Load())
	}
}

// A node that takes no command holds one attempt. The other nodes get theirs
// meanwhile, and the next revocations of that node are left to their jobs.
//
// Task: TASK-0659 AC-01
func TestStuckNodeDoesNotHoldUpOthers(t *testing.T) {
	t.Parallel()
	stuck := ids.New(ids.Node)
	w := newDirectWorld(t, paneltest.Options{})
	w.s.stuck = map[string]bool{stuck: true}
	w.listen(nil)
	for range 20 {
		other := ids.New(ids.Node)
		w.r.Nodes = fixedNodes{stuck, other}
		w.revoke()
		if got := w.s.next(t); got.node != other {
			t.Fatalf("delivered to %s", got.node)
		}
	}
	if n := w.s.mostHeld.Load(); n != 1 {
		t.Errorf("%d attempts at once for the stuck node, want 1", n)
	}
	if n := w.jobs("available"); n != 40 {
		t.Fatalf("%d jobs, want one for every command", n)
	}
}

// A burst is delivered by a few attempts at a time; what does not fit is
// dropped and still has its job.
//
// Task: TASK-0659 AC-02
func TestRevocationBurstIsBounded(t *testing.T) {
	t.Parallel()
	const workers, backlog, burst = 4, 256, 600
	nodes := make([]string, workers+burst)
	for i := range nodes {
		nodes[i] = ids.New(ids.Node)
	}
	w := newDirectWorld(t, paneltest.Options{}, nodes[:workers]...)
	hold := make(chan struct{})
	w.s.before = func(string) { <-hold }
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	w.listen(nil)
	w.revoke()
	w.eventually("every attempt is taken", func() bool { return w.s.open.Load() == workers })
	w.r.Nodes = fixedNodes(nodes[workers:])
	w.revoke()
	w.eventually("the rest is dropped", func() bool {
		return strings.Count(w.p.Logs.String(), "left to its job: too many at once") == burst-backlog
	})
	release()
	seen := map[string]bool{}
	for range workers + backlog {
		seen[w.s.next(t).node] = true
	}
	if n := w.s.most.Load(); n != workers || len(seen) != workers+backlog {
		t.Errorf("%d attempts at once for %d nodes", n, len(seen))
	}
	w.work()
	w.eventually("the jobs deliver the others", func() bool {
		for len(w.s.got) > 0 {
			seen[(<-w.s.got).node] = true
		}
		return len(seen) == len(nodes)
	})
}

// The payload of a notification is only a hint. Garbage and unknown commands
// do nothing, and the listener goes on. Garbage is logged at most once a
// minute and never with what it says.
//
// Task: TASK-0659 AC-01
func TestRevocationAnnouncementIsUntrusted(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	w.listen(nil)
	malformed := []string{"", "x", "'; DROP TABLE authz.revocation_commands; --", ids.New(ids.Node), strings.Repeat("a", 7999)}
	for lines := 1; lines <= 2; lines++ {
		for _, payload := range append(malformed, ids.New(ids.Command)) {
			if _, err := w.p.Pool.Exec(t.Context(), `SELECT pg_notify($1, $2)`, authz.RevocationChannel, payload); err != nil {
				t.Fatal(err)
			}
		}
		w.revoke()
		if got := w.s.next(t); !ids.Valid(ids.Command, got.command) || len(w.s.got) != 0 {
			t.Fatalf("delivered %+v", got)
		}
		log := w.p.Logs.String()
		if n := strings.Count(log, "Ignored a malformed announcement"); n != lines {
			t.Errorf("%d lines after minute %d", n, lines)
		}
		for _, payload := range malformed[2:] {
			if strings.Contains(log, payload) {
				t.Errorf("the log holds %.50q", payload)
			}
		}
		w.p.Clock.Advance(time.Minute)
	}
}

// An outage of the listening connection is logged once however often the panel
// tries, with a growing pause, and the direct delivery then works again. What
// was committed meanwhile is the jobs' work.
//
// Task: TASK-0659 AC-02
func TestDirectDeliveryReconnects(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	pauses := make(chan time.Duration, 64)
	goOn := make(chan struct{})
	var broken atomic.Bool
	w.listen(func(d *authz.DirectDelivery) {
		connect := d.Connect
		d.Connect = func(ctx context.Context) (*pgx.Conn, error) {
			if broken.Load() {
				return nil, errors.New("connection refused")
			}
			return connect(ctx)
		}
		d.Wait = func(ctx context.Context, pause time.Duration) error {
			pauses <- pause
			select {
			case <-goOn:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	const lost, back = "Direct delivery of revocations is interrupted", "Direct delivery of revocations works again"
	for outage := 1; outage <= 2; outage++ {
		broken.Store(true)
		if _, err := w.p.Pool.Exec(t.Context(), `SELECT pg_terminate_backend($1)`, w.listener()); err != nil {
			t.Fatal(err)
		}
		for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
			select {
			case got := <-pauses:
				if got != want*time.Second {
					t.Fatalf("pause %d is %s, want %d s", i, got, want)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("no new attempt")
			}
			if i == 7 {
				w.revoke()
				broken.Store(false)
			}
			goOn <- struct{}{}
		}
		w.listening()
		missed := w.commands("pending")
		// PostgreSQL knows the listener before the panel has read the time at
		// which it began. A delivery shows that it has.
		w.revoke()
		if got := w.s.next(t); slices.Contains(missed, got.command) {
			t.Fatalf("delivered %s, missed %v", got.command, missed)
		}
		w.p.Clock.Advance(time.Minute)
		w.revoke()
		if got := w.s.next(t); slices.Contains(missed, got.command) || len(missed) != outage {
			t.Fatalf("delivered %s, missed %v", got.command, missed)
		}
		w.eventually("the end of the outage is logged", func() bool { return strings.Count(w.p.Logs.String(), back) == outage })
		if n := strings.Count(w.p.Logs.String(), lost); n != outage {
			t.Fatalf("%d outages logged after %d", n, outage)
		}
	}
}

// A connection that breaks again soon after it was opened is still the same
// outage: the pause goes on growing, and the log stays quiet.
//
// Task: TASK-0659 AC-02
func TestDirectDeliveryOnAFlappingConnection(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	pauses := make(chan time.Duration, 64)
	w.listen(func(d *authz.DirectDelivery) {
		d.Wait = func(_ context.Context, pause time.Duration) error { pauses <- pause; return nil }
	})
	w.p.Clock.Advance(time.Minute)
	last := 0
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		w.eventually("the next connection listens", func() bool { pid := w.listener(); return pid != 0 && pid != last })
		last = w.listener()
		// It works as long as it holds.
		w.revoke()
		w.s.next(t)
		if _, err := w.p.Pool.Exec(t.Context(), `SELECT pg_terminate_backend($1)`, last); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-pauses:
			if got != want*time.Second {
				t.Fatalf("pause %d is %s, want %d s", i, got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the lost connection was not noticed")
		}
		w.p.Clock.Advance(time.Second)
	}
	log := w.p.Logs.String()
	if lost, back := strings.Count(log, "Direct delivery of revocations is interrupted"), strings.Count(log, "works again"); lost != 1 || back != 0 {
		t.Errorf("logged %d interruptions and %d ends", lost, back)
	}
}

// deadConn is a connection whose other end is gone without a word: nothing
// arrives, and the first write fails.
type deadConn struct {
	net.Conn
	dead *atomic.Bool
}

func (c deadConn) Write(b []byte) (int, error) {
	if c.dead.Load() {
		return 0, errors.New("the line is dead")
	}
	return c.Conn.Write(b)
}

// A connection that died in silence is noticed by the check, which also says
// why, and replaced.
//
// Task: TASK-0659 AC-02
func TestDirectDeliveryReplacesADeadConnection(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	var dead atomic.Bool
	var connects atomic.Int32
	w.run(func(d *authz.DirectDelivery) {
		d.CheckInterval = 10 * time.Millisecond
		d.Wait = func(context.Context, time.Duration) error { return nil }
		connect := d.Connect
		d.Connect = func(ctx context.Context) (*pgx.Conn, error) {
			if connects.Add(1) > 1 {
				return connect(ctx)
			}
			cfg := w.p.Pool.Config().ConnConfig
			dial := cfg.DialFunc
			cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dial(ctx, network, addr)
				return deadConn{conn, &dead}, err
			}
			return pgx.ConnectConfig(ctx, cfg)
		}
	})
	delivers := func() {
		t.Helper()
		node := ids.New(ids.Node)
		w.r.Nodes = fixedNodes{node}
		w.eventually("a node gets its revocation", func() bool {
			w.revoke()
			for len(w.s.got) > 0 {
				if (<-w.s.got).node == node {
					return true
				}
			}
			return false
		})
	}
	delivers()
	dead.Store(true)
	w.eventually("a new connection is opened", func() bool { return connects.Load() == 2 })
	if log := w.p.Logs.String(); !strings.Contains(log, "the line is dead") {
		t.Errorf("the log does not say why: %s", log)
	}
	delivers()
}

// A silent connection that still answers is kept.
//
// Task: TASK-0659 AC-02
func TestDirectDeliveryKeepsASilentConnection(t *testing.T) {
	t.Parallel()
	w := newDirectWorld(t, paneltest.Options{}, ids.New(ids.Node))
	var connects atomic.Int32
	d := authz.NewDirectDelivery(w.r)
	connect := d.Connect
	d.CheckInterval = time.Millisecond
	d.Connect = func(ctx context.Context) (*pgx.Conn, error) { connects.Add(1); return connect(ctx) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.Run(ctx) }()
	t.Cleanup(func() { cancel(); paneltest.Wait(t, done) })
	w.eventually("the connection is checked", func() bool {
		var checked bool
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND query = '-- ping')`).Scan(&checked); err != nil {
			t.Fatal(err)
		}
		return checked
	})
	for range 20 {
		w.revoke()
		w.s.next(t)
	}
	if n := connects.Load(); n != 1 {
		t.Fatalf("connected %d times", n)
	}
}

// The runtime login of a two-login install owns nothing. It may announce, it
// may listen, and the revocation commits.
//
// Task: TASK-0659 AC-01
func TestDirectDeliveryAsTheRuntimeLogin(t *testing.T) {
	t.Parallel()
	runtime, _ := paneltest.TwoLoginDatabaseURL(t)
	w := newDirectWorld(t, paneltest.Options{DBURL: runtime}, ids.New(ids.Node))
	w.listen(nil)
	var writer, listener string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT current_user, usename FROM pg_stat_activity WHERE pid = $1`, w.listener()).Scan(&writer, &listener); err != nil {
		t.Fatal(err)
	}
	if writer != paneltest.RuntimeLogin || listener != paneltest.RuntimeLogin {
		t.Fatalf("writes as %s, listens as %s", writer, listener)
	}
	w.revoke()
	w.s.next(t)
}
