package nodelink

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

func TestManagementDeliveryPinsEnrollmentEpoch(t *testing.T) {
	registry := NewMemRegistry()
	registry.Attach("node", 1)
	replacement := registry.Attach("node", 2)
	command := &daemonv1.Command{CommandId: "old-command"}
	if registry.SendEpoch(t.Context(), "node", 1, command) == nil {
		t.Fatal("old management command routed to new enrollment")
	}
	select {
	case <-replacement.Out():
		t.Fatal("replacement received old epoch")
	default:
	}
	if registry.SendEpoch(t.Context(), "node", 2, command) != nil {
		t.Fatal("current epoch delivery refused")
	}
	if got := <-replacement.Out(); got != command {
		t.Fatal("wrong command")
	}
}
