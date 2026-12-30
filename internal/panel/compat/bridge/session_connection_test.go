package bridge_test

import (
	"testing"

	"github.com/halvo/halvo/internal/shared/connlimit/connlimittest"
)

// The connection of a console stays once a ticket has opened it, until it ends.
// Before that it makes room like any other. When it has made room while the
// ticket is checked, no console opens.
//
// Task: TASK-0738 AC-02, AC-03 (S-09)
func TestAttackConnectionOfAConsole(t *testing.T) {
	for name, tc := range map[string]struct{ ticket, during bool }{
		"with a ticket": {ticket: true}, "without a ticket": {}, "while a ticket is checked": {ticket: true, during: true},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				conn := connlimittest.New(t)
				w.panel.close()
				w.panel = serve(conn.Handler(w.bridge))
				if tc.during {
					w.bridge.Keys = crashing{w.native, func() {
						if conn.Stays() {
							t.Error("a ticket keeps the connection before it is checked")
						}
					}}
				}
				c := w.connect()
				if tc.ticket {
					c.send("auth", w.ticket(w.key))
				}
				if tc.during {
					c.want()
					if c.err == nil || w.node.shown() != 0 {
						t.Errorf("the client has %v, the node %d tokens", c.err, w.node.shown())
					}
					return
				}
				if conn.Stays() != tc.ticket {
					t.Errorf("the connection stays: %t", !tc.ticket)
				}
				if !tc.ticket {
					return
				}
				c.want("auth success", "status|running")
				_ = c.conn.CloseNow()
				pass(0)
				if conn.Stays() {
					t.Error("the connection stays after its end")
				}
			})
		})
	}
}
