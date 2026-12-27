package console

import (
	"testing"
	"time"

	"github.com/halvo/halvo/gen/ws"
)

// TASK-0219 ALGO-05: a final control event must either arrive or force a
// reconnect/resnapshot, even when no more game output follows it.
func TestAlgoFinalControlOverflowRepairsState(t *testing.T) {
	for _, kind := range []string{"status", "console_state", "feature"} {
		t.Run(kind, func(t *testing.T) {
			p := NewPipeline(time.Now)
			p.Status(ws.ServerStatusStateRunning)
			p.Features("start", []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula})
			_, _, queue, release := p.Subscribe()
			defer release()
			for range 256 {
				p.Line("output")
			}
			switch kind {
			case "status":
				p.Status(ws.ServerStatusStateOffline)
			case "console_state":
				p.ConsoleState(true)
			case "feature":
				p.Line("You need to agree to the EULA in order to run the server")
			}
			for {
				select {
				case message, ok := <-queue:
					if !ok {
						if len(p.clients) != 0 {
							t.Fatal("closed subscriber still registered")
						}
						return
					}
					switch m := message.(type) {
					case ws.ServerStatus:
						if kind == "status" && m.State == ws.ServerStatusStateOffline {
							return
						}
					case ws.ServerConsoleState:
						if kind == "console_state" && m.State == ws.ServerConsoleStateStateDetached {
							return
						}
					case ws.ServerFeatureDetected:
						if kind == "feature" && m.Feature == ws.ServerFeatureDetectedFeatureEula {
							return
						}
					}
				default:
					t.Fatal("final control state lost without closing subscriber")
				}
			}
		})
	}
}
