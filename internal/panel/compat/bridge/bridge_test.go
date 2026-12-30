package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

const revokedClose = websocket.StatusPolicyViolation

// Every event of D29 in both directions, between a client of the other panels
// and the console of a node.
//
// Task: TASK-0530 AC-02 (SPEC-0016 AC-09)
func TestEvents(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		for i := range 400 {
			w.node.backlog = append(w.node.backlog, fmt.Sprintf("old %d", i))
		}
		c := w.open()

		w.node.push(ws.ServerOutput{Lines: []string{"one", "", "\x1b[31mthree"}})
		c.want("console output|one", "console output|", "console output|\x1b[31mthree")
		c.send("send logs")
		logs := c.take()
		if len(logs) != 150 || logs[0] != "console output|old 253" || logs[149] != "console output|\x1b[31mthree" {
			t.Errorf("%d lines of the backlog, from %q to %q", len(logs), logs[0], logs[len(logs)-1])
		}

		started := time.Now().Add(-90 * time.Second)
		w.native.set(func(n *native) { n.server.Applied = &servers.Applied{ContainerStartedAt: &started} })
		pass(3 * time.Second)
		w.node.push(ws.ServerStats{
			SampledAt: "2000-01-01T00:00:00Z", CpuUsagePermille: 1234, MemoryCurrentBytes: 5 << 20, MemoryMaxBytes: 2 << 30,
			NetworkRxBytes: 7, NetworkTxBytes: 8, DiskUsedBytes: 9, DiskState: ws.ServerStatsDiskStateOk,
		})
		const running = `stats|{"memory_bytes":5242880,"memory_limit_bytes":2147483648,"cpu_absolute":123.4,"network":{"rx_bytes":7,"tx_bytes":8},"uptime":93000,"state":"running","disk_bytes":9}`
		c.want(running)
		c.send("send stats")
		c.want(running)

		for _, state := range []ws.ServerStatusState{ws.ServerStatusStateStopping, ws.ServerStatusStateOffline, ws.ServerStatusStateStarting, ws.ServerStatusStateRunning} {
			w.node.push(ws.ServerStatus{State: state})
			got := c.take()
			if len(got) != 2 || got[0] != "status|"+string(state) || !strings.HasPrefix(got[1], "stats|") || !strings.Contains(got[1], `"state":"`+string(state)+`"`) {
				t.Errorf("state %s: %q", state, got)
			}
			if off := `stats|{"memory_bytes":0,"memory_limit_bytes":2147483648,"cpu_absolute":0,"network":{"rx_bytes":0,"tx_bytes":0},"uptime":0,"state":"offline","disk_bytes":9}`; state == ws.ServerStatusStateOffline && got[1] != off {
				t.Errorf("offline: %s", got[1])
			}
		}

		w.native.set(func(n *native) { n.server.InstallState = servers.InstallRunning })
		pass(3 * time.Second)
		c.want("install started")
		w.native.set(func(n *native) { n.server.InstallState = servers.InstallFailed })
		pass(3 * time.Second)
		c.want("install completed")

		w.node.push(ws.ServerError{Code: ws.ServerErrorCodeInternal, Message: "The node has a problem."})
		c.want("daemon error|The node has a problem.")
		for _, unknown := range []ws.ServerMessage{
			ws.ServerNotice{Code: ws.ServerNoticeCodeOutputDropped, Count: 3}, ws.ServerConsoleState{State: ws.ServerConsoleStateStateDetached},
		} {
			w.node.push(unknown)
			c.want()
		}

		c.send("send command", "say hi")
		c.send("set state", "restart") // not held
		c.send("set state", "kill")
		if got, want := w.native.actions(), []string{"command say hi from 192.0.2.1", "power kill from 192.0.2.1"}; !slices.Equal(got, want) {
			t.Errorf("did %q, want %q", got, want)
		}
		c.want("daemon error|This action is unauthorized.")
		if c.closed() != -1 {
			t.Errorf("closed: %v", c.err)
		}
	})
}

// The daemon sends the output of an install only to administrators, and the
// other panels do as well. A daemon that sends it here reaches only them.
//
// Task: TASK-0530 AC-02
func TestAttackInstallOutput(t *testing.T) {
	for _, root := range []bool{false, true} {
		inWorld(t, func(t *testing.T, w *world) {
			w.key.User.RootAdmin = root
			w.native.keys[w.key.ID] = w.key
			c := w.open()
			w.node.push(ws.ServerInstallState{State: ws.ServerInstallStateStateRunning})
			w.node.push(ws.ServerInstallOutput{Lines: []string{"unpacking", "done"}})
			w.node.push(ws.ServerInstallState{State: ws.ServerInstallStateStateSucceeded})
			want := []string{"install started", "install completed"}
			if root {
				want = []string{"install started", "install output|unpacking", "install output|done", "install completed"}
			}
			c.want(want...)
		})
	}
}

// Each message needs its permission at the moment in which it arrives, not
// when the console was opened (S-01).
//
// Task: TASK-0530 AC-02, negative case 1
func TestAttackEveryMessageIsChecked(t *testing.T) {
	const denied = "daemon error|This action is unauthorized."
	inWorld(t, func(t *testing.T, w *world) {
		c := w.open()
		c.send("send command", "first")
		c.want()
		w.native.set(func(n *native) { n.held = []permissions.Permission{permissions.ServerConsoleRead} })
		for _, message := range [][]string{{"send command", "second"}, {"set state", "start"}, {"set state", "stop"}, {"set state", "restart"}, {"set state", "kill"}} {
			c.send(message[0], message[1:]...)
			c.want(denied)
		}
		w.native.set(func(n *native) {
			n.held = []permissions.Permission{permissions.ServerConsoleRead, permissions.ServerPowerStart}
		})
		c.send("set state", "kill")
		c.want(denied)
		c.send("set state", "start")
		if got, want := w.native.actions(), []string{"command first from 192.0.2.1", "power start from 192.0.2.1"}; !slices.Equal(got, want) {
			t.Errorf("did %q, want %q", got, want)
		}

		// The refusals of the native service in the words of the other panel.
		pass(time.Second)
		w.native.set(func(n *native) {
			n.held, n.refuse = []permissions.Permission{permissions.ServerConsoleRead, permissions.ServerConsoleCommand}, problem.New(apierrors.ServerNotRunning, "")
		})
		c.send("send command", "hunter2")
		c.want("daemon error|Server must be online in order to send commands.")
		w.native.set(func(n *native) { n.refuse = errors.New("the database is away") })
		c.send("send command", "hunter2")
		if got := c.take(); len(got) != 1 || strings.Contains(got[0], "database") || !strings.HasPrefix(got[0], "daemon error|") {
			t.Errorf("a fault: %q", got)
		}
		if logs := w.logs.String(); !strings.Contains(logs, "the database is away") || strings.Contains(logs, "hunter2") {
			t.Error("the log lacks the fault, or has the line")
		}
		if got := w.native.actions(); len(got) != 0 {
			t.Errorf("did %q", got)
		}

		// Reading the backlog again needs the permission to read, now.
		w.native.set(func(n *native) { n.held = []permissions.Permission{permissions.ServerConsoleCommand} })
		w.node.push(ws.ServerOutput{Lines: []string{"live"}})
		c.take()
		c.send("send logs")
		c.want("jwt error|access revoked")
		c.wantClosed(revokedClose)

		// So does everything need the key, now: the root flag of its owner, for
		// example, is the one of the start.
		w.native.set(func(n *native) { n.held, n.refuse = append(n.held, permissions.ServerConsoleRead), nil })
		c = w.open()
		w.native.set(func(n *native) { clear(n.keys) })
		c.send("send command", "after the key")
		c.want("jwt error|access revoked")
		c.wantClosed(revokedClose)
		if got := w.native.actions(); len(got) != 0 {
			t.Errorf("did %q", got)
		}
		if w.native.cached {
			t.Error("a check saw the grants that the request cached")
		}
	})
}

// A client may send its lines and leave: they are carried out, in their order.
//
// Task: TASK-0530 AC-02
func TestActionsOutliveTheClient(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		c := w.open()
		hold := make(chan struct{})
		w.native.set(func(n *native) { n.hold = hold })
		for i := range 5 {
			c.send("send command", fmt.Sprint(i))
		}
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
		close(hold)
		if got, want := strings.Join(w.native.actions(), ", "), "command 0 from 192.0.2.1, command 1 from 192.0.2.1, command 2 from 192.0.2.1, command 3 from 192.0.2.1, command 4 from 192.0.2.1"; got != want {
			t.Errorf("did %s", got)
		}
	})
}

// A ticket opens one console, of its server, for a client that could use the
// key itself, and for ten minutes.
//
// Task: TASK-0530 AC-02 (S-02)
func TestAttackTickets(t *testing.T) {
	const refused = "jwt error|jwt: exp claim is invalid"
	inWorld(t, func(t *testing.T, w *world) {
		used := w.ticket(w.key)
		first := w.connect()
		first.send("auth", used)
		first.want("auth success", "status|running")

		late := w.ticket(w.key)
		pass(bridge.TicketLife)
		elsewhere := w.ticket(w.key)
		w.tickets.mu.Lock()
		for hash, ticket := range w.tickets.stored {
			if ticket.ExpiresAt.After(time.Now()) {
				ticket.ServerID = ids.New(ids.Server)
				w.tickets.stored[hash] = ticket
			}
		}
		w.tickets.mu.Unlock()
		gone := w.key
		gone.ID = ids.New(ids.Key)
		for name, ticket := range map[string]string{
			"used": used, "expired": late, "of another server": elsewhere, "of a deleted key": w.ticket(gone),
			"empty": "", "unknown": strings.Repeat("A", 43), "long": strings.Repeat("A", 4000), "the token of the node": nativeToken,
		} {
			c := w.connect()
			c.send("auth", ticket)
			if got := c.take(); !slices.Equal(got, []string{refused}) {
				t.Errorf("a ticket %s: %q", name, got)
			}
			// The connection waits for a better one.
			c.send("send logs")
			c.want(refused)
			c.send("auth", w.ticket(w.key))
			c.want("auth success", "status|running")
			_ = c.conn.CloseNow()
		}

		// From an address that the key does not allow a ticket is worth nothing,
		// although the key was used for it from another one.
		w.native.set(func(n *native) { n.denied = "198.51.100.7" })
		c := w.connect(from("198.51.100.7"))
		c.send("auth", w.ticket(w.key))
		c.want(refused)

		// Guessing ends the connection.
		for range 3 {
			c.send("auth", strings.Repeat("B", 43))
			c.want(refused)
		}
		c.send("auth", strings.Repeat("B", 43))
		c.want()
		c.wantClosed(revokedClose)
	})
}

// Without a ticket nothing is said about the server, and not for long.
//
// Task: TASK-0530 AC-02 (S-08)
func TestAttackNoTicket(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		c := w.connect()
		for _, message := range [][]string{{"send logs"}, {"send stats"}, {"send command", "op me"}, {"set state", "kill"}} {
			c.send(message[0], message[1:]...)
			c.want("jwt error|jwt: exp claim is invalid")
		}
		for _, passedOver := range []string{`{`, `[]`, `"auth"`, `{"event":"unknown","args":[]}`, `{"event":5}`, `{"event":"auth","args":[{}]}`, `{"args":["x"]}`} {
			c.raw(passedOver)
			c.want()
		}
		if got, n := w.native.actions(), w.node.shown(); len(got) != 0 || n != 0 {
			t.Errorf("did %q, showed the node %d tokens", got, n)
		}
		pass(10 * time.Second)
		c.wantClosed(revokedClose)

		unknown := *w
		unknown.uuid = "01890000-0000-7000-8000-000000000000"
		other := unknown.connect()
		other.send("send logs")
		other.want("jwt error|jwt: exp claim is invalid")
		w.clients = append(w.clients, unknown.clients...)
	})
}

// The client is told one minute before its ticket ends and when it does. A new
// ticket, before or after, goes on with the same console.
//
// Task: TASK-0530 AC-02
func TestTicketLife(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		opened := time.Now()
		c := w.open()
		at := func(d time.Duration) {
			t.Helper()
			pass(time.Until(opened.Add(d)))
		}
		at(9*time.Minute - time.Millisecond)
		c.want()
		at(9 * time.Minute)
		c.want("token expiring")
		w.node.push(ws.ServerOutput{Lines: []string{"still there"}})
		c.want("console output|still there")
		renewal := w.ticket(w.key) // ends at 19 minutes, whenever it is used
		pass(30 * time.Second)
		c.send("auth", renewal)
		c.want("auth success", "status|running")

		at(18*time.Minute - time.Millisecond)
		c.want()
		at(18 * time.Minute)
		c.want("token expiring")
		at(19*time.Minute - time.Millisecond)
		c.want()
		at(19 * time.Minute)
		c.want("token expired")
		w.node.push(ws.ServerOutput{Lines: []string{"while away"}})
		w.node.push(ws.ServerStatus{State: ws.ServerStatusStateStopping})
		c.want()
		c.send("send command", "too late")
		c.want("token expired")
		if got := w.native.actions(); len(got) != 0 {
			t.Errorf("did %q", got)
		}

		// The ticket of somebody else extends nothing, nor does the one of
		// another key of the same user: the console has the scopes of its own.
		for name, user := range map[string]string{"another user": ids.New(ids.User), "another key": w.key.User.ID} {
			c.send("auth", w.ticket(w.another(user)))
			if got := c.take(); !slices.Equal(got, []string{"jwt error|jwt: exp claim is invalid"}) {
				t.Errorf("the ticket of %s: %q", name, got)
			}
		}
		w.node.push(ws.ServerOutput{Lines: []string{"not for you"}})
		c.want()

		c.send("auth", w.ticket(w.key))
		c.want("auth success", "status|stopping")
		c.send("send logs")
		c.want("console output|still there", "console output|while away", "console output|not for you")
		if n := w.node.shown(); n < 5 { // two to open, then one every four minutes
			t.Errorf("the node saw %d tokens: they are not renewed", n)
		}

		at(29 * time.Minute)
		c.want("token expiring", "token expired")
		at(30*time.Minute - time.Millisecond)
		if c.closed() != -1 {
			t.Fatalf("closed early: %v", c.err)
		}
		at(30 * time.Minute)
		c.wantClosed(revokedClose)

		for _, message := range c.everything() {
			if strings.Contains(message, nativeToken) {
				t.Fatalf("the client got the token of the node: %s", message)
			}
		}
		if strings.Contains(w.logs.String(), nativeToken) {
			t.Error("the log has the token of the node")
		}
	})
}

// Whatever ends the access of a client ends its console within five seconds,
// also when it reads nothing (S-03).
//
// Task: TASK-0530 AC-02
func TestAttackRevocation(t *testing.T) {
	for name, revoke := range map[string]func(*world){
		"the key is deleted": func(w *world) { w.native.set(func(n *native) { clear(n.keys) }) },
		"the permission is taken away": func(w *world) {
			w.native.set(func(n *native) { n.held = []permissions.Permission{permissions.ServerDetailsRead} })
		},
		"the subuser is removed": func(w *world) { w.native.set(func(n *native) { n.missing = true }) },
		"the server is suspended": func(w *world) {
			w.native.set(func(n *native) { now := time.Now(); n.server.SuspendedAt = &now; n.held = nil })
		},
		"the WebSocket is switched off": func(w *world) { w.native.set(func(n *native) { n.on = false }) },
		"the node was told first": func(w *world) {
			for range 2 { // both of its connections
				w.node.live <- ws.ServerError{Code: ws.ServerErrorCodeSessionRevoked, Message: "Session revoked."}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				c := w.open()
				pass(time.Minute + 1234*time.Millisecond)
				c.want()

				silent, _, err := w.dial()
				if err != nil {
					t.Fatal(err)
				}
				go func() { // reads the two answers to its ticket and then nothing more
					for range 2 {
						_, _, _ = silent.conn.Read(t.Context())
					}
				}()
				silent.send("auth", w.ticket(w.key))
				w.node.live <- ws.ServerOutput{Lines: []string{"stuck"}} // one of the two gets it
				w.node.live <- ws.ServerOutput{Lines: []string{"stuck"}}
				pass(time.Second)
				c.take()

				revoke(w)
				pass(5 * time.Second)
				got := c.take()
				if len(got) == 0 || got[len(got)-1] != "jwt error|access revoked" {
					t.Errorf("the last events are %q", got)
				}
				c.wantClosed(revokedClose)
				if open := w.panel.open(); open != 0 {
					t.Errorf("%d connections to the bridge are open", open)
				}
				if open := w.node.pipes.open(); open != 0 {
					t.Errorf("%d connections to the node are open", open)
				}
			})
		})
	}
}

// A panel that cannot check the key or the permission any more ends the console
// instead of going on; one failed check does not.
//
// Task: TASK-0530 AC-02 (S-03)
func TestAttackNoAnswerAboutTheAccess(t *testing.T) {
	away := errors.New("no database")
	for name, set := range map[string]func(*native, error){
		"key":        func(n *native, err error) { n.keyFault = err },
		"permission": func(n *native, err error) { n.fault = err },
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				c := w.open()
				w.native.set(func(n *native) { set(n, away) })
				pass(5 * time.Second)
				w.native.set(func(n *native) { set(n, nil) })
				pass(time.Minute)
				if c.want(); c.closed() != -1 {
					t.Fatalf("closed after one failure: %v", c.err)
				}
				w.native.set(func(n *native) { set(n, away) })
				pass(15 * time.Second)
				c.want("jwt error|access revoked")
				c.wantClosed(revokedClose)
			})
		})
	}
}

// A client or a node that is gone without a word does not hold a console.
//
// Task: TASK-0530 AC-02 (S-08)
func TestAttackSilence(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		c, _, err := w.dial()
		if err != nil {
			t.Fatal(err)
		}
		go func() { // reads the two answers to its ticket and then nothing more
			for range 2 {
				_, _, _ = c.conn.Read(t.Context())
			}
		}()
		c.send("auth", w.ticket(w.key))
		if w.panel.open() != 1 || w.node.pipes.open() != 1 {
			t.Fatal("no console is open")
		}
		pass(2 * time.Minute)
		if w.panel.open() != 0 || w.node.pipes.open() != 0 {
			t.Error("a client that is gone still has its console")
		}

		w.node.mu.Lock()
		w.node.deaf = true
		w.node.mu.Unlock()
		c = w.open()
		pass(2 * time.Minute)
		c.want("daemon error|The connection to the node was lost.")
		c.wantClosed(websocket.StatusTryAgainLater)
	})
}

// The limits of D29: sockets, the size of a message, the messages of a second
// and the connections without a ticket (S-08). None of them is shared by all
// (S-09).
//
// Task: TASK-0530 AC-02
func TestAttackLimits(t *testing.T) {
	t.Run("consoles per key and server", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			var clients []*client
			for range 5 {
				clients = append(clients, w.open())
			}
			sixth := w.connect()
			sixth.send("auth", w.ticket(w.key))
			sixth.want("daemon error|Too many consoles are open.")
			sixth.wantClosed(websocket.StatusTryAgainLater)

			other := w.key
			other.ID = ids.New(ids.Key)
			w.native.set(func(n *native) { n.keys[other.ID] = other })
			c := w.connect()
			c.send("auth", w.ticket(other))
			c.want("auth success", "status|running")
			_ = clients[0].conn.Close(websocket.StatusNormalClosure, "")
			clients[0].wantClosed(websocket.StatusNormalClosure)
			w.open()
		})
	})
	t.Run("consoles per user and node", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			var clients []*client
			for i := range 16 { // 25 keys of one account have no more
				c := w.connect()
				c.send("auth", w.ticket(w.another(w.key.User.ID)))
				if got := c.take(); !slices.Equal(got, []string{"auth success", "status|running"}) {
					t.Fatalf("console %d: %q", i+1, got)
				}
				clients = append(clients, c)
			}
			refused := w.connect()
			refused.send("auth", w.ticket(w.another(w.key.User.ID)))
			refused.want("daemon error|Too many consoles are open.")
			refused.wantClosed(websocket.StatusTryAgainLater)
			if n := w.node.shown(); n != 2*16 {
				t.Errorf("the node was shown %d tokens", n)
			}

			c := w.connect()
			c.send("auth", w.ticket(w.another(ids.New(ids.User))))
			c.want("auth success", "status|running")
			_ = clients[0].conn.Close(websocket.StatusNormalClosure, "")
			clients[0].wantClosed(websocket.StatusNormalClosure)
			w.open()
		})
	})
	t.Run("a node has no place for the user", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			w.node.perUser = true // with consoles in the web interface
			c := w.connect()
			c.send("auth", w.ticket(w.key))
			c.want("daemon error|Too many consoles are open.")
			c.wantClosed(websocket.StatusTryAgainLater)
			if log := w.logs.String(); strings.Contains(log, "cannot open") {
				t.Errorf("a limit is no fault: %s", log)
			}
		})
	})
	t.Run("consoles that open at once", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			w.node.slow = time.Second // after a restart
			var clients []*client
			for range 40 {
				c := w.connect(from(fmt.Sprintf("198.51.100.%d", len(clients))))
				c.send("auth", w.ticket(w.another(ids.New(ids.User))))
				clients = append(clients, c)
			}
			pass(8 * time.Second)
			for i, c := range clients {
				if got := c.take(); !slices.Equal(got, []string{"auth success", "status|running"}) {
					t.Errorf("console %d: %q (%v)", i+1, got, c.err)
				}
			}
			if w.node.refused != 0 {
				t.Errorf("the node refused %d connections", w.node.refused)
			}
		})
	})
	t.Run("a backlog that does not end", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			set := func(stuck bool) {
				w.node.mu.Lock()
				defer w.node.mu.Unlock()
				w.node.stuck = stuck
			}
			set(true)
			for range 10 {
				w.connect().send("auth", w.ticket(w.another(ids.New(ids.User))))
			}
			set(false)
			w.open()               // it holds back nobody
			pass(15 * time.Second) // the others give up
		})
	})
	t.Run("a node without a place", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			w.node.full = true // one of before TASK-0530 counts every console by address
			patient := w.connect()
			patient.send("auth", w.ticket(w.key))
			pass(10 * time.Second)
			patient.want()
			w.node.mu.Lock()
			if w.node.refused > 11 {
				t.Errorf("%d connections in ten seconds", w.node.refused)
			}
			w.node.full = false
			w.node.mu.Unlock()
			pass(time.Second)
			patient.want("auth success", "status|running")

			w.node.mu.Lock()
			w.node.full = true
			w.node.mu.Unlock()
			c := w.connect()
			c.send("auth", w.ticket(w.key))
			pass(15 * time.Second)
			c.want("daemon error|Too Many Attempts.")
			c.wantClosed(websocket.StatusTryAgainLater)
		})
	})
	t.Run("size of a message", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			c := w.open()
			fits := `{"event":"send command","args":["` + strings.Repeat("x", 64<<10-36) + `"]}`
			if len(fits) != 64<<10 {
				t.Fatalf("%d bytes", len(fits))
			}
			c.raw(fits) // no command is that long: it is refused, never cut
			if got := c.take(); len(got) != 1 || !strings.HasPrefix(got[0], "daemon error|") || c.closed() != -1 {
				t.Fatalf("got %q (%v)", got, c.err)
			}
			longest := strings.Repeat("x", 1024) // for the native service
			c.send("send command", longest)
			if got := w.native.actions(); len(got) != 1 || !strings.HasPrefix(got[0], "command "+longest+" ") {
				t.Fatalf("did %q", got)
			}
			go func() { _ = c.conn.Write(t.Context(), websocket.MessageText, []byte(fits+" ")) }()
			c.wantClosed(websocket.StatusMessageTooBig)
		})
	})
	t.Run("messages per second", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			c, quiet := w.open(), w.open()
			for range 3 { // seconds
				for range 14 {
					c.send("send command", "x")
				}
				if n, refused := len(w.native.actions()), len(c.take()); n != 10 || refused != 4 {
					t.Errorf("%d commands in a second, %d refused", n, refused)
				}
				pass(time.Second)
			}
			quiet.send("send command", "y")
			if n := len(w.native.actions()); n != 1 {
				t.Error("one connection used up the limit of another")
			}
			for range 80 {
				if c.closed() != -1 {
					break
				}
				_ = c.conn.Write(t.Context(), websocket.MessageText, []byte(`{"event":"nothing"}`))
			}
			c.wantClosed(revokedClose)
		})
	})
	t.Run("commands that wait", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			c := w.open()
			hold := make(chan struct{})
			w.native.set(func(n *native) { n.hold = hold })
			for range 20 { // two per second: within the rate, but the node is slow
				c.send("send command", "x")
				c.send("send command", "x")
				if len(c.take()) > 0 {
					close(hold)
					if n := len(w.native.actions()); n > 11 {
						t.Errorf("%d commands waited", n)
					}
					return
				}
				pass(time.Second)
			}
			t.Error("the commands pile up without an end")
		})
	})
	t.Run("connections without a ticket", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			opened := w.open()
			var first *client
			for i := range 10 {
				c := w.connect(from(fmt.Sprintf("2001:db8:1:2::%x", i+1)))
				if first == nil {
					first = c
				}
			}
			if _, answer, err := w.dial(from("2001:db8:1:2:ffff::1")); err == nil || answer == nil || answer.StatusCode != http.StatusTooManyRequests || answer.Header.Get("Retry-After") == "" {
				t.Errorf("the eleventh of a network: %v (%+v)", err, answer)
			}
			for i := range 90 {
				w.connect(from(fmt.Sprintf("198.51.100.%d", i+1)))
			}
			if first.closed() != -1 {
				t.Fatalf("closed early: %v", first.err)
			}
			w.connect(from("203.0.113.1"))
			first.wantClosed(websocket.StatusTryAgainLater)
			if opened.closed() != -1 {
				t.Errorf("a console with a ticket made room: %v", opened.err)
			}
		})
	})
}

// Whatever happens to the consoles that open on a node, those of other users
// and of other nodes open at once.
//
// Task: TASK-0530 AC-02 (S-08, S-09)
func TestAttackOpeningHoldsNobodyUp(t *testing.T) {
	opened := []string{"auth success", "status|running"}
	try := func(w *world, user string) *client {
		c := w.connect()
		c.send("auth", w.ticket(w.another(user)))
		return c
	}
	t.Run("a user whose own calls are in the way", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			greedy, tried := ids.New(ids.User), atomic.Int32{}
			w.bridge.Nodes = dials{w.native, func(ctx context.Context, user, _ string) error {
				if user != greedy {
					return nil
				}
				tried.Add(1)
				select { // as datapath waits for a slot of the key or of the user
				case <-time.After(5 * time.Second):
					return problem.RateLimited(5 * time.Second)
				case <-ctx.Done():
					return context.Cause(ctx)
				}
			}}
			var own []*client
			for range 16 {
				own = append(own, try(w, greedy))
			}
			try(w, ids.New(ids.User)).want(opened...)
			if n := tried.Load(); n != 2 {
				t.Errorf("one user has %d places", n)
			}
			pass(5*time.Second + time.Millisecond)
			if n := tried.Load(); n != 4 {
				t.Errorf("%d tries after the first two ended", n)
			}
			refused := 0
			for _, c := range own {
				if got := c.take(); len(got) > 0 {
					refused++
					if !slices.Equal(got, []string{"daemon error|Too Many Attempts."}) || c.closed() != websocket.StatusTryAgainLater {
						t.Errorf("got %q (%v)", got, c.err)
					}
				}
			}
			if refused != 2 {
				t.Errorf("%d consoles are refused", refused)
			}
			pass(10 * time.Second)
		})
	})
	t.Run("users that a node refuses", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			var refused sync.Map
			w.bridge.Nodes = dials{w.native, func(_ context.Context, user, _ string) error {
				if _, no := refused.Load(user); no {
					return &datapath.Refusal{Err: problem.RateLimited(5 * time.Second)}
				}
				return nil
			}}
			var waiting []*client
			for range 7 {
				user := ids.New(ids.User)
				refused.Store(user, true)
				waiting = append(waiting, try(w, user))
			}
			try(w, ids.New(ids.User)).want(opened...)
			refused.Clear()
			pass(time.Second)
			for _, c := range waiting {
				c.want(opened...)
			}
		})
	})
	t.Run("a refused user whose time ends in the queue", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			refused := ids.New(ids.User)
			w.bridge.Nodes = dials{w.native, func(ctx context.Context, user, _ string) error {
				if user == refused {
					return &datapath.Refusal{Err: problem.RateLimited(5 * time.Second)}
				}
				<-ctx.Done()
				return context.Cause(ctx)
			}}
			c := try(w, refused)
			pass(500 * time.Millisecond)
			for range 6 {
				try(w, ids.New(ids.User)).want()
			}
			pass(14500 * time.Millisecond)
			c.want("daemon error|Too Many Attempts.")
			c.wantClosed(websocket.StatusTryAgainLater)
			pass(time.Second)
		})
	})
	t.Run("openings that failed", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			var fault error
			w.bridge.Nodes = dials{w.native, func(context.Context, string, string) error { return fault }}
			fail := func(how string, after time.Duration) {
				t.Helper()
				for range 7 { // one more than there are places
					c := try(w, ids.New(ids.User))
					pass(after)
					if got := c.take(); len(got) != 1 || !strings.HasPrefix(got[0], "daemon error|") {
						t.Fatalf("%s: %q", how, got)
					}
				}
			}
			fault = problem.New(apierrors.NodeOffline, "")
			fail("no connection", 0)
			fault = nil
			try(w, ids.New(ids.User)).want(opened...)

			silent := func(on bool) {
				w.node.mu.Lock()
				defer w.node.mu.Unlock()
				w.node.mute = on
			}
			silent(true)
			fail("no answer", 15*time.Second)
			silent(false)
			try(w, ids.New(ids.User)).want(opened...)
		})
	})
	t.Run("another node that does not answer", func(t *testing.T) {
		inWorld(t, func(t *testing.T, w *world) {
			var stuck string
			w.native.set(func(n *native) { stuck = n.server.NodeID })
			w.bridge.Nodes = dials{w.native, func(ctx context.Context, _, node string) error {
				if node == stuck {
					<-ctx.Done()
				}
				return context.Cause(ctx)
			}}
			for range 7 {
				try(w, ids.New(ids.User)).want()
			}
			w.native.set(func(n *native) { n.server.NodeID = ids.New(ids.Node) })
			try(w, ids.New(ids.User)).want(opened...)
			pass(15 * time.Second)
		})
	})
}

// The HTTP server survives a panic of a connection. No place stays taken then,
// neither while a console opens nor later.
//
// Task: TASK-0530 AC-02 (S-08)
func TestAttackPanicKeepsNoPlace(t *testing.T) {
	crash := func() { panic(http.ErrAbortHandler) } // the one that the server does not log
	for name, after := range map[string]bool{"while it opens": false, "after it opened": true} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				for range 6 { // more often than there are places
					var c *client
					if after {
						c = w.open()
						w.bridge.Keys = crashing{w.native, crash}
					} else {
						c = w.connect()
						w.bridge.Nodes = dials{w.native, func(context.Context, string, string) error { crash(); return nil }}
					}
					c.send("auth", w.ticket(w.key))
					w.bridge.Keys, w.bridge.Nodes = w.native, w.native
					c.want()
					if c.err == nil {
						t.Fatal("the connection goes on")
					}
				}
				w.open()
			})
		})
	}
}

// A program may send any origin, because the ticket is what counts. A page in a
// browser cannot choose its own: it must be listed (D28).
//
// Task: TASK-0530 AC-02
func TestAttackOrigins(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.native.origins = []string{"https://billing.example.com"}
		browser := header("User-Agent", "Mozilla/5.0 (X11; Linux x86_64)")
		for name, c := range map[string]struct {
			options []dialOption
			ok      bool
		}{
			"a program without one":             {nil, true},
			"a program with one":                {[]dialOption{header("Origin", "https://evil.example.com"), header("User-Agent", "Go-http-client/1.1")}, true},
			"a browser at a listed one":         {[]dialOption{browser, header("Origin", "https://billing.example.com")}, true},
			"a browser at the panel":            {[]dialOption{browser, header("Origin", panelOrigin)}, true},
			"a browser elsewhere":               {[]dialOption{browser, header("Origin", "https://evil.example.com")}, false},
			"a browser at another port":         {[]dialOption{browser, header("Origin", "https://billing.example.com:8443")}, false},
			"a browser at another scheme":       {[]dialOption{browser, header("Origin", "http://billing.example.com")}, false},
			"a browser without a real one":      {[]dialOption{browser, header("Origin", "null")}, false},
			"a browser with two":                {[]dialOption{browser, header("Origin", "https://billing.example.com"), func(r *http.Request) { r.Header.Add("Origin", "https://evil.example.com") }}, false},
			"a page beside a listed one":        {[]dialOption{browser, header("Origin", "https://billing.example.com https://evil.example.com")}, false},
			"a browser with another user agent": {[]dialOption{header("Sec-Fetch-Mode", "websocket"), header("Origin", "https://evil.example.com")}, false},
		} {
			_, answer, err := w.dial(c.options...)
			if ok := err == nil; ok != c.ok || !ok && (answer == nil || answer.StatusCode != http.StatusForbidden) {
				t.Errorf("%s: %v (%+v)", name, err, answer)
			}
		}
	})
}

// A path that is none, a panel without the bridge and another method have the
// answer of every unknown path; the setting also refuses new tickets.
//
// Task: TASK-0530 AC-02
func TestNotFound(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.ticket(w.key)
		uuid := w.uuid
		get := func(method, path string) int {
			t.Helper()
			r, err := http.NewRequestWithContext(t.Context(), method, "http://panel.example.com"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := w.panel.client("").Do(r)
			if err != nil {
				t.Fatal(err)
			}
			_ = answer.Body.Close()
			return answer.StatusCode
		}
		for _, path := range []string{"/compat/ws/", "/compat/ws/servers/", "/compat/ws/servers/" + w.server, "/compat/ws/servers/" + uuid + "/", "/compat/ws/servers/" + uuid[:35], "/compat/ws/servers/" + strings.Repeat("0", 5000)} {
			if got := get(http.MethodGet, path); got != http.StatusNotFound {
				t.Errorf("%.60s: %d", path, got)
			}
		}
		if got := get(http.MethodPost, bridge.Path+uuid); got != http.StatusNotFound {
			t.Errorf("POST: %d", got)
		}
		if got := get(http.MethodGet, bridge.Path+uuid); got != http.StatusUpgradeRequired {
			t.Errorf("no WebSocket: %d", got)
		}
		w.native.set(func(n *native) { n.on = false })
		if _, answer, err := w.dial(); err == nil || answer.StatusCode != http.StatusNotFound {
			t.Errorf("switched off: %v", err)
		}
		if _, err := w.bridge.Issue(t.Context(), w.key, w.server); problem.CodeOf(err) != apierrors.Forbidden || err == nil {
			t.Errorf("a ticket while switched off: %v", err)
		}
		w.native.set(func(n *native) { n.fault = errors.New("no database") })
		if _, answer, err := w.dial(); err == nil || answer.StatusCode != http.StatusInternalServerError {
			t.Errorf("a fault: %v", err)
		}
	})
}

// While the panel updates itself it opens no console and carries out no action,
// as every route of the API; an open console goes on.
//
// Task: TASK-0530 AC-02
func TestAttackMaintenance(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		c := w.open()
		w.native.set(func(n *native) { n.updates = true })
		for _, action := range [][2]string{{"set state", "kill"}, {"send command", "say hunter2"}} {
			c.send(action[0], action[1])
			c.want("daemon error|Service Unavailable")
		}
		if got := w.native.actions(); len(got) != 0 {
			t.Errorf("did %q", got)
		}
		w.node.push(ws.ServerOutput{Lines: []string{"a line"}})
		c.want("console output|a line")
		c.send("send logs")
		c.want("console output|a line")
		if _, err := w.bridge.Issue(t.Context(), w.key, w.server); problem.CodeOf(err) != apierrors.Maintenance {
			t.Errorf("a ticket: %v", err)
		}
		if _, answer, err := w.dial(); err == nil || answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get("Retry-After") != "30" {
			t.Errorf("a connection: %v (%+v)", err, answer)
		}

		w.native.set(func(n *native) { n.updates = false })
		c.send("set state", "kill")
		c.want()
		if got := w.native.actions(); len(got) != 1 {
			t.Errorf("did %q afterwards", got)
		}
		w.open()
	})
}

// While a console is opened its access can end, and the node can refuse or say
// nothing. The client learns which, and no place stays taken.
//
// Task: TASK-0530 AC-02
func TestOpening(t *testing.T) {
	offline := func(n *native) { n.noToken = problem.New(apierrors.NodeOffline, "") }
	for name, c := range map[string]struct {
		before, during func(*native)
		mute           bool
		within         time.Duration
		want           string
		code           websocket.StatusCode
	}{
		"the node says nothing":                {mute: true, within: 15 * time.Second, want: "daemon error|", code: websocket.StatusTryAgainLater},
		"the key ends meanwhile":               {mute: true, during: func(n *native) { clear(n.keys) }, within: 5 * time.Second, want: "jwt error|access revoked", code: revokedClose},
		"the permission is gone by the token":  {before: func(n *native) { n.noToken = problem.New(apierrors.NotFound, "") }, want: "jwt error|access revoked", code: revokedClose},
		"the permission is gone by the ticket": {before: func(n *native) { n.held = nil }, want: "jwt error|access revoked", code: revokedClose},
		"the node is offline":                  {before: offline, want: "daemon error|", code: websocket.StatusTryAgainLater},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.node.mute = c.mute
				if c.before != nil {
					w.native.set(c.before)
				}
				for range 6 { // more often than there are places
					client := w.connect()
					client.send("auth", w.ticket(w.key))
					if c.mute {
						client.want()
					}
					if c.during != nil {
						w.native.set(c.during)
					}
					if c.within > 0 {
						pass(c.within)
					}
					if got := client.take(); len(got) != 1 || !strings.HasPrefix(got[0], c.want) || strings.Contains(got[0], "Too many") {
						t.Fatalf("got %q, want %q", got, c.want)
					}
					client.wantClosed(c.code)
					if c.during != nil {
						return
					}
				}
			})
		})
	}
}

// The end of the console on the node is told to the client, which may come
// back.
//
// Task: TASK-0530 AC-02
func TestTheNodeEndsTheConsole(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		c := w.open()
		w.node.end(4410)
		c.want("daemon error|The connection to the node was lost.")
		c.wantClosed(websocket.StatusTryAgainLater)

		w.native.set(func(n *native) { n.server.NodeID = ids.New(ids.Node) })
		w.native.node.pipes.close()
		w.native.node.pipes = serve(w.node)
		c = w.connect()
		c.send("auth", w.ticket(w.key))
		c.want("auth success", "status|running")
	})
}

// The answer to a ticket is of the dialect of its key, and the stored form of a
// ticket does not have its value.
//
// Task: TASK-0530 AC-02 (S-13)
func TestAttackTicketIsStoredAsHash(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.key.Format = auth.FormatPelican
		ticket := w.ticket(w.key)
		if len(ticket) != 43 || w.ticket(w.key) == ticket {
			t.Errorf("ticket %q", ticket)
		}
		stored, err := json.Marshal(fmt.Sprintf("%+v", w.tickets.stored))
		if err != nil || strings.Contains(string(stored), ticket) || len(w.tickets.stored) != 2 {
			t.Errorf("stored %s (%v)", stored, err)
		}
		for _, one := range w.tickets.stored {
			if one.KeyID != w.key.ID || one.UserID != w.key.User.ID || one.ServerID != w.server || !one.ExpiresAt.Equal(time.Now().Add(bridge.TicketLife)) {
				t.Errorf("stored %+v", one)
			}
		}
		credentials, err := w.bridge.Issue(t.Context(), w.key, w.server)
		if err != nil || strings.Contains(fmt.Sprintf("%+v", credentials), credentials.Token.Reveal()) {
			t.Errorf("the credentials show the ticket (%v)", err)
		}
	})
}
