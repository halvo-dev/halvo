//go:build linux || darwin

package sftp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
)

// memChannel is an ssh.Channel over a fixed input; output is kept (up to
// 1 MiB). A non-nil notify receives a coalesced signal after every write.
type memChannel struct {
	r      io.Reader
	mu     sync.Mutex
	closed bool
	out    bytes.Buffer
	notify chan struct{}
}

func (c *memChannel) Read(p []byte) (int, error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return 0, io.EOF
	}
	return c.r.Read(p)
}

func (c *memChannel) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.EOF
	}
	if c.out.Len() < 1<<20 {
		c.out.Write(p)
	}
	if c.notify != nil {
		select {
		case c.notify <- struct{}{}:
		default: // a signal is pending; its receiver sees this write too
		}
	}
	return len(p), nil
}

func (c *memChannel) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}
func (c *memChannel) CloseWrite() error                              { return nil }
func (c *memChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c *memChannel) Stderr() io.ReadWriter                          { return &bytes.Buffer{} }

var _ ssh.Channel = (*memChannel)(nil)

// testSession is an admitted session without an SSH connection.
func testSession(t testing.TB, srv *Server, h *harness) *session {
	t.Helper()
	ss := &session{
		srv: srv, id: newSessionID(), perms: Perms{Read: true, ReadContent: true, Create: true, Update: true, Delete: true},
		leaseExpiresAt: time.Now().Add(time.Hour), done: make(chan struct{}),
		info: SessionInfo{SessionID: "fuzz", UserID: h.userID, ServerID: h.serverID, AuthVersion: 1, GrantGeneration: 1},
		root: h.roots.root,
	}
	ss.ctx, ss.cancel = context.WithCancelCause(context.Background())
	return ss
}

func frame(typ byte, body []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(1+len(body))) //nolint:gosec // bounded test packets
	b = append(b, typ)
	return append(b, body...)
}

// FuzzSFTPRequests (SPEC-0003 AC-19): arbitrary request packets after INIT
// never panic, never write outside the root, and leave no handle, budget,
// write registration or temporary file behind once the session ends.
// AC: SPEC-0003 AC-19
func FuzzSFTPRequests(f *testing.F) {
	id := func(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }
	str := func(s string) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...) } //nolint:gosec // short
	open := append(append(id(1), str("/f")...), 0, 0, 0, 0x1a, 0, 0, 0, 0)
	write := append(append(append(id(2), str("1")...), make([]byte, 8)...), str("data")...)
	f.Add(append(frame(3, open), frame(6, write)...))
	f.Add(frame(3, append(append(id(1), str("/../../etc/passwd")...), 0, 0, 0, 1, 0, 0, 0, 0)))
	f.Add(frame(11, append(id(1), str("/")...)))                                          // opendir
	f.Add(frame(20, append(append(id(1), str("/a")...), str("/b")...)))                   // symlink
	for _, to := range []string{"/", "0130.123", "/0130-0", "../..", "/etc/passwd", ""} { // links to the root, denied names, out of the root (D56)
		f.Add(append(frame(20, append(append(id(1), str(to)...), str("/l")...)), frame(19, append(id(2), str("/l")...))...))
	}
	f.Add(frame(20, append(append(id(1), str("/")...), str("/0130-0")...)))                    // a link at the denied name
	f.Add(frame(200, append(append(id(1), str("posix-rename@openssh.com")...), str("/a")...))) // extended
	f.Add(frame(9, append(append(id(1), str("/f")...), 0, 0, 0, 0x4, 0, 0, 0x01, 0xff)))       // setstat perms
	f.Add(frame(14, append(append(id(1), str("/d")...), 0, 0, 0, 0)))                          // mkdir
	attrs := func(p string, b ...[]byte) []byte { return append(append(id(1), str(p)...), cat(b...)...) }
	all := cat(be32(0xf), be64(3), be32(0), be32(0), be32(0o644), be32(1), be32(1))
	for _, p := range []string{"/f", "/0130.123", "/0130-0", "/"} { // setstat of the file, the denied file and directory, the root (D57)
		f.Add(frame(9, attrs(p, all)))
		f.Add(frame(9, attrs(p, be32(0x1), be64(0))))
	}
	f.Add(append(frame(3, open), frame(10, append(append(id(2), str("1")...), all...))...))  // fsetstat of an open write handle
	f.Add(frame(9, attrs("/f", be32(0x80000001), be64(1<<63), be32(1), str("k"), str("v")))) // extended
	// Open of an existing file without TRUNC, then a first write at 0 or at
	// its end, with and without a size (D14).
	reopen := append(append(id(3), str("/f")...), 0, 0, 0, 0x02, 0, 0, 0, 0)
	for _, off := range []uint64{0, 4} {
		over := append(append(append(id(4), str("2")...), be64(off)...), str("xy")...)
		f.Add(cat(frame(3, open), frame(6, write), frame(4, append(id(2), str("1")...)), frame(3, reopen), frame(6, over)))
		f.Add(cat(frame(3, open), frame(6, write), frame(4, append(id(2), str("1")...)), frame(3, reopen), frame(6, over),
			frame(10, cat(id(5), str("2"), be32(0x1), be64(3))), frame(4, append(id(6), str("2")...))))
	}
	// SPEC-0014 D15 (T-R02): requests against the denied file 0130.123 and
	// directory /0130-0/ must never change them. The names hold no letters:
	// on a case-insensitive host filesystem (macOS APFS) "/SECRET.YML"
	// reaches secret.yml, a host property the byte-wise matcher does not
	// model (fs/AGENTS.md), so letters would test the host, not the list.
	f.Add(frame(3, append(append(id(1), str("/0130.123")...), 0, 0, 0, 0x1a, 0, 0, 0, 0)))      // open write
	f.Add(frame(3, append(append(id(1), str("/0130.123")...), 0, 0, 0, 0x01, 0, 0, 0, 0)))      // open read
	f.Add(frame(13, append(id(1), str("/0130.123")...)))                                        // remove
	f.Add(frame(18, append(append(id(1), str("/0130.123")...), str("/moved")...)))              // rename
	f.Add(frame(9, append(append(id(1), str("/0130.123")...), 0, 0, 0, 0x4, 0, 0, 0x01, 0xff))) // setstat
	f.Add(frame(14, append(append(id(1), str("/0130-0")...), 0, 0, 0, 0)))                      // mkdir
	f.Add(frame(3, append(append(id(1), str("/0130-0/x")...), 0, 0, 0, 0x1a, 0, 0, 0, 0)))      // create below

	h := newHarness(f, 4<<20)
	h.put("0130.123", "secret")
	deny, err := fs.CompileDenylist([]string{"0130.123", "/0130-0/"})
	if err != nil {
		f.Fatal(err)
	}
	h.deny.Set(deny)
	outside := filepath.Dir(h.dir)
	before, _ := os.ReadDir(outside)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		ss := testSession(t, h.srv, h)
		h.srv.mu.Lock()
		h.srv.sessions[ss.id] = ss
		ss.slotted = true
		h.srv.mu.Unlock()
		in := append(frame(1, []byte{0, 0, 0, 3}), data...)
		ch := &memChannel{r: bytes.NewReader(in)}
		ss.serveRequests(ch, sftp.Handlers{FileGet: &handlers{ss}, FilePut: &handlers{ss}, FileCmd: &handlers{ss}, FileList: &handlers{ss}})
		ss.close(errClientClosed)
		<-ss.done // an output error may already be closing the session
		if got := flightOf(ss); got != (flightUsage{}) {
			t.Fatalf("inflight credit leak: %+v", got)
		}
		h.srv.mu.Lock()
		writers, sessions := len(h.srv.writers), len(h.srv.sessions)
		h.srv.mu.Unlock()
		if writers != 0 || sessions != 0 || h.srv.budgets.used != 0 {
			t.Fatalf("leak: %d writers, %d sessions, %d buffered", writers, sessions, h.srv.budgets.used)
		}
		ss.mu.Lock()
		handles := ss.handles
		ss.mu.Unlock()
		if handles != 0 {
			t.Fatalf("%d handles left open", handles)
		}
		if h.man.len() != 0 {
			t.Fatalf("%d temp records left", h.man.len())
		}
		after, _ := os.ReadDir(outside)
		if len(after) != len(before) {
			t.Fatal("a request wrote outside the root")
		}
		if b, err := os.ReadFile(filepath.Join(h.dir, "0130.123")); err != nil || string(b) != "secret" {
			t.Fatal("a request changed the denied file:", err)
		}
		if st, err := os.Lstat(filepath.Join(h.dir, "0130.123")); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatal("a request changed the denied file:", err)
		}
		if _, err := os.Lstat(filepath.Join(h.dir, "0130-0")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("a request created the denied directory:", err)
		}
		made, err := os.ReadDir(h.dir)
		must(t, err)
		for _, e := range made {
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			text, err := os.Readlink(filepath.Join(h.dir, e.Name()))
			must(t, err)
			to := filepath.Clean(text)
			first, _, _ := strings.Cut(to, "/")
			if filepath.IsAbs(to) || to == ".." || strings.HasPrefix(to, "../") || to == "." || first == "0130.123" || first == "0130-0" {
				t.Fatalf("a request made the link %q -> %q", e.Name(), text)
			}
		}
	})
}

// FuzzSFTPUsername: the split accepts exactly "<username>.<server_id>" with
// both halves valid, at the last '.'.
func FuzzSFTPUsername(f *testing.F) {
	srv := ids.New(ids.Server)
	for _, s := range []string{"alice." + srv, "a.b.c." + srv, "alice", "." + srv, "alice.", "ALICE." + srv, "alice.srv_" + strings.Repeat("0", 27), "al\x00ice." + srv, "ä." + srv} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, full string) {
		user, server, ok := splitUsername(full)
		if !ok {
			if user != "" || server != "" {
				t.Fatal("refusal returned parts")
			}
			return
		}
		if user+"."+server != full || !usernamePattern.MatchString(user) || !ids.Valid(ids.Server, server) || strings.Contains(server, ".") {
			t.Fatalf("accepted %q as %q / %q", full, user, server)
		}
	})
}

// FuzzSFTPFraming: arbitrary byte streams never panic; every packet handed to
// pkg/sftp carries a length prefix within (0, MaxPacket] and is complete.
func FuzzSFTPFraming(f *testing.F) {
	f.Add(frame(1, []byte{0, 0, 0, 3}))
	f.Add([]byte{0, 0, 0x84, 0xd1, 1, 2, 3})
	f.Add([]byte{0, 0, 0, 0})
	f.Add(append(frame(1, []byte{0, 0, 0, 3}), 0xff, 0xff, 0xff, 0xff))
	f.Add(bytes.Repeat(frame(6, make([]byte, 100)), 10))
	h := newHarness(f, 0)
	f.Fuzz(func(t *testing.T, data []byte) {
		ss := testSession(t, h.srv, h)
		fr := newFramer(ss, &memChannel{r: bytes.NewReader(data)})
		var out bytes.Buffer
		buf := make([]byte, 7)
		answered := 0 // bytes of out already answered, as pkg/sftp answers every packet
		for {
			n, err := fr.Read(buf)
			out.Write(buf[:n])
			for b := out.Bytes()[answered:]; len(b) >= 4 && len(b) >= 4+int(binary.BigEndian.Uint32(b)); b = out.Bytes()[answered:] {
				answered += 4 + int(binary.BigEndian.Uint32(b))
				_, _ = fr.Write([]byte{0, 0, 0, 5, 101, 0, 0, 0, 1}) // SSH_FXP_STATUS
			}
			if err != nil {
				break
			}
		}
		b := out.Bytes()
		for len(b) > 0 {
			if len(b) < 4 {
				t.Fatalf("partial length prefix delivered: %x", b)
			}
			n := int(binary.BigEndian.Uint32(b))
			if n == 0 || n > h.srv.lim.MaxPacket || len(b) < 4+n {
				t.Fatalf("delivered a bad packet of length %d (%d bytes left)", n, len(b))
			}
			b = b[4+n:]
		}
		ss.close(errClientClosed)
		<-ss.done
		if got := flightOf(ss); got != (flightUsage{}) {
			t.Fatalf("inflight framing credit leak: %+v", got)
		}
		if errors.Is(context.Cause(ss.ctx), errPacketTooBig) && out.Len() > len(data) {
			t.Fatal("delivered more than received")
		}
	})
}

// recordConn keeps every byte the client writes.
type recordConn struct {
	net.Conn
	mu  sync.Mutex
	out bytes.Buffer
}

func (c *recordConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.out.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

// FuzzSFTPHandshake (T-D03, 03 § 5): the pre-auth SSH transport. Each input
// drives Server.handle twice, inside a synctest bubble with a fresh server:
//   - raw: arbitrary client bytes from the first byte on (version line,
//     KEXINIT, key exchange; the seed is a recorded real client stream),
//     consumed until the server blocks or gives up, then the client closes;
//   - auth: a real client completes the key exchange and authenticates
//     with a fuzzed username, password and (from 32 bytes on) ed25519 key.
//
// Neither may panic (handle recovers and logs at ERROR, so any ERROR log
// fails), handle must return once the client is gone, and every pre-auth
// slot, session slot and root acquisition must be released.
func FuzzSFTPHandshake(f *testing.F) {
	serverID := ids.New(ids.Server)
	user := "alice." + serverID
	// Record a real client's stream against a running server.
	h := newHarness(f, 0)
	rec := &recordConn{Conn: h.ln.dial(f, "192.0.2.50")}
	conn, chans, reqs, err := ssh.NewClientConn(rec, "halvo.test:2022", clientConfig(user, testPassword))
	if err != nil {
		f.Fatal(err)
	}
	_ = ssh.NewClient(conn, chans, reqs).Close()
	rec.mu.Lock()
	recorded := bytes.Clone(rec.out.Bytes())
	rec.mu.Unlock()
	version := recorded[:bytes.IndexByte(recorded, '\n')+1]
	seedKey := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	for _, raw := range [][]byte{
		recorded,
		recorded[:len(version)+64],
		version,
		nil,
		[]byte("SSH-1.99-x\r\n"),
		[]byte("banner line\r\nSSH-2.0-x\r\n"),
		append([]byte(strings.Repeat("A", 300)), '\r', '\n'),
		append(bytes.Clone(version), 0xff, 0xff, 0xff, 0xff, 0x14),
		append(bytes.Clone(version), 0, 0, 0, 12, 4, 20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
	} {
		f.Add(raw, user, []byte(testPassword), []byte(nil))
	}
	f.Add(version, user, []byte("wrong"), seedKey)
	f.Add(version, "alice", []byte(testPassword), []byte(nil))
	f.Add(version, "alice."+strings.Repeat("x", 300), []byte{}, seedKey)
	f.Add(version, "\x00."+serverID, bytes.Repeat([]byte{0xff}, 1024), []byte(nil))
	f.Fuzz(func(t *testing.T, raw []byte, username string, password, keySeed []byte) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, 0)
			run := func(client func(net.Conn)) {
				server, c := bufPipe()
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.srv.handle(context.Background(), addrConn{Conn: server, remote: &net.TCPAddr{IP: net.IPv4(198, 51, 100, 7), Port: 40000}})
				}()
				client(c)
				_ = c.Close()
				<-done // a handle that never returns deadlocks the bubble
				synctest.Wait()
			}
			run(func(c net.Conn) {
				go func() { _, _ = io.Copy(io.Discard, c) }()
				if len(raw) > 0 {
					_, _ = c.Write(raw)
				}
				synctest.Wait() // the server consumed what it could
			})
			run(func(c net.Conn) {
				methods := []ssh.AuthMethod{ssh.Password(string(password))}
				if len(keySeed) >= ed25519.SeedSize {
					signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(keySeed[:ed25519.SeedSize]))
					if err != nil {
						t.Fatal(err)
					}
					methods = append([]ssh.AuthMethod{ssh.PublicKeys(signer)}, methods...)
				}
				cfg := &ssh.ClientConfig{User: username, Auth: methods, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: time.Minute} //nolint:gosec // test server with a random key
				if conn, chans, reqs, err := ssh.NewClientConn(c, "halvo.test:2022", cfg); err == nil {
					_ = ssh.NewClient(conn, chans, reqs).Close()
				}
			})
			if logs := h.logs.String(); strings.Contains(logs, "level=ERROR") {
				t.Fatalf("ERROR logged (a contained panic?):\n%s", logs)
			}
			h.srv.mu.Lock()
			left := len(h.srv.preauth) + len(h.srv.perIP) + len(h.srv.perNet) + len(h.srv.sessions) + len(h.srv.slotsIP) + len(h.srv.slotsUS)
			h.srv.mu.Unlock()
			if left != 0 {
				t.Fatalf("%d pre-auth or session slots left", left)
			}
			h.roots.mu.Lock()
			acquired := h.roots.acquired
			h.roots.mu.Unlock()
			if acquired != 0 {
				t.Fatalf("%d root acquisitions left", acquired)
			}
		})
	})
}
