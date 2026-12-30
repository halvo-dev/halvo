package api

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// pullHarness serves pull sources: /file (Content-Length), /chunked (no
// Content-Length), /stall (headers, then silence until release), /big
// (a Content-Length over the maximum), /named (Content-Disposition).
type pullHarness struct {
	*filesHarness
	source  *httptest.Server
	release chan struct{}
	mu      sync.Mutex
	queries []string
}

func newPullHarness(t *testing.T, cfg fileops.PullConfig, options ...harnessOption) *pullHarness {
	t.Helper()
	p := &pullHarness{filesHarness: newFilesHarness(t, options...), release: make(chan struct{})}
	p.withActivity()
	p.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.queries = append(p.queries, r.URL.RawQuery)
		p.mu.Unlock()
		switch r.URL.Path {
		case "/dl/file.jar":
			w.Header().Set("Content-Length", "11")
			_, _ = w.Write([]byte("hello world"))
		case "/named":
			w.Header().Set("Content-Disposition", `attachment; filename="../../evil/Plugin.jar"`)
			_, _ = w.Write([]byte("named"))
		case "/chunked":
			f := w.(http.Flusher)
			for range 64 {
				_, _ = w.Write(make([]byte, 1024))
				f.Flush()
			}
		case "/stall":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			select {
			case <-p.release:
			case <-r.Context().Done():
			}
		case "/big":
			w.Header().Set("Content-Length", "1000000")
			_, _ = w.Write([]byte("x"))
		case "/redirect":
			http.Redirect(w, r, "/dl/file.jar", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		select {
		case <-p.release:
		default:
			close(p.release)
		}
		p.source.Close()
	})
	if cfg.Client == nil {
		cfg.Client = p.source.Client()
	}
	p.ops.Pull = cfg
	p.files.PullHTTP = func(context.Context) bool { return true }
	return p
}

func (p *pullHarness) pull(t *testing.T, body string) (response, []byte) {
	t.Helper()
	return p.do(http.MethodPost, "/pulls", writeToken(p.filesHarness), strings.NewReader(body))
}

func (p *pullHarness) wait(t *testing.T, id string) *store.FileOperation {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p.ops.Wait(ctx, id)
	op, err := p.ops.Get(context.Background(), p.serverID, id)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func (p *pullHarness) noTemp(t *testing.T) {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(p.dir, "recovery"))
	var names []string
	_ = filepath.WalkDir(p.data, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, path)
		}
		return nil
	})
	if len(entries) != 0 || len(names) != 0 {
		t.Fatalf("partial files left: recovery %v data %v", entries, names)
	}
}

func TestPullForegroundNameEventAndProgress(t *testing.T) {
	var progressMu sync.Mutex
	var progress []store.FileOperation
	p := newPullHarness(t, fileops.PullConfig{Progress: func(op *store.FileOperation) {
		progressMu.Lock()
		progress = append(progress, *op)
		progressMu.Unlock()
	}})
	if err := os.Mkdir(filepath.Join(p.data, "plugins"), 0o750); err != nil {
		t.Fatal(err)
	}
	res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/dl/file.jar?secret=1#frag","directory":"plugins","use_header_name":false,"foreground":true}`, p.source.URL))
	if res.StatusCode != http.StatusAccepted {
		t.Fatal(res.StatusCode, string(body))
	}
	op := decodeJSON[daemonapi.FileOperation](t, body)
	if op.Kind != "pull" || op.State != "succeeded" || op.Target == nil || *op.Target != "plugins/file.jar" || op.Progress.ProcessedBytes != 11 {
		t.Fatalf("operation %+v", op)
	}
	if got, _ := os.ReadFile(filepath.Join(p.data, "plugins", "file.jar")); string(got) != "hello world" {
		t.Fatalf("content %q", got)
	}
	// D64, S-13: host and path only, never the query or fragment.
	events := p.events(gen.ServerFilePull)
	if len(events) != 1 || events[0]["path"] != "/dl/file.jar" || events[0]["directory"] != "plugins" || events[0]["host"] != "127.0.0.1" {
		t.Fatalf("pull events %v", events)
	}
	for _, v := range events[0] {
		if s, ok := v.(string); ok && strings.Contains(s, "secret") {
			t.Fatal("query in the event")
		}
	}
	// The journal never holds the query either.
	stored, _ := p.ops.Get(context.Background(), p.serverID, op.Id)
	if strings.Contains(strings.Join(stored.Inputs, ""), "secret") {
		t.Fatal("query journaled", stored.Inputs)
	}
	progressMu.Lock()
	last := progress[len(progress)-1]
	progressMu.Unlock()
	if last.State != store.OpSucceeded || last.ID != op.Id {
		t.Fatalf("pull_progress end %+v", last)
	}
	// An existing file is 409 file_exists before any byte.
	if res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/dl/file.jar","directory":"plugins","use_header_name":false,"foreground":false}`, p.source.URL)); res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_exists") {
		t.Fatal("existing", res.StatusCode, string(body))
	}
	// The header name is reduced to its base name; filename wins over it.
	res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/named","directory":".","use_header_name":true,"foreground":true}`, p.source.URL))
	if op = decodeJSON[daemonapi.FileOperation](t, body); res.StatusCode != http.StatusAccepted || op.Target == nil || *op.Target != "Plugin.jar" {
		t.Fatal("header name", res.StatusCode, string(body))
	}
	res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/redirect","directory":".","filename":"x/own.jar","use_header_name":true,"foreground":true}`, p.source.URL))
	if op = decodeJSON[daemonapi.FileOperation](t, body); res.StatusCode != http.StatusAccepted || op.Target == nil || *op.Target != "own.jar" || op.State != "succeeded" {
		t.Fatal("filename", res.StatusCode, string(body))
	}
}

// AC: SPEC-0014 AC-14
func TestPullRefusals(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{MaxBytes: 1000}, withDenylist("denied.jar"))
	cases := []struct {
		name, body, code string
		status           int
	}{
		{"too large Content-Length", `{"url":"%s/big","directory":".","use_header_name":false,"foreground":false}`, "pull_too_large", http.StatusRequestEntityTooLarge},
		{"denied target", `{"url":"%s/dl/file.jar","directory":".","filename":"denied.jar","use_header_name":false,"foreground":false}`, "file_denied", http.StatusForbidden},
		{"missing directory", `{"url":"%s/dl/file.jar","directory":"nope","use_header_name":false,"foreground":false}`, "not_found", http.StatusNotFound},
		{"remote 404", `{"url":"%s/gone","directory":".","use_header_name":false,"foreground":false}`, "not_found", http.StatusNotFound},
		{"missing foreground", `{"url":"%s/dl/file.jar","directory":".","use_header_name":false}`, "validation_failed", http.StatusUnprocessableEntity},
		{"user info", `{"url":"http://user:pw@127.0.0.1/x","directory":".","use_header_name":false,"foreground":false}%.0s`, "validation_failed", http.StatusUnprocessableEntity},
	}
	for _, c := range cases {
		res, body := p.pull(t, fmt.Sprintf(c.body, p.source.URL))
		if res.StatusCode != c.status || !strings.Contains(string(body), c.code) {
			t.Fatal(c.name, res.StatusCode, string(body))
		}
	}
	p.noTemp(t)
	// D76, D78: plain http is refused before a request is sent, unless the
	// node allows it.
	sent := len(p.queries)
	for name, allowed := range map[string]func(context.Context) bool{"no setting": nil, "off": func(context.Context) bool { return false }} {
		p.files.PullHTTP = allowed
		if res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/dl/file.jar","directory":".","use_header_name":false,"foreground":false}`, p.source.URL)); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") || len(p.queries) != sent {
			t.Fatal("plain http with", name, res.StatusCode, string(body), len(p.queries)-sent)
		}
	}
	// D67: the node switch and the instance setting.
	p.files.PullDisabled = func() bool { return true }
	if res, body := p.pull(t, `{"url":"https://example.com/x","directory":".","use_header_name":false,"foreground":false}`); res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "pull_disabled") {
		t.Fatal("disabled", res.StatusCode, string(body))
	}
}

// D39: the byte cap and the idle timeout abort mid-stream and leave no
// partial file; cancel leaves none either.
func TestPullByteCapIdleTimeoutCancelLeaveNoFile(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{MaxBytes: 4096, Idle: time.Minute})
	res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/chunked","directory":".","use_header_name":false,"foreground":true}`, p.source.URL))
	op := decodeJSON[daemonapi.FileOperation](t, body)
	if res.StatusCode != http.StatusAccepted || op.State != "failed" || op.ErrorType == nil || *op.ErrorType != "pull_too_large" {
		t.Fatal("byte cap", res.StatusCode, string(body))
	}
	p.noTemp(t)
	p.ops.Pull.Idle = 300 * time.Millisecond
	res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/stall","directory":".","use_header_name":false,"foreground":true}`, p.source.URL))
	op = decodeJSON[daemonapi.FileOperation](t, body)
	if res.StatusCode != http.StatusAccepted || op.State != "failed" || op.ErrorType == nil || *op.ErrorType != "pull_timeout" {
		t.Fatal("idle timeout", res.StatusCode, string(body))
	}
	p.noTemp(t)
	p.ops.Pull.Idle = time.Minute
	res, body = p.pull(t, fmt.Sprintf(`{"url":"%s/stall","directory":".","use_header_name":false,"foreground":false}`, p.source.URL))
	op = decodeJSON[daemonapi.FileOperation](t, body)
	if res.StatusCode != http.StatusAccepted || op.State != "running" {
		t.Fatal("stall start", res.StatusCode, string(body))
	}
	if res, body = p.do(http.MethodPost, "/operations/"+op.Id+"/cancel", writeToken(p.filesHarness), nil); res.StatusCode != http.StatusOK {
		t.Fatal("cancel", res.StatusCode, string(body))
	}
	if final := p.wait(t, op.Id); final.State != store.OpCanceled || final.ErrorType != fileops.CodeCanceled {
		t.Fatalf("canceled %+v", final)
	}
	p.noTemp(t)
}

// D13: at most 3 pulls per server, checked atomically.
func TestPullLimitRace(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{})
	const n = 8
	p.start() // the server starts once, before the goroutines
	statuses := make(chan int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			res, _ := p.pull(t, fmt.Sprintf(`{"url":"%s/stall","directory":".","filename":"f%d.bin","use_header_name":false,"foreground":false}`, p.source.URL, i))
			statuses <- res.StatusCode
		})
	}
	wg.Wait()
	close(statuses)
	accepted, limited := 0, 0
	for s := range statuses {
		switch s {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
			limited++
		}
	}
	if accepted != fileops.PullsPerServer || limited != n-fileops.PullsPerServer {
		t.Fatalf("accepted %d limited %d", accepted, limited)
	}
	// Release the stalled pulls.
	close(p.release)
}

// D76, T-R01: through safehttp's public client a redirect to a loopback
// address is refused at dial time (pull_target_forbidden), and so is a
// target the deny tuples cover.
// AC: SPEC-0014 AC-14
func TestPullRedirectToPrivateRefusedAtDial(t *testing.T) {
	var source *httptest.Server
	source = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "example.com" {
			http.Redirect(w, r, "https://internal.example:"+source.URL[strings.LastIndexByte(source.URL, ':')+1:]+"/x", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("private"))
	}))
	defer source.Close()
	pool := x509.NewCertPool()
	pool.AddCert(source.Certificate())
	listen := source.Listener.Addr().String()
	resolver := fakeResolver{"example.com": netip.MustParseAddr("8.8.8.8"), "internal.example": netip.MustParseAddr("127.0.0.1")}
	dialer := dialFunc(func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, listen)
	})
	client, err := safehttp.NewPublic(safehttp.PublicConfig{RootCAs: pool, Resolver: resolver, Dialer: dialer, MaxRedirects: 5})
	if err != nil {
		t.Fatal(err)
	}
	p := newPullHarness(t, fileops.PullConfig{Client: client.Stream()})
	port := source.URL[strings.LastIndexByte(source.URL, ':')+1:]
	res, body := p.pull(t, `{"url":"https://example.com:`+port+`/start","directory":".","use_header_name":false,"foreground":false}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") {
		t.Fatal("redirect to loopback", res.StatusCode, string(body))
	}
	// A literal private target is refused the same way.
	res, body = p.pull(t, `{"url":"https://127.0.0.1:`+port+`/x","directory":".","use_header_name":false,"foreground":false}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") {
		t.Fatal("literal loopback", res.StatusCode, string(body))
	}
	// A deny tuple (SPEC-0007 D65) refuses a public address at dial time.
	d, err := safehttp.NewDialer(safehttp.DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort("8.8.8.8:" + port)}})
	if err != nil {
		t.Fatal(err)
	}
	denied, err := safehttp.NewPublic(safehttp.PublicConfig{RootCAs: pool, Resolver: resolver, Dialer: d})
	if err != nil {
		t.Fatal(err)
	}
	p.ops.Pull.Client = denied.Stream()
	res, body = p.pull(t, `{"url":"https://example.com:`+port+`/x","directory":".","use_header_name":false,"foreground":false}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") {
		t.Fatal("deny tuple", res.StatusCode, string(body))
	}
	p.noTemp(t)
}

// SPEC-0014 D78: a pull gets a file over https from a private address of the
// node's list, on the listed port and on no other.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0755 AC-01
func TestPullFromAnAllowedPrivateAddress(t *testing.T) {
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("private")) }))
	defer source.Close()
	pool := x509.NewCertPool()
	pool.AddCert(source.Certificate())
	entry, err := safehttp.ParsePrivateTarget("example.com", []uint32{443})
	if err != nil {
		t.Fatal(err)
	}
	client, err := safehttp.NewPullClient(safehttp.PullPolicy{
		Allow: []safehttp.PrivateTarget{entry}, RootCAs: pool, Resolver: fakeResolver{"example.com": netip.MustParseAddr("10.99.77.5")},
		Networks: func(context.Context) ([]netip.Prefix, error) { return nil, nil },
		Dialer: dialFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, source.Listener.Addr().String())
			return connTo{conn, net.TCPAddrFromAddrPort(netip.MustParseAddrPort(address))}, err
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	p := newPullHarness(t, fileops.PullConfig{Client: client})
	res, body := p.pull(t, `{"url":"https://example.com/file.jar","directory":".","use_header_name":false,"foreground":true}`)
	if op := decodeJSON[daemonapi.FileOperation](t, body); res.StatusCode != http.StatusAccepted || op.State != "succeeded" || p.content("file.jar") != "private" {
		t.Errorf("listed port: %d %s", res.StatusCode, body)
	}
	res, body = p.pull(t, `{"url":"https://example.com:8443/other.jar","directory":".","use_header_name":false,"foreground":true}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "pull_target_forbidden") {
		t.Errorf("another port: %d %s", res.StatusCode, body)
	}
}

// connTo is a connection that ends at the address it was opened to.
type connTo struct {
	net.Conn
	to net.Addr
}

func (c connTo) RemoteAddr() net.Addr { return c.to }

type fakeResolver map[string]netip.Addr

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := r[host]; ok {
		return []netip.Addr{a}, nil
	}
	return nil, errors.New("no such host")
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

func (f dialFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return f(ctx, network, address)
}

// Review L1: a foreground pull answers before the REST write deadline, in
// the state the pull has then (here still running), never with a reset.
func TestPullForegroundAnswersBeforeTheDeadline(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{})
	p.files.RESTDeadline = 4 * time.Second
	p.handler = p.wrap(Handler(NewConsole(p.files.Verifier, nil, panelOrigin), p.files))
	started := time.Now()
	res, body := p.pull(t, fmt.Sprintf(`{"url":"%s/stall","directory":".","use_header_name":false,"foreground":true}`, p.source.URL))
	op := decodeJSON[daemonapi.FileOperation](t, body)
	if res.StatusCode != http.StatusAccepted || op.State != "running" {
		t.Fatal("foreground at the deadline", res.StatusCode, string(body))
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second || elapsed < time.Second {
		t.Fatalf("answered after %s", elapsed)
	}
}
