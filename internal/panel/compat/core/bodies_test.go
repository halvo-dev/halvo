package core_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// slowBody is a body that a client sends up to a point and not further until
// rest is closed.
type slowBody struct {
	first, last io.Reader
	rest        chan struct{}
	read        atomic.Int64
}

func (s *slowBody) Read(p []byte) (int, error) {
	n, err := s.first.Read(p)
	if err == io.EOF {
		<-s.rest
		n, err = s.last.Read(p)
	}
	s.read.Add(int64(n))
	return n, err
}

// A large body that a client sends slowly has a place while it is in memory:
// four of a user with all keys, and 32 of the panel. The others wait with the
// little that is read without a place, and are told to come back. One user
// never takes the places of the others, and a small body needs none.
//
// Task: TASK-0531 AC-02 (S-07, S-09)
func TestAttackLargeBodiesHavePlaces(t *testing.T) {
	t.Parallel()
	const free, large = 16 << 10, 200 << 10
	for _, route := range []struct{ id, query, media, head, tail string }{
		{"C33", "file=/a", "text/plain", "", ""},
		{"A50", "", "application/json", "", ""},
		{"C36", "", jsonType, `{"root":"/","files":["`, `"]}`},
		{"C36", "", formType, "root=/&files[]=", ""},
	} {
		for _, dialect := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
			if route.id == "A50" && dialect == compat.Pterodactyl {
				continue // it has no such route
			}
			synctest.Test(t, func(t *testing.T) {
				var world *coretest.World
				api, first := ask{t: t, route: route.id, query: route.query, media: route.media, kind: dialect, change: func(_ *front, w *coretest.World) { world = w }}.request(
					func(_ context.Context, call *core.Call) (core.Reply, error) {
						if call.RawBody != nil {
							if _, err := io.ReadAll(call.RawBody); err != nil {
								return core.Reply{}, err
							}
						}
						return core.Reply{}, core.NotImplemented()
					})
				rest := make(chan struct{})
				send := func(user string, size int) (*slowBody, chan *httptest.ResponseRecorder) {
					world.Key.User.ID = user
					text := strings.Repeat("a", size)
					body := &slowBody{first: strings.NewReader(route.head + text), last: strings.NewReader(route.tail), rest: rest}
					r := first.Clone(t.Context())
					r.Body, r.ContentLength = io.NopCloser(body), int64(len(route.head)+size+len(route.tail))
					done := make(chan *httptest.ResponseRecorder, 1)
					go func() {
						res := coretest.NewRecorder()
						api.ServeHTTP(res, r)
						done <- res.ResponseRecorder
					}()
					synctest.Wait()
					return body, done
				}
				held := func(b *slowBody) bool { return b.read.Load() > free }
				refused := func(name string, start time.Time, body *slowBody, done chan *httptest.ResponseRecorder) {
					t.Helper()
					if held(body) {
						t.Errorf("%s has %d bytes in memory", name, body.read.Load())
					}
					res := <-done
					code, _, halvo := errorOf(t, res)
					if res.Code != http.StatusTooManyRequests || code != "ThrottleRequestsException" || halvo != "rate_limited" || res.Header().Get("Retry-After") == "" || time.Since(start) != 5*time.Second || held(body) {
						t.Errorf("%s: %d %s after %s, %d bytes read", name, res.Code, res.Body, time.Since(start), body.read.Load())
					}
				}
				var running []chan *httptest.ResponseRecorder
				fill := func(user string) {
					for range 4 {
						body, done := send(user, large)
						if !held(body) {
							t.Fatalf("%s waits with a free place", user)
						}
						running = append(running, done)
					}
				}
				fill("usr_0")
				start := time.Now()
				body, done := send("usr_0", large)
				refused("the fifth of a user", start, body, done)
				for i := 1; i < 8; i++ { // all the others still have theirs
					fill(fmt.Sprintf("usr_%d", i))
				}
				for range 4 { // who gets none keeps none of its own
					start = time.Now()
					body, done = send("usr_8", large)
					refused("the first of a ninth user", start, body, done)
				}

				_, small := send("usr_0", free-100)
				waiting, late := send("usr_8", large)
				close(rest)
				synctest.Wait()
				if !held(waiting) {
					t.Error("a place that is free again was not taken")
				}
				for i, done := range append(running, small, late) {
					if res := <-done; res.Code != http.StatusNotImplemented {
						t.Errorf("%d: %d %s", i, res.Code, res.Body)
					}
				}
			})
		}
	}
}

// Two large bodies of a user wait for a place, and the next one is refused at
// once with the same answer.
//
// Task: TASK-0751 AC-02 (S-07, S-09)
func TestAttackFewLargeBodiesWait(t *testing.T) {
	t.Parallel()
	for _, dialect := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		synctest.Test(t, func(t *testing.T) {
			api, first := ask{t: t, route: "C36", media: jsonType, kind: dialect}.request(nil)
			rest := make(chan struct{})
			send := func() chan *httptest.ResponseRecorder {
				r := first.Clone(t.Context())
				r.Body = io.NopCloser(&slowBody{first: strings.NewReader(`{"root":"/","files":["` + strings.Repeat("a", 200<<10)), last: strings.NewReader(`"]}`), rest: rest})
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					res := coretest.NewRecorder()
					api.ServeHTTP(res, r)
					done <- res.ResponseRecorder
				}()
				synctest.Wait()
				return done
			}
			var sent []chan *httptest.ResponseRecorder
			for range 4 + 2 {
				sent = append(sent, send())
			}
			start := time.Now()
			res := <-send()
			if code, _, halvo := errorOf(t, res); res.Code != http.StatusTooManyRequests || code != "ThrottleRequestsException" || halvo != "rate_limited" || res.Header().Get("Retry-After") == "" || time.Since(start) != 0 {
				t.Errorf("the third that waits: %d %s after %s", res.Code, res.Body, time.Since(start))
			}
			close(rest)
			for i, done := range sent {
				if res := <-done; res.Code == http.StatusTooManyRequests {
					t.Errorf("%d: %d %s", i, res.Code, res.Body)
				}
			}
		})
	}
}

// Nothing of the body is read for a request that is refused anyway: without a
// permission, or in a state in which the server takes no request.
//
// Task: TASK-0531 AC-02 (S-01, S-07)
func TestAttackRefusedBeforeTheBody(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, change := range map[string]func(w *coretest.World){
		"no permission": func(w *coretest.World) { w.Hold(auth.KeyAccount, permissions.ServerFilesRead) },
		"suspended":     func(w *coretest.World) { w.Server.SuspendedAt = &now },
		"installing":    func(w *coretest.World) { w.Server.InstallState = servers.InstallRunning },
	} {
		for _, route := range []string{"C33", "C36"} {
			body := &slowBody{first: strings.NewReader("{}"), last: strings.NewReader("")}
			res := ask{t: t, route: route, query: "file=/a", media: jsonType, body: body, change: func(_ *front, w *coretest.World) { change(w) }}.answer(nil)
			if res.Code == http.StatusNotImplemented || res.Code < 400 || body.read.Load() > 0 {
				t.Errorf("%s, %s: %d after %d bytes", name, route, res.Code, body.read.Load())
			}
		}
	}
}
