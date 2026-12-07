package server

import (
	"context"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"google.golang.org/protobuf/proto"
)

func TestUpdateResourcesUsesSharedContainerAccessValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUpdateHarness(t)
		defer u.close()
		u.send(t, "create")
		calls := 0
		u.m.options.ApplyNodeSettings = func(context.Context, *daemonv1.NodeSettings) error { calls++; return network.ErrAccessProtected }
		c := updateCommand(u.spec.GetServerId(), proto.Clone(u.spec.GetLimits()).(*daemonv1.ServerLimits), nil)
		c.GetUpdateResources().NodeSettings = &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 512, ContainerAccess: []*daemonv1.ContainerAccess{{Address: "127.0.0.1", Port: 15432}}}
		got := u.update(t, c)
		if calls != 1 || got.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal("node-level refusal failed server update", calls, got)
		}
	})
}

// SPEC-0014 D59 (review m1): the node settings of an UpdateResources are
// checked by Options.ValidNodeSettings when set (the platform's check after
// substituting locked fields), so an out-of-range locked field no longer
// fails the server command; without it the plain check still refuses.
func TestUpdateResourcesNodeSettingsCheckIsInjectable(t *testing.T) {
	for _, locked := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			u := newUpdateHarness(t)
			defer u.close()
			u.send(t, "create")
			var applied *daemonv1.NodeSettings
			u.m.options.ApplyNodeSettings = func(_ context.Context, s *daemonv1.NodeSettings) error { applied = s; return nil }
			if locked {
				u.m.options.ValidNodeSettings = func(*daemonv1.NodeSettings) bool { return true }
			}
			c := updateCommand(u.spec.GetServerId(), proto.Clone(u.spec.GetLimits()).(*daemonv1.ServerLimits), nil)
			c.GetUpdateResources().NodeSettings = &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 1}
			got := u.update(t, c)
			if locked && (got.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || applied == nil) {
				t.Fatal("locked out-of-range field failed the update", got)
			}
			if !locked && (got.GetErrorCode() != "validation_failed" || applied != nil) {
				t.Fatal("unlocked out-of-range field accepted", got)
			}
		})
	}
}
