package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// TASK-0013: in the first E2E run a create failed with runtime_failed because
// the disk probe could not statfs Docker's root, and the daemon logged
// nothing. A command that fails with an unexpected error now logs that error
// with the server and command IDs; the panel still only sees the code.
func TestUnexpectedCommandFailureIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(context.Background(), t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		spec := testSpec()
		var logs syncBuffer
		probeErr := errors.New("statfs /var/lib/docker: no such file or directory")
		o := Options{
			Store:     s,
			Runtime:   &fakeRuntime{ready: true},
			Policy:    testPolicy(spec.GetImage()),
			Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 0, probeErr }, 1<<30, 30<<20),
			GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
				return proto.Clone(spec).(*daemonv1.ServerSpec), nil
			},
			Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		}
		m, err := New(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		h := &harness{m: m, s: s, rt: o.Runtime.(*fakeRuntime), spec: spec, o: o}
		c := h.send(t, "create")
		if r := h.result(t, c); r.Phase != "done" || r.ErrorCode != "runtime_failed" {
			t.Fatalf("command %+v", r)
		}
		out := logs.String()
		for _, want := range []string{`"level":"WARN"`, probeErr.Error(), spec.GetServerId(), c.GetCommandId(), `"action":"create"`, `"error_code":"runtime_failed"`} {
			if !strings.Contains(out, want) {
				t.Fatalf("log %q does not contain %q", out, want)
			}
		}
	})
}

// A GetSpec failure before start/stop is logged with its cause (TASK-0013 review nit).
func TestSpecFailureIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(context.Background(), t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		spec := testSpec()
		var logs syncBuffer
		specErr := errors.New("get spec: panel unreachable")
		var failSpec atomic.Bool
		o := Options{
			Store:     s,
			Runtime:   &fakeRuntime{ready: true},
			Policy:    testPolicy(spec.GetImage()),
			Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 40, nil }, 1<<30, 30<<20),
			GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
				if failSpec.Load() {
					return nil, specErr
				}
				return proto.Clone(spec).(*daemonv1.ServerSpec), nil
			},
			Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		}
		m, err := New(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		h := &harness{m: m, s: s, rt: o.Runtime.(*fakeRuntime), spec: spec, o: o}
		if r := h.result(t, h.send(t, "create")); r.ErrorCode != "" {
			t.Fatalf("create %+v", r)
		}
		failSpec.Store(true)
		// A newer generation forces a fresh GetSpec, which now fails.
		c := command(spec.GetServerId(), "start")
		c.GetStartServer().Generation = 2
		if _, err := m.Submit(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if r := h.result(t, c); r.Phase != "done" || r.ErrorCode != "runtime_failed" {
			t.Fatalf("command %+v", r)
		}
		out := logs.String()
		for _, want := range []string{`"level":"WARN"`, specErr.Error(), c.GetCommandId(), `"error_code":"runtime_failed"`} {
			if !strings.Contains(out, want) {
				t.Fatalf("log %q does not contain %q", out, want)
			}
		}
	})
}
