package servers_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
)

const logoPath = "/api/application/settings/branding/logo"

// begin sends the head of an upload of size bytes and the part of its body.
func (w *iw) begin(t *testing.T, cookie, path string, size int, part []byte) net.Conn {
	t.Helper()
	conn := w.dial(t)
	go func() { // the panel may answer and hang up before it has read all of it
		_, _ = fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: panel\r\nCookie: __Host-halvo_session=%s\r\nContent-Length: %d\r\n\r\n", path, cookie, size)
		_, _ = conn.Write(part)
	}()
	return conn
}

func (w *iw) dial(t *testing.T) net.Conn {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", strings.TrimPrefix(w.p.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	return conn
}

func answered(conn net.Conn) (status int, retryAfter string) {
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, ""
	}
	_ = res.Body.Close()
	return res.StatusCode, res.Header.Get("Retry-After")
}

// Who may not change a picture is told so before the panel reads any of it,
// and the service decides on its own once more.
//
// Task: TASK-0751 AC-01 (S-01, S-07)
func TestAttackUploadWithoutPermission(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	srv := w.newServer()
	icon := w.clientPath(srv, "/icon")
	mate, mateSession := w.user("mate")
	w.member(srv, mate, "control.console")
	stranger, strangerSession := w.user("stranger")
	for _, c := range []struct {
		name, cookie, path string
		want               int
	}{
		{"a stranger", strangerSession, icon, http.StatusNotFound},
		{"a subuser without the permission", mateSession, icon, http.StatusForbidden},
		{"the owner of a server, for its egg", w.ownerSession, w.eggPath(), http.StatusForbidden},
		{"the owner of a server, for the logo", w.ownerSession, logoPath, http.StatusForbidden},
	} {
		if got, _ := answered(w.begin(t, c.cookie, c.path, 512<<10, nil)); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	for name, u := range map[string]paneltest.User{"not_found": stranger, "forbidden": mate} {
		if _, err := w.p.App.Servers.SetIcon(t.Context(), paneltest.Subject(u), srv, icontest.WebP(32, 32)); string(problem.CodeOf(err)) != name {
			t.Errorf("the service: %v, want %s", err, name)
		}
	}
	if w.stored(srv) != 0 {
		t.Error("an icon was stored")
	}
}

// A place is free again when the picture is stored.
//
// Task: TASK-0751 AC-02 (S-07)
func TestUploadsInTurn(t *testing.T) {
	t.Parallel()
	w := newIW(t)
	picture := icontest.PNG(t, icontest.Noise(300, 200))
	if len(picture) <= 64<<10 || len(picture) >= 512<<10 {
		t.Fatalf("the fixture has %d bytes", len(picture))
	}
	for _, path := range []string{w.clientPath(w.newServer(), "/icon"), w.eggPath(), logoPath} {
		for range 3 {
			wantStatus(t, path, w.do(w.admin, http.MethodPut, path, picture), http.StatusOK, "")
		}
	}
}

// One user holds two uploads at most, however many stop before their last
// byte and wherever they go: the icon of a server, the one of an egg, a
// picture of the branding or the font of an account. Not in parallel: the heap
// is the one of all tests that run.
//
// Task: TASK-0751 AC-02, AC-03, AC-06 (S-07, S-09)
func TestAttackSlowUploads(t *testing.T) {
	w := newIW(t)
	srv := w.newServer()
	path := w.clientPath(srv, "/icon")
	picture := icontest.PNG(t, icontest.Noise(500, 400))
	part := make([]byte, 1<<20)
	kinds := []struct {
		path string
		size int
	}{{path, 1 << 20}, {w.eggPath(), 1 << 20}, {logoPath, 512 << 10}, {"/api/client/account/console-font", 1 << 20}}
	// Two uploads have a place, two wait for one, and the others are refused at
	// once. Over HTTP/2 the panel takes a part of each body before it reads any,
	// so the uploads that are refused count only until they have their answer,
	// and the buffers of the client are in this heap, too.
	const n = 100
	const refused = n - upload.PerUser - upload.Queue
	limits := map[string]struct {
		from int // the answers before it is measured
		most int64
	}{"HTTP/1.1": {0, 8 << 20}, "HTTP/2": {refused, 16 << 20}}
	// What the first requests leave, as the connections to the database, is
	// there before it is measured.
	var first [n]net.Conn
	for i := range first {
		first[i] = w.begin(t, w.admin, logoPath, 1, part[:1])
	}
	for _, conn := range first {
		if status, _ := answered(conn); status != http.StatusUnprocessableEntity {
			t.Fatalf("a body that is no picture: %d", status)
		}
		_ = conn.Close()
	}
	type answer struct {
		status int
		retry  string
	}
	for name, send := range map[string]func(t *testing.T, path string, size int, out chan<- answer){
		"HTTP/1.1": func(t *testing.T, path string, size int, out chan<- answer) {
			conn := w.begin(t, w.admin, path, size, part[:size-1])
			go func() {
				status, retry := answered(conn)
				out <- answer{status, retry}
			}()
		},
		"HTTP/2": func(t *testing.T, path string, size int, out chan<- answer) {
			h2 := new(http.Protocols)
			h2.SetUnencryptedHTTP2(true)
			own := &http.Transport{Protocols: h2, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}} // a connection of its own
			stop, last := io.Pipe()
			t.Cleanup(func() { _ = last.Close(); own.CloseIdleConnections() })
			body := struct { // Close ends a Read that waits for the last byte
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(part[:size-1]), stop), stop}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, w.p.URL+path, body)
			if err != nil {
				t.Fatal(err)
			}
			req.ContentLength = int64(size)
			req.Header.Set("Cookie", "__Host-halvo_session="+w.admin)
			go func() {
				res, err := own.RoundTrip(req)
				if err != nil {
					out <- answer{}
					return
				}
				_ = res.Body.Close()
				own.CloseIdleConnections() // its buffers would count
				out <- answer{res.StatusCode, res.Header.Get("Retry-After")}
			}()
		},
	} {
		t.Run(name, func(t *testing.T) {
			live := func() int64 {
				runtime.GC() // twice, so that the buffers in pools are gone
				runtime.GC()
				s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}} // as paneltest.HeapOf
				metrics.Read(s)
				return int64(s[0].Value.Uint64()) //nolint:gosec // far below the limit of int64
			}
			before, most, start := live(), int64(0), int64(0)
			look := func(answers int) {
				held := live() - before
				if start = max(start, held); answers >= limits[name].from {
					most = max(most, held)
				}
			}
			answers := make(chan answer, n)
			for i := range n {
				send(t, kinds[i%len(kinds)].path, kinds[i%len(kinds)].size, answers)
			}
			again := time.NewTicker(100 * time.Millisecond)
			defer again.Stop()
			for i := 0; i < n-upload.PerUser; {
				select {
				case got := <-answers:
					if i++; got.status != http.StatusTooManyRequests || got.retry == "" {
						t.Fatalf("answer %d: %+v", i, got)
					}
				case <-again.C:
					look(i)
				}
			}
			look(n)
			t.Logf("%d uploads: at most %d KiB, %d KiB with those that are refused", n, most>>10, start>>10)
			if most > limits[name].most {
				t.Errorf("%d uploads of one user hold %d MiB", n, most>>20)
			}
			wantStatus(t, "another user", w.do(w.ownerSession, http.MethodPut, path, picture), http.StatusOK, "")
			if len(answers) != 0 {
				t.Errorf("an upload that has a place was answered: %+v", <-answers)
			}
		})
	}
}
