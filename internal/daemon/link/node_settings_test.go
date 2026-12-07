package link

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type settingsBackend struct{ testBackend }

func (b settingsBackend) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(4 * time.Second):
		return b.testBackend.Submit(ctx, c)
	}
}

func TestNodeSettingsHasIndependentBoundedLane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		responses := make(chan *daemonv1.ConnectRequest, 1)
		d := &dispatcher{ctx: t.Context(), backend: settingsBackend{}, normal: 256, send: func(r *daemonv1.ConnectRequest) { responses <- r }}
		command := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: &daemonv1.NodeSettings{SettingsRevision: 2}}}}
		d.submit(command)
		result := <-responses
		d.wg.Wait()
		if result.GetCommandAccepted().GetCommandId() != command.GetCommandId() || d.normal != 256 || len(d.slots) != 0 {
			t.Fatal("server capacity or 3-second budget blocked node settings", result)
		}
	})
}

func TestHelloSettingsFailureStillCatchesUpAndKeepsLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		authority := withAuthority(t, h)
		user := ids.New(ids.User)
		original := h.hello
		h.hello = func(req *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			res, err := original(req)
			res.Revocations = []*daemonv1.RevocationEntry{userRevocation(5, user, 7)}
			res.RevocationHead = 6
			return res, err
		}
		guard := &network.Guard{RequireSettings: true}
		h.client.HelloSettings = func(context.Context, *daemonv1.NodeSettings) error {
			guard.SuspendSettings()
			guard.ReportAccessStatus(network.ErrUnavailable)
			return network.ErrUnavailable
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		<-h.peers
		synctest.Wait()
		if !authority.Fresh() || authority.Cursor() != 6 {
			t.Fatal("settings failure prevented revocation catch-up")
		}
		if version, _ := authority.Watermark(user, ""); version != 7 {
			t.Fatal("missed credential revocation", version)
		}
		if guard.Require() == nil || !errors.Is(guard.AccessStatus(), network.ErrUnavailable) {
			t.Fatal("settings failure admitted starts or hid node status")
		}
		select {
		case err := <-done:
			t.Fatal("settings failure closed link", err)
		default:
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
