package api

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/ws"
)

// TASK-0219 ALGO-05: a saturated subscriber closes the transport with a
// retryable code, and reconnecting snapshots the final state after silence.
func TestAlgoConsoleOverflowReconnectsWithFinalState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		p := h.backend.pipeline
		p.Status(ws.ServerStatusStateRunning)
		c := h.dial(t)
		c.SetReadLimit(1 << 20)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, nil)
		p.Line(strings.Repeat("x", 65536))
		synctest.Wait() // the server blocks on the unread net.Pipe
		for range 256 {
			p.Line("output")
		}
		p.Status(ws.ServerStatusStateOffline)
		for {
			_, _, err := c.Read(context.Background())
			if err != nil {
				if websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
					t.Fatalf("overflow close: %v", err)
				}
				break
			}
		}
		reconnected := h.dial(t)
		defer func() { _ = reconnected.CloseNow() }()
		send(t, reconnected, ws.ClientAuth{Token: h.token(t, nil).Reveal()})
		if _, ok := read(t, reconnected).(ws.ServerAuthOK); !ok {
			t.Fatal("missing auth_ok")
		}
		status, ok := read(t, reconnected).(ws.ServerStatus)
		if !ok || status.State != ws.ServerStatusStateOffline {
			t.Fatal("reconnect did not repair final lifecycle state")
		}
	})
}
