package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func rawRequest(method, target string, headers map[string]string, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: daemon\r\n", method, target)
	for k, v := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	b.WriteString("\r\n")
	b.WriteString(body)
	return b.String()
}

// readRaw reads one response from a raw connection and returns its status.
func readRaw(t testing.TB, conn net.Conn) response {
	t.Helper()
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return response{StatusCode: res.StatusCode, Header: res.Header}
}

func decodeJSON[T any](t testing.TB, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return v
}

// AC-24: the download pre-parse refuses an oversized body, a slow body, the
// 9th concurrent pre-parse per client IP and the 65th per node, all before
// verification; a 4096-byte path of 3-byte UTF-8 characters downloads; no
// token or form body reaches the log.
// AC: SPEC-0003 AC-24
func TestDownloadPreParseLimitsAndLongPath(t *testing.T) {
	h := newFilesHarness(t)
	target := "/api/servers/" + h.serverID + "/fs/download"
	form := func(token, p string) string { return url.Values{"token": {token}, "path": {p}}.Encode() }

	// Over 32 KiB.
	big := form(readToken(h), strings.Repeat("a", FormBodyLimit))
	res, body := h.do(http.MethodPost, "/download", "", strings.NewReader(big), header("Content-Type", "application/x-www-form-urlencoded"))
	if res.StatusCode != http.StatusBadRequest || h.roots.acquisitions.Load() != 0 {
		t.Fatalf("oversized form: %d %s", res.StatusCode, body)
	}

	// A body slower than the pre-parse deadline.
	h.files.PreParseTimeout = 50 * time.Millisecond
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", h.start().Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte(rawRequest("POST", target, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Content-Length": "100"}, "token=")))
	if r := readRaw(t, conn); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("slow form: %d", r.StatusCode)
	}
	_ = conn.Close()
	h.files.PreParseTimeout = time.Hour

	// Pre-auth caps: 8 per client IP, 64 per node. One more form ends the oldest
	// one of the address that has most of them.
	p := h.pipe()
	p.bubble = false
	entered := make(chan struct{}, 128)
	h.files.Hook = func(point string) {
		if point == "preparse" {
			entered <- struct{}{}
		}
	}
	stall := rawRequest("POST", target, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Content-Length": "100"}, "")
	var open []net.Conn
	stalled := func(ip net.IP) {
		c := p.raw(ip)
		open = append(open, c)
		go func() { _, _ = c.Write([]byte(stall)) }()
		<-entered
	}
	ip := net.IPv4(198, 51, 100, 7)
	for range PreParsePerIP + 1 {
		stalled(ip)
	}
	if r := readRaw(t, open[0]); r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Fatalf("the oldest of 9 pre-parses per IP: %d", r.StatusCode)
	}
	for i := PreParsePerIP; i < PreParsePerNode; i++ {
		stalled(net.IPv4(198, 51, 101, byte(i)))
	}
	stalled(net.IPv4(203, 0, 113, 9))
	if r := readRaw(t, open[1]); r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the oldest of 65 pre-parses per node: %d", r.StatusCode)
	}
	if n, _, _, _ := h.files.Active(); n != PreParsePerNode {
		t.Fatalf("%d pre-parses, want %d", n, PreParsePerNode)
	}
	for _, c := range open {
		_ = c.Close()
	}
	h.files.Hook = nil
	if h.roots.acquisitions.Load() != 0 {
		t.Fatal("a refused pre-parse acquired a root")
	}

	// A 4096-byte path of 3-byte characters (≈ 12 KiB percent-encoded).
	component := strings.Repeat("€", 85) // 255 bytes
	parts := make([]string, 16)
	for i := range parts {
		parts[i] = component
	}
	long := strings.Join(parts, "/")
	if len(long) != 4095 {
		t.Fatal(len(long))
	}
	ctx := t.Context()
	if err := h.root.MkdirAll(ctx, strings.Join(parts[:15], "/"), 0); err != nil {
		t.Fatal(err)
	}
	if err := h.root.Create(ctx, long, strings.NewReader("long path content"), 17, 0); err != nil {
		t.Fatal(err)
	}
	token := readToken(h)
	encoded := form(token, long)
	if len(encoded) < 12<<10 {
		t.Fatal("form shorter than expected", len(encoded))
	}
	res, body = h.do(http.MethodPost, "/download", "", strings.NewReader(encoded), header("Content-Type", "application/x-www-form-urlencoded"))
	if res.StatusCode != http.StatusOK || string(body) != "long path content" {
		t.Fatalf("long path: %d %q", res.StatusCode, body)
	}
	if got := res.Header.Get("Content-Disposition"); got != "attachment; filename*=UTF-8''"+url.PathEscape(component) {
		t.Fatal(got)
	}
	// D49: the same token cannot download twice.
	res, body = h.do(http.MethodPost, "/download", "", strings.NewReader(encoded), header("Content-Type", "application/x-www-form-urlencoded"))
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "token_invalid") {
		t.Fatalf("replayed download token: %d %s", res.StatusCode, body)
	}
	logs := h.logs.String()
	if strings.Contains(logs, token) || strings.Contains(logs, encoded[:64]) || strings.Contains(logs, "token=") {
		t.Fatal("token or form body logged")
	}
}

// AC-25: listing order, the 5 001st entry truncates; ETag/If-Match; mkdir;
// chmod refuses setuid; download headers.
// AC: SPEC-0003 AC-25
func TestEndpointsListETagMkdirChmodDownload(t *testing.T) {
	h := newFilesHarness(t)
	for i := range ListLimit + 1 {
		h.write(fmt.Sprintf("f%05d", i), "")
	}
	for _, d := range []string{"zdir", "Adir"} {
		if err := os.Mkdir(filepath.Join(h.data, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcile()
	token := writeToken(h)
	reader := readToken(h)
	res, body := h.do(http.MethodGet, "/entries?path=.", reader, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.StatusCode, string(body))
	}
	list := decodeJSON[daemonapi.EntryList](t, body)
	if !list.Truncated || len(list.Entries) != ListLimit {
		t.Fatal("truncation", list.Truncated, len(list.Entries))
	}
	if list.Entries[0].Name != "Adir" || list.Entries[1].Name != "zdir" || list.Entries[2].Name != "f00000" || list.Entries[0].Type != "directory" {
		t.Fatal("order", list.Entries[:3])
	}
	if list.Usage.QuotaBytes != h.quota || list.Usage.ReconciledAt == nil {
		t.Fatal("usage", list.Usage)
	}
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("headers", res.Header)
	}

	// ETag / If-Match.
	h.write("cfg.yml", "v1")
	res, body = h.do(http.MethodGet, "/content?path=cfg.yml", reader, nil)
	tag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || string(body) != "v1" || tag == "" || res.Header.Get("X-Halvo-File-Mode") != "0600" {
		t.Fatal("read", res.StatusCode, string(body), res.Header)
	}
	h.write("cfg.yml", "v2 changed elsewhere")
	res, body = h.do(http.MethodPut, "/content?path=cfg.yml&mode=replace", token, strings.NewReader("mine"), header("If-Match", tag), header("Content-Type", "application/octet-stream"))
	if res.StatusCode != http.StatusPreconditionFailed || !strings.Contains(string(body), "file_changed") {
		t.Fatal("stale If-Match", res.StatusCode, string(body))
	}
	if b, _ := os.ReadFile(filepath.Join(h.data, "cfg.yml")); string(b) != "v2 changed elsewhere" {
		t.Fatal("412 wrote", string(b))
	}
	res, _ = h.do(http.MethodGet, "/content?path=cfg.yml", reader, nil)
	res, body = h.do(http.MethodPut, "/content?path=cfg.yml&mode=replace", token, strings.NewReader("mine"), header("If-Match", res.Header.Get("ETag")), header("Content-Type", "application/octet-stream"))
	if res.StatusCode != http.StatusOK || res.Header.Get("ETag") == "" {
		t.Fatal("current If-Match", res.StatusCode, string(body))
	}
	// create never replaces.
	res, body = h.do(http.MethodPut, "/content?path=cfg.yml&mode=create", token, strings.NewReader("x"), header("Content-Type", "application/octet-stream"))
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_exists") {
		t.Fatal("create over existing", res.StatusCode, string(body))
	}

	// mkdir.
	res, body = h.do(http.MethodPost, "/directories", token, strings.NewReader(`{"path":"newdir"}`))
	if res.StatusCode != http.StatusCreated || decodeJSON[daemonapi.Entry](t, body).Type != "directory" {
		t.Fatal("mkdir", res.StatusCode, string(body))
	}
	res, body = h.do(http.MethodPost, "/directories", token, strings.NewReader(`{"path":"newdir"}`))
	if res.StatusCode != http.StatusConflict {
		t.Fatal("mkdir existing", res.StatusCode, string(body))
	}
	res, _ = h.do(http.MethodPost, "/directories", token, strings.NewReader(`{"path":"missing/child"}`))
	if res.StatusCode != http.StatusNotFound {
		t.Fatal("mkdir without parent", res.StatusCode)
	}

	// chmod: no setuid, never masked.
	for _, mode := range []string{"4755", "2755", "1777", "755x", "0800"} {
		res, body = h.do(http.MethodPost, "/modes", token, strings.NewReader(`{"path":"cfg.yml","mode":"`+mode+`"}`))
		if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "/mode") {
			t.Fatal("chmod", mode, res.StatusCode, string(body))
		}
	}
	res, body = h.do(http.MethodPost, "/modes", token, strings.NewReader(`{"path":"cfg.yml","mode":"0600"}`))
	if res.StatusCode != http.StatusOK || decodeJSON[daemonapi.Entry](t, body).Mode != "0600" {
		t.Fatal("chmod 0600", res.StatusCode, string(body))
	}

	// Download headers.
	res, body = h.do(http.MethodPost, "/download", "", strings.NewReader(url.Values{"token": {readToken(h)}, "path": {"cfg.yml"}}.Encode()), header("Content-Type", "application/x-www-form-urlencoded"))
	if res.StatusCode != http.StatusOK || string(body) != "mine" || res.Header.Get("Content-Disposition") != "attachment; filename*=UTF-8''cfg.yml" ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Length") != "4" || res.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatal("download", res.StatusCode, res.Header)
	}

	// Moves: per item, in order, never replacing, never into the own subtree.
	h.write("m/a", "a")
	res, body = h.do(http.MethodPost, "/moves", token, strings.NewReader(`{"items":[{"from":"m/a","to":"m/b"},{"from":"cfg.yml","to":"m/b"},{"from":"m","to":"m/sub"},{"from":"nope","to":"x"}]}`))
	results := decodeJSON[daemonapi.MoveResults](t, body).Results
	if res.StatusCode != http.StatusOK || results[0].Error != nil || *results[1].Error != "file_exists" || *results[2].Error != "validation_failed" || *results[3].Error != "not_found" {
		t.Fatal("moves", res.StatusCode, string(body))
	}
}

// AC-25 (N1): a 25 000-entry directory whose removal outlasts the request
// deadline answers partial with file_limit_exceeded and the entries deleted
// so far; a second request finishes it. The deadline ends the first request
// after its first bounded step, not after a wall-clock time, and never ends
// the second one, so neither outcome depends on how fast the disk is.
// AC: SPEC-0003 AC-25
func TestDeleteBatchPartialOnLargeTree(t *testing.T) {
	h := newFilesHarness(t)
	for i := range 25000 {
		h.write(fmt.Sprintf("big/d%02d/f%05d", i%50, i), "")
	}
	h.write("single.txt", "x")
	h.reconcile()
	token := writeToken(h)
	var expire atomic.Bool
	expire.Store(true)
	h.files.deleteStep = func(end context.CancelFunc) {
		if expire.CompareAndSwap(true, false) {
			end()
		}
	}
	res, body := h.do(http.MethodPost, "/deletions", token, strings.NewReader(`{"paths":["big","single.txt","missing"]}`))
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.StatusCode, string(body))
	}
	results := decodeJSON[daemonapi.DeleteResults](t, body).Results
	first := results[0]
	if !first.Partial || first.Error == nil || *first.Error != "file_limit_exceeded" || first.DeletedEntries == 0 {
		t.Fatalf("expected a partial removal: %s", body)
	}
	res, body = h.do(http.MethodPost, "/deletions", token, strings.NewReader(`{"paths":["big"]}`))
	second := decodeJSON[daemonapi.DeleteResults](t, body).Results[0]
	if res.StatusCode != http.StatusOK || second.Error != nil || second.Partial {
		t.Fatalf("second request: %s", body)
	}
	if total := first.DeletedEntries + second.DeletedEntries; total != 25000+50+1 {
		t.Fatalf("deleted %d entries, want %d", total, 25000+50+1)
	}
	if _, err := os.Lstat(filepath.Join(h.data, "big")); !os.IsNotExist(err) {
		t.Fatal("tree still there")
	}
	res, body = h.do(http.MethodPost, "/deletions", token, strings.NewReader(`{"paths":["."]}`))
	if res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatal("delete root", res.StatusCode, string(body))
	}
}

// AC-26: fs errors map to § Error cases; no response contains a host path.
// AC: SPEC-0003 AC-26
func TestErrorMappingWithoutHostPaths(t *testing.T) {
	h := newFilesHarness(t, withQuota(1<<20))
	h.write("dir/file", "x")
	if err := os.Symlink("/etc/passwd", filepath.Join(h.data, "link")); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	token := writeToken(h)
	cases := []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodGet, "/content?path=missing", "", 404, "not_found"},
		{http.MethodGet, "/content?path=link", "", 409, "file_type_unsupported"},
		{http.MethodGet, "/content?path=dir", "", 409, "file_type_unsupported"},
		{http.MethodGet, "/entries?path=dir/file", "", 409, "file_type_unsupported"},
		{http.MethodGet, "/entries?path=/etc", "", 422, "validation_failed"},
		{http.MethodGet, "/entries?path=../x", "", 422, "validation_failed"},
		{http.MethodGet, "/content?path=a%5Cb", "", 422, "validation_failed"},
		{http.MethodPut, "/content?path=big&mode=create", strings.Repeat("x", 2<<20), 507, "quota_exceeded"},
		{http.MethodPost, "/modes", `{"path":"link","mode":"0600"}`, 409, "file_type_unsupported"},
		{http.MethodPost, "/directories", `{"path":".halvo-tmp"}`, 422, "validation_failed"},
		{http.MethodPost, "/directories", `{"path":"x","extra":1}`, 422, "validation_failed"},
		{http.MethodPost, "/directories", `{"path":`, 400, "bad_request"},
	}
	for _, c := range cases {
		var body io.Reader
		opts := []reqOpt{}
		if c.body != "" {
			body = strings.NewReader(c.body)
			if c.method == http.MethodPut {
				opts = append(opts, header("Content-Type", "application/octet-stream"))
			}
		}
		tok := token
		if c.method == http.MethodGet {
			tok = readToken(h)
		}
		res, b := h.do(c.method, c.path, tok, body, opts...)
		if res.StatusCode != c.status || !strings.Contains(string(b), `"`+c.code+`"`) {
			t.Fatalf("%s %s: %d %s, want %d %s", c.method, c.path, res.StatusCode, b, c.status, c.code)
		}
		if res.Header.Get("Content-Type") != "application/problem+json" {
			t.Fatal("problem type", res.Header)
		}
		h.noHostPath(b)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.dir, "recovery")); len(entries) != 0 {
		t.Fatal("a failed upload left a temporary file", entries)
	}
	if _, err := os.Lstat(filepath.Join(h.data, "big")); !os.IsNotExist(err) {
		t.Fatal("quota failure published")
	}
}

// The File API opens, downloads and lists nothing through a link that a client
// made over SFTP, although its target is in the same server.
//
// AC: SPEC-0003 AC-50
// Task: TASK-0755 AC-01
func TestAttackReadsFollowNoLink(t *testing.T) {
	h := newFilesHarness(t)
	h.write("world/level.dat", "level")
	h.reconcile()
	for name, target := range map[string]string{"file": "/world/level.dat", "folder": "/world"} {
		if err := h.root.Symlink(t.Context(), target, name); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, res response, body []byte) {
		t.Helper()
		if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_type_unsupported") {
			t.Errorf("%s: %d %s", what, res.StatusCode, body)
		}
	}
	for _, name := range []string{"file", "folder/level.dat"} {
		res, body := h.do(http.MethodGet, "/content?path="+name, readToken(h), nil)
		refused("open "+name, res, body)
		form := url.Values{"token": {readToken(h)}, "path": {name}}.Encode()
		res, body = h.do(http.MethodPost, "/download", "", strings.NewReader(form), header("Content-Type", "application/x-www-form-urlencoded"))
		refused("download "+name, res, body)
	}
	res, body := h.do(http.MethodGet, "/entries?path=folder", readToken(h), nil)
	refused("list", res, body)
}

// AC-27 (D17): CORS only for the panel origin, without credentials; a
// foreign Origin is refused before the token check; no Origin is allowed.
// AC: SPEC-0003 AC-27
func TestCORSAndOrigin(t *testing.T) {
	h := newFilesHarness(t)
	token := readToken(h)
	res, _ := h.do(http.MethodOptions, "/entries?path=.", "", nil, header("Origin", panelOrigin), header("Access-Control-Request-Method", "GET"))
	hd := res.Header
	if res.StatusCode != http.StatusNoContent || hd.Get("Access-Control-Allow-Origin") != panelOrigin || hd.Get("Vary") != "Origin" ||
		hd.Get("Access-Control-Allow-Methods") != "GET, POST, PUT" || hd.Get("Access-Control-Allow-Headers") != "Authorization, Content-Type, If-Match" ||
		hd.Get("Access-Control-Max-Age") != "600" || hd.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("preflight", res.StatusCode, hd)
	}
	res, b := h.do(http.MethodOptions, "/entries?path=.", "", nil, header("Origin", "https://evil.example"))
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "cross_origin_rejected") {
		t.Fatal("foreign preflight", res.StatusCode, string(b))
	}
	res, b = h.do(http.MethodGet, "/entries?path=.", token, nil, header("Origin", "https://evil.example"))
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "cross_origin_rejected") || h.roots.acquisitions.Load() != 0 {
		t.Fatal("foreign origin", res.StatusCode, string(b))
	}
	res, b = h.do(http.MethodGet, "/entries?path=.", "garbage", nil, header("Origin", "https://evil.example"))
	if !strings.Contains(string(b), "cross_origin_rejected") {
		t.Fatal("origin is checked before the token", string(b))
	}
	res, _ = h.do(http.MethodGet, "/entries?path=.", token, nil, header("Origin", panelOrigin))
	if res.StatusCode != http.StatusOK || res.Header.Get("Access-Control-Allow-Origin") != panelOrigin || res.Header.Get("Access-Control-Expose-Headers") != exposedHeaders || res.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("panel origin", res.StatusCode, res.Header)
	}
	res, _ = h.do(http.MethodGet, "/entries?path=.", token, nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("no origin", res.StatusCode, res.Header)
	}
}

// D52 (TASK-0038): under the panel's Referrer-Policy: same-origin the
// browser's download form posts with "Origin: null". Download form routes
// treat it like a missing Origin; downloadFile needs a fresh single-use token;
// every other route rejects null like any foreign origin.
func TestOriginNullOnlyForDownload(t *testing.T) {
	h := newFilesHarness(t)
	h.write("cfg.yml", "content")
	form := func(token string) io.Reader {
		return strings.NewReader(url.Values{"path": {"cfg.yml"}, "token": {token}}.Encode())
	}
	formType := header("Content-Type", "application/x-www-form-urlencoded")
	null := header("Origin", "null")

	token := readToken(h)
	res, body := h.do(http.MethodPost, "/download", "", form(token), formType, null)
	if res.StatusCode != http.StatusOK || string(body) != "content" || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("null origin with a valid token", res.StatusCode, string(body), res.Header)
	}
	res, body = h.do(http.MethodPost, "/download", "", form(token), formType, null)
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "token_invalid") {
		t.Fatal("null origin with a replayed token", res.StatusCode, string(body))
	}
	res, body = h.do(http.MethodPost, "/download", "", form(""), formType, null)
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "token_invalid") {
		t.Fatal("null origin with an empty token", res.StatusCode, string(body))
	}
	res, body = h.do(http.MethodPost, "/download", "", strings.NewReader("path=cfg.yml"), formType, null)
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "bad_request") || strings.Contains(string(body), "content") {
		t.Fatal("null origin without a token field", res.StatusCode, string(body))
	}
	res, body = h.do(http.MethodPost, "/download", "", form(readToken(h)), formType, header("Origin", "https://evil.example"))
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "cross_origin_rejected") {
		t.Fatal("foreign origin on download", res.StatusCode, string(body))
	}

	for _, ep := range datapath.Endpoints() {
		// SPEC-0003 D52: only the listed form routes take null
		// (TestNullOriginRoutesAreBoundToOneUse); every other route refuses it.
		if nullOrigin(ep.OperationID) {
			continue
		}
		h.roots.acquisitions.Store(0)
		req := endpointRequest(t, h, ep, h.token(tokens.Scope(ep.Scope), tokens.AllowedPerms(tokens.Scope(ep.Scope))...))
		req.Header.Set("Origin", "null")
		status, body := sendReq(t, h, req)
		if status != http.StatusForbidden || !strings.Contains(body, "cross_origin_rejected") || h.roots.acquisitions.Load() != 0 {
			t.Fatalf("%s with Origin: null: %d %s", ep.OperationID, status, body)
		}
	}
	// The preflight never accepts null either.
	res, body = h.do(http.MethodOptions, "/download", "", nil, null, header("Access-Control-Request-Method", "POST"))
	if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "cross_origin_rejected") {
		t.Fatal("null preflight", res.StatusCode, string(body))
	}
}

// AC-28: caps and rates; 1 000 aborted uploads leave no held counter, slot,
// root or session; an upload that stalls for 30 s publishes nothing.
// AC: SPEC-0003 AC-28
func TestCapsRatesReleaseAndUploadIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		p := h.pipe()
		defer drainBubble()
		token := writeToken(h)
		target := "/api/servers/" + h.serverID + "/fs/content?path=up.bin&mode=create"
		headers := map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/octet-stream", "Content-Length": "1000"}
		for range 1000 {
			c := p.raw(nil)
			_, _ = c.Write([]byte(rawRequest("PUT", target, headers, "partial")))
			_ = c.Close()
		}
		synctest.Wait()
		if pre, reqs, writes, downs := h.files.Active(); pre+reqs+writes+downs != 0 || h.roots.held.Load() != 0 || h.authority.Sessions() != 0 {
			t.Fatal("leak after aborted uploads", pre, reqs, writes, downs, h.roots.held.Load(), h.authority.Sessions())
		}
		if _, err := os.Lstat(filepath.Join(h.data, "up.bin")); !os.IsNotExist(err) {
			t.Fatal("an aborted upload was published")
		}

		// 4 content writes per server: the 5th concurrent one is refused.
		var stalled []net.Conn
		for i := range WritesPerServer {
			c := p.raw(nil)
			stalled = append(stalled, c)
			go func() {
				_, _ = c.Write([]byte(rawRequest("PUT", fmt.Sprintf("/api/servers/%s/fs/content?path=s%d&mode=create", h.serverID, i), map[string]string{"Authorization": "Bearer " + writeToken(h), "Content-Type": "application/octet-stream", "Content-Length": "10"}, "ab")))
			}()
		}
		synctest.Wait()
		res, err := p.client().Do(mustRequest(t, http.MethodPut, "http://daemon/api/servers/"+h.serverID+"/fs/content?path=fifth&mode=create", writeToken(h), "x"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" {
			t.Fatal("5th concurrent write", res.StatusCode)
		}
		// The stalled bodies hit the 30 s idle bound: nothing is published.
		synctest.Sleep(31 * time.Second)
		for i := range WritesPerServer {
			if _, err := os.Lstat(filepath.Join(h.data, fmt.Sprintf("s%d", i))); !os.IsNotExist(err) {
				t.Fatal("a stalled upload was published")
			}
		}
		for _, c := range stalled {
			_ = c.Close()
		}
		synctest.Wait()
		if entries, _ := os.ReadDir(filepath.Join(h.dir, "recovery")); len(entries) != 0 {
			t.Fatal("stalled uploads left temporaries", entries)
		}

		// Per-jti rate: 20/s, burst 40.
		list := h.token(tokens.ScopeFilesRead)
		limited := 0
		for range TokenBurst + 5 {
			res, err := p.client().Do(mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/entries?path=.", list, ""))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			if res.StatusCode == http.StatusTooManyRequests {
				limited++
			}
		}
		if limited != 5 {
			t.Fatal("rate limited", limited)
		}
		synctest.Wait()
		if pre, reqs, writes, downs := h.files.Active(); pre+reqs+writes+downs != 0 || h.roots.held.Load() != 0 {
			t.Fatal("leak", pre, reqs, writes, downs)
		}
	})
}

// drainBubble lets the HTTP server's lingering-close sleeps (500 ms) end
// before a synctest bubble exits.
func drainBubble() {
	synctest.Sleep(time.Second)
}

func mustRequest(t testing.TB, method, u, token, body string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequestWithContext(context.Background(), method, u, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	return req
}
