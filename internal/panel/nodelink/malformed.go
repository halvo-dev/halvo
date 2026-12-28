package nodelink

import (
	"context"
	"slices"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// PostgreSQL refuses a NUL byte in a text and in a JSON string. The query
// fails, and with it the Hello or the stream; the node sends the value again
// and stays offline. The strings of a node that have no form a handler checks
// are therefore checked here, before any transaction: a malformed one costs
// the entry it stands in, not the message (TASK-0661).

// malformedValues counts what was discarded from one message. It never keeps
// a value: only the count and the names of the fields get into the log.
type malformedValues struct {
	count  int
	fields []string // sorted, each once
}

func (m *malformedValues) add(field string) {
	m.count++
	if i, found := slices.BinarySearch(m.fields, field); !found {
		m.fields = slices.Insert(m.fields, i, field)
	}
}

func storable(s string) bool { return !strings.Contains(s, "\x00") }

// fact clears a malformed fact, as if the node had not reported it.
func (m *malformedValues) fact(field string, s *string) {
	if !storable(*s) {
		*s = ""
		m.add(field)
	}
}

// text replaces the NUL bytes of a text that people read; the rest of it stays.
func (m *malformedValues) text(field string, s *string) {
	if !storable(*s) {
		*s = strings.ReplaceAll(*s, "\x00", "�")
		m.add(field)
	}
}

func (m *malformedValues) system(s *daemonv1.SystemInfo) {
	if s == nil {
		return
	}
	m.fact("system.os", &s.Os)
	m.fact("system.arch", &s.Arch)
	m.fact("system.kernel", &s.Kernel)
	m.fact("system.docker_version", &s.DockerVersion)
}

// result discards the malformed values of a result. The result itself stays:
// without it the command would never settle, and every Hello would repeat it.
func (m *malformedValues) result(res *daemonv1.CommandResult) {
	if o := res.GetStart(); o != nil {
		for i := range o.EffectiveArgv {
			m.text("start.effective_argv", &o.EffectiveArgv[i])
		}
		if !storable(o.GetApplied().GetContainerId()) {
			o.Applied = nil
			m.add("start.applied.container_id")
		}
	}
	if o := res.GetResourceUpdate(); o != nil && !storable(o.GetApplied().GetContainerId()) {
		o.Applied = nil
		m.add("resource_update.applied.container_id")
	}
	if o := res.GetUpdateDaemon(); o != nil {
		m.text("update_daemon.detail", &o.Detail)
	}
}

// containers discards the applied resources and ports of a Hello with a
// malformed container ID. It returns the servers whose ports were discarded:
// a server without an entry has no container, but of these nothing is known.
func (m *malformedValues) containers(req *daemonv1.HelloRequest) (unknown []string) {
	req.AppliedResources = slices.DeleteFunc(req.GetAppliedResources(), func(a *daemonv1.AppliedResources) bool {
		if storable(a.GetContainerId()) {
			return false
		}
		m.add("applied_resources.container_id")
		return true
	})
	req.AppliedPorts = slices.DeleteFunc(req.GetAppliedPorts(), func(p *daemonv1.ServerPorts) bool {
		if storable(p.GetContainerId()) {
			return false
		}
		m.add("applied_ports.container_id")
		unknown = append(unknown, p.GetServerId())
		return true
	})
	return unknown
}

func (m *malformedValues) report(r *daemonv1.ResourceReport) {
	r.Servers = slices.DeleteFunc(r.GetServers(), func(s *daemonv1.ServerResources) bool {
		if ids.Valid(ids.Server, s.GetServerId()) {
			return false
		}
		m.add("servers.server_id")
		return true
	})
}

// progress reports whether every ID of a progress sample has its form.
func (m *malformedValues) progress(p *daemonv1.BackupProgress) bool {
	switch {
	case !ids.Valid(ids.Backup, p.GetOperationId()) && !ids.Valid(ids.Restore, p.GetOperationId()):
		m.add("operation_id")
	case !ids.Valid(ids.Server, p.GetServerId()):
		m.add("server_id")
	case !backups.ValidAttemptID(p.GetAttemptId()):
		m.add("attempt_id")
	default:
		return true
	}
	return false
}

// exitReason clears an exit reason that the panel does not know. The state
// change itself stays: the node repeats it until it is acknowledged.
func (m *malformedValues) exitReason(ev *daemonv1.ServerStateChanged) {
	if ev.ExitReason != nil && !servers.KnownExitReason(ev.GetExitReason()) {
		ev.ExitReason = nil
		m.add("exit_reason")
	}
}

// logMalformed logs what was discarded from the message in, at most once per
// node and interval.
func (h *Handler) logMalformed(ctx context.Context, nodeID, in string, m *malformedValues) {
	if m.count == 0 {
		return
	}
	if suppressed, ok := h.malformedLog.allow(nodeID, h.Clock, commandDropLogInterval); ok {
		h.Logger.WarnContext(ctx, "malformed values of a node message discarded (summary)", "node_id", nodeID, "in", in,
			"count", m.count, "fields", m.fields, "suppressed", suppressed)
	}
}
