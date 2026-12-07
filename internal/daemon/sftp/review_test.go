//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/pkg/sftp"
)

func flightSession(t testing.TB, h *harness, ip string) *session {
	t.Helper()
	ss := testSession(t, h.srv, h)
	ss.ipKey = ip
	t.Cleanup(func() { ss.close(errClientClosed); <-ss.done })
	return ss
}

func tinyFlightLimits(l *Limits) {
	l.SessionsPerNode = 8
	l.InflightSessionBytes = 16
	l.InflightSessionFloorBytes = 1
	l.InflightNodeBytes = 8
	l.InflightIPBytes = 4
	l.InflightRequestsPerSession = 16
	l.InflightSessionFloorRequests = 1
	l.InflightRequestsPerNode = 8
	l.InflightRequestsPerIP = 4
}

// Saturated excess cannot consume a new session's floor, even at the same
// IP. An excess wait retires the largest holder, never the floor user.
func TestInflightAggregateFloorsAndOffenders(t *testing.T) {
	for _, dimension := range []string{"bytes", "requests"} {
		for _, scope := range []string{"node", "ip"} {
			t.Run(dimension+"/"+scope, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness(t, 0, withLimits(tinyFlightLimits))
					b := h.srv.inflight
					if dimension == "requests" {
						b.floor.bytes = 1024
						b.session.bytes = 1 << 20
					}
					holder := flightSession(t, h, "a")
					take := func(ss *session, excess int) {
						if dimension == "bytes" {
							if err := b.reserve(ss, int64(excess)+b.floor.bytes); err != nil {
								t.Fatal(err)
							}
						} else {
							for range excess + b.floor.requests {
								if err := b.reserve(ss, 0); err != nil {
									t.Fatal(err)
								}
							}
						}
					}
					take(holder, 4)
					if scope == "node" {
						take(flightSession(t, h, "b"), 3)
						take(flightSession(t, h, "b"), 1)
					}
					ip := "fresh"
					if scope == "ip" {
						ip = "a"
					}
					victim := flightSession(t, h, ip)
					if err := b.reserve(victim, b.floor.bytes); err != nil {
						t.Fatal(err)
					}
					innocent := flightSession(t, h, "a")
					if err := b.reserve(innocent, b.floor.bytes); err != nil {
						t.Fatal("same-IP floor blocked", err)
					}
					done := make(chan error, 1)
					go func() {
						if dimension == "bytes" {
							done <- b.grow(victim, 1)
						} else {
							done <- b.reserve(victim, 0)
						}
					}()
					synctest.Wait()
					synctest.Sleep(31 * time.Second)
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					if holder.ctx.Err() == nil || victim.ctx.Err() != nil || innocent.ctx.Err() != nil {
						t.Fatal("wrong session retired")
					}
				})
			})
		}
	}
}

func TestInflightFIFOExcessAndFloorBypass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(tinyFlightLimits))
		b := h.srv.inflight
		a, c := flightSession(t, h, "a"), flightSession(t, h, "c")
		for _, ss := range []*session{a, c} {
			if err := b.reserve(ss, 5); err != nil {
				t.Fatal(err)
			}
		}
		first, second := flightSession(t, h, "first"), flightSession(t, h, "second")
		for _, ss := range []*session{first, second} {
			if err := b.reserve(ss, 1); err != nil {
				t.Fatal(err)
			}
		}
		one, two := make(chan error, 1), make(chan error, 1)
		go func() { one <- b.grow(first, 2) }()
		synctest.Wait()
		go func() { two <- b.grow(second, 1) }()
		synctest.Wait()
		b.release(a, 1, 0)
		synctest.Wait()
		select {
		case err := <-two:
			t.Fatalf("small later ticket jumped the FIFO: %v", err)
		default:
		}
		fresh := flightSession(t, h, "fresh")
		if err := b.reserve(fresh, 1); err != nil {
			t.Fatal("floor blocked behind excess queue", err)
		}
		b.release(a, 1, 0)
		if err := <-one; err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-two:
			t.Fatalf("later ticket admitted without shared room: %v", err)
		default:
		}
		b.release(first, 2, 0)
		if err := <-two; err != nil {
			t.Fatal(err)
		}
	})
}

func TestInflightSmallRequestsUnderSharedContention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0, withLimits(func(l *Limits) {
			l.InflightSessionFloorBytes = 8 << 10
			l.SessionsPerNode = 4
			l.InflightNodeBytes = 32 << 10
			l.InflightIPBytes = 16 << 10
		}))
		b := h.srv.inflight
		var firstHolder *session
		for _, ip := range []string{"a", "b"} {
			holder := flightSession(t, h, ip)
			if firstHolder == nil {
				firstHolder = holder
			}
			if err := b.reserve(holder, b.floor.bytes+(16<<10)); err != nil {
				t.Fatal(err)
			}
		}
		large := flightSession(t, h, "large")
		if err := b.reserve(large, b.floor.bytes); err != nil {
			t.Fatal(err)
		}
		waiting := make(chan error, 1)
		go func() { waiting <- b.grow(large, 512) }()
		synctest.Wait()
		ss := flightSession(t, h, "fresh")
		input := frame(17, append([]byte{0, 0, 0, 1}, sftpString("/")...))
		fr := newFramer(ss, &memChannel{r: bytes.NewReader(input)})
		start := time.Now()
		if _, err := io.ReadFull(fr, make([]byte, len(input))); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 0 || flightOf(ss).bytes != packetCredit(int64(len(input)-4), 256) {
			t.Fatal("small STAT waited for a hypothetical large response")
		}
		select {
		case err := <-waiting:
			t.Fatalf("large request was not waiting: %v", err)
		default:
		}
		b.release(firstHolder, 512, 0)
		if err := <-waiting; err != nil {
			t.Fatal(err)
		}
	})
}

type connectionChannel struct{ net.Conn }

func (c connectionChannel) CloseWrite() error                              { return nil }
func (c connectionChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c connectionChannel) Stderr() io.ReadWriter                          { return &bytes.Buffer{} }

type heldReader struct {
	started chan struct{}
	release chan struct{}
}

func (r *heldReader) ReadAt(p []byte, _ int64) (int, error) {
	close(r.started)
	<-r.release
	return copy(p, "x"), io.EOF
}

type heldGet struct{ reader *heldReader }

func (g heldGet) Fileread(*sftp.Request) (io.ReaderAt, error) { return g.reader, nil }

func TestInflightCancelKeepsCreditsAndSlotsUntilServeReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, 0)
		ss := testSession(t, h.srv, h)
		ss.slotted = true
		h.srv.sessions[ss.id] = ss
		h.srv.slotsIP[ss.ipKey] = 1
		h.srv.slotsUS[ss.usKey] = 1
		var released atomic.Bool
		ss.releaseRoot = func() { released.Store(true) }
		server, client := bufPipe()
		reader := &heldReader{make(chan struct{}), make(chan struct{})}
		release := sync.OnceFunc(func() { close(reader.release) })
		defer release()
		done := make(chan struct{})
		hh := &handlers{ss: ss}
		go func() {
			ss.serveRequests(connectionChannel{server}, sftp.Handlers{FileGet: heldGet{reader}, FilePut: hh, FileCmd: hh, FileList: hh})
			close(done)
		}()
		c, err := sftp.NewClientPipe(client, client)
		if err != nil {
			t.Fatal(err)
		}
		f, err := c.Open("/held")
		if err != nil {
			t.Fatal(err)
		}
		readDone := make(chan struct{})
		go func() { _, _ = f.ReadAt(make([]byte, 32<<10), 0); close(readDone) }()
		<-reader.started
		before := flightOf(ss)
		ss.close(errClientClosed)
		synctest.Wait()
		if before.requests == 0 || flightOf(ss) != before || released.Load() || h.sessions() != 1 {
			t.Fatal("cancellation recycled live request credits, root or session slot")
		}
		select {
		case <-ss.done:
			t.Fatal("cleanup completed with a live handler")
		default:
		}
		release()
		<-done
		<-ss.done
		<-readDone
		if flightOf(ss) != (flightUsage{}) || !released.Load() || h.sessions() != 0 {
			t.Fatal("Serve completion did not release ownership")
		}
		_ = c.Close()
	})
}

type syntheticDirectory struct{ at, total, nameBytes, calls int }

func (d *syntheticDirectory) Next(_ context.Context, n int) ([]fs.Entry, error) {
	d.calls++
	if d.at >= d.total {
		return nil, io.EOF
	}
	out := make([]fs.Entry, 0, min(n, d.total-d.at))
	for range cap(out) {
		name := fmt.Sprintf("entry-%06d", d.at)
		if d.nameBytes > len(name) {
			name += string(bytes.Repeat([]byte{'x'}, d.nameBytes-len(name)))
		}
		out = append(out, fs.Entry{Name: name, Mode: 0o100600})
		d.at++
	}
	return out, nil
}
func (*syntheticDirectory) Close() error { return nil }

type countedLister struct {
	*dirLister
	full *atomic.Int64
}

func (l countedLister) ListAt(out []iofs.FileInfo, off int64) (int, error) {
	n, err := l.dirLister.ListAt(out, off)
	if n == 100 {
		l.full.Add(1)
	}
	return n, err
}

type syntheticList struct {
	*handlers
	cursor *syntheticDirectory
	full   *atomic.Int64
}

func (l syntheticList) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	if r.Method != "List" {
		return l.handlers.Filelist(r)
	}
	if !l.ss.openHandle() {
		return nil, errTooMany
	}
	return countedLister{&dirLister{h: l.handlers, d: l.cursor, ctx: l.ss.ctx}, l.full}, nil
}

func TestInflightReadDirHundredThousandRoundTrip(t *testing.T) {
	h := newHarness(t, 0)
	ss := testSession(t, h.srv, h)
	server, client := bufPipe()
	var full atomic.Int64
	cursor := &syntheticDirectory{total: 100_000}
	hh := &handlers{ss: ss}
	done := make(chan struct{})
	go func() {
		ss.serveRequests(connectionChannel{server}, sftp.Handlers{FileGet: hh, FilePut: hh, FileCmd: hh, FileList: syntheticList{hh, cursor, &full}})
		close(done)
	}()
	c, err := sftp.NewClientPipe(client, client)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 100_000 {
		t.Fatalf("round trip: got %d entries", len(entries))
	}
	for i, e := range entries {
		if e.Name() != fmt.Sprintf("entry-%06d", i) {
			t.Fatalf("lost or duplicated entry %d", i)
		}
	}
	_ = c.Close()
	<-done
	if cursor.calls >= 50_000 {
		t.Fatalf("unbatched directory reads: %d", cursor.calls)
	}
	if full.Load() != 1000 {
		t.Fatalf("lost normal 100-entry pages: %d", full.Load())
	}
	if flightOf(ss) != (flightUsage{}) {
		t.Fatal("directory round trip leaked credits")
	}
}

func TestInflightReadDirLongNameLookahead(t *testing.T) {
	h := newHarness(t, 0)
	ss := flightSession(t, h, "list")
	l := &dirLister{h: &handlers{ss: ss}, d: &syntheticDirectory{total: 100, nameBytes: 4096}, ctx: ss.ctx}
	out := make([]iofs.FileInfo, 100)
	seen := 0
	for {
		n, err := l.ListAt(out, int64(seen))
		estimate := 13
		for _, e := range out[:n] {
			estimate += 2*len(e.Name()) + 256
			want := fmt.Sprintf("entry-%06d", seen)
			if e.Name()[:len(want)] != want {
				t.Fatal("lookahead dropped or duplicated an entry")
			}
			seen++
		}
		if estimate > maxResponseBytes {
			t.Fatal("oversized NAME response")
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen != 100 {
		t.Fatalf("long names: %d entries", seen)
	}
}

func TestInflightOutputTimerAllocations(t *testing.T) {
	h := newHarness(t, 0)
	ss := flightSession(t, h, "timer")
	fr := newFramer(ss, &memChannel{r: bytes.NewReader(nil)})
	defer fr.stopOutputTimer()
	response := frame(101, make([]byte, 12))
	allocs := testing.AllocsPerRun(1000, func() {
		if _, err := fr.Write(response); err != nil {
			panic(err)
		}
	})
	if allocs > 0.01 {
		t.Fatalf("per-response timer allocations: %.2f", allocs)
	}
}

// Ten offenders on two IPs exhaust shared excess. A fresh tenant's floor
// still admits INIT/STAT, and only stalled offenders are disconnected.
func TestAttackInflightMultipleOffenders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const attackers = 10
		h := newHarness(t, 0, withLimits(func(l *Limits) { l.SessionsPerUserServer = 16 }))
		h.put("read", strings.Repeat("x", 32<<10))
		var packets atomic.Int64
		h.srv.delivered = func(n int) {
			if n == 4 {
				packets.Add(1)
			}
		}
		all := make([]*raw, 0, attackers)
		for i := 0; i < attackers; i++ {
			a := h.rawSFTP(fmt.Sprintf("192.0.2.%d", 100+i%2))
			synctest.Wait()
			a.open(fmt.Sprintf("/attacker-%d", i), "1")
			synctest.Wait()
			a.packet(3, append(append(append(binary.BigEndian.AppendUint32(nil, 77), sftpString("/read")...), 0, 0, 0, 1), 0, 0, 0, 0))
			synctest.Wait()
			all = append(all, a)
		}
		b := h.srv.budgets
		var holders []*session
		for remaining := b.node; remaining > 0; {
			ss := testSession(t, h.srv, h)
			n := min(remaining, b.session)
			if !b.tryReserve(ss, n) {
				t.Fatal("copy budget fixture")
			}
			remaining -= n
			holders = append(holders, ss)
		}
		defer func() {
			for _, ss := range holders {
				ss.close(errClientClosed)
			}
		}()
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		admittedBefore := packets.Load()
		for _, a := range all {
			a.write("1", 1000, 1000)
			// Four times the per-session request cap; across ten sessions
			// this is still thousands of requests without a GiB-sized red run.
			for range 512 {
				body := append(binary.BigEndian.AppendUint32(nil, 77), sftpString("2")...)
				body = binary.BigEndian.AppendUint64(body, 0)
				body = binary.BigEndian.AppendUint32(body, 0xffffffff)
				a.packet(5, body)
			}
		}
		synctest.Wait()
		runtime.GC()
		runtime.ReadMemStats(&after)
		ib := h.srv.inflight
		ib.mu.Lock()
		shared, used := ib.shared, ib.used
		ib.mu.Unlock()
		if shared.bytes < ib.node.bytes-3*2*readResponseBytes || shared.bytes > ib.node.bytes {
			t.Fatalf("shared node not saturated: %+v", shared)
		}
		if n := packets.Load() - admittedBefore; n > attackers*int64(h.srv.lim.InflightRequestsPerSession) {
			t.Fatalf("delivered %d incomplete packets", n)
		}
		const envelope = (64 << 20) + attackers*(128<<10) + ((attackers*4 + 16) << 20)
		if used.bytes > ib.node.bytes+attackers*ib.floor.bytes || retainedHeapGrowth(before.HeapAlloc, after.HeapAlloc) > envelope {
			t.Fatalf("multi-offender heap/credit bound: heap delta %d, usage %+v", retainedHeapGrowth(before.HeapAlloc, after.HeapAlloc), used)
		}
		fresh := h.rawSFTP("192.0.2.250")
		synctest.Wait()
		admitted := packets.Load()
		fresh.stat()
		synctest.Wait()
		if packets.Load() <= admitted || fresh.isClosed() {
			t.Fatal("fresh tenant starved by shared excess")
		}
		synctest.Sleep(31 * time.Second)
		if fresh.isClosed() {
			t.Fatal("innocent floor user closed")
		}
		for _, a := range all {
			if !a.isClosed() {
				t.Fatal("stalled offender not closed")
			}
		}
		ib.mu.Lock()
		defer ib.mu.Unlock()
		if ib.used != (flightUsage{}) || ib.shared != (flightUsage{}) || len(ib.queue) != 0 {
			t.Fatalf("drain leaked inflight state: %+v %+v", ib.used, ib.shared)
		}
	})
}

func retainedHeapGrowth(before, after uint64) uint64 {
	if after > before {
		return after - before
	}
	return 0
}
