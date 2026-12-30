package core_test

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
)

// slowClient reads an answer with rate bytes in a second, or not at all, and
// is gone at the deadline of the panel.
type slowClient struct {
	*httptest.ResponseRecorder
	rate    int
	mu      sync.Mutex
	last    time.Time
	started atomic.Bool
}

func (s *slowClient) SetReadDeadline(time.Time) error { return nil }

func (s *slowClient) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = t
	return nil
}

func (s *slowClient) Write(p []byte) (int, error) {
	s.started.Store(true)
	s.mu.Lock()
	left := time.Until(s.last)
	s.mu.Unlock()
	if s.rate > 0 {
		if needs := time.Duration(len(p)) * time.Second / time.Duration(s.rate); needs <= left {
			<-time.After(needs)
			return s.ResponseRecorder.Write(p)
		}
	}
	<-time.After(left)
	return 0, os.ErrDeadlineExceeded
}

// served is what became of a request.
type served struct {
	*slowClient
	cut   bool
	after time.Duration
}

// crowd sends requests of many users to one API.
type crowd struct {
	t     *testing.T
	api   http.Handler
	first *http.Request
	world *coretest.World
	calls atomic.Int32 // of the handler
}

func newCrowd(t *testing.T, route string, handler core.HandlerFunc) *crowd {
	t.Helper()
	c := &crowd{t: t}
	kind, query := compat.Pterodactyl, ""
	switch route {
	case "A49": // only there
		kind = compat.Pelican
	case "C24":
		query = "include=password"
	case "C29":
		query = "file=a"
	}
	c.api, c.first = ask{t: t, route: route, kind: kind, query: query, change: func(_ *front, w *coretest.World) { c.world = w }}.request(
		func(ctx context.Context, call *core.Call) (core.Reply, error) {
			c.calls.Add(1)
			return handler(ctx, call)
		})
	return c
}

// send sends a request of user and returns when it waits for something.
func (c *crowd) send(user string, rate int) (*slowClient, <-chan served) {
	c.t.Helper()
	c.world.Key.User.ID = user
	client := &slowClient{ResponseRecorder: httptest.NewRecorder(), rate: rate, last: time.Now().Add(30 * time.Second)}
	done := make(chan served, 1)
	go func() {
		start := time.Now()
		cut := abortedBy(func() { c.api.ServeHTTP(client, c.first.Clone(c.t.Context())) })
		done <- served{client, cut, time.Since(start)}
	}()
	synctest.Wait()
	return client, done
}

// refused checks the answer to a request that got no place.
func (c *crowd) refused(what string, got served) {
	c.t.Helper()
	code, _, halvo := errorOf(c.t, got.ResponseRecorder)
	if got.Code != http.StatusTooManyRequests || code != "ThrottleRequestsException" || halvo != "rate_limited" || got.Header().Get("Retry-After") == "" || got.after.Round(100*time.Millisecond) != 5*time.Second {
		c.t.Errorf("%s: %d %.200s after %s", what, got.Code, got.Body, got.after)
	}
}

const (
	largeAnswer = 512 << 10
	inPace      = 256 << 10 // bytes in a second that are enough for largeAnswer
)

func backup(size int) compat.BackupItem {
	return compat.BackupItem{Attributes: compat.Backup{IgnoredFiles: []string{strings.Repeat("a", size)}}}
}

// largeAnswers are the ways in which a read has a large answer in memory.
var largeAnswers = map[string]struct {
	route string
	reply func(call *core.Call, size int) (core.Reply, error)
}{
	"one resource": {"C62", func(_ *core.Call, size int) (core.Reply, error) { return core.Reply{Body: backup(size)}, nil }},
	"one that is counted while it loads": {"C62", func(call *core.Call, size int) (core.Reply, error) {
		return core.Reply{Body: backup(size)}, call.Count(size)
	}},
	"a list without pages": {"C41", func(_ *core.Call, size int) (core.Reply, error) {
		return core.Reply{List: &core.List{Each: func(write func(any) error) error {
			return write(compat.ScheduleItem{Attributes: compat.Schedule{Name: strings.Repeat("a", size)}})
		}}}, nil
	}},
	"a file of the panel": {"A49", func(_ *core.Call, size int) (core.Reply, error) {
		return core.Reply{Raw: &core.Raw{MediaType: "application/json", Length: int64(size), Body: bytes.NewReader(bytes.Repeat([]byte("a"), size))}}, nil
	}},
}

// A large answer that nobody reads has a place: two of a user with all keys,
// and 16 of the panel. The others are told to come back. It has the place only
// for the time in which a client reads such an answer, not until the deadline
// of the request, and a small answer needs none.
//
// Task: TASK-0733 AC-01 (S-07, S-09)
func TestAttackLargeAnswersHavePlaces(t *testing.T) {
	t.Parallel()
	for name, tc := range largeAnswers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				size := largeAnswer
				c := newCrowd(t, tc.route, func(_ context.Context, call *core.Call) (core.Reply, error) { return tc.reply(call, size) })
				var stalled []<-chan served
				fill := func(user string) {
					t.Helper()
					for range 2 {
						client, done := c.send(user, 0)
						if !client.started.Load() {
							t.Fatalf("%s waits with a free place", user)
						}
						stalled = append(stalled, done)
					}
				}
				fill("usr_0")
				client, third := c.send("usr_0", inPace)
				if client.started.Load() {
					t.Error("a third answer of one user is in memory")
				}
				for i := 1; i < 8; i++ { // all the others still have theirs
					fill("usr_" + strconv.Itoa(i))
				}
				_, ninth := c.send("usr_8", inPace)
				size = 32 << 10
				client, small := c.send("usr_0", 0)
				if !client.started.Load() {
					t.Error("a small answer needs a place")
				}
				size = largeAnswer
				c.refused("the third of a user", <-third)
				c.refused("the first of a ninth user", <-ninth)
				for _, done := range stalled {
					if got := <-done; !got.cut || got.after < 5*time.Second || got.after > 6*time.Second {
						t.Errorf("an answer that nobody reads: cut %v after %s", got.cut, got.after)
					}
				}
				_, after := c.send("usr_0", inPace)
				if got := <-after; got.cut || got.Code != http.StatusOK || got.Body.Len() < largeAnswer {
					t.Errorf("after them: %d with %d bytes, cut %v", got.Code, got.Body.Len(), got.cut)
				}
				<-small
			})
		})
	}
}

// A read that waits for a place has nothing in memory: it starts again when
// there is one. Its answer is whole, and so is every answer to a client that
// keeps the pace.
//
// Task: TASK-0733 AC-01 (S-07)
func TestLargeAnswersInTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range largeAnswers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newCrowd(t, tc.route, func(_ context.Context, call *core.Call) (core.Reply, error) { return tc.reply(call, largeAnswer) })
				_, one := c.send("usr_0", inPace)
				_, two := c.send("usr_0", inPace)
				_, three := c.send("usr_0", inPace)
				if n := c.calls.Load(); n != 3 {
					t.Errorf("%d calls", n)
				}
				first, second, third := <-one, <-two, <-three
				if n := c.calls.Load(); n != 4 {
					t.Errorf("%d calls, want one again", n)
				}
				if first.Code != http.StatusOK || first.Body.Len() < largeAnswer || third.after <= first.after || third.after > 5*time.Second {
					t.Errorf("%d with %d bytes after %s, and the third after %s", first.Code, first.Body.Len(), first.after, third.after)
				}
				for _, got := range []served{first, second, third} {
					if got.cut || !bytes.Equal(got.Body.Bytes(), first.Body.Bytes()) || got.Header().Get("Cache-Control") != "no-store" {
						t.Errorf("cut %v, %d bytes, %v", got.cut, got.Body.Len(), got.Header())
					}
				}
			})
		})
	}
}

// A client may take one second for every MiB and five on top, so also the
// largest answer has a time in which it can be read. A slower one is cut then.
//
// Task: TASK-0733 AC-01 (S-07)
func TestPaceOfALargeAnswer(t *testing.T) {
	t.Parallel()
	const size = 8 << 20
	for rate, ends := range map[int]time.Duration{size / 12: 12 * time.Second, size / 14: 13 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			c := newCrowd(t, "C62", func(context.Context, *core.Call) (core.Reply, error) { return core.Reply{Body: backup(size)}, nil })
			_, done := c.send("usr_0", rate)
			if got := <-done; got.cut != (rate == size/14) || got.after.Round(time.Second) != ends {
				t.Errorf("%d bytes in a second: cut %v after %s, want %s", rate, got.cut, got.after, ends)
			}
		})
	}
}

// A read without a place is stopped before its answer is built: by Count while
// the handler loads, and else before it is encoded. The second is seen by an
// answer that cannot be encoded.
//
// Task: TASK-0733 AC-01 (S-07)
func TestAttackNoAnswerIsBuiltWithoutAPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var loaded atomic.Int32
		c := newCrowd(t, "C62", func(_ context.Context, call *core.Call) (core.Reply, error) {
			if err := call.Count(largeAnswer); err != nil {
				return core.Reply{}, err
			}
			loaded.Add(1)
			return core.Reply{Body: backup(largeAnswer)}, nil
		})
		_, one := c.send("usr_0", 0)
		_, two := c.send("usr_0", 0)
		_, third := c.send("usr_0", inPace)
		c.refused("a read that counts", <-third)
		<-one
		<-two
		if n := loaded.Load(); n != 2 {
			t.Errorf("%d reads went on after Count, want 2", n)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		broken := false
		c := newCrowd(t, "C10", func(context.Context, *core.Call) (core.Reply, error) {
			entry := compat.ActivityLog{Description: new(strings.Repeat("a", largeAnswer))}
			if broken {
				entry.Properties = map[string]any{"x": func() {}}
			}
			return core.Reply{Body: compat.ActivityLogPage{Data: []compat.ActivityLogItem{{Attributes: entry}}}}, nil
		})
		_, one := c.send("usr_0", 0)
		_, two := c.send("usr_0", 0)
		broken = true
		_, third := c.send("usr_0", inPace)
		c.refused("a read that would fail", <-third)
		<-one
		<-two
	})
}

// A write whose answer can be large without a large body is refused before it
// changes anything. Any other write was carried out when its answer turns out
// large, so it is answered also without a place.
//
// Task: TASK-0733 AC-01 (S-07)
func TestAttackLargeAnswersToWrites(t *testing.T) {
	t.Parallel()
	for route, refused := range map[string]bool{"C44": true, "C64": true, "C65": true, "C47": false, "C48": false, "C61": false} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newCrowd(t, route, func(_ context.Context, call *core.Call) (core.Reply, error) {
					text := strings.Repeat("a", largeAnswer)
					switch call.Route.Response.(type) {
					case compat.ScheduleItem:
						return core.Reply{Body: compat.ScheduleItem{Attributes: compat.Schedule{Name: text}}}, nil
					case compat.ScheduleTaskItem:
						return core.Reply{Body: compat.ScheduleTaskItem{Attributes: compat.ScheduleTask{Payload: text}}}, nil
					}
					return core.Reply{Body: backup(largeAnswer)}, nil
				})
				_, one := c.send("usr_0", 0)
				_, two := c.send("usr_0", 0)
				_, three := c.send("usr_0", inPace)
				got := <-three
				switch {
				case refused:
					if c.refused(route, got); c.calls.Load() != 2 {
						t.Errorf("%d calls, want 2: the third changed something", c.calls.Load())
					}
				case got.cut || got.Code != http.StatusOK || got.Body.Len() < largeAnswer || c.calls.Load() != 3:
					t.Errorf("%d with %d bytes, cut %v, %d calls", got.Code, got.Body.Len(), got.cut, c.calls.Load())
				}
				for _, done := range []<-chan served{one, two} {
					if got := <-done; !got.cut {
						t.Error("an answer that nobody reads is whole")
					}
				}
			})
		})
	}
}

// The answer with a password leaves an event. There is one for every answer and
// none for a request that is refused, however large the answers are and however
// often a read has to start again: it has its place before.
//
// Task: TASK-0733 AC-01, TASK-0740 AC-01 (S-07)
func TestAttackOneEventForOneAnswer(t *testing.T) {
	t.Parallel()
	for name, counts := range map[string]bool{"a large answer": false, "one that is counted before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var events atomic.Int32
				size, pause := largeAnswer, 3*time.Second // until the others have their answers
				c := newCrowd(t, "C24", func(ctx context.Context, call *core.Call) (core.Reply, error) {
					var refused error
					if counts {
						if refused = call.Count(size); refused != nil {
							<-time.After(pause)
						}
					}
					password, err := core.Relate(ctx, call.Query.Include, "password", func(context.Context, core.Includes) (compat.DatabasePasswordItem, error) {
						events.Add(1)
						return compat.DatabasePasswordItem{Attributes: compat.DatabasePassword{Password: compat.NewSecret(strings.Repeat("a", size))}}, nil
					})
					database := compat.ClientDatabase{Relationships: &compat.ClientDatabaseRelationships{Password: password}}
					return core.Reply{Body: compat.ClientDatabaseList{Data: []compat.ClientDatabaseItem{{Attributes: database}}}}, cmp.Or(refused, err)
				})
				send := func(rates ...int) (out []<-chan served) {
					for _, rate := range rates {
						_, done := c.send("usr_0", rate)
						out = append(out, done)
					}
					return out
				}
				for i, done := range send(inPace, inPace, inPace) {
					if got := <-done; got.cut || got.Code != http.StatusOK || got.Body.Len() < size {
						t.Errorf("answer %d: %d with %d bytes, cut %v", i+1, got.Code, got.Body.Len(), got.cut)
					}
				}
				if n, calls := events.Swap(0), c.calls.Swap(0); n != 3 || calls != 4 {
					t.Errorf("%d events for three answers in %d calls, want 4", n, calls)
				}
				pause = 0
				unread := send(0, 0, inPace)
				if c.refused("without a place", <-unread[2]); events.Swap(0) != 2 {
					t.Error("not two events for two answers and a refusal")
				}
				<-unread[0]
				<-unread[1]
				size = 32 << 10
				for _, done := range send(0, 0, 0) { // each has its place only until it goes out
					defer func() { <-done }()
				}
				if n := events.Load(); n != 3 {
					t.Errorf("%d of three small answers that nobody reads", n)
				}
			})
		})
	}
}

// The content of a file has a slot at its node. It is passed on in small
// pieces, so a slow client may take as long as the request may.
//
// Task: TASK-0733 AC-01 (S-07)
func TestPassedOnBodiesNeedNoPlace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newCrowd(t, "C29", func(context.Context, *core.Call) (core.Reply, error) {
			return core.Reply{Raw: &core.Raw{MediaType: "text/plain", Length: largeAnswer, Body: &closer{Reader: io.LimitReader(endless{}, largeAnswer)}}}, nil
		})
		var all []<-chan served
		for range 3 {
			_, done := c.send("usr_0", largeAnswer/30)
			all = append(all, done)
		}
		for _, done := range all {
			if got := <-done; got.cut || got.Code != http.StatusOK || got.Body.Len() != largeAnswer {
				t.Errorf("%d with %d bytes after %s, cut %v", got.Code, got.Body.Len(), got.after, got.cut)
			}
		}
	})
}

// endless is a file without an end.
type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

// An archive takes minutes. The body that asked for it gives its place back as
// soon as it is decoded.
//
// Task: TASK-0733 AC-01 (S-07)
func TestAttackArchivesKeepNoPlaceForABody(t *testing.T) {
	t.Parallel()
	for route, body := range map[string]string{"C34": `{"root":"/","files":["a"],"x":"`, "C35": `{"root":"/","file":"a","x":"`} {
		synctest.Test(t, func(t *testing.T) {
			running := make(chan struct{})
			c := newCrowd(t, route, func(ctx context.Context, _ *core.Call) (core.Reply, error) {
				select {
				case <-running:
				case <-ctx.Done():
				}
				return core.Reply{}, core.NotImplemented()
			})
			c.first.Header.Set("Content-Type", jsonType)
			var all []<-chan served
			for n := range int32(6) { // more than the places of a user
				text := body + strings.Repeat("a", 100<<10) + `"}`
				c.first.Body = io.NopCloser(strings.NewReader(text))
				c.first.ContentLength = int64(len(text))
				_, done := c.send("usr_0", inPace)
				if all = append(all, done); c.calls.Load() != n+1 {
					t.Errorf("%s: the body of request %d waits for an archive", route, n+1)
				}
			}
			close(running)
			for _, done := range all {
				<-done
			}
		})
	}
}
