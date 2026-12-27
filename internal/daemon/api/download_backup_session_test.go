package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// exportBackend serves one export to the token prepared for it.
type exportBackend struct {
	backupDownloadBackend
	server, backup, jti string
	export              backup.Export
	content             []byte
	pace                *backup.Pace // of the server

	mu       sync.Mutex
	consumed bool
	uses     int // of the export, by the session
	readers  int
	gone     bool
}

func (b *exportBackend) ExchangeExport(_ context.Context, server, backupID, jti string) (*backup.Export, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if server != b.server || backupID != b.backup || jti != b.jti {
		return nil, nil, runtime.Failure("not_found")
	}
	if b.consumed {
		return nil, nil, runtime.Failure("token_invalid")
	}
	b.consumed = true
	b.uses++
	return &b.export, func() { b.mu.Lock(); b.uses--; b.mu.Unlock() }, nil
}

type backendReader struct {
	io.ReaderAt
	b *exportBackend
}

func (r backendReader) ReadAt(p []byte, off int64) (int, error) {
	r.b.mu.Lock()
	gone := r.b.gone
	r.b.mu.Unlock()
	if gone {
		return 0, os.ErrNotExist
	}
	return r.ReaderAt.ReadAt(p, off)
}

func (r backendReader) Pace() *backup.Pace { return r.b.pace }

func (r backendReader) Close() error { r.b.mu.Lock(); r.b.readers--; r.b.mu.Unlock(); return nil }

func (b *exportBackend) OpenExport(id string) (backup.ExportReader, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gone || id != b.export.ID {
		return nil, runtime.Failure("not_found")
	}
	b.readers++
	return backendReader{bytes.NewReader(b.content), b}, nil
}

func (b *exportBackend) state() (uses, readers int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.uses, b.readers
}

// withExport prepares an export of size random bytes and its token.
func withExport(t *testing.T, h *filesHarness, size int) (*exportBackend, string) {
	t.Helper()
	tok, claims, err := h.signer.Sign(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeBackupDownload, AuthVersion: 1, GrantGeneration: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b := &exportBackend{server: h.serverID, backup: ids.New(ids.Backup), jti: claims.ID, content: make([]byte, size), pace: &backup.Pace{}}
	_, _ = rand.Read(b.content)
	sum := sha256.Sum256(b.content)
	b.export = backup.Export{ID: "e1", Name: h.serverID + "-" + b.backup + ".tar.gz", Size: int64(size), SHA256: hex.EncodeToString(sum[:])}
	h.files.Backups, h.files.Exports = b, b
	return b, tok.Reveal()
}

func exchangeRequest(t *testing.T, base, server, backupID, token string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/api/servers/"+server+"/backups/"+backupID+"/download", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", formContent)
	r.Header.Set("Origin", "null")
	return r
}

func exchangeBackup(t *testing.T, client *http.Client, base string, b *exportBackend, token string) (string, *http.Cookie) {
	t.Helper()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(exchangeRequest(t, base, b.server, b.backup, token))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || len(res.Cookies()) != 1 {
		t.Fatal("exchange", res.StatusCode, string(body))
	}
	location, c := res.Header.Get("Location"), res.Cookies()[0]
	if c.Name != DownloadSessionCookie || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != location || c.MaxAge != 600 ||
		!strings.HasPrefix(location, "/api/servers/"+b.server+"/backups/"+b.backup+"/download-sessions/dls_") {
		t.Fatalf("cookie %+v location %q", c, location)
	}
	return location, c
}

// Task: TASK-0551 AC-01 (SPEC-0006 AC-71)
func TestBackupSessionHeadRangeAndIfRange(t *testing.T) {
	h := newFilesHarness(t)
	const size = 100_000
	b, token := withExport(t, h, size)
	location, cookie := exchangeBackup(t, h.start().Client(), h.start().URL, b, token)
	sum, _ := hex.DecodeString(b.export.SHA256)
	tag := `"sha256-` + b.export.SHA256 + `"`
	for _, c := range []struct {
		name, method, spec, ifRange string
		status                      int
		first, length               int
	}{
		{"head", http.MethodHead, "", "", 200, 0, size},
		{"full", http.MethodGet, "", "", 200, 0, size},
		{"head range", http.MethodHead, "bytes=10-19", "", 206, 10, 10},
		{"range", http.MethodGet, "bytes=10-19", "", 206, 10, 10},
		{"resume", http.MethodGet, "bytes=60000-", "", 206, 60000, size - 60000},
		{"suffix", http.MethodGet, "bytes=-7", "", 206, size - 7, 7},
		{"end beyond the size", http.MethodGet, "bytes=99990-200000", "", 206, 99990, 10},
		{"current ETag", http.MethodGet, "bytes=5-", tag, 206, 5, size - 5},
		{"other ETag", http.MethodGet, "bytes=5-", `"sha256-00"`, 200, 0, size},
		{"weak ETag", http.MethodGet, "bytes=5-", "W/" + tag, 200, 0, size},
		{"date", http.MethodGet, "bytes=5-", time.Now().UTC().Format(http.TimeFormat), 200, 0, size},
		{"several ranges", http.MethodGet, "bytes=0-1,5-6", "", 200, 0, size},
		{"overlapping ranges", http.MethodGet, "bytes=0-10,5-16", "", 200, 0, size},
		{"malformed", http.MethodGet, "bytes=x-", "", 200, 0, size},
		{"reversed", http.MethodGet, "bytes=9-3", "", 200, 0, size},
		{"other unit", http.MethodGet, "items=0-3", "", 200, 0, size},
		{"at the end", http.MethodGet, "bytes=100000-", "", 416, 0, 0},
		{"out of bounds", http.MethodGet, "bytes=200000-200001", "", 416, 0, 0},
		{"empty suffix", http.MethodGet, "bytes=-0", "", 416, 0, 0},
		{"head out of bounds", http.MethodHead, "bytes=100000-", "", 416, 0, 0},
		{"long header", http.MethodGet, "bytes=0-1" + strings.Repeat(",5-6", 80), "", 400, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, body := h.session(t, c.method, location, cookie, func(r *http.Request) {
				if c.spec != "" {
					r.Header.Set("Range", c.spec)
				}
				if c.ifRange != "" {
					r.Header.Set("If-Range", c.ifRange)
				}
			})
			if res.StatusCode != c.status || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatal(res.StatusCode, res.Header, string(body[:min(len(body), 200)]))
			}
			if c.status == http.StatusBadRequest {
				return
			}
			if res.Header.Get("ETag") != tag || res.Header.Get("Accept-Ranges") != "bytes" || res.Header.Get("Repr-Digest") != "sha-256=:"+base64.StdEncoding.EncodeToString(sum)+":" {
				t.Error("validators", res.Header)
			}
			contentRange := ""
			switch c.status {
			case http.StatusRequestedRangeNotSatisfiable:
				contentRange = "bytes */100000"
			case http.StatusPartialContent:
				contentRange = "bytes " + strconv.Itoa(c.first) + "-" + strconv.Itoa(c.first+c.length-1) + "/100000"
			}
			if res.Header.Get("Content-Range") != contentRange || res.Header.Get("Content-Length") != strconv.Itoa(c.length) {
				t.Error("Content-Range", res.Header)
			}
			if c.length > 0 && (res.Header.Get("Content-Type") != "application/gzip" || !strings.Contains(res.Header.Get("Content-Disposition"), b.export.Name)) {
				t.Error("body headers", res.Header)
			}
			want := b.content[c.first : c.first+c.length]
			if c.method == http.MethodHead {
				want = nil
			}
			if !bytes.Equal(body, want) {
				t.Errorf("body of %d bytes, want %d", len(body), len(want))
			}
		})
	}
	if uses, readers := b.state(); uses != 1 || readers != 0 {
		t.Fatal("uses", uses, "readers", readers)
	}
}

// A download cut in the middle and resumed gives the same file.
//
// Task: TASK-0551 AC-01 (SPEC-0006 AC-71)
func TestBackupSessionResumedDownloadIsByteIdentical(t *testing.T) {
	h := newFilesHarness(t)
	b, token := withExport(t, h, 3<<20)
	location, cookie := exchangeBackup(t, h.start().Client(), h.start().URL, b, token)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.start().URL+location, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	res, err := h.start().Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 1<<20+17)
	if _, err = io.ReadFull(res.Body, got); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close() // the connection breaks
	part, rest := h.session(t, http.MethodGet, location, cookie, header("Range", "bytes="+strconv.Itoa(len(got))+"-"), header("If-Range", res.Header.Get("ETag")))
	if part.StatusCode != http.StatusPartialContent {
		t.Fatal(part.StatusCode)
	}
	got = append(got, rest...)
	if sum := sha256.Sum256(got); hex.EncodeToString(sum[:]) != b.export.SHA256 || !bytes.Equal(got, b.content) {
		t.Fatal("the resumed file differs")
	}
}

// Task: TASK-0551 AC-02 (S-02, SPEC-0006 AC-71)
func TestBackupSessionOpensOnlyItsOwnBackup(t *testing.T) {
	h := newFilesHarness(t)
	b, token := withExport(t, h, 1000)
	client := h.start().Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	send := func(server, backupID, token string) (int, string) {
		t.Helper()
		status, body := sendReq(t, h, exchangeRequest(t, h.start().URL, server, backupID, token))
		return status, body
	}
	if status, body := send(b.server, ids.New(ids.Backup), token); status != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Fatal("token for another backup", status, body)
	}
	if status, body := send(ids.New(ids.Server), b.backup, token); status != http.StatusUnauthorized {
		t.Fatal("token for another server", status, body)
	}
	for _, scope := range tokens.Scopes() {
		if scope == tokens.ScopeBackupDownload {
			continue
		}
		if status, body := send(b.server, b.backup, h.token(scope, tokens.AllowedPerms(scope)...)); status != http.StatusUnauthorized {
			t.Errorf("scope %s: %d %s", scope, status, body)
		}
	}
	location, cookie := exchangeBackup(t, client, h.start().URL, b, token)
	if status, body := send(b.server, b.backup, token); status != http.StatusUnauthorized || !strings.Contains(body, `"token_invalid"`) {
		t.Fatal("second exchange", status, body)
	}
	h.write("a.txt", "aaaa")
	fileLocation, fileCookie := h.exchange(t, "a.txt")
	id := location[strings.LastIndex(location, "/")+1:]
	for name, c := range map[string]struct {
		location string
		cookie   *http.Cookie
	}{
		"no cookie":             {location, nil},
		"wrong cookie":          {location, &http.Cookie{Name: cookie.Name, Value: strings.Repeat("A", 43), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}},
		"cookie of a file":      {location, fileCookie},
		"file through backup":   {strings.TrimSuffix(location, id) + fileLocation[strings.LastIndex(fileLocation, "/")+1:], fileCookie},
		"backup through file":   {sessionPath(b.server, id), cookie},
		"another backup's path": {strings.Replace(location, b.backup, ids.New(ids.Backup), 1), cookie},
		"another server's path": {strings.Replace(location, b.server, ids.New(ids.Server), 1), cookie},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			res, body := h.session(t, method, c.location, c.cookie)
			if method == http.MethodGet {
				invalidSession(t, name, res, body)
			} else if res.StatusCode != http.StatusNotFound {
				t.Errorf("%s: HEAD %d", name, res.StatusCode)
			}
		}
	}
	if res, body := h.session(t, http.MethodGet, location, cookie); res.StatusCode != http.StatusOK || !bytes.Equal(body, b.content) {
		t.Fatal("the session broke", res.StatusCode)
	}
	b.mu.Lock()
	b.gone = true
	b.mu.Unlock()
	res, body := h.session(t, http.MethodGet, location, cookie)
	invalidSession(t, "removed export", res, body)
	if uses, _ := b.state(); uses != 0 || h.files.DownloadSessions() != 1 {
		t.Fatal("the session of a removed export stayed", uses, h.files.DownloadSessions())
	}
}

// The session ends after ten minutes and with its read budget.
//
// Task: TASK-0551 AC-02 (SPEC-0006 AC-71)
func TestBackupSessionExpiryAndReadBudget(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		h := newFilesHarness(t)
		b, token := withExport(t, h, 1000)
		location, cookie := exchangeBackup(t, h.start().Client(), h.start().URL, b, token)
		at := time.Now().Add(DownloadSessionLifetime - time.Second)
		h.files.Now = func() time.Time { return at }
		if res, _ := h.session(t, http.MethodGet, location, cookie); res.StatusCode != http.StatusOK {
			t.Fatal(res.StatusCode)
		}
		at = at.Add(2 * time.Second)
		res, body := h.session(t, http.MethodGet, location, cookie)
		invalidSession(t, "expired", res, body)
	})
	t.Run("budget", func(t *testing.T) {
		h := newFilesHarness(t)
		h.files.SessionReadAllowance = 1
		b, token := withExport(t, h, 1000)
		location, cookie := exchangeBackup(t, h.start().Client(), h.start().URL, b, token)
		for range DownloadSessionReadFactor {
			if res, _ := h.session(t, http.MethodGet, location, cookie); res.StatusCode != http.StatusOK {
				t.Fatal(res.StatusCode)
			}
		}
		res, body := h.session(t, http.MethodGet, location, cookie)
		invalidSession(t, "over the budget", res, body)
		if res.Header.Get("ETag") != "" {
			t.Fatal("the refusal names the export", res.Header)
		}
		if uses, _ := b.state(); uses != 0 {
			t.Fatal("the export stays in use")
		}
	})
}

// openDownload sends a request of a session and leaves its body running.
func openDownload(t *testing.T, client *http.Client, method, location string, cookie *http.Cookie, opts ...reqOpt) (response, io.ReadCloser) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://daemon"+location, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	for _, o := range opts {
		o(req)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	return response{StatusCode: res.StatusCode, Header: res.Header}, res.Body
}

// A revocation ends the first and the resumed response of a session within a
// second, and the session with them.
//
// Task: TASK-0551 AC-02 (S-03, SPEC-0006 AC-71)
func TestBackupSessionRevocation(t *testing.T) {
	for _, kind := range []string{"user", "server", "stale"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newFilesHarness(t)
				b, token := withExport(t, h, 8<<20)
				p := h.pipe()
				defer drainBubble()
				location, cookie := exchangeBackup(t, p.client(), "http://daemon", b, token)
				var running []io.ReadCloser
				for _, opts := range [][]reqOpt{nil, {header("Range", "bytes=1000-")}} {
					res, body := openDownload(t, p.client(), http.MethodGet, location, cookie, opts...)
					if res.StatusCode >= 300 {
						t.Fatal(res.StatusCode)
					}
					running = append(running, body)
				}
				start := time.Now()
				if kind == "stale" {
					h.authority.Disconnected(time.Now())
					synctest.Sleep(120 * time.Second)
				} else {
					e := store.RevocationEntry{Seq: 1, UserID: h.userID, AuthVersion: 2}
					if kind == "server" {
						e = store.RevocationEntry{Seq: 1, ServerID: h.serverID, GrantGeneration: 2}
					}
					if err := h.authority.Apply(t.Context(), []store.RevocationEntry{e}, 0, nil); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				if kind != "stale" && time.Since(start) > time.Second {
					t.Fatal("revocation exceeded 1s")
				}
				if uses, readers := b.state(); uses != 0 || readers != 0 || h.files.DownloadSessions() != 0 || h.authority.Sessions() != 0 {
					t.Fatal("retained", uses, readers, h.files.DownloadSessions(), h.authority.Sessions())
				}
				for _, body := range running {
					if _, err := io.Copy(io.Discard, body); err == nil {
						t.Fatal("a revoked download completed")
					}
				}
				res, body := openDownload(t, p.client(), http.MethodGet, location, cookie)
				refusal, _ := io.ReadAll(body)
				invalidSession(t, "after the revocation", res, refusal)
			})
		})
	}
}

// Task: TASK-0551 AC-02 (S-08)
func TestBackupSessionLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		b, token := withExport(t, h, 1<<20)
		p := h.pipe()
		defer drainBubble()
		location, cookie := exchangeBackup(t, p.client(), "http://daemon", b, token)
		get := func(method string) (response, io.ReadCloser) {
			t.Helper()
			return openDownload(t, p.client(), method, location, cookie)
		}
		limited := func(what string) {
			t.Helper()
			res, body := get(http.MethodGet)
			_ = body.Close()
			if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" {
				t.Fatal(what, res.StatusCode, res.Header)
			}
		}
		var running []io.ReadCloser
		for range BackupSessionDownloads {
			res, body := get(http.MethodGet)
			if res.StatusCode != http.StatusOK {
				t.Fatal(res.StatusCode)
			}
			running = append(running, body)
		}
		limited("one more response of the token")
		if res, _ := get(http.MethodHead); res.StatusCode != http.StatusOK {
			t.Fatal("HEAD", res.StatusCode)
		}
		for _, body := range running {
			_ = body.Close()
		}
		synctest.Sleep(time.Minute)
		// The server's and the address's limits hold for sessions too.
		var held []func()
		for range DownloadsPerServer {
			release, ok := h.files.slot(h.files.downs, &h.files.downsAll, h.serverID, DownloadsPerServer, DownloadsPerNode)
			if !ok {
				t.Fatal("a finished response kept its slot")
			}
			held = append(held, release)
		}
		limited("server")
		for _, release := range held {
			release()
		}
		ip, err := clientIP((addressedConn{}).RemoteAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		h.files.mu.Lock()
		h.files.ipActive[ip] = RequestsPerIP
		h.files.mu.Unlock()
		limited("address")
		h.files.mu.Lock()
		delete(h.files.ipActive, ip)
		h.files.mu.Unlock()
		res, body := get(http.MethodGet)
		got, err := io.ReadAll(body)
		if err != nil || !bytes.Equal(got, b.content) {
			t.Fatal("after the limits", res.StatusCode, len(got), err)
		}
		synctest.Wait()
		if pre, reqs, writes, downs := h.files.Active(); pre+reqs+writes+downs != 0 {
			t.Fatal("leak", pre, reqs, writes, downs)
		}
	})
}

// HEAD takes no slot and no read budget, so the requests of a session have a
// rate of their own.
//
// Task: TASK-0551 AC-02 (S-08)
func TestBackupSessionRequestRate(t *testing.T) {
	h := newFilesHarness(t)
	at := time.Now()
	h.files.Now = func() time.Time { return at }
	b, token := withExport(t, h, 1000)
	location, cookie := exchangeBackup(t, h.start().Client(), h.start().URL, b, token)
	for i := range BackupSessionBurst {
		if res, _ := h.session(t, http.MethodHead, location, cookie); res.StatusCode != http.StatusOK {
			t.Fatal(i, res.StatusCode)
		}
	}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		if res, _ := h.session(t, method, location, cookie); res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" {
			t.Fatal(method, res.StatusCode, res.Header)
		}
	}
	at = at.Add(time.Second)
	for i := range BackupSessionRate {
		if res, _ := h.session(t, http.MethodHead, location, cookie); res.StatusCode != http.StatusOK {
			t.Fatal("after a second", i, res.StatusCode)
		}
	}
	if res, _ := h.session(t, http.MethodHead, location, cookie); res.StatusCode != http.StatusTooManyRequests {
		t.Fatal("over the rate", res.StatusCode)
	}
}

// exportBackends serves the exports of several backups.
type exportBackends []*exportBackend

func (l exportBackends) ExchangeExport(ctx context.Context, server, backupID, jti string) (*backup.Export, func(), error) {
	for _, b := range l {
		if b.backup == backupID {
			return b.ExchangeExport(ctx, server, backupID, jti)
		}
	}
	return nil, nil, runtime.Failure("not_found")
}

func (l exportBackends) OpenExport(id string) (backup.ExportReader, error) {
	for _, b := range l {
		if b.export.ID == id {
			return b.OpenExport(id)
		}
	}
	return nil, runtime.Failure("not_found")
}

// Two sessions of one server share the node's download limit.
//
// Task: TASK-0551 AC-02
func TestBackupSessionsOfAServerShareTheDownloadLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		first, firstToken := withExport(t, h, 512<<10)
		second, secondToken := withExport(t, h, 512<<10)
		second.export.ID, second.pace = "e2", first.pace
		first.export.LimitKiB, second.export.LimitKiB = 128, 128
		h.files.Exports = exportBackends{first, second}
		p := h.pipe()
		defer drainBubble()
		start := time.Now()
		var wg sync.WaitGroup
		for b, token := range map[*exportBackend]string{first: firstToken, second: secondToken} {
			location, cookie := exchangeBackup(t, p.client(), "http://daemon", b, token)
			_, body := openDownload(t, p.client(), http.MethodGet, location, cookie)
			wg.Go(func() {
				if got, err := io.ReadAll(body); err != nil || !bytes.Equal(got, b.content) {
					t.Error(len(got), err)
				}
			})
		}
		wg.Wait()
		if took := time.Since(start); took < 7*time.Second || took > 9*time.Second {
			t.Fatal("twice 512 KiB at 128 KiB/s took", took)
		}
	})
}

// The node's download limit holds for the whole session, however many
// ranges it uses at once.
//
// Task: TASK-0551 AC-02
func TestBackupSessionKeepsTheDownloadLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		b, token := withExport(t, h, 1<<20)
		b.export.LimitKiB = 128
		p := h.pipe()
		defer drainBubble()
		location, cookie := exchangeBackup(t, p.client(), "http://daemon", b, token)
		start := time.Now()
		var wg sync.WaitGroup
		for _, spec := range []string{"bytes=0-524287", "bytes=524288-"} {
			_, body := openDownload(t, p.client(), http.MethodGet, location, cookie, header("Range", spec))
			wg.Go(func() {
				if n, err := io.Copy(io.Discard, body); err != nil || n != 512<<10 {
					t.Error(n, err)
				}
			})
		}
		wg.Wait()
		if took := time.Since(start); took < 7*time.Second || took > 9*time.Second {
			t.Fatal("1 MiB at 128 KiB/s took", took)
		}
	})
}
