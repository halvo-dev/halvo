//go:build linux

package docker

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestLinuxFloodedConsoleCannotDelayPowerAcrossTenants(t *testing.T) {
	r := testDocker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	first, second := dockerSpec(), dockerSpec()
	first.Limits.CpuPercent = 10
	// Use the normal startup budget rather than the one-second timeout fixture;
	// the load test also runs on shared hosts while fuzzers consume CPU.
	first.StartupTimeoutSeconds, second.StartupTimeoutSeconds = 30, 30
	specs := map[string]*daemonv1.ServerSpec{first.GetServerId(): first, second.GetServerId(): second}
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m, err := server.New(ctx, server.Options{Store: db, Runtime: r, Policy: testPolicy(first.GetImage()), Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20), GetSpec: func(_ context.Context, id string) (*daemonv1.ServerSpec, error) {
		return proto.Clone(specs[id]).(*daemonv1.ServerSpec), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for id := range specs {
			c, err := r.Find(cleanup, id)
			if err != nil {
				t.Errorf("test cleanup: find %s: %v", id, err)
			}
			if c != nil {
				removeContainer(t, r.client, c.ID)
			}
		}
	}()
	submit := func(id, action string) string {
		t.Helper()
		command := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute))}
		switch action {
		case "create":
			command.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: id, Generation: 1}}
		case "start":
			command.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: 1}}
		case "stop":
			command.Action = &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: id}}
		}
		if _, err := m.Submit(ctx, command); err != nil {
			t.Fatal(err)
		}
		return command.GetCommandId()
	}
	await := func(id string) {
		t.Helper()
		for {
			command, err := db.Command(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if command != nil && command.Phase == "done" {
				if command.ErrorCode != "" {
					t.Fatal(command.ErrorCode)
				}
				if command.CompletedAt.After(command.ExecutionDeadline) {
					t.Fatal("command exceeded its execution deadline")
				}
				if command.Action == "start" && command.CompletedAt.After(command.StartDeadline) {
					t.Fatal("start exceeded its original startup deadline")
				}
				return
			}
			select {
			case <-db.Wake:
			case err := <-m.Errors:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	await(submit(first.GetServerId(), "create"))
	await(submit(first.GetServerId(), "start"))
	await(submit(second.GetServerId(), "create"))
	if err = m.Input(ctx, first.GetServerId(), "flood 1024"); err != nil {
		t.Fatal(err)
	}
	// Fill the real Docker stdin transport directly to establish the reviewer's
	// blocked-write precondition despite the new console admission limits.
	c, err := r.Find(ctx, first.GetServerId())
	if err != nil || c == nil {
		t.Fatal(err)
	}
	raw, err := r.Attach(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(io.Discard, raw)
	}()
	defer func() { _ = raw.Close(); <-drained }()
	blocked := false
	for i := 0; i < 1024; i++ {
		writeCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		err = raw.Input(writeCtx, strings.Repeat("a", 2048))
		stop()
		if err != nil {
			blocked = true
			break
		}
	}
	if !blocked {
		t.Fatal("real Docker stdin never blocked; flood regression did not exercise the attack")
	}
	replies := make(chan error, 320)
	for i := 0; i < 320; i++ {
		go func() {
			request, stop := context.WithTimeout(ctx, 1900*time.Millisecond)
			defer stop()
			replies <- m.Input(request, first.GetServerId(), strings.Repeat("b", 2048))
		}()
	}
	before := time.Now()
	stop, start := submit(first.GetServerId(), "stop"), submit(second.GetServerId(), "start")
	if time.Since(before) > 3*time.Second {
		t.Fatal("console load delayed command acceptance")
	}
	await(stop)
	await(start)
	t.Logf("own stop and other server start completed after %s under blocked stdin", time.Since(before))
	for i := 0; i < 320; i++ {
		select {
		case inputErr := <-replies:
			if inputErr != nil && !errors.Is(inputErr, context.DeadlineExceeded) {
				var code runtime.Failure
				if !errors.As(inputErr, &code) && !errors.Is(inputErr, context.Canceled) {
					t.Fatal(inputErr)
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
