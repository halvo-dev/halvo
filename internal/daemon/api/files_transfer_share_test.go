package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// oneRoot gives every server the files of the harness.
type oneRoot struct{ *countingRoots }

func (r oneRoot) Acquire(ctx context.Context, _ string) (*fs.Root, func(), error) {
	return r.countingRoots.Acquire(ctx, r.serverID)
}

// transfers sends requests that take a place of a node for as long as their
// client likes.
type transfers struct {
	*filesHarness
	pipe *pipeHarness
}

func newTransfers(t *testing.T) *transfers {
	t.Helper()
	h := newFilesHarness(t)
	h.write("a.txt", "content")
	random := make([]byte, 1<<20) // more than the buffers between the node and a client take, also as an archive
	_, _ = rand.Read(random)
	h.write("large", string(random))
	h.reconcile()
	h.files.Roots = oneRoot{h.roots}
	h.files.Links = &Links{Store: h.db, NodeID: h.nodeID}
	h.handler = h.wrap(Handler(NewConsole(h.files.Verifier, nil, panelOrigin), h.files))
	return &transfers{h, h.pipe()}
}

// client connects anew for each request.
func (x *transfers) client(from net.IP) *http.Client {
	return &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, DialContext: func(context.Context, string, string) (net.Conn, error) { return x.pipe.raw(from), nil }},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (x *transfers) request(method, server, path, token string, body io.Reader) *http.Request {
	x.t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), method, "http://daemon/api/servers/"+server+"/fs"+path, body)
	if err != nil {
		x.t.Fatal(err)
	}
	if token == "" {
		r.Header.Set("Content-Type", formContent)
	} else {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func (x *transfers) token(user, server string, scope tokens.Scope, perms ...string) string {
	x.t.Helper()
	return x.tokenFor(tokens.DataPathRequest{NodeID: x.nodeID, UserID: user, ServerID: server, Scope: scope, Perms: perms, AuthVersion: 1, GrantGeneration: 1, Lifetime: DownloadTokenLifetime})
}

func (x *transfers) read(user, server string) string {
	return x.token(user, server, tokens.ScopeFilesRead, tokens.PermFilesReadContent)
}

// upload is one that sends size bytes from body.
func (x *transfers) upload(user, server, name string, body io.Reader, size int64) *http.Request {
	r := x.request(http.MethodPut, server, "/content?mode=create&path="+name, x.token(user, server, tokens.ScopeFilesWrite, tokens.PermFilesCreate), body)
	r.ContentLength = size
	return r
}

func (x *transfers) download(user, server, path string) *http.Request {
	return x.request(http.MethodPost, server, "/download", "", sessionForm(x.read(user, server), path))
}

func (x *transfers) archive(user, server, path string) *http.Request {
	return x.request(http.MethodPost, server, "/download-archive", "", strings.NewReader(url.Values{"token": {x.read(user, server)}, "root": {"."}, "paths": {path}}.Encode()))
}

// link opens a new link for a file or a backup (TASK-0615).
func (x *transfers) link(op daemonv1.LinkTokenOperation, user, server, path string) *http.Request {
	x.t.Helper()
	if err := x.db.Commit(context.Background(), &store.Server{ID: server, Spec: []byte{1}, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil); err != nil {
		x.t.Fatal(err)
	}
	h := &linkHarness{filesHarness: x.filesHarness, backup: ids.New(ids.Backup)}
	token := h.mint(op, path, func(l *store.LinkToken) { l.UserID, l.ServerID = user, server })
	return mustRequest(x.t, http.MethodGet, "http://daemon"+strings.Replace(h.path(op), x.serverID, server, 1)+"?token="+token, "", "")
}

// edit reads a file for the editor.
func (x *transfers) edit(user, server, path string) *http.Request {
	return x.request(http.MethodGet, server, "/content?path="+path, x.read(user, server), nil)
}

// session starts a download session and returns a request of it.
func (x *transfers) session(user, server, path string) *http.Request {
	x.t.Helper()
	res, err := x.client(otherIP).Do(x.request(http.MethodPost, server, "/download-sessions", "", sessionForm(x.read(user, server), path)))
	if err != nil {
		x.t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		x.t.Fatal("start of a session", res.StatusCode)
	}
	r := mustRequest(x.t, http.MethodGet, "http://daemon"+res.Header.Get("Location"), "", "")
	r.Header.Del("Authorization")
	r.AddCookie(res.Cookies()[0])
	return r
}

// slow is a transfer whose client does nothing any more: it sends nothing to
// an upload and reads nothing of a download.
type slow struct {
	refused bool
	end     func() // goes on to the end
	abort   func() // closes the connection
}

// start sends the i-th transfer of a user, from one of two addresses. A
// download has an answer at once, an upload only if it is refused.
func (x *transfers) start(kind, user, server string, i int) *slow {
	x.t.Helper()
	from := panelIP
	if i%4 == 0 {
		from = otherIP
	}
	var r *http.Request
	rest := ""
	switch kind {
	case "upload":
		r, rest = x.upload(user, server, server+strconv.Itoa(i), strings.NewReader("1234"), 8), "5678"
	case "download":
		if r = x.download(user, server, "large"); i%3 == 0 { // a user has at most 32 sessions
			r = x.session(user, server, "large")
		}
	case "archive":
		r = x.archive(user, server, "large")
	case "read":
		r = x.edit(user, server, "large")
	}
	conn := x.pipe.raw(from)
	read := make(chan struct{})
	readOn := sync.OnceFunc(func() { close(read) })
	s := &slow{abort: func() { _ = conn.Close(); readOn() }}
	x.t.Cleanup(s.abort)
	type answer struct {
		status int
		wait   string // Retry-After
		size   int64
		err    error
	}
	got, whole := make(chan answer, 1), make(chan answer, 1)
	go func() {
		res, err := http.ReadResponse(bufio.NewReader(conn), r)
		if err != nil {
			got <- answer{err: err}
			return
		}
		defer func() { _ = res.Body.Close() }()
		got <- answer{status: res.StatusCode, wait: res.Header.Get("Retry-After")}
		<-read
		n, err := io.Copy(io.Discard, res.Body)
		whole <- answer{status: res.StatusCode, size: n, err: err}
	}()
	var raw bytes.Buffer
	if err := r.Write(&raw); err != nil && rest == "" { // the body of an upload is too short
		x.t.Fatal(err)
	}
	_, _ = raw.WriteTo(conn) // fails if the answer comes first
	synctest.Wait()
	s.end = func() {
		_, _ = io.WriteString(conn, rest)
		if res := <-got; res.err != nil {
			x.t.Fatal(kind, i, res.err)
		}
		readOn()
		if res := <-whole; res.err != nil || res.status >= http.StatusBadRequest || res.size == 0 {
			x.t.Errorf("%s %d: %d after %d bytes, %v", kind, i, res.status, res.size, res.err)
		}
		s.abort()
	}
	select {
	case res := <-got:
		switch {
		case res.err != nil:
			x.t.Fatal(kind, i, res.err)
		case res.status == http.StatusTooManyRequests && res.wait == "1":
			s.refused = true
			s.abort()
		case res.status != http.StatusOK || rest != "":
			x.t.Fatal(kind, i, res.status)
		}
		got <- res
	default:
	}
	return s
}

// hold sends transfers of a user, as many at a server as it takes, until the
// node had to answer n of them. It returns those that go on.
func (x *transfers) hold(kind, user string, n, perServer int) []*slow {
	x.t.Helper()
	var held []*slow
	server := ""
	for i := range n {
		if i%perServer == 0 {
			server = ids.New(ids.Server)
		}
		if s := x.start(kind, user, server, i); !s.refused {
			held = append(held, s)
		}
	}
	return held
}

// transferKinds are the transfers of which a node runs only so many at a time.
var transferKinds = []struct {
	name               string
	perServer, perNode int
	otherKind          string
}{
	{name: "upload", perServer: WritesPerServer, perNode: WritesPerNode, otherKind: "download"},
	{name: "download", perServer: DownloadsPerServer, perNode: DownloadsPerNode, otherKind: "upload"},
	{name: "archive", perServer: ArchiveDownloadsPerServer, perNode: ArchiveDownloadsPerNode, otherKind: "download"},
	{name: "read", perServer: ContentReadsPerServer, perNode: ContentReadsPerNode, otherKind: "download"},
}

// A user who starts as many slow transfers as a node runs, over as many servers
// as that needs, from two addresses, with a token for each and with download
// sessions, gets half of the places. The other half is there for everybody else,
// on every route; the user is refused on each of them, but not for another kind
// of transfer.
//
// Task: TASK-0739 AC-01 (S-08, S-09)
func TestAttackTransfersOfOneUser(t *testing.T) {
	for _, kind := range transferKinds {
		for _, own := range []bool{false, true} {
			name := kind.name + ", somebody else"
			if own {
				name = kind.name + ", the user"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					x := newTransfers(t)
					defer drainBubble()
					b, backupToken := withExport(t, x.filesHarness, 1000)
					client := x.client(panelIP)
					backupURL, backupCookie := exchangeBackup(t, client, "http://daemon", b, backupToken)
					backup := mustRequest(t, http.MethodGet, "http://daemon"+backupURL, "", "")
					backup.Header.Del("Authorization")
					backup.AddCookie(backupCookie)
					probes := map[string]map[string]*http.Request{
						"upload": {
							"upload": x.upload(x.userID, x.serverID, "b.txt", strings.NewReader("content"), 7),
							"copy":   mustRequest(t, http.MethodPost, "http://daemon/api/servers/"+x.serverID+"/fs/copies", writeToken(x.filesHarness), `{"path":"a.txt"}`),
						},
						"download": {
							"download":            x.download(x.userID, x.serverID, "a.txt"),
							"session of a file":   x.session(x.userID, x.serverID, "a.txt"),
							"session of a backup": backup,
							"link":                x.link(linkGet, x.userID, x.serverID, "a.txt"),
						},
						"archive": {"archive": x.archive(x.userID, x.serverID, "a.txt")},
						"read":    {"read": x.edit(x.userID, x.serverID, "a.txt")},
					}

					user := ids.New(ids.User)
					if own {
						user = x.userID
					}
					held := x.hold(kind.name, user, kind.perNode, kind.perServer)
					if len(held) != kind.perNode/2 {
						t.Errorf("one user holds %d of %d places, want half of them", len(held), kind.perNode)
					}
					for _, k := range []string{kind.name, kind.otherKind} {
						for name, r := range probes[k] {
							res, err := client.Do(r)
							if err != nil {
								t.Fatal(name, err)
							}
							body, _ := io.ReadAll(res.Body)
							_ = res.Body.Close()
							if own && k == kind.name {
								if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" || problemCode(t, body) != string(apierrors.RateLimited) {
									t.Errorf("%s: %d %v, want rate_limited", name, res.StatusCode, res.Header)
								}
							} else if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
								t.Errorf("%s: %d %s", name, res.StatusCode, body)
							}
						}
					}
					for _, s := range held {
						s.abort()
					}
					wantNothingHeld(t, x.filesHarness, "after all of them")
				})
			})
		}
	}
}

// The bounds of a server and of the node are what they were: a second user gets
// the other half of the places, a third one nothing, and one server not more
// than its share. A place comes back however a transfer ends.
//
// Task: TASK-0739 AC-02 (S-03, S-08)
func TestTransferPlacesComeBack(t *testing.T) {
	for _, kind := range transferKinds {
		t.Run(kind.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := newTransfers(t)
				defer drainBubble()
				first, second, third := ids.New(ids.User), ids.New(ids.User), ids.New(ids.User)
				server := ids.New(ids.Server)
				if held := x.hold(kind.name, first, kind.perServer+1, kind.perServer+1); len(held) != kind.perServer {
					t.Errorf("%d transfers of one server, want %d", len(held), kind.perServer)
				} else {
					for _, s := range held {
						s.end()
					}
				}
				wantNothingHeld(t, x.filesHarness, "an end")

				held := x.hold(kind.name, first, kind.perNode/2, kind.perServer)
				held = append(held, x.hold(kind.name, second, kind.perNode/2, kind.perServer)...)
				if len(held) != kind.perNode {
					t.Errorf("two users hold %d places, want all %d", len(held), kind.perNode)
				}
				if s := x.start(kind.name, third, server, 0); !s.refused {
					t.Error("the node runs one more than it may")
				}
				held[0].abort()
				synctest.Wait()
				if s := x.start(kind.name, second, server, 0); !s.refused {
					t.Error("the second user takes the place that the first one left")
				}
				if s := x.start(kind.name, third, server, 0); s.refused {
					t.Error("no place after one was left")
				}
				for _, s := range held[1:] {
					s.abort()
				}
				synctest.Wait()
				if _, _, writes, downloads := x.files.Active(); writes+downloads > 1 {
					t.Errorf("%d uploads and %d downloads are still counted after the end of their connections", writes, downloads)
				}
				synctest.Sleep(time.Minute) // the last one has not ended
				wantNothingHeld(t, x.filesHarness, "a deadline")

				x.hold(kind.name, first, kind.perServer, kind.perServer)
				if err := x.authority.Apply(t.Context(), []store.RevocationEntry{{Seq: 1, UserID: first, AuthVersion: 2}}, 0, nil); err != nil {
					t.Fatal(err)
				}
				wantNothingHeld(t, x.filesHarness, "a revocation")
			})
		})
	}
}
