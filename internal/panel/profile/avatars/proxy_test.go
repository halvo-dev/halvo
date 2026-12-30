package avatars

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/panel/profile/avatars/store"
	"github.com/halvo/halvo/internal/shared/safehttp/safehttptest"
)

const (
	service = "https://gravatar.com"
	marker  = "HASH-OF-A-USER"
)

// fetchWorld is a proxy whose services answer from h, without a database.
type fetchWorld struct {
	*testing.T
	hosts *safehttptest.Hosts
	clock *clock.Manual
	logs  *bytes.Buffer
	proxy *proxy
}

func newFetchWorld(t *testing.T, h http.HandlerFunc) *fetchWorld {
	t.Helper()
	w := &fetchWorld{T: t, clock: clock.NewManual(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)), logs: &bytes.Buffer{}}
	w.hosts = safehttptest.New(t, map[string]http.Handler{"gravatar.com": h, "ui-avatars.com": h, "elsewhere.example": h})
	logger := slog.New(slog.NewTextHandler(w.logs, nil))
	icons, err := icon.New(icon.Config{Pool: struct{ db.DBTX }{}, Clock: w.clock, Logger: logger, Public: w.hosts.Config(), Uploads: upload.NewReader(),
		OwnAddresses: func(context.Context) ([]netip.Addr, error) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if w.proxy, err = newProxy(Config{Clock: w.clock, Logger: logger, Icons: icons, Public: w.hosts.Config()}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.proxy.client.CloseIdleConnections)
	return w
}

// fetched gets path and returns the number of requests it took and whether
// there was a picture.
func (w *fetchWorld) fetched(path string) (requests int, picture bool) {
	w.Helper()
	before := len(w.hosts.Requests())
	i, err := w.proxy.get(w.Context(), Gravatar, service+path)
	if err != nil && !errors.Is(err, ErrNotFound) {
		w.Fatalf("%s: %v", path, err)
	}
	if picture = err == nil; picture && !bytes.HasPrefix(i.PNG, []byte("\x89PNG\r\n\x1a\n")) {
		w.Errorf("%s: not a PNG", path)
	}
	return len(w.hosts.Requests()) - before, picture
}

func (w *fetchWorld) want(what, path string, requests int, picture bool) {
	w.Helper()
	if n, ok := w.fetched(path); n != requests || ok != picture {
		w.Errorf("%s: %d requests and a picture %v, want %d and %v", what, n, ok, requests, picture)
	}
}

// answers serves a picture, or what the path asks for.
func answers(t *testing.T) http.HandlerFunc {
	jpeg := icontest.JPEG(t, icontest.Solid(256, 256, icontest.Red))
	return func(w http.ResponseWriter, r *http.Request) {
		var n int
		switch path, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); path {
		case "missing":
			http.NotFound(w, r)
		case "broken":
			http.Error(w, "broken", http.StatusBadGateway)
		case "limited":
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "big":
			_, _ = w.Write(append(bytes.Clone(jpeg), make([]byte, MaxFetchBytes)...))
		case "svg":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		case "bomb":
			_, _ = w.Write(icontest.Bomb(4096, 4096))
		case "slow":
			<-r.Context().Done()
		case "redirect":
			_, _ = fmt.Sscanf(r.URL.Path, "/redirect/%d/", &n)
			to := "/picture/" + marker
			if n > 1 {
				to = fmt.Sprintf("/redirect/%d/%s", n-1, marker)
			}
			w.Header().Set("Location", to)
			w.WriteHeader(http.StatusFound)
		case "to":
			w.Header().Set("Location", r.URL.Query().Get("u"))
			w.WriteHeader(http.StatusFound)
		default:
			_, _ = w.Write(jpeg)
		}
	}
}

// A picture is kept for a day, a 404 and an unusable picture for an hour and a
// failure for a minute; meanwhile nobody is asked again.
//
// Task: TASK-0548 AC-03
func TestProxyKeepsAnswers(t *testing.T) {
	w := newFetchWorld(t, answers(t))
	for path, c := range map[string]struct {
		picture bool
		kept    time.Duration
	}{
		"/picture/" + marker: {true, 24 * time.Hour},
		"/missing/" + marker: {false, time.Hour},
		"/svg/" + marker:     {false, time.Hour},
		"/bomb/" + marker:    {false, time.Hour},
		"/broken/" + marker:  {false, time.Minute},
		"/limited/" + marker: {false, time.Minute},
	} {
		w.want("first", path, 1, c.picture)
		w.clock.Advance(c.kept - time.Second)
		w.want("before it expires", path, 0, c.picture)
		w.clock.Advance(time.Second)
		w.want("after it expired", path, 1, c.picture)
	}
}

// What a service sends is bounded, decoded and never passed on as it is, and
// the log says why a picture is missing without saying whose it is.
//
// Task: TASK-0548 AC-02 AC-03
func TestAttackProxyAnswers(t *testing.T) {
	w := newFetchWorld(t, answers(t))
	for path, reason := range map[string]string{
		"/svg/" + marker:     "unusable picture",
		"/bomb/" + marker:    "unusable picture",
		"/big/" + marker:     "body unreadable or too large",
		"/broken/" + marker:  "status 502",
		"/missing/" + marker: "",
	} {
		w.logs.Reset()
		w.want("refused", path, 1, false)
		if line := w.logs.String(); (reason == "") != (line == "") || !strings.Contains(line, reason) {
			t.Errorf("%s: the log says %q, want %q", path, line, reason)
		}
	}
	w.logs.Reset()
	w.proxy.timeout = 50 * time.Millisecond
	w.want("no answer in time", "/slow/"+marker, 1, false)
	w.proxy.wait = 10 * time.Millisecond
	for range maxFetches {
		w.proxy.slots <- struct{}{}
	}
	w.want("no free connection", "/picture/"+marker, 0, false)
	if line := w.logs.String(); !strings.Contains(line, "reason=timeout") || !strings.Contains(line, "too many fetches at once") || strings.Contains(line, marker) {
		t.Errorf("the log says %q", line)
	}
}

// The panel's own overload is not taken for an answer of the service: the next
// look asks again at once. Neither the connections nor the decoders of the panel
// are the service's fault.
//
// Task: TASK-0548 AC-03
func TestProxyForgetsItsOwnOverload(t *testing.T) {
	w := newFetchWorld(t, answers(t))
	w.proxy.wait = 10 * time.Millisecond
	for range maxFetches {
		w.proxy.slots <- struct{}{}
	}
	w.want("no free connection", "/picture/"+marker, 0, false)
	for range maxFetches {
		<-w.proxy.slots
	}
	w.want("a connection is free again", "/picture/"+marker, 1, true)

	decode := w.proxy.decode
	w.proxy.decode = func(context.Context, []byte) (icon.Icon, error) { return icon.Icon{}, problem.RateLimited(time.Second) }
	w.want("no free decoder", "/picture/other", 1, false)
	w.proxy.decode = decode
	w.want("a decoder is free again", "/picture/other", 1, true)
}

// The time of a fetch starts with its connection. A long list of users would
// otherwise lose the pictures at its end.
//
// Task: TASK-0548 AC-03
func TestProxyWaitsForItsTurn(t *testing.T) {
	p := newFetchWorld(t, http.NotFound).proxy
	synctest.Test(t, func(t *testing.T) {
		p.slots = make(chan struct{}, maxFetches)
		for range maxFetches {
			p.slots <- struct{}{}
		}
		// Not https, so it is refused without a connection once it is its turn.
		const refused = "http://gravatar.com/picture"
		start := time.Now()
		time.AfterFunc(WaitTimeout-time.Second, func() { <-p.slots })
		if _, _, reason := p.body(t.Context(), refused); reason != "connection" || time.Since(start) != WaitTimeout-time.Second {
			t.Errorf("a connection just in time: %q after %s", reason, time.Since(start))
		}
		p.slots <- struct{}{}
		start = time.Now()
		if _, _, reason := p.body(t.Context(), refused); reason != tooMany || time.Since(start) != WaitTimeout {
			t.Errorf("no connection: %q after %s", reason, time.Since(start))
		}
	})
}

// Two redirects on the same host are followed. No other host is ever asked: the
// address stands for a user.
//
// Task: TASK-0548 AC-03
func TestAttackProxyRedirects(t *testing.T) {
	w := newFetchWorld(t, answers(t))
	w.want("two redirects", "/redirect/2/"+marker, 3, true)
	w.want("three redirects", "/redirect/3/"+marker, 3, false)
	for name, to := range map[string]string{
		"another host":  "https://elsewhere.example/picture/" + marker,
		"plain http":    "http://gravatar.com/picture/" + marker,
		"another port":  "https://gravatar.com:8443/picture/" + marker,
		"user info":     "https://user@gravatar.com/picture/" + marker,
		"a local one":   "https://127.0.0.1/picture/" + marker,
		"no address":    "",
		"scheme change": "//elsewhere.example/picture/" + marker,
	} {
		w.want(name, "/to/"+marker+"?u="+to, 1, false)
	}
	for _, u := range w.hosts.Requests() {
		if !strings.HasPrefix(u, service+"/") {
			t.Errorf("asked %s", u)
		}
	}
	if strings.Contains(w.logs.String(), marker) {
		t.Errorf("the log names the picture: %s", w.logs)
	}
}

// A service learns nothing but the address: no cookie, no referrer and nothing
// that names the panel.
//
// Task: TASK-0548 AC-03
func TestProxyRequest(t *testing.T) {
	var mu sync.Mutex
	var seen []*http.Request
	answer := answers(t)
	w := newFetchWorld(t, func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Clone(context.Background()))
		mu.Unlock()
		http.SetCookie(rw, &http.Cookie{Name: "c", Value: "1", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		answer(rw, r)
	})
	w.want("with a redirect", "/redirect/1/"+marker, 2, true)
	if len(seen) != 2 {
		t.Fatalf("%d requests", len(seen))
	}
	for _, r := range seen {
		if r.Method != http.MethodGet || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" || r.Header.Get("Authorization") != "" ||
			strings.Contains(strings.ToLower(r.UserAgent()), "halvo") {
			t.Errorf("%s %s with %v", r.Method, r.URL, r.Header)
		}
	}
}

// Many viewers of one picture cost one request, and one who leaves does not end
// it for the others.
//
// Task: TASK-0548 AC-03
func TestProxyAsksOnce(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	answer := answers(t)
	w := newFetchWorld(t, func(rw http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		answer(rw, r)
	})
	path := service + "/picture/" + marker
	left, leave := context.WithCancel(t.Context())
	gone := make(chan error, 1)
	go func() {
		_, err := w.proxy.get(left, Gravatar, path)
		gone <- err
	}()
	<-arrived
	leave()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Errorf("the viewer who left: %v", err)
	}
	results := make(chan error, 5)
	for range cap(results) {
		go func() {
			_, err := w.proxy.get(t.Context(), Gravatar, path)
			results <- err
		}()
	}
	close(release)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if n := len(w.hosts.Requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// The cache keeps neither more pictures nor more bytes than its bounds, and
// gives up the ones nobody looked at the longest.
//
// Task: TASK-0548 AC-03
func TestProxyCacheBounds(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	fill := func(t *testing.T, n, size int) *proxy {
		t.Helper()
		p := newFetchWorld(t, http.NotFound).proxy
		for i := range n {
			p.keep(&entry{raw: fmt.Sprint(i), picture: icon.Icon{PNG: make([]byte, size)}, expires: now.Add(time.Hour)})
			if _, ok := p.cached("0"); !ok {
				t.Fatalf("the picture in use was dropped by picture %d", i)
			}
		}
		if len(p.entries) != p.recent.Len() || len(p.entries) > CacheEntries || p.bytes > CacheBytes || p.bytes != len(p.entries)*size {
			t.Errorf("%d and %d entries with %d bytes", len(p.entries), p.recent.Len(), p.bytes)
		}
		if _, ok := p.cached("1"); ok {
			t.Error("the least recently used picture is still there")
		}
		return p
	}
	if p := fill(t, CacheEntries+10, 1); len(p.entries) != CacheEntries {
		t.Errorf("%d entries, want %d", len(p.entries), CacheEntries)
	}
	if p := fill(t, CacheBytes>>20+10, 1<<20); p.bytes != CacheBytes {
		t.Errorf("%d bytes, want %d", p.bytes, CacheBytes)
	}
	p := fill(t, 3+CacheEntries, 0)
	p.keep(&entry{raw: "0", picture: icon.Icon{PNG: make([]byte, 7)}, expires: now.Add(time.Hour)})
	if len(p.entries) != CacheEntries || p.bytes != 7 {
		t.Errorf("a new answer for a kept one: %d entries with %d bytes", len(p.entries), p.bytes)
	}
}

// UI Avatars gets the letters the web app shows (avatarInitials): at most two.
//
// Task: TASK-0548 AC-03
func TestInitials(t *testing.T) {
	for name, want := range map[string]string{
		"anna.berg": "AB", "admin": "AD", "x": "X", "anna.berg@example.com": "AB", "anna+minecraft@example.com": "AM", "_max_": "MA",
		"Öz Ünal": "ÖÜ", "𝒜nna": "𝒜N", "": "?", "@example.com": "?", "a-b-c-d": "AB",
	} {
		if got := initials(name); got != want {
			t.Errorf("%q → %q, want %q", name, got, want)
		}
	}
}

// The services learn a hash, or two letters and a color, whatever the account
// holds. Without a service there is no address to ask.
//
// Task: TASK-0548 AC-02 AC-03
func TestProviderURL(t *testing.T) {
	u := store.VisibleUsersRow{ID: "usr_1", Username: "anna.berg", Email: " Anna.Berg@Example.COM "}
	for provider, want := range map[string]string{
		Gravatar:  "https://gravatar.com/avatar/" + hexSHA256("anna.berg@example.com") + "?s=256&d=404",
		UIAvatars: "https://ui-avatars.com/api/?background=" + hexSHA256("usr_1")[:6] + "&color=ffffff&format=png&name=AB&size=256",
		Initials:  "", "": "", "other": "",
	} {
		if got := providerURL(provider, u); got != want {
			t.Errorf("%q: %s, want %s", provider, got, want)
		}
	}
}
