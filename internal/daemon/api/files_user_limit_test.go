package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

var (
	panelIP = net.IPv4(192, 0, 2, 10) // also of a game server on the host of the panel
	otherIP = net.IPv4(192, 0, 2, 20)
)

// slowRequests opens n requests of a user that wait for the rest of their body:
// some from another address, with several tokens and for two servers.
func slowRequests(t *testing.T, h *filesHarness, p *pipeHarness, user string, n int) []net.Conn {
	t.Helper()
	var open []net.Conn
	token, server := "", ""
	for i := range n {
		if i%16 == 0 { // a token has a burst of 40
			server = h.serverID
			if i%32 == 0 {
				server = ids.New(ids.Server)
			}
			token = h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: user, ServerID: server, Scope: tokens.ScopeFilesWrite, Perms: []string{tokens.PermFilesUpdate}, AuthVersion: 1, GrantGeneration: 1})
		}
		ip := panelIP
		if i%4 == 0 {
			ip = otherIP
		}
		c := p.raw(ip)
		t.Cleanup(func() { _ = c.Close() })
		if _, err := io.WriteString(c, rawRequest("POST", "/api/servers/"+server+"/fs/moves", map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json", "Content-Length": "100"}, "{")); err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
	}
	synctest.Wait()
	if got := h.files.activeOf(user); got != n {
		t.Fatalf("%d requests in progress, want %d", got, n)
	}
	return open
}

func (f *Files) activeOf(user string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[user]
}

func (f *Files) tokensInUse() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.buckets)
}

func held(p *places) int { return p.node + len(p.servers) + len(p.users) }

// wantNothingHeld fails if a request left something behind.
func wantNothingHeld(t *testing.T, h *filesHarness, what string) {
	t.Helper()
	synctest.Wait()
	h.files.mu.Lock()
	users, pre, reads, writes, downs, archives := len(h.files.active), len(h.files.forms), held(&h.files.reads), held(&h.files.writes), held(&h.files.downs), held(&h.files.archives)
	h.files.mu.Unlock()
	if users+pre+reads+writes+downs+archives != 0 {
		t.Errorf("%s: %d users, %d forms, %d reads, %d writes, %d downloads and %d archives are still counted", what, users, pre, reads, writes, downs, archives)
	}
	// A download session is registered on its own, next to its requests.
	if n := h.authority.Sessions() - h.files.DownloadSessions(); n != 0 || h.roots.held.Load() != 0 {
		t.Errorf("%s: %d requests can still be revoked and %d use the files", what, n, h.roots.held.Load())
	}
}

// All requests of the panel for its users come from one address, and so do
// those of a game server on its host. With as many slow requests as a user may
// have there, one user holds nobody else up on any route; for the user itself
// the next request is refused on each of them, whatever the address, the token
// and the server.
//
// Task: TASK-0727 AC-01, AC-02 (S-08, S-09)
func TestAttackFileRequestsOfOneUser(t *testing.T) {
	for _, own := range []bool{false, true} {
		name := "of somebody else"
		if own {
			name = "of the user"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newFilesHarness(t)
				h.write("a.txt", "content")
				h.reconcile()
				b, backupToken := withExport(t, h, 1000)
				p := h.pipe()
				defer drainBubble()
				p.transport.DisableKeepAlives = true
				p.transport.DialContext = func(context.Context, string, string) (net.Conn, error) { return p.raw(panelIP), nil }
				client := p.client()
				backupURL, backupCookie := exchangeBackup(t, client, "http://daemon", b, backupToken)
				fs := "http://daemon/api/servers/" + h.serverID + "/fs"
				form := func(path string) *http.Request {
					r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fs+path, sessionForm(readToken(h), "a.txt"))
					if err != nil {
						t.Fatal(err)
					}
					r.Header.Set("Content-Type", formContent)
					return r
				}
				res, err := client.Do(form("/download-sessions"))
				if err != nil || res.StatusCode != http.StatusSeeOther {
					t.Fatal(err, res)
				}
				_ = res.Body.Close()
				fileURL, fileCookie := res.Header.Get("Location"), res.Cookies()[0]
				session := func(method, location string, cookie *http.Cookie) *http.Request {
					r := mustRequest(t, method, "http://daemon"+location, "", "")
					r.Header.Del("Authorization")
					r.AddCookie(cookie)
					return r
				}

				user := ids.New(ids.User)
				if own {
					user = h.userID
				}
				open := slowRequests(t, h, p, user, RequestsPerUser)
				used := h.files.tokensInUse()
				for name, tc := range map[string]struct {
					r    *http.Request
					want int
				}{
					"list":                  {mustRequest(t, http.MethodGet, fs+"/entries?path=.", readToken(h), ""), http.StatusOK},
					"read":                  {mustRequest(t, http.MethodGet, fs+"/content?path=a.txt", readToken(h), ""), http.StatusOK},
					"write":                 {mustRequest(t, http.MethodPut, fs+"/content?path=b.txt&mode=create", writeToken(h), "content"), http.StatusCreated},
					"download":              {form("/download"), http.StatusOK},
					"start of a session":    {form("/download-sessions"), http.StatusSeeOther},
					"session of a file":     {session(http.MethodGet, fileURL, fileCookie), http.StatusOK},
					"HEAD of that session":  {session(http.MethodHead, fileURL, fileCookie), http.StatusOK},
					"session of a backup":   {session(http.MethodGet, backupURL, backupCookie), http.StatusOK},
					"HEAD of that session ": {session(http.MethodHead, backupURL, backupCookie), http.StatusOK},
				} {
					res, err := client.Do(tc.r)
					if err != nil {
						t.Fatal(name, err)
					}
					body, _ := io.ReadAll(res.Body)
					_ = res.Body.Close()
					if own {
						if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" || (tc.r.Method != http.MethodHead && problemCode(t, body) != string(apierrors.RateLimited)) {
							t.Errorf("%s: %d %v %s, want rate_limited", name, res.StatusCode, res.Header, body)
						}
					} else if res.StatusCode != tc.want {
						t.Errorf("%s: %d %s, want %d", name, res.StatusCode, body, tc.want)
					}
				}
				if got := h.files.activeOf(user); got != RequestsPerUser {
					t.Errorf("%d slow requests are in progress, want all %d", got, RequestsPerUser)
				}
				if got := h.files.tokensInUse(); own && got != used {
					t.Errorf("the refused requests took %d of the tokens that a server may have in use", got-used)
				}
				// One of them ends, and there is a place again.
				_ = open[0].Close()
				synctest.Wait()
				if res, err := client.Do(mustRequest(t, http.MethodGet, fs+"/entries?path=.", readToken(h), "")); err != nil || res.StatusCode != http.StatusOK {
					t.Errorf("after one ended: %v %v", res, err)
				} else {
					_ = res.Body.Close()
				}
				for _, c := range open {
					_ = c.Close()
				}
				wantNothingHeld(t, h, "after all of them")
			})
		})
	}
}

// panicRoots is a server whose files let every request fail with a panic.
type panicRoots struct{ FileRoots }

func (panicRoots) Acquire(context.Context, string) (*fs.Root, func(), error) {
	panic(http.ErrAbortHandler) // like any other panic, without its trace in the log
}

// A request gives its place back however it ends.
//
// Task: TASK-0727 AC-03
func TestFileRequestGivesItsPlaceBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		h.write("a.txt", "content")
		h.reconcile()
		p := h.pipe()
		defer drainBubble()
		client := p.client()
		fsURL := "http://daemon/api/servers/" + h.serverID + "/fs"

		for _, c := range slowRequests(t, h, p, h.userID, 3) {
			_ = c.Close()
		}
		wantNothingHeld(t, h, "a closed connection")

		slowRequests(t, h, p, h.userID, 3)
		synctest.Sleep(time.Minute)
		wantNothingHeld(t, h, "the deadline of a request")

		// A session is made while its server is there.
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fsURL+"/download-sessions", sessionForm(readToken(h), "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", formContent)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := client.Do(r)
		if err != nil || res.StatusCode != http.StatusSeeOther {
			t.Fatal(err, res)
		}
		_ = res.Body.Close()
		session := mustRequest(t, http.MethodGet, "http://daemon"+res.Header.Get("Location"), "", "")
		session.Header.Del("Authorization")
		session.AddCookie(res.Cookies()[0])
		h.files.Roots = panicRoots{h.roots}
		for what, r := range map[string]*http.Request{"list": mustRequest(t, http.MethodGet, fsURL+"/entries?path=.", readToken(h), ""), "session": session} {
			if res, err := client.Do(r); err == nil {
				_ = res.Body.Close()
				t.Errorf("%s: %d in spite of a panic", what, res.StatusCode)
			}
			wantNothingHeld(t, h, "a panic, "+what)
		}
		h.files.Roots = h.roots

		slowRequests(t, h, p, h.userID, 3)
		if err := h.authority.Apply(t.Context(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		wantNothingHeld(t, h, "a revocation")
	})
}

// A request without a user cannot leave the limit. The token has to name one,
// else it is refused and takes no place; a download session has the user of its
// token. Requests without one would count together, not each on its own.
//
// Task: TASK-0727 AC-04
func TestFileRequestsWithoutAUser(t *testing.T) {
	fixture, err := tokens.NegativeCases(tokens.ScopeFilesRead)
	if err != nil {
		t.Fatal(err)
	}
	h := newFilesHarness(t, withFixture(fixture))
	refused := 0
	for _, c := range fixture.Cases {
		if !strings.HasPrefix(c.Name, "sub:") && c.Name != "missing-claim:sub" {
			continue
		}
		refused++
		if res, body := h.do(http.MethodGet, "/entries?path=.", c.Token.Reveal(), nil); res.StatusCode != http.StatusUnauthorized || problemCode(t, body) != string(apierrors.TokenInvalid) {
			t.Errorf("%s: %d %s", c.Name, res.StatusCode, body)
		}
		if n := len(h.files.active); n != 0 {
			t.Errorf("%s: %d users are counted", c.Name, n)
		}
	}
	if refused != 2 {
		t.Errorf("%d tokens without a user, want the one without sub and the one with another ID", refused)
	}
	for i := range RequestsPerUser + 1 {
		if _, ok := h.files.userSlot(""); ok != (i < RequestsPerUser) {
			t.Errorf("request %d without a user: %t", i+1, ok)
		}
	}
	if _, ok := h.files.userSlot(h.userID); !ok {
		t.Error("they hold up a user")
	}
}
