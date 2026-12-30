package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

// limited is pipe behind the listener of a node, as in the daemon.
func (h *filesHarness) limited(limit int) *pipeHarness {
	return h.pipeBehind(func(inner net.Listener) (net.Listener, http.Handler) {
		l := connlimit.HTTP(inner, limit, nil, nil)
		return l, l.InProgress(h.handler)
	})
}

// backupOf is a backup service with one backup.
type backupOf string

func (b backupOf) Download(_ context.Context, _, _, _ string, w io.Writer, header func(string), _ func()) error {
	header("backup.tar.gz")
	_, err := io.Copy(struct{ io.Writer }{w}, struct{ io.Reader }{strings.NewReader(string(b))}) // in pieces, like a stream
	return err
}

// A client reads a file slowly. The last bytes are still with the server when
// everything else has been read, and until the client takes them the request
// counts for its user, and its place among the transfers is taken. A neighbor
// of the client then opens as many connections as the address may have, and the
// client gets its whole file. A client that does not take the end holds its
// place until the write deadline, and not beyond a revocation or its own end.
//
// Task: TASK-0726 AC-02, TASK-0727 AC-01, TASK-0739 AC-01, AC-02 (S-03, S-08, S-09)
func TestAttackEndOfAnAnswerCounts(t *testing.T) {
	const (
		file = "tail" // the server sends its last 1,796 bytes at the very end
		left = 64     // that the client does not take: more than its reader looks ahead
	)
	for _, way := range []struct {
		name    string
		request func(x *transfers, user, server string) *http.Request
		places  func(f *Files) *places // of the transfer
	}{
		{"a file", func(x *transfers, user, server string) *http.Request {
			return x.edit(user, server, file)
		}, func(f *Files) *places { return &f.reads }},
		{"a link", func(x *transfers, user, server string) *http.Request { return x.link(linkGet, user, server, file) }, func(f *Files) *places { return &f.downs }},
		{"a backup by link", func(x *transfers, user, server string) *http.Request { return x.link(linkBackup, user, server, "") }, nil},
		{"a download", func(x *transfers, user, server string) *http.Request { return x.download(user, server, file) }, func(f *Files) *places { return &f.downs }},
		{"a download session", func(x *transfers, user, server string) *http.Request { return x.session(user, server, file) }, func(f *Files) *places { return &f.downs }},
		{"an archive", func(x *transfers, user, server string) *http.Request { return x.archive(user, server, file) }, func(f *Files) *places { return &f.archives }},
	} {
		for _, end := range []struct {
			name   string
			finish func(x *transfers, user string, c net.Conn)
			takes  time.Duration
			whole  bool
		}{
			{name: "a flood", whole: true, finish: func(x *transfers, _ string, _ net.Conn) {
				for range connlimit.HTTPPerKey(1) + 1 {
					c := x.pipe.raw(panelIP)
					x.t.Cleanup(func() { _ = c.Close() })
				}
			}},
			{name: "the write deadline", takes: httpserver.TransferWriteDeadline, finish: func(*transfers, string, net.Conn) { synctest.Sleep(httpserver.TransferWriteDeadline) }},
			{name: "a revocation", finish: func(x *transfers, user string, _ net.Conn) {
				if err := x.authority.Apply(x.t.Context(), []store.RevocationEntry{{Seq: 1, UserID: user, AuthVersion: 2}}, 0, nil); err != nil {
					x.t.Fatal(err)
				}
			}},
			{name: "its own end", finish: func(_ *transfers, _ string, c net.Conn) { _ = c.Close() }},
		} {
			t.Run(way.name+", "+end.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					x := newTransfers(t)
					defer drainBubble()
					// An archive of it is large, too, and also has a small end.
					random := make([]byte, 32<<10)
					_, _ = rand.Read(random)
					content := (hex.EncodeToString(random) + strings.Repeat("0123456789", 10_000))[:100_100]
					x.write(file, content)
					x.reconcile()
					x.files.Backups = backupOf(content)
					x.pipe = x.limited(200)
					user, server := ids.New(ids.User), ids.New(ids.Server)

					// The first client takes everything at once, and shows the size.
					get := func() (net.Conn, io.Reader) {
						t.Helper()
						r := way.request(x, user, server)
						c := x.pipe.raw(panelIP)
						t.Cleanup(func() { _ = c.Close() })
						if err := r.Write(c); err != nil {
							t.Fatal(err)
						}
						res, err := http.ReadResponse(bufio.NewReaderSize(c, 16), r)
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { _ = res.Body.Close() })
						if res.StatusCode != http.StatusOK {
							t.Fatal(res.Status)
						}
						return c, res.Body
					}
					_, body := get()
					size, err := io.Copy(io.Discard, body)
					if err != nil || way.name != "an archive" && size != int64(len(content)) {
						t.Fatalf("%d bytes, %v", size, err)
					}
					wantNothingHeld(t, x.filesHarness, "the first client")

					c, body := get()
					if _, err := io.CopyN(io.Discard, body, size-left); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if n := x.files.activeOf(user); n != 1 {
						t.Errorf("%d requests of the user count, want 1", n)
					}
					if way.places != nil {
						x.files.mu.Lock()
						n := way.places(x.files).node
						x.files.mu.Unlock()
						if n != 1 {
							t.Errorf("%d places are taken, want 1", n)
						}
					}
					start := time.Now()
					end.finish(x, user, c)
					synctest.Wait()
					if end.whole {
						if n, err := io.Copy(io.Discard, body); n != left || err != nil {
							t.Errorf("the client gets %d more bytes, %v", n, err)
						}
					}
					wantNothingHeld(t, x.filesHarness, end.name)
					if took := time.Since(start); took != end.takes {
						t.Errorf("the places come back after %v, want %v", took, end.takes)
					}
				})
			})
		}
	}
}
