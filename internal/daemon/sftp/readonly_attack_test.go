//go:build linux || darwin

package sftp

import (
	"bytes"
	"encoding/binary"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// rawRequest is one SFTP packet of the read-only attack corpus. mutation
// marks a request that must be answered with permission denied.
type rawRequest struct {
	name     string
	typ      byte
	body     func(id uint32) []byte
	mutation bool
}

func be32(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }

func sstr(s string) []byte { return append(be32(uint32(len(s))), s...) } //nolint:gosec // short test strings

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// responses parses a session's output: every answered request id, and
// request id -> status code for the STATUS responses (type 101).
func responses(out []byte) (answered map[uint32]bool, status map[uint32]uint32) {
	answered, status = map[uint32]bool{}, map[uint32]uint32{}
	for len(out) >= 4 {
		n := int(binary.BigEndian.Uint32(out))
		if n < 5 || len(out) < 4+n {
			break
		}
		p := out[4 : 4+n]
		if p[0] != 2 { // every response but VERSION carries the request id
			id := binary.BigEndian.Uint32(p[1:])
			answered[id] = true
			if p[0] == 101 && len(p) >= 9 {
				status[id] = binary.BigEndian.Uint32(p[5:])
			}
		}
		out = out[4+n:]
	}
	return answered, status
}

// TestAttackReadOnlyRawPackets (SPEC-0010 AC-05, negative case 1; T-D03):
// with read-only mode on, raw SFTP packets of every v3 request type, every
// OPEN flag combination, every attribute kind of SETSTAT and FSETSTAT and
// every extension pkg/sftp knows (plus unknown ones) change nothing on disk,
// reserve no temporary file and leave no write registration; every request
// that would change a file is answered with permission denied.
// AC: SPEC-0010 AC-05
func TestAttackReadOnlyRawPackets(t *testing.T) {
	h := newHarness(t, 4<<20)
	readOnlyFixture(t, h)
	h.srv.SetReadOnly(true)
	before := tree(t, h.dir)

	none := be32(0)
	attrs := map[string][]byte{
		"size":      cat(be32(0x1), make([]byte, 8)),
		"uidgid":    cat(be32(0x2), be32(0), be32(0)),
		"perms":     cat(be32(0x4), be32(0o777)),
		"acmodtime": cat(be32(0x8), be32(1), be32(1)),
		"extended":  cat(be32(0x80000000), be32(1), sstr("k"), sstr("v")),
		"none":      none,
	}
	// The first packet opens /a.txt for reading: handle "1" (pkg/sftp
	// numbers every OPEN and OPENDIR from 1), the target of FSETSTAT.
	reqs := []rawRequest{{name: "open read", typ: 3, body: func(id uint32) []byte { return cat(be32(id), sstr("/a.txt"), be32(0x1), none) }}}
	for kind, a := range attrs {
		reqs = append(reqs,
			rawRequest{"setstat " + kind, 9, func(id uint32) []byte { return cat(be32(id), sstr("/a.txt"), a) }, true},
			rawRequest{"fsetstat " + kind, 10, func(id uint32) []byte { return cat(be32(id), sstr("1"), a) }, true},
			rawRequest{"mkdir " + kind, 14, func(id uint32) []byte { return cat(be32(id), sstr("/m"), a) }, true},
		)
	}
	for flags := uint32(0); flags < 64; flags++ {
		write := flags&0x1e != 0 // WRITE, APPEND, CREAT or TRUNC; EXCL alone opens for reading (pkg/sftp request.go open)
		for _, p := range []string{"/a.txt", "/n.txt", "/dir/c.txt", "/dir"} {
			reqs = append(reqs, rawRequest{"open " + p, 3, func(id uint32) []byte { return cat(be32(id), sstr(p), be32(flags), attrs["perms"]) }, write})
		}
	}
	for _, p := range []string{"/a.txt", "/dir/c.txt", "/missing"} {
		reqs = append(reqs,
			rawRequest{"remove " + p, 13, func(id uint32) []byte { return cat(be32(id), sstr(p)) }, true},
			rawRequest{"rename " + p, 18, func(id uint32) []byte { return cat(be32(id), sstr(p), sstr("/r")) }, true},
			rawRequest{"rename onto " + p, 18, func(id uint32) []byte { return cat(be32(id), sstr("/b.txt"), sstr(p)) }, true},
			rawRequest{"symlink " + p, 20, func(id uint32) []byte { return cat(be32(id), sstr("/s"), sstr(p)) }, true},
			rawRequest{"posix-rename " + p, 200, func(id uint32) []byte {
				return cat(be32(id), sstr("posix-rename@openssh.com"), sstr(p), sstr("/r"))
			}, true},
			rawRequest{"hardlink " + p, 200, func(id uint32) []byte {
				return cat(be32(id), sstr("hardlink@openssh.com"), sstr(p), sstr("/l"))
			}, true},
		)
	}
	for _, p := range []string{"/empty", "/dir", "/a.txt"} {
		reqs = append(reqs, rawRequest{"rmdir " + p, 15, func(id uint32) []byte { return cat(be32(id), sstr(p)) }, true})
	}
	// Writes and closes on the read handle and on handles that were refused.
	for _, hd := range []string{"1", "2", "999"} {
		reqs = append(reqs,
			rawRequest{"write " + hd, 6, func(id uint32) []byte { return cat(be32(id), sstr(hd), make([]byte, 8), sstr("data")) }, false},
			rawRequest{"fsync " + hd, 200, func(id uint32) []byte { return cat(be32(id), sstr("fsync@openssh.com"), sstr(hd)) }, false},
		)
	}
	// Extensions pkg/sftp does not implement, and every other type byte
	// with a path-shaped body.
	for _, ext := range []string{"copy-data", "lsetstat@openssh.com", "limits@openssh.com", "expand-path@openssh.com", "users-groups-by-id@openssh.com", "statvfs@openssh.com", "fstatvfs@openssh.com"} {
		reqs = append(reqs, rawRequest{"extended " + ext, 200, func(id uint32) []byte {
			return cat(be32(id), sstr(ext), sstr("/a.txt"), sstr("/x"), make([]byte, 24))
		}, false})
	}
	reqs = append(reqs, rawRequest{"close 1", 4, func(id uint32) []byte { return cat(be32(id), sstr("1")) }, false})

	// The well-formed corpus runs in one session that must answer every
	// request.
	answered, got := runRaw(t, h, reqs)
	for i, r := range reqs {
		if id := uint32(i + 1); !answered[id] {
			t.Errorf("%s (id %d, type %d) not answered: the session ended early", r.name, id, r.typ)
		}
	}
	for i, r := range reqs {
		if !r.mutation {
			continue
		}
		id := uint32(i + 1)
		if code, ok := got[id]; !ok || code != codePermission {
			t.Errorf("%s (id %d): status %d (answered %v), want permission denied", r.name, id, code, ok)
		}
	}
	// Every other type byte, each in its own session behind an open read
	// handle: pkg/sftp ends a session at a packet it cannot decode (for
	// example a client-sent SSH_FXP_VERSION), which would cut a shared
	// corpus short.
	for typ := 2; typ < 256; typ++ {
		runRaw(t, h, []rawRequest{
			reqs[0],
			{"type", byte(typ), func(id uint32) []byte { return cat(be32(id), sstr("1"), sstr("/a.txt"), sstr("/x"), make([]byte, 16)) }, false},
			{"type", byte(typ), func(id uint32) []byte { return cat(be32(id), sstr("/a.txt"), sstr("/x"), none) }, false},
		})
	}
	if after := tree(t, h.dir); after != before {
		t.Fatalf("read-only mode changed files:\nbefore\n%s\nafter\n%s", before, after)
	}
	h.srv.mu.Lock()
	writers := len(h.srv.writers)
	h.srv.mu.Unlock()
	if writers != 0 || h.man.len() != 0 {
		t.Fatalf("%d write registrations, %d temporary files", writers, h.man.len())
	}
}

// runRaw serves reqs (ids 1..n) after INIT on a fresh session and returns
// the answered ids and STATUS codes. The input stays open until every
// request is answered or the session ended, both signaled by the session
// (the channel's write notification, the session context); an early EOF
// would end the session while later responses are still in flight. The
// deadline is only a watchdog that fails the test.
func runRaw(t *testing.T, h *harness, reqs []rawRequest) (map[uint32]bool, map[uint32]uint32) {
	t.Helper()
	in := frame(1, []byte{0, 0, 0, 3})
	for i, r := range reqs {
		in = append(in, frame(r.typ, r.body(uint32(i+1)))...)
	}
	ss := testSession(t, h.srv, h)
	h.srv.mu.Lock()
	h.srv.sessions[ss.id] = ss
	ss.slotted = true
	h.srv.mu.Unlock()
	pr, pw := io.Pipe()
	ch := &memChannel{r: pr, notify: make(chan struct{}, 1)}
	output := func() (map[uint32]bool, map[uint32]uint32) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		return responses(ch.out.Bytes())
	}
	var feeding sync.WaitGroup
	feeding.Go(func() { _, _ = pw.Write(in) }) // ends at the last byte or when the session closes pr
	feeding.Go(func() {
		defer func() { _ = pw.Close() }()
		watchdog := time.NewTimer(time.Minute)
		defer watchdog.Stop()
		for {
			if answered, _ := output(); len(answered) == len(reqs) {
				return
			}
			select {
			case <-ch.notify:
			case <-ss.ctx.Done():
				return
			case <-watchdog.C:
				t.Errorf("watchdog: the session neither answered all %d requests nor ended", len(reqs))
				return
			}
		}
	})
	feeding.Go(func() { // the session may end before it read everything
		<-ss.done
		_ = pr.Close()
	})
	ss.serveRequests(ch, sftp.Handlers{FileGet: &handlers{ss}, FilePut: &handlers{ss}, FileCmd: &handlers{ss}, FileList: &handlers{ss}})
	ss.close(errClientClosed)
	<-ss.done
	feeding.Wait()
	return output()
}
