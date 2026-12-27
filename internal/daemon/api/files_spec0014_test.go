package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const formContent = "application/x-www-form-urlencoded"

func (h *filesHarness) withActivity() {
	h.files.Activity = &activity.Recorder{Sink: h.db}
}

// events returns the buffered events of name with their properties.
func (h *filesHarness) events(name gen.Name) []map[string]any {
	h.t.Helper()
	var out []map[string]any
	for _, ev := range drainActivity(h.t, h.db) {
		if ev.GetEvent() != string(name) {
			continue
		}
		v, err := activity.Values(ev)
		if err != nil {
			h.t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

// --- SPEC-0014 D10 copy, D11 search (AC-06) ---

func TestCopyNamesDirectoriesAndEvent(t *testing.T) {
	h := newFilesHarness(t)
	h.withActivity()
	h.write("plugins/a.txt", "hello")
	if err := os.Mkdir(filepath.Join(h.data, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	token := writeToken(h)
	res, body := h.do(http.MethodPost, "/copies", token, strings.NewReader(`{"path":"plugins/a.txt"}`))
	if res.StatusCode != http.StatusCreated {
		t.Fatal(res.StatusCode, string(body))
	}
	out := decodeJSON[daemonapi.CopyResult](t, body)
	if out.Path != "plugins/a copy.txt" || out.Entry.Name != "a copy.txt" || out.Entry.Size != 5 {
		t.Fatalf("copy %+v", out)
	}
	if res, body = h.do(http.MethodPost, "/copies", token, strings.NewReader(`{"path":"plugins/a.txt"}`)); res.StatusCode != http.StatusCreated || decodeJSON[daemonapi.CopyResult](t, body).Path != "plugins/a copy 2.txt" {
		t.Fatal("second copy", res.StatusCode, string(body))
	}
	if got, _ := os.ReadFile(filepath.Join(h.data, "plugins", "a copy 2.txt")); string(got) != "hello" {
		t.Fatalf("copied content %q", got)
	}
	// D10: a directory is 409 (as Wings), a missing file 404.
	if res, body = h.do(http.MethodPost, "/copies", token, strings.NewReader(`{"path":"dir"}`)); res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "file_type_unsupported") {
		t.Fatal("directory copy", res.StatusCode, string(body))
	}
	if res, _ = h.do(http.MethodPost, "/copies", token, strings.NewReader(`{"path":"missing.txt"}`)); res.StatusCode != http.StatusNotFound {
		t.Fatal("missing copy", res.StatusCode)
	}
	if res, _ = h.do(http.MethodPost, "/copies", token, strings.NewReader(`{"path":"../x"}`)); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatal("invalid path", res.StatusCode)
	}
	// D64: server:file.copy with source and target per successful copy.
	events := h.events(gen.ServerFileCopy)
	if len(events) != 2 || events[0]["source"] != "plugins/a.txt" || events[0]["target"] != "plugins/a copy.txt" || events[1]["target"] != "plugins/a copy 2.txt" {
		t.Fatalf("copy events %v", events)
	}
}

func TestSearchBoundsAndValidation(t *testing.T) {
	h := newFilesHarness(t)
	h.write("world/level.dat", "x")
	h.write("plugins/LevelTools.jar", "x")
	h.write("node_modules/level.js", "x")
	token := readToken(h)
	res, body := h.do(http.MethodGet, "/search?root=.&query=level", token, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.StatusCode, string(body))
	}
	out := decodeJSON[daemonapi.SearchResult](t, body)
	var paths []string
	for _, e := range out.Entries {
		paths = append(paths, e.Path)
	}
	slices.Sort(paths)
	// Case-insensitive substring; node_modules is in the default skip list.
	if out.Truncated || !slices.Equal(paths, []string{"plugins/LevelTools.jar", "world/level.dat"}) {
		t.Fatalf("search %v truncated=%v", paths, out.Truncated)
	}
	// --search-skip replaces the defaults.
	h.files.SearchSkip = func() []string { return []string{"world"} }
	_, body = h.do(http.MethodGet, "/search?root=.&query=*.js", token, nil)
	if out = decodeJSON[daemonapi.SearchResult](t, body); len(out.Entries) != 1 || out.Entries[0].Path != "node_modules/level.js" {
		t.Fatalf("glob with custom skip %+v", out)
	}
	for _, q := range []string{"/search?root=.&query=ab", "/search?root=.", "/search?root=../x&query=abc", "/search?root=.&query=abc&query=def"} {
		if res, body = h.do(http.MethodGet, q, token, nil); res.StatusCode != http.StatusUnprocessableEntity {
			t.Fatal(q, res.StatusCode, string(body))
		}
	}
}

// --- D36 denylist wiring and the dlb bypass ---

func withDenylist(patterns ...string) harnessOption {
	return func(h *filesHarness) { h.denylist = patterns }
}

func TestDenylistInTheFileAPIAndBypass(t *testing.T) {
	h := newFilesHarness(t, withDenylist("secret.yml", "private/"))
	h.write("secret.yml", "token: x")
	h.write("private/key.pem", "x")
	h.write("ok.txt", "fine")
	plain, write := readToken(h), writeToken(h)
	for _, c := range []struct{ method, path, body, token string }{
		{http.MethodGet, "/content?path=secret.yml", "", plain},
		{http.MethodPost, "/copies", `{"path":"secret.yml"}`, write},
		{http.MethodGet, "/search?root=private&query=key", "", plain},
	} {
		var body io.Reader
		if c.body != "" {
			body = strings.NewReader(c.body)
		}
		res, b := h.do(c.method, c.path, c.token, body)
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "file_denied") {
			t.Fatal(c.path, res.StatusCode, string(b))
		}
	}
	// Search leaves denied entries out.
	_, b := h.do(http.MethodGet, "/search?root=.&query=*e*", plain, nil)
	for _, e := range decodeJSON[daemonapi.SearchResult](t, b).Entries {
		if e.Path == "secret.yml" || strings.HasPrefix(e.Path, "private/") {
			t.Fatalf("denied entry in the search: %s", e.Path)
		}
	}
	// A verified dlb claim bypasses the list in the File API (D36).
	bypassRead := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesRead,
		Perms: []string{tokens.PermFilesReadContent}, AuthVersion: 1, GrantGeneration: 1, DenylistBypass: true})
	bypassWrite := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesWrite,
		Perms: []string{tokens.PermFilesCreate}, AuthVersion: 1, GrantGeneration: 1, DenylistBypass: true})
	if res, b := h.do(http.MethodGet, "/content?path=secret.yml", bypassRead, nil); res.StatusCode != http.StatusOK || string(b) != "token: x" {
		t.Fatal("bypass read", res.StatusCode, string(b))
	}
	if res, b := h.do(http.MethodPost, "/copies", bypassWrite, strings.NewReader(`{"path":"secret.yml"}`)); res.StatusCode != http.StatusCreated {
		t.Fatal("bypass copy", res.StatusCode, string(b))
	}
	// Live swap (D16): the next request sees the new list.
	h.source.Set(nil)
	if res, _ := h.do(http.MethodGet, "/content?path=secret.yml", plain, nil); res.StatusCode != http.StatusOK {
		t.Fatal("after the swap", res.StatusCode)
	}
}

// --- D34, D61 download sessions ---

func sessionForm(token, p string) io.Reader {
	return strings.NewReader(url.Values{"token": {token}, "path": {p}}.Encode())
}

// exchange creates a download session and returns its URL path and cookie.
func (h *filesHarness) exchange(t *testing.T, p string, opts ...reqOpt) (string, *http.Cookie) {
	t.Helper()
	opts = append([]reqOpt{header("Content-Type", formContent)}, opts...)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, h.url("/download-sessions"), sessionForm(readToken(h), p))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range opts {
		o(req)
	}
	client := h.start().Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusSeeOther {
		b, _ := io.ReadAll(res.Body)
		t.Fatal("exchange", res.StatusCode, string(b))
	}
	location := res.Header.Get("Location")
	cookies := res.Cookies()
	if len(cookies) != 1 {
		t.Fatal("cookies", cookies)
	}
	c := cookies[0]
	// D61: __Secure- name, Secure, HttpOnly, SameSite=Lax, no Domain, Path
	// = the session's URL.
	if c.Name != DownloadSessionCookie || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != location ||
		!strings.HasPrefix(location, "/api/servers/"+h.serverID+"/fs/download-sessions/dls_") || c.MaxAge != 600 {
		t.Fatalf("cookie %+v location %q", c, location)
	}
	if strings.Contains(location, "token") {
		t.Fatal("token in the URL")
	}
	return location, c
}

func (h *filesHarness) session(t *testing.T, method, location string, c *http.Cookie, opts ...reqOpt) (response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, h.start().URL+location, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c != nil {
		req.AddCookie(c)
	}
	for _, o := range opts {
		o(req)
	}
	res, err := h.start().Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return response{StatusCode: res.StatusCode, Header: res.Header}, b
}

func invalidSession(t *testing.T, what string, res response, body []byte) {
	t.Helper()
	if res.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"download_session_invalid"`) || strings.Contains(string(body), "detail") {
		t.Fatalf("%s: %d %s", what, res.StatusCode, body)
	}
}

func TestDownloadSessionRangeHeadETagAndOneEvent(t *testing.T) {
	h := newFilesHarness(t)
	h.withActivity()
	h.write("world.zip", "0123456789")
	// D61: panel and node on different sites; the exchange is a cross-site
	// form POST (Origin null or the panel origin), the GET a navigation
	// without Origin.
	location, cookie := h.exchange(t, "world.zip", header("Origin", "null"))
	res, body := h.session(t, http.MethodGet, location, cookie)
	tag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || string(body) != "0123456789" || res.Header.Get("Accept-Ranges") != "bytes" || tag == "" ||
		!strings.Contains(res.Header.Get("Content-Disposition"), "world.zip") || res.Header.Get("Last-Modified") == "" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("full GET", res.StatusCode, string(body), res.Header)
	}
	res, body = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=2-4"))
	if res.StatusCode != http.StatusPartialContent || string(body) != "234" || res.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Fatal("range", res.StatusCode, string(body), res.Header.Get("Content-Range"))
	}
	if res, body = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=-3")); res.StatusCode != http.StatusPartialContent || string(body) != "789" {
		t.Fatal("suffix range", res.StatusCode, string(body))
	}
	if res, body = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=0-1,4-5")); res.StatusCode != http.StatusOK || string(body) != "0123456789" {
		t.Fatal("multi-range", res.StatusCode, string(body))
	}
	if res, body = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=8-"), header("If-Range", tag)); res.StatusCode != http.StatusPartialContent || string(body) != "89" {
		t.Fatal("If-Range match", res.StatusCode, string(body))
	}
	if res, body = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=8-"), header("If-Range", `"other"`)); res.StatusCode != http.StatusOK || len(body) != 10 {
		t.Fatal("If-Range mismatch", res.StatusCode, string(body))
	}
	if res, _ = h.session(t, http.MethodGet, location, cookie, header("Range", "bytes=20-")); res.StatusCode != http.StatusRequestedRangeNotSatisfiable || res.Header.Get("Content-Range") != "bytes */10" {
		t.Fatal("unsatisfiable", res.StatusCode, res.Header)
	}
	if res, body = h.session(t, http.MethodHead, location, cookie); res.StatusCode != http.StatusOK || len(body) != 0 || res.Header.Get("ETag") != tag || res.Header.Get("Content-Length") != "10" {
		t.Fatal("HEAD", res.StatusCode, res.Header)
	}
	// SPEC-0008 D60, D61: one server:file.download for the whole session.
	if events := h.events(gen.ServerFileDownload); len(events) != 1 || !slices.Equal(events[0]["paths"].([]string), []string{"world.zip"}) {
		t.Fatalf("download events %v", events)
	}
}

func TestDownloadSessionRefusalsAreUniform(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "aaaa")
	h.write("b.txt", "bbbb")
	location, cookie := h.exchange(t, "a.txt")
	// A second exchange of the same token is token_invalid.
	token := readToken(h)
	if res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(token, "a.txt"), header("Content-Type", formContent)); res.StatusCode != http.StatusSeeOther {
		t.Fatal("first exchange", res.StatusCode, string(b))
	}
	if res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(token, "a.txt"), header("Content-Type", formContent)); res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "token_invalid") {
		t.Fatal("replayed exchange", res.StatusCode, string(b))
	}
	// No cookie, another session's cookie, a forged cookie, another
	// session ID with this cookie: the same 404.
	res, b := h.session(t, http.MethodGet, location, nil)
	invalidSession(t, "no cookie", res, b)
	other, otherCookie := h.exchange(t, "b.txt")
	res, b = h.session(t, http.MethodGet, location, otherCookie)
	invalidSession(t, "another session's cookie", res, b)
	res, b = h.session(t, http.MethodGet, location, &http.Cookie{Name: DownloadSessionCookie, Value: "forged", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	invalidSession(t, "forged cookie", res, b)
	res, b = h.session(t, http.MethodGet, "/api/servers/"+h.serverID+"/fs/download-sessions/"+ids.New(ids.DownloadSession), cookie)
	invalidSession(t, "unknown session", res, b)
	res, b = h.session(t, http.MethodGet, strings.Replace(location, h.serverID, ids.New(ids.Server), 1), cookie)
	invalidSession(t, "another server", res, b)
	// A changed file identity (replaced file) ends the session.
	// Keep the old inode allocated while replacing its path (Linux can reuse a
	// just-unlinked inode, which would not exercise the changed-identity check).
	h.write("b-replacement.txt", "BBBB")
	if err := os.Rename(filepath.Join(h.data, "b-replacement.txt"), filepath.Join(h.data, "b.txt")); err != nil {
		t.Fatal(err)
	}
	res, b = h.session(t, http.MethodGet, other, otherCookie)
	invalidSession(t, "changed file identity", res, b)
	// Expiry after 10 minutes.
	now := time.Now()
	h.files.Now = func() time.Time { return now.Add(DownloadSessionLifetime + time.Second) }
	res, b = h.session(t, http.MethodGet, location, cookie)
	invalidSession(t, "expired", res, b)
	h.files.Now = nil
	// Revocation (S-03) ends a session at once.
	third, thirdCookie := h.exchange(t, "a.txt")
	h.authority.CloseServer(h.serverID)
	res, b = h.session(t, http.MethodGet, third, thirdCookie)
	invalidSession(t, "revoked", res, b)
	if n := h.files.DownloadSessions(); n != 0 {
		t.Fatalf("%d sessions left after revocation and expiry", n)
	}
}

func TestDownloadSessionExchangeRefusals(t *testing.T) {
	h := newFilesHarness(t, withDenylist("secret.txt"))
	h.write("secret.txt", "x")
	if err := os.Mkdir(filepath.Join(h.data, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, code string
		status     int
	}{{"secret.txt", "file_denied", http.StatusForbidden}, {"dir", "file_type_unsupported", http.StatusConflict}, {"missing", "not_found", http.StatusNotFound}} {
		res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(readToken(h), c.path), header("Content-Type", formContent))
		if res.StatusCode != c.status || !strings.Contains(string(b), c.code) {
			t.Fatal(c.path, res.StatusCode, string(b))
		}
	}
	// A token of another scope never exchanges.
	if res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(writeToken(h), "secret.txt"), header("Content-Type", formContent)); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("write token", res.StatusCode, string(b))
	}
}

// --- D14, D47, D62 archive download ---

func archiveForm(token, root string, paths ...string) io.Reader {
	return strings.NewReader(url.Values{"token": {token}, "root": {root}, "paths": paths}.Encode())
}

func tarMembers(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out[hdr.Name] = string(data)
	}
}

func TestArchiveDownloadFormTokenBoundsAndEvent(t *testing.T) {
	h := newFilesHarness(t)
	h.withActivity()
	h.write("plugins/a.jar", "A")
	h.write("plugins/cfg/b.yml", "B")
	h.write("plugins/c.txt", "C")
	if err := os.Symlink("/etc/passwd", filepath.Join(h.data, "plugins", "cfg", "link")); err != nil {
		t.Fatal(err)
	}
	token := readToken(h)
	res, body := h.do(http.MethodPost, "/download-archive", "", archiveForm(token, "plugins", "a.jar", "cfg"), header("Content-Type", formContent), header("Origin", "null"))
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/gzip" || !strings.Contains(res.Header.Get("Content-Disposition"), "plugins.tar.gz") {
		t.Fatal(res.StatusCode, string(body))
	}
	members := tarMembers(t, body)
	if members["a.jar"] != "A" || members["cfg/b.yml"] != "B" || !strings.Contains(members["HALVO-SKIPPED.txt"], "link") {
		t.Fatalf("members %v", members)
	}
	if _, ok := members["c.txt"]; ok {
		t.Fatal("unselected member")
	}
	// The form token is single use.
	if res, b := h.do(http.MethodPost, "/download-archive", "", archiveForm(token, "plugins", "a.jar"), header("Content-Type", formContent)); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("replay", res.StatusCode, string(b))
	}
	// Overlapping or repeated selections are refused before any byte.
	if res, _ := h.do(http.MethodPost, "/download-archive", "", archiveForm(readToken(h), "plugins", "cfg", "cfg/b.yml"), header("Content-Type", formContent)); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatal("overlap", res.StatusCode)
	}
	// D47: 1 per server and 2 per node at once.
	release, ok := h.files.slot(h.files.archives, &h.files.archivesAll, h.serverID, ArchiveDownloadsPerServer, ArchiveDownloadsPerNode)
	if !ok {
		t.Fatal("slot")
	}
	if res, b := h.do(http.MethodPost, "/download-archive", "", archiveForm(readToken(h), "plugins", "a.jar"), header("Content-Type", formContent)); res.StatusCode != http.StatusTooManyRequests {
		t.Fatal("concurrency", res.StatusCode, string(b))
	}
	release()
	// D64: server:file.download with the selected paths.
	if events := h.events(gen.ServerFileDownload); len(events) != 1 || !slices.Equal(events[0]["paths"].([]string), []string{"plugins/a.jar", "plugins/cfg"}) || events[0]["file_count"] != int64(2) {
		t.Fatalf("archive events %v", events)
	}
}

func TestArchiveDownloadEntryBoundTruncates(t *testing.T) {
	h := newFilesHarness(t)
	for _, n := range []string{"a", "b", "c", "d"} {
		h.write("many/"+n, n)
	}
	h.files.ArchiveLimits = fs0014Limits(2)
	res, body := h.do(http.MethodPost, "/download-archive", "", archiveForm(readToken(h), ".", "many"), header("Content-Type", formContent))
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.StatusCode, string(body))
	}
	if _, ok := tarMembers(t, body)["HALVO-TRUNCATED.txt"]; !ok {
		t.Fatal("no truncation member")
	}
}

// --- D19, D48, D60 install log ---

func installToken(h *filesHarness, serverID string) string {
	return h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: serverID, Scope: tokens.ScopeInstallRead, AuthVersion: 1, GrantGeneration: 1})
}

func TestInstallLogMissingRangeAndETag(t *testing.T) {
	h := newFilesHarness(t)
	h.files.InstallLogDir = t.TempDir()
	logURL := "/api/servers/" + h.serverID + "/install/log"
	get := func(token string, opts ...reqOpt) (response, []byte) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, h.start().URL+logURL, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		for _, o := range opts {
			o(req)
		}
		res, err := h.start().Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return response{StatusCode: res.StatusCode, Header: res.Header}, b
	}
	res, b := get(installToken(h, h.serverID))
	if res.StatusCode != http.StatusNotFound || !strings.Contains(string(b), "install_log_missing") {
		t.Fatal("missing log", res.StatusCode, string(b))
	}
	first, second := ids.New(ids.Command), ids.New(ids.Command)
	for _, c := range []struct{ id, text string }{{first, "old install\n"}, {second, "[halvo] install attempt\nline one\nline two\n"}} {
		path, _ := install.LogPath(h.files.InstallLogDir, h.serverID, c.id)
		if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res, b = get(installToken(h, h.serverID))
	tag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(string(b), "[halvo] install attempt") || tag == "" || res.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatal("latest log", res.StatusCode, string(b))
	}
	if res, b = get(installToken(h, h.serverID), header("Range", "bytes=24-31")); res.StatusCode != http.StatusPartialContent || string(b) != "line one" {
		t.Fatal("range", res.StatusCode, string(b))
	}
	if res, _ = get(installToken(h, h.serverID), header("Range", "bytes=24-31"), header("If-Range", `"old"`)); res.StatusCode != http.StatusOK {
		t.Fatal("If-Range of another install", res.StatusCode)
	}
	// S-02: exactly install.read; a files token never reads the log.
	if res, _ = get(readToken(h)); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("files token", res.StatusCode)
	}
	// A new install changes the ETag.
	third := ids.New(ids.Command)
	path, _ := install.LogPath(h.files.InstallLogDir, h.serverID, third)
	if err := os.WriteFile(path, []byte("reinstall\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, _ = get(installToken(h, h.serverID)); res.Header.Get("ETag") == tag {
		t.Fatal("ETag unchanged after a new install")
	}
}

func fs0014Limits(entries int) archive.Limits {
	l := archive.DefaultLimits()
	l.MaxEntries = entries
	return l
}
