//go:build linux || darwin

package sftp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
)

func flightOf(ss *session) flightUsage {
	ss.srv.inflight.mu.Lock()
	defer ss.srv.inflight.mu.Unlock()
	return ss.flight
}

func TestInflightReleasedOnlyAfterFullOrderedResponse(t *testing.T) {
	h := newHarness(t, 0)
	ss := testSession(t, h.srv, h)
	defer ss.close(errClientClosed)
	input := frame(5, make([]byte, 21))
	fr := newFramer(ss, &memChannel{r: bytes.NewReader(append(input, input...))})
	for range 2 {
		if _, err := io.ReadFull(fr, make([]byte, len(input))); err != nil {
			t.Fatal(err)
		}
	}
	initial := flightOf(ss)
	if initial.requests != 2 || initial.bytes < 4*readResponseBytes {
		t.Fatalf("missing maximal responses: %+v", initial)
	}
	// Identical IDs, split DATA header and payload; no handler-return or
	// header-only release is allowed, including the first byte of the ID.
	response := frame(103, append(binary.BigEndian.AppendUint32(nil, 7), sftpString("data")...))
	for _, p := range [][]byte{response[:1], response[1:5], response[5 : len(response)-1]} {
		if _, err := fr.Write(p); err != nil {
			t.Fatal(err)
		}
		if got := flightOf(ss); got != initial {
			t.Fatalf("premature release: %+v, want %+v", got, initial)
		}
	}
	if _, err := fr.Write(response[len(response)-1:]); err != nil {
		t.Fatal(err)
	}
	if got := flightOf(ss); got.requests != 1 || got.bytes != initial.bytes/2 {
		t.Fatalf("first ordered completion: %+v", got)
	}
	if _, err := fr.Write(response); err != nil {
		t.Fatal(err)
	}
	if got := flightOf(ss); got != (flightUsage{}) {
		t.Fatalf("last ordered completion: %+v", got)
	}
}

func TestInflightNoPayloadReadBeforeAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.InflightRequestsPerSession = 1 }))
		ss := testSession(t, h.srv, h)
		defer ss.close(errClientClosed)
		packet := frame(6, make([]byte, 21))
		in := bytes.NewReader(append(packet, packet...))
		fr := newFramer(ss, &memChannel{r: in})
		if _, err := io.ReadFull(fr, make([]byte, len(packet))); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := fr.Read(make([]byte, len(packet))); done <- err }()
		synctest.Wait()
		if in.Len() != len(packet)-4 || flightOf(ss).requests != 1 {
			t.Fatalf("read an uncredited payload: %d bytes remain", in.Len())
		}
		// Completion wakes the reader; the second request is admitted.
		if _, err := fr.Write(frame(101, make([]byte, 12))); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if in.Len() != 0 || flightOf(ss).requests != 1 {
			t.Fatal("completion did not resume admission")
		}
	})
}

func TestInflightByteAndRequestCaps(t *testing.T) {
	for _, dimension := range []string{"bytes", "requests"} {
		t.Run(dimension, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				ss := testSession(t, h.srv, h)
				defer ss.close(errClientClosed)
				b := h.srv.inflight
				if dimension == "bytes" {
					if err := b.reserve(ss, b.session.bytes); err != nil {
						t.Fatal(err)
					}
				} else {
					for range b.session.requests {
						if err := b.reserve(ss, 0); err != nil {
							t.Fatal(err)
						}
					}
				}
				start := time.Now()
				if err := b.reserve(ss, 1); !errors.Is(err, errBufferStall) || time.Since(start) != h.srv.lim.BufferStall {
					t.Fatalf("local cap: %v", err)
				}
				ss.close(errClientClosed)
				b.release(ss, 1, 1)
				if b.used != (flightUsage{}) {
					t.Fatalf("abort credits: %+v", b.used)
				}
			})
		})
	}
}

type shortWriteChannel struct{ *memChannel }

func (c shortWriteChannel) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestInflightShortWriteClosesAndReleases(t *testing.T) {
	h := newHarness(t, 0)
	ss := testSession(t, h.srv, h)
	defer ss.close(errClientClosed)
	packet := frame(17, make([]byte, 9))
	fr := newFramer(ss, shortWriteChannel{&memChannel{r: bytes.NewReader(packet)}})
	if _, err := io.ReadFull(fr, make([]byte, len(packet))); err != nil {
		t.Fatal(err)
	}
	if _, err := fr.Write(frame(105, make([]byte, 8))); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if got := flightOf(ss); got != (flightUsage{}) {
		t.Fatalf("short write leak: %+v", got)
	}
}

func TestInflightOtherProgressDoesNotExtendStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.InflightRequestsPerSession = 1 }))
		ss, other := testSession(t, h.srv, h), testSession(t, h.srv, h)
		defer ss.close(errClientClosed)
		defer other.close(errClientClosed)
		b := h.srv.inflight
		if err := b.reserve(ss, 1); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- b.reserve(ss, 1) }()
		synctest.Wait()
		for range 5 {
			synctest.Sleep(5 * time.Second)
			if err := b.reserve(other, 1); err != nil {
				t.Fatal(err)
			}
			b.release(other, 1, 1)
			synctest.Wait()
		}
		synctest.Sleep(5 * time.Second)
		if err := <-done; !errors.Is(err, errBufferStall) {
			t.Fatal(err)
		}
		if other.ctx.Err() != nil {
			t.Fatal("other session closed")
		}
	})
}

func TestInflightPartialPayloadReturnsCredits(t *testing.T) {
	h := newHarness(t, 0)
	ss := testSession(t, h.srv, h)
	defer ss.close(errClientClosed)
	input := frame(5, make([]byte, 21))
	fr := newFramer(ss, &memChannel{r: bytes.NewReader(input[:len(input)-1])})
	if _, err := fr.Read(make([]byte, len(input))); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if got := flightOf(ss); got != (flightUsage{}) {
		t.Fatalf("partial payload leak: %+v", got)
	}
}

type gatedWriteChannel struct {
	*memChannel
	gate     <-chan struct{}
	canceled <-chan struct{}
}

func (c gatedWriteChannel) Write(p []byte) (int, error) {
	select {
	case <-c.gate:
		return c.memChannel.Write(p)
	case <-c.canceled:
		return 0, io.ErrClosedPipe
	}
}

func TestInflightBlockedOutput(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "timeout"}[abort], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, 0)
				ss := testSession(t, h.srv, h)
				defer ss.close(errClientClosed)
				packet := frame(17, make([]byte, 9))
				gate := make(chan struct{})
				fr := newFramer(ss, gatedWriteChannel{&memChannel{r: bytes.NewReader(packet)}, gate, ss.ctx.Done()})
				if _, err := io.ReadFull(fr, make([]byte, len(packet))); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { _, err := fr.Write(frame(105, make([]byte, 8))); done <- err }()
				synctest.Wait()
				if got := flightOf(ss); got.requests != 1 {
					t.Fatalf("released before SSH write returned: %+v", got)
				}
				if abort {
					synctest.Sleep(30 * time.Second)
				} else {
					close(gate)
				}
				err := <-done
				if (err != nil) != abort {
					t.Fatal(err)
				}
				if got := flightOf(ss); got != (flightUsage{}) {
					t.Fatalf("output credit leak: %+v", got)
				}
			})
		})
	}
}

// Exercise the allowances against the pinned RequestServer, including
// maximum incoming REALPATH and multiple long-name READDIR pages.
func TestInflightResponseAllowances(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		for i := 0; i < 100; i++ {
			h.put(string(rune('a'+i))+strings.Repeat("x", 253), "")
		}
		ss := testSession(t, h.srv, h)
		defer ss.close(errClientClosed)
		var input bytes.Buffer
		types := []byte{1, 16, 11}
		bodies := [][]byte{{0, 0, 0, 3}, append(binary.BigEndian.AppendUint32(nil, 7), sftpString("/"+strings.Repeat("x", 33_980))...), append(binary.BigEndian.AppendUint32(nil, 7), sftpString("/")...)}
		for range 8 {
			types = append(types, 12)
			bodies = append(bodies, append(binary.BigEndian.AppendUint32(nil, 7), sftpString("1")...))
		}
		for i, typ := range types {
			input.Write(frame(typ, bodies[i]))
		}
		tail, end := io.Pipe()
		defer func() { _ = end.Close() }()
		ch := &memChannel{r: io.MultiReader(&input, tail)}
		handlers := &handlers{ss: ss}
		rs := sftp.NewRequestServer(newFramer(ss, ch), sftp.Handlers{FileGet: handlers, FilePut: handlers, FileCmd: handlers, FileList: handlers})
		done := make(chan error, 1)
		go func() { done <- rs.Serve() }()
		// Keep input open while output drains: pkg/sftp may discard queued
		// responses when its controller selects fini after input EOF.
		synctest.Wait()
		_ = end.Close()
		if err := <-done; !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal(err)
		}
		_ = rs.Close()
		ch.mu.Lock()
		output := append([]byte(nil), ch.out.Bytes()...)
		ch.mu.Unlock()
		entries := 0
		for i, typ := range types {
			if len(output) < 4 {
				t.Fatalf("missing response %d", i)
			}
			n := 4 + int(binary.BigEndian.Uint32(output[:4]))
			if n > len(output) || int64(n) > responseLimit(typ, int64(1+len(bodies[i]))) {
				t.Fatalf("response %d type %d exceeds allowance: %d bytes", i, typ, n)
			}
			if typ == 12 && output[4] == 104 {
				count := int(binary.BigEndian.Uint32(output[9:13]))
				if count > 100 {
					t.Fatal("READDIR exceeded bounded page size")
				}
				entries += count
			}
			output = output[n:]
		}
		if len(output) != 0 {
			t.Fatal("unexpected response")
		}
		if entries != 100 {
			t.Fatalf("READDIR paging lost entries: got %d, want 100", entries)
		}
	})
}

// An early WRITE waiting for the full copy budget must not let pkg/sftp's
// ordered packet manager retain thousands of later READ/STAT responses.
func TestAttackInflightBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		var delivered atomic.Int64
		var packets atomic.Int64
		h.srv.delivered = func(n int) {
			delivered.Add(int64(n))
			if n == 4 {
				packets.Add(1)
			}
		}
		h.put("read", strings.Repeat("x", 32<<10))
		a, other := h.rawSFTP("192.0.2.70"), h.rawSFTP("192.0.2.71")
		synctest.Wait()
		wh := a.open("/write", "1")
		synctest.Wait()
		a.packet(3, append(append(append(binary.BigEndian.AppendUint32(nil, 77), sftpString("/read")...), 0, 0, 0, 1), 0, 0, 0, 0))
		synctest.Wait()
		// Occupy the entire node copy budget without introducing a timer
		// that could free it before the admission-stall deadline.
		b := h.srv.budgets
		var holders []*session
		for i := 0; i < 32; i++ {
			ss := testSession(t, h.srv, h)
			if !b.tryReserve(ss, b.session) {
				t.Fatal("could not fill node copy budget")
			}
			holders = append(holders, ss)
		}
		defer func() {
			for _, ss := range holders {
				ss.close(errClientClosed)
			}
		}()
		runtime.GC()
		var memoryBefore, memoryAfter runtime.MemStats
		runtime.ReadMemStats(&memoryBefore)
		beforePackets := packets.Load()
		a.write(wh, 1000, 1000)
		for i := 0; i < 5000; i++ {
			if i%2 == 0 {
				body := append(binary.BigEndian.AppendUint32(nil, 77), sftpString("2")...)
				body = binary.BigEndian.AppendUint64(body, 0)
				body = binary.BigEndian.AppendUint32(body, 0xffffffff)
				a.packet(5, body)
			} else {
				a.stat()
			}
		}
		synctest.Wait()
		runtime.GC()
		runtime.ReadMemStats(&memoryAfter)
		if got := packets.Load() - beforePackets; got > int64(h.srv.lim.InflightRequestsPerSession) {
			t.Fatalf("delivered %d uncompleted requests", got)
		}
		// Include both SSH windows, client buffers, and GC/runtime slack.
		// The old unbounded 2,500 DATA responses retain about 78 MiB.
		const transportAndRuntimeSlack = 12 << 20
		if retainedHeapGrowth(memoryBefore.HeapAlloc, memoryAfter.HeapAlloc) > (8<<20)+transportAndRuntimeSlack {
			t.Fatalf("retained heap grew by %d bytes", retainedHeapGrowth(memoryBefore.HeapAlloc, memoryAfter.HeapAlloc))
		}
		ib := h.srv.inflight
		ib.mu.Lock()
		used, requests := ib.used.bytes, ib.used.requests
		ib.mu.Unlock()
		if requests != h.srv.lim.InflightRequestsPerSession || used <= 32<<10 || used > h.srv.lim.InflightSessionBytes {
			t.Fatalf("unbounded or unexercised admission: %d bytes, %d requests", used, requests)
		}
		before := delivered.Load()
		other.stat()
		synctest.Wait()
		if other.isClosed() || a.isClosed() || delivered.Load() <= before {
			t.Fatal("another session was blocked or a session closed before stall deadline")
		}
		synctest.Sleep(31 * time.Second)
		if !a.isClosed() || other.isClosed() {
			t.Fatalf("offender closed %v, other closed %v", a.isClosed(), other.isClosed())
		}
		ib.mu.Lock()
		defer ib.mu.Unlock()
		if ib.used != (flightUsage{}) || len(ib.ips) != 0 {
			t.Fatalf("credits leaked after abort: %+v, IPs %v", ib.used, ib.ips)
		}
	})
}
