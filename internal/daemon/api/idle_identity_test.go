package api

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// crowded opens connections from many addresses until a listener with room for
// limit of them is full, and some more, after nothing has come or gone on the
// connections before for longer than the listener lets them wait then.
func crowded(t *testing.T, limit int, raw func(net.IP) net.Conn) {
	t.Helper()
	synctest.Sleep(connlimit.HTTPIdle + time.Second)
	for i := range limit + 5 {
		c := raw(net.IPv4(203, 0, 113, byte(i/20)))
		t.Cleanup(func() { _ = c.Close() })
	}
	synctest.Wait()
}

// Many addresses open connections until the node takes no more. Requests of
// users and of other nodes go on, even when nothing has come or gone in them for
// a while. What waits without having shown who it is makes room.
//
// Task: TASK-0726 AC-02 (S-08, S-09)
func TestAttackFullNodeEndsNoIdentifiedRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		// request returns a request and what the client sends of it after the
		// pause; an answer, if there is one before, is read after it, too.
		request func(x *transfers, user, server string) (r *http.Request, rest string)
		want    int // 0: the connection is closed
	}{
		{"an upload", func(x *transfers, user, server string) (*http.Request, string) {
			return x.upload(user, server, "new", strings.NewReader("1234"), 8), "5678"
		}, http.StatusCreated},
		{"a download", func(x *transfers, user, server string) (*http.Request, string) {
			return x.download(user, server, "large"), ""
		}, http.StatusOK},
		{"a download session", func(x *transfers, user, server string) (*http.Request, string) {
			return x.session(user, server, "large"), ""
		}, http.StatusOK},
		{"an archive", func(x *transfers, user, server string) (*http.Request, string) {
			return x.archive(user, server, "large"), ""
		}, http.StatusOK},
		{"a link", func(x *transfers, user, server string) (*http.Request, string) {
			return x.link(linkGet, user, server, "large"), ""
		}, http.StatusOK},
		{"a file in the editor", func(x *transfers, user, server string) (*http.Request, string) {
			return x.edit(user, server, "large"), ""
		}, http.StatusOK},
		{"a transfer of another node", func(x *transfers, _, _ string) (*http.Request, string) {
			token := x.filesHarness.token(tokens.ScopeTransfer)
			receiver := &fakeReceiver{transferID: ids.New(ids.Transfer), serverID: x.serverID, jti: jtiOf(x.t, token)}
			x.files.Transfers = receiver
			r := mustRequest(x.t, http.MethodPost, "http://daemon/api/transfers/"+receiver.transferID+"/stream", token, "1234")
			r.ContentLength = 8
			return r, "5678"
		}, http.StatusNoContent},
		{"a form without its token", func(x *transfers, user, server string) (*http.Request, string) {
			r := x.request(http.MethodPost, server, "/download", "", strings.NewReader("token="))
			r.ContentLength = 100
			return r, strings.Repeat("x", 94)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 200
				x := newTransfers(t)
				defer drainBubble()
				x.pipe = x.limited(limit)
				r, rest := tc.request(x, ids.New(ids.User), ids.New(ids.Server))
				c := x.pipe.raw(otherIP)
				t.Cleanup(func() { _ = c.Close() })
				var raw bytes.Buffer
				_ = r.Write(&raw) // fails after what there is of the body
				if _, err := raw.WriteTo(c); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				crowded(t, limit, x.pipe.raw)
				_, err := io.WriteString(c, rest)
				if tc.want == 0 {
					if err == nil {
						t.Error("the connection is still open")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				res, err := http.ReadResponse(bufio.NewReader(c), r)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, res.Body); err != nil || res.StatusCode != tc.want {
					t.Errorf("%d, %v", res.StatusCode, err)
				}
				_ = res.Body.Close()
				wantNothingHeld(t, x.filesHarness, "the request")
			})
		})
	}
}

// The same for a console without output. One that has shown no token makes room.
//
// Task: TASK-0726 AC-02 (S-08, S-09)
func TestAttackFullNodeEndsNoQuietConsole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 200
		h := newSocketHarness(t)
		defer h.close()
		inner := &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}
		l := connlimit.HTTP(inner, limit, nil, nil)
		server := &http.Server{Handler: l.InProgress(h.handler.Handler()), ReadHeaderTimeout: 5 * time.Second}
		served := make(chan struct{})
		go func() { defer close(served); _ = server.Serve(l) }()
		defer func() { _ = server.Close(); <-served; synctest.Sleep(time.Second) }()
		raw := func(from net.IP) net.Conn {
			client, conn := net.Pipe()
			inner.connections <- addressedConn{Conn: conn, remote: from}
			return client
		}
		h.httpClient.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return raw(panelIP), nil }}
		user := h.dial(t)
		defer func() { _ = user.CloseNow() }()
		auth(t, h, user, nil)
		crowded(t, limit, raw)
		h.backend.pipeline.Line("still here")
		if m, ok := read(t, user).(ws.ServerOutput); !ok || len(m.Lines) != 1 {
			t.Errorf("the console gets %v", m)
		}
	})
}
