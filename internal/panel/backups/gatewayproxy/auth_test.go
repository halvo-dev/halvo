package gatewayproxy

import (
	"bufio"
	"crypto/sha256"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/halvo/halvo/internal/shared/ids"
)

type unreadBody struct{ reads int }

func (b *unreadBody) Read([]byte) (int, error) { b.reads++; return 0, io.ErrUnexpectedEOF }
func (*unreadBody) Close() error               { return nil }

func TestAuthenticationPrecedesReservationAndRefusalJournal(t *testing.T) {
	p, id := newTestProxy(t, 1, 100, 100, nil)
	for _, test := range []struct {
		name, user, password string
		status               int
	}{
		{"unauthenticated", "", "", 401},
		{"wrong-password", id, "wrong", 401},
		{"wrong-repository", ids.New(ids.BackupRepository), "fixture", 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := &unreadBody{}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/config", body)
			r.ContentLength = 100
			if test.user != "" {
				r.SetBasicAuth(test.user, test.password)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != test.status || body.reads != 0 {
				t.Fatalf("authentication consumed/forwarded body: status=%d reads=%d", w.Code, body.reads)
			}
			if u := p.Usage()[id]; u != (Usage{}) {
				t.Fatalf("authentication touched budgets: %+v", u)
			}
			j, err := ReadRefusals(p.cfg.StateFile)
			if err != nil || len(j.Events) != 0 || j.Through != 0 {
				t.Fatal("authentication fabricated D107 evidence")
			}
		})
	}
	// Correct authentication alone permits a storage-limit refusal.
	if status := upload(p, id, 2); status != 507 {
		t.Fatal(status)
	}
}

func TestUnauthenticatedTrickleGetsResponseWithoutSendingBody(t *testing.T) {
	p, id := newTestProxy(t, 1, 100, 100, nil)
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// Send no body at all. A handler/server body drain would block here.
	if _, err := io.WriteString(conn, "POST /"+id+"/config HTTP/1.1\r\nHost: gateway\r\nContent-Length: 100\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("authentication waited on a trickling body: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 401 || p.Usage()[id] != (Usage{}) {
		t.Fatal("unauthenticated trickle reserved budget")
	}
	j, err := ReadRefusals(p.cfg.StateFile)
	if err != nil || len(j.Events) != 0 {
		t.Fatal("unauthenticated trickle fabricated refusal evidence")
	}
}

func TestAuthenticationCacheIsBoundedAndChecksPasswordDigest(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	c := &credentials{authCache: &authCache{}, hashes: map[string]string{}, verifying: make(chan struct{}, 4), compare: bcrypt.CompareHashAndPassword}
	for range 129 {
		user := ids.New(ids.BackupRepository)
		c.hashes[user] = string(hash)
	}
	c.retain(c.hashes)
	for user := range c.hashes {
		valid, err := c.verify(t.Context(), user, "fixture")
		invalid, invalidErr := c.verify(t.Context(), user, "wrong")
		if !valid || err != nil || invalid || invalidErr != nil {
			t.Fatal("cache did not check the password")
		}
	}
	if len(c.cache) != len(c.hashes) || c.capacity != len(c.hashes) {
		t.Fatalf("cache bound: %d", len(c.cache))
	}
}

// AC: SPEC-0006 AC-55
func TestCredentialRotationInvalidatesProxyAuthentication(t *testing.T) {
	p, id := newTestProxy(t, 100, 100, 100, nil)
	if got := upload(p, id, 1); got != 200 {
		t.Fatal(got)
	}
	// Rotate the same htpasswd file consumed by the upstream.
	writeTestCredentials(t, p.cfg.BudgetsFile, map[string]string{id: "rotated"})
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := upload(p, id, 1); got != 401 {
		t.Fatalf("cached old credential survived reload: %d", got)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+id+"/config", strings.NewReader("x"))
	r.SetBasicAuth(id, "rotated")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("rotated credential rejected: %d", w.Code)
	}
}

func TestConcurrentFirstAuthenticationSaturationReturnsRetryable503(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, id := newTestProxy(t, 100, 100, 100, nil)
		// Four bcrypt checks are already running; eight more arrive together.
		for range 4 {
			p.credentials.verifying <- struct{}{}
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+id+"/config", nil)
				r.SetBasicAuth(id, "fixture")
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != 503 || w.Header().Get("Retry-After") == "" {
					t.Errorf("correct credential treated as invalid: status=%d retry=%q", w.Code, w.Header().Get("Retry-After"))
				}
			})
		}
		wg.Wait()
	})
}

func TestQueuedConcurrentFirstAuthenticationsSucceedWhenWorkCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, id := newTestProxy(t, 100, 100, 100, nil)
		entered, release := make(chan struct{}, 4), make(chan struct{})
		p.credentials.compare = func(_, _ []byte) error { entered <- struct{}{}; <-release; return nil }
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+id+"/config", nil)
				r.SetBasicAuth(id, "fixture")
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != 200 {
					t.Errorf("queued correct credential: %d", w.Code)
				}
			})
		}
		for range 4 {
			<-entered
		}
		synctest.Wait()
		close(release)
		wg.Wait()
	})
}

func TestUnknownUsernameUsesSameBcryptWorkBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := newTestProxy(t, 100, 100, 100, nil)
		for range 4 {
			p.credentials.verifying <- struct{}{}
		}
		unknown := ids.New(ids.BackupRepository)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+unknown+"/config", nil)
		r.SetBasicAuth(unknown, "fixture")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 503 {
			t.Fatalf("unknown username skipped bounded dummy work: %d", w.Code)
		}
	})
}

func TestUnknownUsernameComparedWithDummyHashAndNeverCached(t *testing.T) {
	p, _ := newTestProxy(t, 100, 100, 100, nil)
	calls := 0
	p.credentials.compare = func(hash, _ []byte) error {
		calls++
		if string(hash) != dummyHash {
			t.Error("unknown username did not use dummy hash")
		}
		return nil // even the dummy password must not authenticate a username.
	}
	valid, err := p.credentials.verify(t.Context(), ids.New(ids.BackupRepository), "fixture")
	if err != nil || valid || calls != 1 || len(p.credentials.cache) != 0 {
		t.Fatal("unknown-user dummy comparison was skipped, accepted or cached")
	}
	if cost, err := bcrypt.Cost([]byte(dummyHash)); err != nil || cost != bcrypt.DefaultCost {
		t.Fatal("dummy hash cost differs from issued credentials")
	}
}

func TestAuthenticationLRUEvictsLeastRecentAndRejectsRevokedRefills(t *testing.T) {
	c := &authCache{}
	c.retain(map[string]string{"a": "hash-a", "b": "hash-b", "c": "hash-c"})
	c.capacity = 2 // Exercise eviction independently of credential-count sizing.
	digest := sha256.Sum256([]byte("fixture"))
	a, b, d := authKey{"a", "hash-a"}, authKey{"b", "hash-b"}, authKey{"c", "hash-c"}
	c.put(a, digest)
	c.put(b, digest)
	if !c.get(a, digest) {
		t.Fatal("cache miss")
	}
	c.put(d, digest)
	if c.get(b, digest) || !c.get(a, digest) || !c.get(d, digest) {
		t.Fatal("cache did not evict least recently used entry")
	}
	c.retain(map[string]string{"a": "hash-a", "c": "rotated"})
	c.put(d, digest) // an old bcrypt completion races the reload.
	if c.get(d, digest) || len(c.cache) != 1 {
		t.Fatal("revoked completion refilled cache")
	}
}

func TestReloadKeepsCachedAuthenticationDuringUpload(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p, id := newTestProxy(t, 100, 100, 100, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			close(started)
			<-release
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}))
	var wg sync.WaitGroup
	wg.Go(func() { upload(p, id, 1) })
	<-started
	t.Cleanup(func() { close(release); wg.Wait() })
	if err := p.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(p.credentials.cache) != 1 {
		t.Fatal("unchanged credential cache was discarded during upload")
	}
	for range 4 {
		p.credentials.verifying <- struct{}{}
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+id+"/config", nil)
	r.SetBasicAuth(id, "fixture")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("cached authentication waited for bcrypt after reload: %d", w.Code)
	}
}
