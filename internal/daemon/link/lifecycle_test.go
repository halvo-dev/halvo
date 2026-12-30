package link

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AC-31 (D34, D3, D40): Hello reports the contract version and the SystemInfo
// fields bridge_ipv6 and api_port.
// AC: SPEC-0002 AC-33
// AC: SPEC-0006 AC-15
func TestHelloReportsV15Fields(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		h.client.System = func() *daemonv1.SystemInfo {
			return &daemonv1.SystemInfo{Os: "linux", BridgeIpv6: true, ApiPort: 8443}
		}
		original := h.hello
		seen := make(chan *daemonv1.HelloRequest, 1)
		h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			seen <- req
			return original(req)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		req := <-seen
		if req.GetContractVersion() != "v1.13" || !req.GetSystem().GetBridgeIpv6() || req.GetSystem().GetApiPort() != 8443 {
			t.Fatal("Hello", req.GetContractVersion(), req.GetSystem())
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// D31: KillServer and DeleteServer use the reserved stop capacity, so a
// server flooded with normal commands still accepts them.
func TestKillAndDeleteUseReservedCapacity(t *testing.T) {
	for _, action := range []string{"kill", "delete"} {
		if !server.Reserved(action) {
			t.Fatal(action, "not reserved")
		}
	}
	synctest.Test(t, func(t *testing.T) {
		id := ids.New(ids.Server)
		backend := blockedBackend{blocked: id, handled: make(chan *daemonv1.Command, 8)}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		responses := make(chan *daemonv1.ConnectRequest, 32)
		dispatch := &dispatcher{ctx: ctx, backend: backend, send: func(r *daemonv1.ConnectRequest) { responses <- r }}
		for range 8 {
			dispatch.submit(&daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: 1}}})
		}
		synctest.Wait()
		kill := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_KillServer{KillServer: &daemonv1.KillServer{ServerId: id}}}
		dispatch.submit(kill)
		synctest.Wait()
		for len(responses) > 0 {
			if r := <-responses; r.GetCommandResult().GetCommandId() == kill.GetCommandId() && r.GetCommandResult().GetErrorCode() == "server_busy" {
				t.Fatal("kill refused for a full normal queue")
			}
		}
		synctest.Sleep(3 * time.Second)
		found := false
		for len(backend.handled) > 0 {
			if c := <-backend.handled; c.GetCommandId() == kill.GetCommandId() {
				found = true
			}
		}
		if !found {
			t.Fatal("kill was not dispatched")
		}
		cancel()
		dispatch.wg.Wait()
	})
}

// SPEC-0011 D40: every Hello carries the SHA-256 of the current data-path
// certificate's SPKI (exactly 32 bytes); a certificate change reconnects,
// so the next Hello carries the new value. Another length is never sent.
func TestHelloReportsDataSPKI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		spki := make([]byte, 32)
		spki[0] = 1
		h.client.DataSPKI = func() []byte { return spki }
		original := h.hello
		seen := make(chan *daemonv1.HelloRequest, 4)
		h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			seen <- req
			return original(req)
		}
		for _, tc := range []struct {
			spki []byte
			want int
		}{{spki, 32}, {[]byte{1, 2, 3}, 0}, {nil, 0}} {
			spki = tc.spki
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- h.client.session(ctx) }()
			req := <-seen
			if len(req.GetDataTlsSpkiSha256()) != tc.want {
				t.Fatalf("Hello SPKI %x", req.GetDataTlsSpkiSha256())
			}
			h.client.Reconnect()
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
	})
}

// A wanted new Hello (another certificate or listener of the data path, a
// revocation gap) is no failure of the link, wherever it finds the session: the
// daemon goes on, and the next Hello comes with the first retry.
//
// Task: TASK-0582 AC-02
func TestReconnectIsNoFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		h.client.NodeRuntimeChanged = make(chan struct{})
		h.client.NodeRuntime = func(ctx context.Context) *daemonv1.NodeRuntimeReport {
			return &daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: ctx.Err() != nil}
		}
		hellos, original := 0, h.hello
		h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			if hellos++; hellos%3 == 0 {
				h.client.Reconnect() // while the panel answers
			}
			return original(req)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.Run(ctx) }()
		for i := range 60 {
			synctest.Wait()
			before := hellos
			h.client.Reconnect()
			synctest.Sleep(20 * time.Second) // the session is long enough to retry after 1 s
			if len(done) > 0 {
				t.Fatalf("the link ended after %d Hellos: %v", i, <-done)
			}
			if hellos == before {
				t.Fatalf("no new Hello after %d", hellos)
			}
			for len(h.peers) > 0 {
				<-h.peers
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
