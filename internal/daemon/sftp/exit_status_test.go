//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"slices"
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
		in      []byte
		panic   string
		want    int
		answers []uint32 // the ids; nil: the connection may end before them
	}{
		"clean":              {hello, "", 0, []uint32{3}},
		"no packet":          {nil, "", 0, []uint32{}},
		"several requests":   {cat(hello, stats(8)), "", 0, []uint32{3, 1, 2, 3, 4, 5, 6, 7, 8}},
		"a handle left open": {cat(hello, open), "", 1, []uint32{3, 1}},
		"cut packet":         {cat(hello, open[:9]), "", -1, nil},
		"server failure":     {cat(hello, open), "frame", 1, nil},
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
				out := make(chan []byte, 1)
				go func() { b, _ := io.ReadAll(ch); out <- b }()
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
				if got := answered(t, <-out); tt.answers != nil && !slices.Equal(got, tt.answers) {
					t.Fatalf("answers %v, want %v", got, tt.answers)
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

// stats is n requests with the ids 1 to n.
func stats(n uint32) []byte {
	var b []byte
	for id := range n {
		b = append(b, frame(17, cat(be32(id+1), sstr("/")))...)
	}
	return b
}

// answered returns the id of every response in b; for the first one, the
// answer to INIT, it is the version.
func answered(t *testing.T, b []byte) []uint32 {
	t.Helper()
	ids := []uint32{}
	for len(b) > 0 {
		if len(b) < 9 || len(b) < 4+int(binary.BigEndian.Uint32(b)) {
			t.Fatalf("cut response after %v", ids)
		}
		ids = append(ids, binary.BigEndian.Uint32(b[5:9]))
		b = b[4+int(binary.BigEndian.Uint32(b)):]
	}
	return ids
}

// slowChannel is a channel whose writes wait for the client.
type slowChannel struct {
	*memChannel
	wait         func() error
	statusSent   chan struct{}
	beforeStatus []byte // what was written when the exit status was sent
	status       []byte
}

func (c *slowChannel) Write(p []byte) (int, error) {
	if err := c.wait(); err != nil {
		return 0, err
	}
	return c.memChannel.Write(p)
}

func (c *slowChannel) SendRequest(_ string, _ bool, payload []byte) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false, io.EOF
	}
	c.beforeStatus, c.status = bytes.Clone(c.out.Bytes()), payload
	close(c.statusSent)
	return true, nil
}

// TestEveryResponseBeforeExitStatus: a client that sends its requests and ends
// its side at once gets every response, and only then the exit status, however
// slowly it takes them.
// Task: TASK-0683 AC-02
func TestEveryResponseBeforeExitStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		ss := testSession(t, h.srv, h)
		in := cat(frame(1, []byte{0, 0, 0, 3}), stats(8))
		ch := &slowChannel{memChannel: &memChannel{r: bytes.NewReader(in)}, statusSent: make(chan struct{})}
		ch.wait = func() error {
			select {
			case <-time.After(time.Second):
			case <-ch.statusSent: // too early: the check below reports it
			}
			return nil
		}
		ss.serveSFTP(ch)
		if got, want := answered(t, ch.beforeStatus), []uint32{3, 1, 2, 3, 4, 5, 6, 7, 8}; !slices.Equal(got, want) {
			t.Fatalf("answers before the exit status %v, want %v", got, want)
		}
		if !bytes.Equal(ch.status, be32(0)) {
			t.Fatalf("exit status %v", ch.status)
		}
		<-ss.done
	})
}

// TestAttackLastResponseEnds: the wait for the last responses has an end: a
// client that does not read them holds the session for BufferStall, and a
// response that never comes is not waited for.
// Task: TASK-0683 AC-02 (S-08)
func TestAttackLastResponseEnds(t *testing.T) {
	in := cat(frame(1, []byte{0, 0, 0, 3}), stats(8))
	for name, tt := range map[string]struct {
		in      []byte
		reads   bool // the client takes the responses
		panicAt int  // the packet that fails the server
		closeIn time.Duration
		want    time.Duration
		cause   error
	}{
		"client does not read": {in: in, want: 30 * time.Second, cause: errBufferStall},
		"connection closed":    {in: in, closeIn: time.Second, want: time.Second, cause: errShutdown},
		"cut packet":           {in: in[:len(in)-1], cause: errClientClosed},
		"server failure":       {in: in, panicAt: 9, cause: errPanic},
		"malformed packet":     {in: cat(in, frame(17, be32(9))), reads: true, cause: errClientClosed},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				ss := testSession(t, h.srv, h)
				packets := 0
				hook := func(op string) {
					if op == "frame" {
						if packets++; packets == tt.panicAt {
							panic("injected")
						}
					}
				}
				h.srv.inHandler.Store(&hook)
				ch := &slowChannel{memChannel: &memChannel{r: bytes.NewReader(tt.in)}, statusSent: make(chan struct{}), wait: func() error {
					if tt.reads {
						return nil
					}
					<-ss.ctx.Done()
					return io.ErrClosedPipe
				}}
				if tt.closeIn > 0 {
					time.AfterFunc(tt.closeIn, func() { ss.close(tt.cause) })
				}
				start := time.Now()
				go ss.serveSFTP(ch)
				select {
				case <-ss.done:
				case <-time.After(time.Minute):
					t.Fatal("still waiting")
				}
				if got := time.Since(start); got != tt.want {
					t.Fatalf("ended after %v, want %v", got, tt.want)
				}
				if got := context.Cause(ss.ctx); !errors.Is(got, tt.cause) {
					t.Fatalf("ended with %v, want %v", got, tt.cause)
				}
				if got := flightOf(ss); got != (flightUsage{}) {
					t.Fatalf("credits left: %+v", got)
				}
			})
		})
	}
}
