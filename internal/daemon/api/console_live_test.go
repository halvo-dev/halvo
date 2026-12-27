package api

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/ws"
)

// Three consoles of one server get the same live stats, one message per second
// each, from one sampler. It starts with the first authenticated client and
// ends with the last one.
// Task: TASK-0561 AC-01, AC-02
func TestConsoleLiveStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		var samples atomic.Int64
		h.backend.pipeline.LiveStats(t.Context(), func(context.Context) (ws.ServerStats, bool) {
			n := samples.Add(1)
			return ws.ServerStats{SampledAt: time.Now().UTC().Format(time.RFC3339Nano), CpuUsagePermille: n, DiskState: ws.ServerStatsDiskStateOk, BlockIo: &ws.ServerStatsBlockIo{ReadBytes: 10 * n, WriteBytes: 20 * n}}, true
		})
		h.backend.pipeline.Status(ws.ServerStatusStateRunning)
		var consoles []*websocket.Conn
		for range 3 {
			c := h.dial(t)
			defer func() { _ = c.CloseNow() }()
			consoles = append(consoles, c)
		}
		// Connected but not authenticated: nobody may see stats yet.
		synctest.Sleep(3 * time.Second)
		if n := samples.Load(); n != 0 {
			t.Fatalf("%d samples before auth", n)
		}
		for _, c := range consoles {
			auth(t, h, c, nil)
			synctest.Wait() // the first client has its first sample
		}
		start := time.Now()
		var last int64
		for second := range 4 {
			for i, c := range consoles {
				if second == 0 && i > 0 {
					continue // the first sample was taken for the first client
				}
				m, ok := read(t, c).(ws.ServerStats)
				if !ok || m.BlockIo == nil || m.BlockIo.ReadBytes != 10*m.CpuUsagePermille || m.BlockIo.WriteBytes != 20*m.CpuUsagePermille {
					t.Fatalf("console %d second %d: %+v", i, second, m)
				}
				if last = int64(second + 1); m.CpuUsagePermille != last || time.Since(start) != time.Duration(second)*time.Second {
					t.Fatalf("console %d got sample %d after %v, want %d", i, m.CpuUsagePermille, time.Since(start), last)
				}
			}
		}
		for _, c := range consoles {
			_ = c.CloseNow()
		}
		synctest.Sleep(time.Minute)
		if n := samples.Load(); n != last {
			t.Fatalf("%d samples after the last console closed, want %d", n, last)
		}
	})
}
