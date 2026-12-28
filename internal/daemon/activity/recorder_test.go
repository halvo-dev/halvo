package activity

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

var (
	testServer = ids.New(ids.Server)
	testUser   = ids.New(ids.User)
)

// memorySink reads back what a real store buffered: every batch is taken
// and acknowledged, in seq order.
type memorySink struct {
	t      testing.TB
	store  *store.Store
	events []*daemonv1.ActivityEvent
}

func (s *memorySink) all() []*daemonv1.ActivityEvent {
	s.t.Helper()
	for {
		b, _, err := s.store.ActivityBatch(context.Background())
		if err != nil {
			s.t.Fatal(err)
		}
		if b == nil {
			return append([]*daemonv1.ActivityEvent{}, s.events...)
		}
		s.events = append(s.events, b.GetEvents()...)
		last := b.GetEvents()[len(b.GetEvents())-1].GetSeq()
		if err = s.store.AckActivity(context.Background(), b.GetEpoch(), last, b.GetDropped()); err != nil {
			s.t.Fatal(err)
		}
	}
}

// failingSink fails every write.
type failingSink struct{ err error }

func (f failingSink) AppendActivity(context.Context, ...*daemonv1.ActivityEvent) error { return f.err }
func (f failingSink) AggregateActivity(context.Context, []store.ActivityOp, store.BuildActivity) error {
	return f.err
}
func (f failingSink) FlushActivityAggregates(context.Context, time.Time, store.BuildActivity) error {
	return f.err
}
func (f failingSink) DropActivity(context.Context, uint64) error { return f.err }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newRecorder(t testing.TB) (*Recorder, *memorySink, *clock, *bytes.Buffer) {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sink := &memorySink{t: t, store: db}
	c := &clock{t: time.Date(2026, 11, 24, 12, 0, 10, 0, time.UTC)}
	var logs bytes.Buffer
	return &Recorder{Sink: db, Now: c.now, Logger: slog.New(slog.NewTextHandler(&logs, nil))}, sink, c, &logs
}

func props(t *testing.T, ev *daemonv1.ActivityEvent) map[string]any {
	t.Helper()
	v, err := Values(ev)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// AC-13, D10: SFTP operations are aggregated per user, server, event and
// minute into one event with the file count and arrival-order samples.
// AC: SPEC-0008 AC-13
func TestSFTPAggregatesPerUserServerAndMinute(t *testing.T) {
	r, sink, c, _ := newRecorder(t)
	other := ids.New(ids.User)
	for i := range 30 {
		r.SFTP(gen.ServerSftpWrite, testServer, testUser, "203.0.113.7", "plugins/p"+strings.Repeat("x", i)+".jar")
	}
	r.SFTP(gen.ServerSftpWrite, testServer, other, "203.0.113.8", "a")
	r.SFTP(gen.ServerSftpDelete, testServer, testUser, "203.0.113.7", "old.log")
	r.FlushEnded(context.Background(), c.t) // the minute has not ended
	if n := len(sink.all()); n != 0 {
		t.Fatalf("flushed %d events inside the window", n)
	}
	c.t = c.t.Add(time.Minute)
	r.SFTP(gen.ServerSftpWrite, testServer, testUser, "203.0.113.7", "next-minute")
	r.FlushEnded(context.Background(), c.t)
	events := sink.all()
	if len(events) != 3 {
		t.Fatalf("want 3 aggregates of the ended minute, got %d", len(events))
	}
	first := events[0]
	p := props(t, first)
	if first.GetEvent() != string(gen.ServerSftpWrite) || first.GetUserId() != testUser || first.GetServerId() != testServer || first.GetIp() != "203.0.113.7" {
		t.Fatalf("wrong envelope: %v", first)
	}
	if p["file_count"] != int64(30) || first.GetCount() != 30 || p["samples_truncated"] != true {
		t.Fatalf("wrong aggregate: %v", p)
	}
	paths := p["paths"].([]string)
	if len(paths) != MaxSamples || paths[0] != "plugins/p.jar" || paths[1] != "plugins/px.jar" {
		t.Fatalf("samples not in arrival order: %v", paths[:2])
	}
	if !first.GetOccurredAt().AsTime().Equal(time.Date(2026, 11, 24, 12, 0, 10, 0, time.UTC)) {
		t.Fatal("occurred_at is not the first operation", first.GetOccurredAt().AsTime())
	}
	if props(t, events[1])["file_count"] != int64(1) || events[1].GetUserId() != other {
		t.Fatal("users share an aggregate")
	}
	if events[2].GetEvent() != string(gen.ServerSftpDelete) {
		t.Fatal("event kinds share an aggregate")
	}
	r.Close(context.Background())
	events = sink.all()
	if len(events) != 4 || props(t, events[3])["paths"].([]string)[0] != "next-minute" {
		t.Fatal("Close did not flush the open window")
	}
}

// S-07: the open aggregates are bounded; the oldest is flushed early.
//
// The MaxPendingOps commit is one transaction of 4096 new aggregates; under
// -race on a loaded CI runner it can outlast AppendTimeout (10 s) on the wall
// clock, which drops the group (TASK-0273). The bubble's fake clock advances
// only while every goroutine is durably blocked, never during the commit, so
// the bound is checked without depending on host speed.
func TestSFTPOpenAggregatesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, sink, _, logs := newRecorder(t)
		for range store.MaxActivityAggregates + 3 {
			r.SFTP(gen.ServerSftpCreate, ids.New(ids.Server), testUser, "", "dir")
		}
		r.Sync(context.Background())
		if logs.Len() != 0 {
			t.Fatalf("operations dropped: %s", logs)
		}
		open, err := sink.store.OpenActivityAggregates(context.Background())
		if err != nil || open != store.MaxActivityAggregates || len(sink.all()) != 3 {
			t.Fatalf("open %d, flushed %d, err %v", open, len(sink.all()), err)
		}
	})
}

// Review R3: Run group-commits SFTP operations within GroupCommitDelay, and
// at once when GroupCommitOps are pending; nothing is journaled per
// operation.
func TestSFTPGroupCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, sink, _, _ := newRecorder(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		open := func() int {
			synctest.Wait()
			n, err := sink.store.OpenActivityAggregates(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		r.SFTP(gen.ServerSftpWrite, testServer, testUser, "", "a")
		r.SFTP(gen.ServerSftpWrite, ids.New(ids.Server), testUser, "", "b")
		if n := open(); n != 0 {
			t.Fatalf("committed before the group delay: %d", n)
		}
		synctest.Sleep(GroupCommitDelay)
		if n := open(); n != 2 || r.pendingOps() != 0 {
			t.Fatalf("not committed after the group delay: %d open, %d pending", n, r.pendingOps())
		}
		for range GroupCommitOps {
			r.SFTP(gen.ServerSftpDelete, ids.New(ids.Server), testUser, "", "c")
		}
		if n := open(); n != 2+GroupCommitOps {
			t.Fatalf("a full group waited for the delay: %d open", n)
		}
		cancel()
		<-done
	})
}

// Review F5: operations from two client IPs in one minute are two events,
// each attributed to its own IP.
func TestSFTPAggregatesPerClientIP(t *testing.T) {
	r, sink, _, _ := newRecorder(t)
	r.SFTP(gen.ServerSftpDelete, testServer, testUser, "192.0.2.10", "a")
	r.SFTP(gen.ServerSftpDelete, testServer, testUser, "198.51.100.66", "b")
	r.SFTP(gen.ServerSftpDelete, testServer, testUser, "192.0.2.10", "c")
	r.Close(context.Background())
	events := sink.all()
	if len(events) != 2 || events[0].GetIp() != "192.0.2.10" || props(t, events[0])["file_count"] != int64(2) || events[1].GetIp() != "198.51.100.66" || props(t, events[1])["paths"].([]string)[0] != "b" {
		t.Fatalf("events %v", events)
	}
}

// D60, review F1: a journal write runs on a daemon-owned context: a caller
// context canceled after the operation took effect (client disconnect,
// revocation) still records the event.
func TestCancelledCallerContextStillRecords(t *testing.T) {
	r, sink, _, logs := newRecorder(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("client went away"))
	r.Files(ctx, gen.ServerFileDelete, testServer, testUser, "", []string{"world"})
	r.ConsoleCommand(ctx, time.Now(), testServer, testUser, "", 4)
	if events := sink.all(); len(events) != 2 || events[0].GetEvent() != string(gen.ServerFileDelete) {
		t.Fatalf("events lost to a canceled caller context: %v %s", events, logs)
	}
}

// D39, D54, S-13: console and crash events carry only their metadata keys;
// there is no property that could hold console or log text.
func TestConsoleAndCrashCarryMetadataOnly(t *testing.T) {
	r, sink, _, logs := newRecorder(t)
	const secretLine = "say hunter2-not-a-variable https://example.com/hook?token=abc123"
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC) // of the command, not of the recorder
	r.ConsoleCommand(context.Background(), at, testServer, testUser, "2001:db8::1", len(secretLine))
	r.Crashed(context.Background(), testServer, 137, ExitOOMKilled, 412, "")
	events := sink.all()
	if len(events) != 2 {
		t.Fatal(len(events))
	}
	console, crash := props(t, events[0]), props(t, events[1])
	if keys := sortedKeys(console); !slices.Equal(keys, []string{"length", "source"}) || console["length"] != int64(len(secretLine)) || console["source"] != "websocket" {
		t.Fatalf("console properties: %v", console)
	}
	if keys := sortedKeys(crash); !slices.Equal(keys, []string{"buffered_line_count", "exit_code", "exit_reason"}) || crash["exit_code"] != int64(137) || crash["exit_reason"] != "oom_killed" || crash["buffered_line_count"] != int64(412) {
		t.Fatalf("crash properties: %v", crash)
	}
	if events[1].GetUserId() != "" || events[0].GetIp() != "2001:db8::1" || !events[0].GetOccurredAt().AsTime().Equal(at) {
		t.Fatal("wrong envelope")
	}
	for _, ev := range events {
		b, _ := proto.Marshal(ev)
		if bytes.Contains(b, []byte("hunter2")) || bytes.Contains(b, []byte("token=")) {
			t.Fatal("console text in an event")
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("unexpected logs: %s", logs)
	}
}

// SPEC-0014 D63: server:crashed carries restart_decision when the daemon
// decided; only the three catalog values pass.
func TestCrashRestartDecision(t *testing.T) {
	for _, decision := range []string{DecisionRestarted, DecisionCrashLocked, DecisionPolicyDisabled} {
		ev, err := Crashed(Meta{ServerID: testServer}, 3, ExitExited, 2, decision)
		if err != nil {
			t.Fatal(decision, err)
		}
		v := props(t, ev)
		if keys := sortedKeys(v); !slices.Equal(keys, []string{"buffered_line_count", "exit_code", "exit_reason", "restart_decision"}) || v["restart_decision"] != decision {
			t.Fatalf("%s: %v", decision, v)
		}
	}
	for _, bad := range []string{"not_a_crash", "restarting", strings.Repeat("x", 33)} {
		if _, err := Crashed(Meta{ServerID: testServer}, 3, ExitExited, 0, bad); err == nil {
			t.Fatalf("restart_decision %q accepted", bad)
		}
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// D9: a node console event with any source but websocket, a panel-only
// event and an unknown exit reason are refused before buffering.
func TestCheckRefusesNonNodeEvents(t *testing.T) {
	ev, err := ConsoleCommand(Meta{ServerID: testServer, UserID: testUser}, 4)
	if err != nil {
		t.Fatal(err)
	}
	ev.Properties[1].Value = &daemonv1.ActivityProperty_S{S: "schedule"}
	if Check(ev) == nil {
		t.Fatal("schedule console event accepted from the node")
	}
	ev.Event = string(gen.ServerPowerStart)
	if Check(ev) == nil {
		t.Fatal("panel-only event accepted")
	}
	if _, err = Crashed(Meta{ServerID: testServer}, 1, "segfault", 0, ""); err == nil {
		t.Fatal("unknown exit reason accepted")
	}
	if _, err = PathEvent(gen.ServerSftpWrite, Meta{ServerID: "srv_bogus"}, 1, []string{"a"}); err == nil {
		t.Fatal("invalid server ID accepted")
	}
	if _, err = PathEvent(gen.ServerConsoleCommand, Meta{ServerID: testServer}, 1, []string{"a"}); err == nil {
		t.Fatal("non-path event built as a path event")
	}
}

// A failed buffer write never fails the operation; only the event name
// and the error are logged, never paths.
func TestSinkFailureIsLoggedWithoutContent(t *testing.T) {
	r, _, _, logs := newRecorder(t)
	r.Sink = failingSink{err: errors.New("disk full")}
	r.Files(context.Background(), gen.ServerFileWrite, testServer, testUser, "198.51.100.1", []string{"secret-name.txt"})
	r.SFTP(gen.ServerSftpWrite, testServer, testUser, "", "secret-name.txt")
	r.Sync(context.Background())
	if !strings.Contains(logs.String(), "server:file.write") || !strings.Contains(logs.String(), "server:sftp.write") || strings.Contains(logs.String(), "secret-name") {
		t.Fatalf("log: %s", logs)
	}
	var nilRecorder *Recorder
	nilRecorder.Files(context.Background(), gen.ServerFileWrite, testServer, testUser, "", []string{"a"})
	nilRecorder.SFTP(gen.ServerSftpWrite, testServer, testUser, "", "a")
	nilRecorder.ConsoleCommand(context.Background(), time.Now(), testServer, testUser, "", 1)
	nilRecorder.Crashed(context.Background(), testServer, 1, ExitExited, 0, "")
	nilRecorder.Close(context.Background())
}

func TestClientIP(t *testing.T) {
	for in, want := range map[string]string{"[::ffff:192.0.2.1]:22": "192.0.2.1", "[fe80::1%eth0]:1": "fe80::1", "198.51.100.2:80": "198.51.100.2", "2001:db8::5": "2001:db8::5", "nonsense": ""} {
		if got := ClientIP(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}

// FuzzSFTPAggregate checks the per-minute aggregation and the D53 sample
// selection for arbitrary path bytes: every flushed event passes the
// catalog and budgets, samples are cleaned arrival-order prefixes, and the
// file counts add up to the number of operations.
func FuzzSFTPAggregate(f *testing.F) {
	f.Add([]byte("plugins/a.jar\nworld/region/r.0.0.mca\n"), uint8(3))
	f.Add([]byte(strings.Repeat("\"\\\n\t\x01", 120)+"\n\x00\xff\n"), uint8(40))
	f.Add([]byte(strings.Repeat("é", 300)), uint8(25))
	f.Fuzz(func(t *testing.T, data []byte, ops uint8) {
		r, sink, c, _ := newRecorder(t)
		lines := strings.Split(string(data), "\n")
		names := []gen.Name{gen.ServerSftpWrite, gen.ServerSftpCreate, gen.ServerSftpRename, gen.ServerSftpDelete}
		want := map[gen.Name]int64{}
		for i := range int(ops) {
			name := names[i%len(names)]
			p := lines[i%len(lines)]
			if i%7 == 0 {
				p = strings.Repeat(p, 1+i%5) // long paths
			}
			want[name]++
			r.SFTP(name, testServer, testUser, "", p)
			if i%11 == 10 {
				c.t = c.t.Add(time.Minute)
				r.FlushEnded(context.Background(), c.t)
			}
		}
		r.Close(context.Background())
		got := map[gen.Name]int64{}
		for _, ev := range sink.all() {
			if err := Check(ev); err != nil {
				t.Fatal(err)
			}
			p := props(t, ev)
			canonical, _ := gen.CanonicalJSON(p)
			if len(canonical) > gen.MaxPropertiesBytes || proto.Size(ev) > gen.MaxEventBytes {
				t.Fatal("budget exceeded")
			}
			paths := p["paths"].([]string)
			n := p["file_count"].(int64)
			if len(paths) > MaxSamples || int64(len(paths)) > n || p["samples_truncated"] != (int64(len(paths)) < n) {
				t.Fatalf("inconsistent samples: %d of %d, %v", len(paths), n, p["samples_truncated"])
			}
			for _, s := range paths {
				if len(s) > MaxPathBytes || strings.ContainsRune(s, 0) || s != Clean(s) {
					t.Fatalf("unclean sample %q", s)
				}
			}
			got[gen.Name(ev.GetEvent())] += n
		}
		for name, n := range want {
			if got[name] != n {
				t.Fatalf("%s: %d operations, %d counted", name, n, got[name])
			}
		}
	})
}
