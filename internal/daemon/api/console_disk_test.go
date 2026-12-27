package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/store/storetest"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// slowSink is a database whose writes wait until it is released.
type slowSink struct {
	activity.Sink
	release chan struct{}
	mu      sync.Mutex
	lengths []int64
}

func (s *slowSink) AppendActivity(_ context.Context, events ...*daemonv1.ActivityEvent) error {
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range events {
		values, err := activity.Values(ev)
		if err != nil {
			return err
		}
		length, _ := values["length"].(int64)
		s.lengths = append(s.lengths, length)
	}
	return nil
}

func (s *slowSink) written() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lengths)
}

func sockets(h *socketHarness) int {
	h.handler.mu.Lock()
	defer h.handler.mu.Unlock()
	return h.handler.servers[h.serverID]
}

// The activity of a command is stored while the socket goes on: neither the
// output nor the next command waits for the disk. Every event is stored, in
// order, also when the user leaves and when more wait than the socket keeps.
//
// Task: TASK-0686 AC-01
func TestConsoleGoesOnWhileItsActivityIsStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		sink := &slowSink{release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(sink.release) })
		defer release()
		h.handler.Activity = &activity.Recorder{Sink: sink}
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, []string{tokens.PermConsoleCommand})
		var want []int64
		command := func() {
			t.Helper()
			line := strings.Repeat("x", len(want)+1)
			send(t, c, ws.ClientCommand{Line: line})
			want = append(want, int64(len(line)))
		}
		for range consoleEvents + 1 { // the first one is with the disk
			command()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			_, b, err := c.Read(ctx)
			cancel()
			if err != nil {
				t.Fatalf("no output after command %d: %v", len(want), err)
			}
			if !bytes.Contains(b, []byte(`"echo: `+strings.Repeat("x", len(want))+`"`)) {
				t.Fatalf("after command %d: %s", len(want), b)
			}
			synctest.Sleep(time.Second / 4) // within the rate of a console
		}
		h.backend.pipeline.Line("still here")
		if m, ok := read(t, c).(ws.ServerOutput); !ok || m.Lines[0] != "still here" {
			t.Fatal("no output while the disk is slow", m)
		}
		if got := sink.written(); len(got) != 0 {
			t.Fatal("the disk was not slow", got)
		}
		second := h.dial(t)
		defer func() { _ = second.CloseNow() }()
		auth(t, h, second, []string{tokens.PermConsoleCommand})
		read(t, second) // the lines so far
		send(t, second, ws.ClientCommand{Line: strings.Repeat("y", 100)})
		read(t, second)
		read(t, c)
		command() // more than the socket keeps
		synctest.Wait()
		_, _ = c.CloseNow(), second.CloseNow()
		synctest.Wait()
		// Events that wait keep the place of their socket, so that users who
		// connect again cannot pile them up.
		if n := sockets(h); n != 2 {
			t.Errorf("%d sockets while their events wait", n)
		}
		release()
		synctest.Wait()
		if n := sockets(h); n != 0 {
			t.Errorf("%d sockets at the end", n)
		}
		got := sink.written()
		if n := len(got); n != len(want)+1 {
			t.Fatalf("%d events stored: %v", n, got)
		}
		if got = slices.DeleteFunc(got, func(n int64) bool { return n == 100 }); !slices.Equal(got, want) {
			t.Fatalf("stored %v, want %v", got, want)
		}
	})
}

// An event that waits for the database has the time of its command.
//
// Task: TASK-0686 AC-01
func TestConsoleActivityHasTheTimeOfTheCommand(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	h := newSocketHarness(t)
	defer h.close()
	var now atomic.Pointer[time.Time]
	start := time.Now().Truncate(time.Microsecond)
	now.Store(&start)
	h.handler.Now = func() time.Time { return *now.Load() }
	h.handler.Activity = &activity.Recorder{Sink: db}
	c := h.dial(t)
	defer func() { _ = c.CloseNow() }()
	auth(t, h, c, []string{tokens.PermConsoleCommand})

	release := sync.OnceFunc(storetest.Hold(t, db))
	defer release()
	var want []time.Time
	for i := range 3 {
		at := start.Add(time.Duration(i) * time.Second)
		now.Store(&at)
		want = append(want, at)
		send(t, c, ws.ClientCommand{Line: "list"})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, _, err := c.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("no output after command %d: %v", i+1, err)
		}
	}
	later := start.Add(time.Minute)
	now.Store(&later)
	release()
	_ = c.CloseNow()
	h.close()
	for sockets(h) != 0 { // the last socket ends after its events are stored
		goruntime.Gosched()
	}
	events := drainActivity(t, db)
	if len(events) != len(want) {
		t.Fatalf("%d events", len(events))
	}
	for i, ev := range events {
		if at := ev.GetOccurredAt().AsTime(); !at.Equal(want[i]) {
			t.Errorf("command %d: %v, want %v", i+1, at, want[i])
		}
	}
}

// failingBackend refuses every command with err.
type failingBackend struct {
	*backend
	err error
}

func (b failingBackend) Input(context.Context, string, string) error { return b.err }

// Task: TASK-0686 AC-03
func TestConsoleLogsTheCauseOfAnInternalRefusal(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code ws.ServerErrorCode
		want string // the cause in the log
	}{
		{fmt.Errorf("store: %w", context.DeadlineExceeded), ws.ServerErrorCodeInternal, "store: context deadline exceeded"},
		{errors.New("disk I/O error"), ws.ServerErrorCodeInternal, "disk I/O error"},
		{runtime.Failure("server_restoring"), ws.ServerErrorCodeInternal, "server_restoring"},
		{runtime.Failure("server_not_running"), ws.ServerErrorCodeServerNotRunning, ""},
		{runtime.Failure("rate_limited"), ws.ServerErrorCodeRateLimited, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			h := newSocketHarness(t)
			defer h.close()
			var logs lockedBuffer
			h.handler.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			h.handler.Backend = failingBackend{h.backend, tc.err}
			c := h.dial(t)
			defer func() { _ = c.CloseNow() }()
			auth(t, h, c, []string{tokens.PermConsoleCommand})
			send(t, c, ws.ClientCommand{Line: "login planted-password"})
			if m, ok := read(t, c).(ws.ServerError); !ok || m.Code != tc.code {
				t.Fatalf("%v: %v", tc.err, m)
			}
			lines := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n"))
			if tc.want == "" {
				if len(logs.Bytes()) != 0 {
					t.Errorf("%v is logged: %s", tc.err, logs.Bytes())
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("%v: %d log lines: %s", tc.err, len(lines), logs.Bytes())
			}
			var fields map[string]any
			if err := json.Unmarshal(lines[0], &fields); err != nil {
				t.Fatal(err)
			}
			if fields["level"] != "WARN" || fields["error"] != tc.want || fields["server_id"] != h.serverID {
				t.Errorf("%v: %s", tc.err, lines[0])
			}
			if bytes.Contains(lines[0], []byte("planted")) {
				t.Errorf("the log has the command: %s", lines[0])
			}
		})
	}
}
