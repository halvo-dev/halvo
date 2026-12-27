package server

import (
	"context"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// NodeSettingsWindow bounds the dedicated node lane independently of servers.
const NodeSettingsWindow = 60 * time.Second

func (m *Manager) submitNodeSettings(ctx context.Context, command *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if m.options.NodeSettings == nil {
		return nil, runtime.Failure("not_implemented")
	}
	ctx, cancel := context.WithTimeout(ctx, NodeSettingsWindow)
	defer cancel()
	select {
	case m.nodeSettingsGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.ctx.Done():
		return nil, m.ctx.Err()
	}
	defer func() { <-m.nodeSettingsGate }()
	now := time.Now()
	c, fresh, err := m.options.Store.Accept(ctx, &store.Command{ID: command.GetCommandId(), Action: "node-settings", ReceivedAt: now, ExecutionDeadline: now.Add(NodeSettingsWindow)}, command.GetExpiresAt().AsTime())
	if err != nil {
		return nil, err
	}
	if c.Action != "node-settings" {
		return nil, runtime.Failure("validation_failed")
	}
	if !fresh {
		return report(c), nil
	}
	outcome, err := m.options.NodeSettings(ctx, command.GetApplyNodeSettings().GetNodeSettings())
	code := ""
	if err == nil {
		err = c.SetNodeSettings(outcome)
	}
	if err != nil {
		_ = c.SetNodeSettings(nil)
		code = runtime.Code(err)
	}
	done(c, code)
	if err = m.options.Store.Commit(m.ctx, nil, []*store.Command{c}, nil); err != nil {
		return nil, err
	}
	return report(c), nil
}
