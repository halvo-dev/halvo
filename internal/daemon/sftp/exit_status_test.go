//go:build linux || darwin

package sftp

import (
	"encoding/binary"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

// TestExitStatus: the client learns how the subsystem ended: 0 after a clean
// end, 1 when it left a handle open or the server failed. A broken packet ends
// the connection without a status (-1), which ssh reports as 255. Nothing of the session is left, also when the client keeps
// the connection.
// Task: TASK-0683 AC-02
func TestExitStatus(t *testing.T) {
	hello := frame(1, []byte{0, 0, 0, 3})
	open := frame(3, cat(be32(1), sstr("/new.txt"), be32(0x02|0x08|0x10), be32(0)))
	for name, tt := range map[string]struct {
		in    []byte
		panic string
		want  int
	}{
		"clean":              {hello, "", 0},
		"no packet":          {nil, "", 0},
		"a handle left open": {cat(hello, open), "", 1},
		"cut packet":         {cat(hello, open[:9]), "", -1},
		"server failure":     {cat(hello, open), "frame", 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				if tt.panic != "" {
					hook := func(op string) {
						if op == tt.panic {
							panic("injected")
						}
					}
					h.srv.inHandler.Store(&hook)
				}
				conn, err := h.connect("192.0.2.10", clientConfig(h.username(), testPassword))
				must(t, err)
				ch, reqs, err := conn.OpenChannel("session", nil)
				must(t, err)
				status := make(chan int, 1)
				go func() {
					got := -1 // none sent
					for req := range reqs {
						if req.Type == "exit-status" {
							got = int(binary.BigEndian.Uint32(req.Payload))
						}
					}
					status <- got // the channel is closed
				}()
				ok, err := ch.SendRequest("subsystem", true, sstr("sftp"))
				if err != nil || !ok {
					t.Fatal(ok, err)
				}
				go func() { _, _ = io.Copy(io.Discard, ch) }()
				_, _ = ch.Write(tt.in) // fails when the server already gave up
				_ = ch.CloseWrite()
				start := time.Now()
				if got := <-status; got != tt.want {
					t.Fatalf("exit status %d, want %d", got, tt.want)
				}
				if time.Since(start) != 0 {
					t.Fatalf("answered after %v", time.Since(start))
				}
				if tt.want == 0 && h.sessions() != 1 {
					t.Fatal("the server did not leave the end of the connection to the client")
				}
				// The client keeps the connection: the server ends it.
				synctest.Sleep(clientEndWait)
				if h.sessions() != 0 || h.authz.count() != 0 {
					t.Fatal("session left")
				}
				if err := conn.Wait(); err == nil {
					t.Fatal("connection left")
				}
				h.wantClean()
			})
		})
	}
}

// deafChannel is a channel whose client does not read: a request ends only
// with the session.
type deafChannel struct {
	*memChannel
	ss *session
}

func (c deafChannel) SendRequest(string, bool, []byte) (bool, error) {
	<-c.ss.ctx.Done()
	return false, io.EOF
}

// TestAttackExitStatusNotRead: a client that does not read cannot hold the
// session with the exit status.
// Task: TASK-0683 AC-02 (S-08)
func TestAttackExitStatusNotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		ss := testSession(t, h.srv, h)
		start := time.Now()
		ss.exitStatus(deafChannel{&memChannel{}, ss}, io.EOF, errClientClosed)
		if time.Since(start) != clientEndWait {
			t.Fatalf("ended after %v", time.Since(start))
		}
		<-ss.done
	})
}
