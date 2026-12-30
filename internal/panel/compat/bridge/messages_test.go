package bridge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/shared/ids"
)

// text sends a message to one connection as it is written here.
func (n *node) text(message string) {
	n.raw <- func(ctx context.Context, conn *websocket.Conn) {
		_ = conn.Write(ctx, websocket.MessageText, []byte(message))
	}
	synctest.Wait()
}

// A large message of the node reaches the client like a small one: its last
// lines, as many as "send logs" has, with every character as it was.
//
// Task: TASK-0530 AC-02
func TestLargeMessages(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.key.User.RootAdmin = true
		w.native.keys[w.key.ID] = w.key
		c := w.open()
		encoded := func(kind string, lines []string) string {
			text, err := json.Marshal(lines)
			if err != nil {
				t.Fatal(err)
			}
			return `{"type":"` + kind + `","lines":` + string(text) + `}`
		}
		frames := func(event string, lines []string) []string {
			out := make([]string, len(lines))
			for i, line := range lines {
				out[i] = event + "|" + line
			}
			return out
		}
		many := make([]string, 256)
		for i := range many {
			many[i] = fmt.Sprintf("%d %s", i, strings.Repeat("ä€😀\x1b[0m\"\\<", 40))
		}
		w.node.text(encoded("output", many))
		c.want(frames("console output", many[106:])...)
		c.send("send logs")
		c.want(frames("console output", many[106:])...)
		w.node.text(encoded("install_output", many))
		c.want(frames("install output", many[106:])...)

		// The longest line of a node, with a part ending inside of every kind
		// of character.
		for shift := range 4 {
			line := strings.Repeat("x", shift) + strings.Repeat("\x01", 30000)
			line += strings.Repeat("😀", (65536-len(line))/4)
			w.node.text(encoded("output", []string{line}))
			c.want("console output|" + line)
		}
		escaped := strings.Repeat("\x01", 65536)
		w.node.text(encoded("output", []string{escaped}))
		c.want("console output|" + escaped)

		// 128 KiB of the last lines, and the members in the other order.
		wide := []string{strings.Repeat("a", 50000), strings.Repeat("b", 50000), strings.Repeat("c", 50000)}
		text, _ := json.Marshal(wide)
		w.node.text(`{"lines":` + string(text) + `,"type":"output"}`)
		c.want(frames("console output", wide[1:])...)
		if c.closed() != -1 {
			t.Errorf("closed: %v", c.err)
		}
	})
}

// A large message that is none of the contract is passed over whole, and what
// comes after it arrives.
//
// Task: TASK-0530 AC-02
func TestAttackLargeMessages(t *testing.T) {
	filler := strings.Repeat("x", 60000)
	for name, message := range map[string]string{
		"a line that is too long":    `{"type":"output","lines":["` + strings.Repeat("x", 65537) + `"]}`,
		"a line without an end":      `{"type":"output","lines":["` + strings.Repeat("x", 1<<20),
		"a number":                   `{"type":"output","lines":["` + filler + `","` + filler + `",1]}`,
		"no list":                    `{"type":"output","lines":"` + filler + filler + `"}`,
		"another member":             `{"type":"output","lines":["` + filler + `","` + filler + `"],"more":1}`,
		"the lines twice":            `{"type":"output","lines":["` + filler + `"],"lines":["` + filler + `"]}`,
		"another type":               `{"type":"status","lines":["` + filler + `","` + filler + `"]}`,
		"no type":                    `{"lines":["` + filler + `","` + filler + `"]}`,
		"a type that is none":        `{"type":{"type":"output"},"lines":["` + filler + `","` + filler + `"]}`,
		"no object":                  `["` + filler + `","` + filler + `"]`,
		"cut off":                    `{"type":"output","lines":["` + filler + `","` + filler + `"]`,
		"more after it":              `{"type":"output","lines":["` + filler + `","` + filler + `"]}{}`,
		"a report the clients lack":  `{"type":"crash_report","lines":["` + filler + `","` + filler + `"],"exit_code":1}`,
		"nothing but space":          strings.Repeat(" ", 1<<20),
		"nested without an end":      strings.Repeat("[", 1<<20),
		"names without an end":       `{"` + strings.Repeat("n", 1<<20) + `":1}`,
		"text that is no UTF-8":      `{"type":"output","lines":["` + filler + `","` + filler + "\xff" + `"]}`,
		"small, and not the message": `{"type":"output","lines":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				c := w.open()
				w.node.text(message)
				c.want()
				w.node.push(ws.ServerOutput{Lines: []string{"after"}})
				c.want("console output|after")
				c.send("send logs")
				c.want("console output|after")
			})
		})
	}
}

// The console of a server says what its owner wants, and a client can read as
// slowly as it wants. What a connection can make the panel hold is far less than
// one large message, also while the node takes its time to finish one (S-08).
//
// Task: TASK-0530 AC-02
func TestAttackMemoryOfManyConsoles(t *testing.T) {
	const consoles = 40
	inWorld(t, func(t *testing.T, w *world) {
		release := make(chan struct{})
		w.native.set(func(n *native) { n.hold = release })
		defer close(release)
		// Every byte of the lines needs six in JSON.
		line := `"` + strings.Repeat(`\u0001`, ws.ServerOutputLinesMaxBytes) + `"`
		large := []byte(`{"type":"output","lines":[` + strings.Repeat(line+",", 9) + line + `]}`)
		live := []byte(`{"type":"output","lines":[` + line + `]}`)
		command := []byte(`{"event":"send command","args":["` + strings.Repeat("x", 65000) + `"]}`)
		var clients []*client
		heap := func() uint64 {
			synctest.Wait()
			runtime.GC() // twice: a pool gives its objects back with the second
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return m.HeapAlloc
		}
		for i := range consoles {
			if i%5 == 0 { // so many per key and server
				w.key = w.another(ids.New(ids.User))
			}
			c, answer, err := w.dial()
			if err != nil {
				t.Fatalf("%v (%+v)", err, answer)
			}
			c.open(w.ticket(w.key))
			clients = append(clients, c)
		}
		before := heap()
		check := func(when string, most uint64) {
			t.Helper()
			used := (max(heap(), before) - before) / consoles
			t.Logf("%s: %d KiB for each console", when, used>>10)
			if used > most {
				t.Errorf("%s: %d KiB for each console, want at most %d", when, used>>10, most>>10)
			}
			for _, c := range clients {
				if c.closed() != -1 {
					t.Fatalf("%s: closed: %v", when, c.err)
				}
			}
		}

		for _, c := range clients {
			for range 10 {
				c.raw(string(command))
			}
		}
		check("commands that wait", 64<<10)

		end := make(chan struct{})
		for range consoles {
			w.node.raw <- func(ctx context.Context, conn *websocket.Conn) {
				out, err := conn.Writer(ctx, websocket.MessageText)
				if err != nil {
					return
				}
				_, _ = out.Write(large[:len(large)-10])
				<-end
				_, _ = out.Write(large[len(large)-10:])
				_ = out.Close()
				_ = conn.Write(ctx, websocket.MessageText, live)
				_ = conn.Write(ctx, websocket.MessageText, live)
			}
		}
		check("messages that are not over", 768<<10)

		// Now each connection has a line for its client, the next one behind
		// it and a command that nobody read yet.
		close(end)
		synctest.Wait()
		for _, c := range clients {
			c.raw(string(command))
		}
		check("clients that do not read", 256<<10)
	})
}

// open shows a ticket and reads the answer to it, and nothing after it.
func (c *client) open(ticket string) {
	c.t.Helper()
	c.raw(`{"event":"auth","args":["` + ticket + `"]}`)
	var got []string
	for range 2 {
		_, data, err := c.conn.Read(c.t.Context())
		if err != nil {
			c.t.Fatal(err)
		}
		got = append(got, string(data))
	}
	if !slices.Equal(got, []string{`{"event":"auth success"}`, `{"event":"status","args":["running"]}`}) {
		c.t.Fatalf("got %q", got)
	}
}
