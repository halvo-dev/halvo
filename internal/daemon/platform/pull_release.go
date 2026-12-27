//go:build !halvo_e2e

package platform

import (
	"context"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fileops"
)

// pullClient is the release pull client (SPEC-0014 D39, D76): public
// https targets only. Release builds contain no test-origin path.
func pullClient(own func() []uint16, settings func(context.Context) (*daemonv1.NodeSettings, error)) (fileops.Doer, bool, error) {
	return &publicPulls{own: own, settings: settings}, false, nil
}
