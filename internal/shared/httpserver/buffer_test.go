package httpserver

import (
	"bytes"
	"net"
	"net/http"
	"runtime"
	"runtime/metrics"
	"sync"
	"testing"
	"testing/synctest"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// nothing is what the clients send. They share it, so that the heap of the
// tests is the one of the server.
var nothing = make([]byte, 16<<10)

// post opens requests on one connection and sends as much of their bodies as
// the server allows. It returns how much that is.
func post(t *testing.T, conn net.Conn, requests int) (sent int) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := conn.Write([]byte(http2.ClientPreface))
	must(err)
	fr := http2.NewFramer(conn, conn)
	must(fr.WriteSettings())
	request, connection := 0, 65535 // the connection starts with that much
	for request == 0 || connection == 65535 {
		f, err := fr.ReadFrame()
		must(err)
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if v, ok := f.Value(http2.SettingInitialWindowSize); ok {
				request = int(v)
			}
		case *http2.WindowUpdateFrame:
			connection += int(f.Increment)
		}
	}
	go func() { // the server never waits for this client
		for {
			if _, err := fr.ReadFrame(); err != nil {
				return
			}
		}
	}()
	must(fr.WriteSettingsAck())
	var head bytes.Buffer
	enc := hpack.NewEncoder(&head)
	for i := range requests {
		head.Reset()
		for _, h := range [][2]string{{":method", "POST"}, {":scheme", "http"}, {":authority", "panel"}, {":path", "/"}} {
			must(enc.WriteField(hpack.HeaderField{Name: h[0], Value: h[1]}))
		}
		id := uint32(2*i + 1)
		must(fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: head.Bytes(), EndHeaders: true}))
		for left := request; left > 0 && connection > 0; {
			n := min(left, connection, len(nothing))
			must(fr.WriteData(id, false, nothing[:n]))
			left, connection, sent = left-n, connection-n, sent+n
		}
	}
	return sent
}

// Bodies that no handler reads take little memory of the panel, for each
// request and for all of a connection. Without a limit it is 1 MiB for each.
//
// Task: TASK-0752 AC-01 (S-07, S-08)
func TestAttackUnreadBodies(t *testing.T) {
	live := func() int64 {
		runtime.GC() // twice, so that the buffers in pools are gone
		runtime.GC()
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)
		return int64(s[0].Value.Uint64()) //nolint:gosec // far below the limit of int64
	}
	for _, c := range []struct {
		name                  string
		config                Config
		connections, requests int
		sent                  int // over each connection
		least, most           int64
	}{
		{"defaults", Config{}, 100, 1, 1 << 20, 100 << 20, 120 << 20},
		{"panel", Config{RequestBuffer: PanelRequestBuffer, ConnectionBuffer: PanelConnectionBuffer}, 100, 1, 128 << 10, 0, 24 << 20},
		{"panel, many requests", Config{RequestBuffer: PanelRequestBuffer, ConnectionBuffer: PanelConnectionBuffer}, 1, 100, 1 << 20, 0, 4 << 20},
		{"a smaller connection", Config{RequestBuffer: PanelRequestBuffer, ConnectionBuffer: 256 << 10}, 1, 100, 256 << 10, 0, 2 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var waiting sync.WaitGroup
				answer := make(chan struct{})
				waiting.Add(c.connections * c.requests)
				c.config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { waiting.Done(); <-answer })
				c.config.Dev, c.config.Logger = true, quiet
				s, err := New(c.config)
				if err != nil {
					t.Fatal(err)
				}
				_, l := serve(t, s, nil)
				before := live()
				for range c.connections {
					conn, err := l.dial(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = conn.Close() }()
					if sent := post(t, conn, c.requests); sent != c.sent {
						t.Fatalf("the server takes %d bytes over a connection, want %d", sent, c.sent)
					}
				}
				waiting.Wait()
				synctest.Wait()
				held := live() - before
				close(answer)
				t.Logf("%d bodies: %d KiB", c.connections*c.requests, held>>10)
				if held < c.least || held > c.most {
					t.Errorf("%d bodies hold %d KiB", c.connections*c.requests, held>>10)
				}
			})
		})
	}
}
