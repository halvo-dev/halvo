package link

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type blockedBackend struct {
	testBackend
	blocked string
	handled chan *daemonv1.Command
}

func (b blockedBackend) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if c.GetStartServer().GetServerId() == b.blocked {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	b.handled <- c
	return b.testBackend.Submit(ctx, c)
}
func TestDispatchHasIndependentStopAndServerCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := ids.New(ids.Server)
		backend := blockedBackend{blocked: id, handled: make(chan *daemonv1.Command, 8)}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		responses := make(chan *daemonv1.ConnectRequest, 32)
		dispatch := &dispatcher{ctx: ctx, backend: backend, send: func(r *daemonv1.ConnectRequest) { responses <- r }}
		start := func(server string) *daemonv1.Command {
			return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: server, Generation: 1}}}
		}
		for i := 0; i < 8; i++ {
			dispatch.submit(start(id))
		}
		synctest.Wait()
		stop := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: id}}}
		dispatch.submit(stop)
		other := start(ids.New(ids.Server))
		dispatch.submit(other)
		synctest.Wait()
		if len(backend.handled) != 1 {
			t.Fatal("one server blocked the other server", len(backend.handled))
		}
		synctest.Sleep(3 * time.Second)
		if len(backend.handled) != 2 {
			t.Fatal("reserved stop was not dispatched after preceding deliveries settled")
		}
		cancel()
		dispatch.wg.Wait()
		if len(dispatch.slots) != 0 {
			t.Fatal("dispatch slots leaked")
		}
	})
}

func TestOverAckResetsStreamAndIsTransient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		done := make(chan error, 1)
		go func() { done <- h.client.session(context.Background()) }()
		p := <-h.peers
		p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_EventAck{EventAck: &daemonv1.EventAck{Epoch: 1, Seq: 1}}}
		err := <-done
		if connect.CodeOf(err) != connect.CodeFailedPrecondition || !Transient(err) {
			t.Fatal("over-ack terminated the daemon", err)
		}
	})
}

type orderedBackend struct {
	testBackend
	first   string
	release <-chan struct{}
	handled chan string
}

func (b orderedBackend) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	b.handled <- c.GetCommandId()
	if c.GetCommandId() == b.first {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.testBackend.Submit(ctx, c)
}

func TestDispatchPreservesFIFOForOneServerWhileOtherServersProceed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := ids.New(ids.Server)
		first := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: 1}}}
		stop := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: first.ExpiresAt, Action: &daemonv1.Command_StopServer{StopServer: &daemonv1.StopServer{ServerId: id}}}
		last := proto.Clone(first).(*daemonv1.Command)
		last.CommandId = ids.New(ids.Command)
		other := proto.Clone(first).(*daemonv1.Command)
		other.CommandId = ids.New(ids.Command)
		other.GetStartServer().ServerId = ids.New(ids.Server)
		release := make(chan struct{})
		handled := make(chan string, 8)
		backend := orderedBackend{first: first.GetCommandId(), release: release, handled: handled}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		dispatch := &dispatcher{ctx: ctx, backend: backend, send: func(*daemonv1.ConnectRequest) {}}
		dispatch.submit(first)
		if got := <-handled; got != first.GetCommandId() {
			t.Fatal(got)
		}
		dispatch.submit(stop)
		dispatch.submit(last)
		dispatch.submit(other)
		synctest.Wait()
		if len(handled) != 1 || <-handled != other.GetCommandId() {
			t.Fatal("same-server command overtook its predecessor or blocked another server")
		}
		close(release)
		dispatch.wg.Wait()
		for _, want := range []string{stop.GetCommandId(), last.GetCommandId()} {
			if got := <-handled; got != want {
				t.Fatal("FIFO order changed", got, want)
			}
		}
	})
}
