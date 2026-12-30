package client

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The states of a server that are no state of its container.
const (
	stateOffline = "offline"
	stateMissing = "missing" // for Pelican clients: the node cannot be reached
)

// GetResources is C20, GET /api/client/servers/{server}/resources: what the
// node reported last. A server that is offline uses nothing but its disk.
func (h *Handler) GetResources(ctx context.Context, call *core.Call) (core.Reply, error) {
	s := *call.Server
	if !s.NodeOnline {
		if call.Dialect == compat.Pterodactyl {
			return core.Reply{}, problem.New(apierrors.NodeOffline, "")
		}
		return core.Reply{Body: compat.StatsItem{Attributes: compat.Stats{CurrentState: stateMissing}}}, nil
	}
	sample, err := h.Servers.CurrentResources(ctx, call.Subject, s.ID)
	if err != nil && problem.CodeOf(err) != apierrors.NotFound { // the node has not reported the server yet
		return core.Reply{}, err
	}
	resources, err := h.usage(s, sample)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.StatsItem{Attributes: compat.Stats{CurrentState: stateOf(s), Resources: resources}}}, nil
}

// stateOf is the state of the container in the words of the clients, which
// know no unknown one.
func stateOf(s servers.Server) string {
	if s.RuntimeState == servers.StateUnknown {
		return stateOffline
	}
	return s.RuntimeState
}

// usage is a sample in the units of the clients. The panel does not store what
// a server reads from its disk and writes to it yet (TASK-0512): both are 0.
func (h *Handler) usage(s servers.Server, sample servers.SampleJSON) (compat.StatsResources, error) {
	out := compat.StatsResources{}
	if sample.DiskUsedBytes != nil {
		out.DiskBytes = bytesOf(*sample.DiskUsedBytes)
	}
	if stateOf(s) == stateOffline || s.Applied == nil || s.Applied.ContainerStartedAt == nil {
		return out, nil
	}
	started := *s.Applied.ContainerStartedAt
	out.Uptime = max(h.Clock.Now().Sub(started).Milliseconds(), 0)
	if sample.SampledAt.Before(started) {
		return out, nil // of the container before this one
	}
	out.MemoryBytes, out.CPUAbsolute = bytesOf(sample.MemoryBytes), sample.CPUUsagePercent
	// The native answer leaves out the counters of the network.
	var stored servers.SampleJSON
	if len(s.Extra.Sample) > 0 {
		if err := json.Unmarshal(s.Extra.Sample, &stored); err != nil {
			return out, fmt.Errorf("compat: sample of a server: %w", err)
		}
	}
	if stored.NetworkRxBytes != nil && stored.NetworkTxBytes != nil {
		out.NetworkRxBytes, out.NetworkTxBytes = bytesOf(*stored.NetworkRxBytes), bytesOf(*stored.NetworkTxBytes)
	}
	return out, nil
}

func bytesOf(n uint64) int64 { return int64(min(n, math.MaxInt64)) }
