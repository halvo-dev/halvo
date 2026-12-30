package bridge

import (
	"encoding/json"
	"slices"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The events of the client.
const (
	eventAuth      = "auth"
	eventCommand   = "send command"
	eventPower     = "set state"
	eventSendLogs  = "send logs"
	eventSendStats = "send stats"
)

// The events of the bridge.
const (
	eventAuthSuccess      = "auth success"
	eventStatus           = "status"
	eventConsoleOutput    = "console output"
	eventStats            = "stats"
	eventInstallOutput    = "install output"
	eventInstallStarted   = "install started"
	eventInstallCompleted = "install completed"
	eventDaemonError      = "daemon error"
	eventExpiring         = "token expiring"
	eventExpired          = "token expired"
	eventJWTError         = "jwt error"
)

// The arguments of a jwt error. Clients of the other panels get new
// credentials when they read the first one.
const (
	argTicket  = "jwt: exp claim is invalid"
	argRevoked = "access revoked"
)

// frame is a message in both directions.
type frame struct {
	Event string   `json:"event"`
	Args  []string `json:"args,omitempty"`
}

// arg is the first argument, or nothing.
func (f frame) arg() string {
	if len(f.Args) == 0 {
		return ""
	}
	return f.Args[0]
}

// decodeFrame reads a message of the client. Like the daemon of the other
// panels it passes over what is no event (ok is false) and reads a missing
// argument, which their clients send as null, as an empty one.
func decodeFrame(data []byte) (f frame, ok bool) {
	if len(data) > maxFrame || json.Unmarshal(data, &f) != nil {
		return frame{}, false
	}
	return f, slices.Contains([]string{eventAuth, eventCommand, eventPower, eventSendLogs, eventSendStats}, f.Event)
}

// stats is the argument of a stats event, a JSON text of its own.
type stats struct {
	MemoryBytes      int64        `json:"memory_bytes"`
	MemoryLimitBytes int64        `json:"memory_limit_bytes"`
	CPUAbsolute      float64      `json:"cpu_absolute"`
	Network          networkStats `json:"network"`
	Uptime           int64        `json:"uptime"` // milliseconds
	State            string       `json:"state"`
	DiskBytes        int64        `json:"disk_bytes"`
}

type networkStats struct {
	RxBytes int64 `json:"rx_bytes"`
	TxBytes int64 `json:"tx_bytes"`
}

// statsOf is a sample of the node in the units of the clients: percent of one
// core, bytes and milliseconds. A server that is offline uses nothing but its
// disk; the node knows its memory limit only while it runs.
func statsOf(sample ws.ServerStats, state ws.ServerStatusState, memoryLimit, uptime int64) stats {
	out := stats{State: string(state), DiskBytes: sample.DiskUsedBytes, MemoryLimitBytes: memoryLimit}
	if sample.MemoryMaxBytes > 0 {
		out.MemoryLimitBytes = sample.MemoryMaxBytes
	}
	if state == ws.ServerStatusStateOffline {
		return out
	}
	out.MemoryBytes, out.CPUAbsolute, out.Uptime = sample.MemoryCurrentBytes, float64(sample.CpuUsagePermille)/10, max(uptime, 0)
	out.Network = networkStats{RxBytes: sample.NetworkRxBytes, TxBytes: sample.NetworkTxBytes}
	return out
}

// installing reports whether the install of a server is under way.
func installing(s servers.Server) bool {
	return s.InstallState == servers.InstallPending || s.InstallState == servers.InstallRunning
}

// backlog keeps the last lines of the console for "send logs".
type backlog struct {
	lines []string
	bytes int
}

const (
	backlogLines = 150
	backlogBytes = 128 << 10
)

func (b *backlog) add(lines ...string) {
	b.lines = append(b.lines, lines...)
	for _, line := range lines {
		b.bytes += len(line)
	}
	drop := 0
	for drop < len(b.lines) && (len(b.lines)-drop > backlogLines || b.bytes > backlogBytes) {
		b.bytes -= len(b.lines[drop])
		drop++
	}
	clear(b.lines[:drop]) // frees them
	b.lines = b.lines[drop:]
}
