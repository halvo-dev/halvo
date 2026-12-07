package api

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func downloadRequest(t testing.TB, h *filesHarness, token, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://daemon/api/servers/"+h.serverID+"/fs/download", strings.NewReader(url.Values{"token": {token}, "path": {path}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func zipBytes(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.Create("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("a"))
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// AC-30: within 1 s of a revocation a running download is reset, a
// running upload is not published, and new requests with the old av get
// session_revoked; a token whose av equals the watermark passes.
// AC: SPEC-0003 AC-30
func TestRevocationEndsTransfersWithinOneSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		p := h.pipe()
		defer drainBubble()
		h.write("big.bin", strings.Repeat("x", 8<<20))
		h.reconcile()
		res, err := p.client().Do(downloadRequest(t, h, readToken(h), "big.bin"))
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatal(err, res.StatusCode)
		}
		// The client holds the body unread; an upload stalls mid-body.
		upload := p.raw(nil)
		go func() {
			_, _ = upload.Write([]byte(rawRequest("PUT", "/api/servers/"+h.serverID+"/fs/content?path=up.bin&mode=create", map[string]string{"Authorization": "Bearer " + writeToken(h), "Content-Type": "application/octet-stream", "Content-Length": "100"}, "part")))
		}()
		synctest.Wait()
		start := time.Now()
		if err = h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, err = io.Copy(io.Discard, res.Body); err == nil {
			t.Fatal("download completed after the revocation")
		}
		_ = res.Body.Close()
		if time.Since(start) > time.Second {
			t.Fatal("download not reset within 1 s", time.Since(start))
		}
		if _, err = os.Lstat(filepath.Join(h.data, "up.bin")); !os.IsNotExist(err) {
			t.Fatal("revoked upload published")
		}
		_ = upload.Close()
		stale := mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/entries?path=.", h.token(tokens.ScopeFilesRead), "")
		res, err = p.client().Do(stale)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "session_revoked") {
			t.Fatal("old av accepted", res.StatusCode, string(b))
		}
		current := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesRead, AuthVersion: 2, GrantGeneration: 1})
		res, err = p.client().Do(mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/entries?path=.", current, ""))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatal("av equal to the watermark refused", res.StatusCode)
		}
		synctest.Wait()
		if h.authority.Sessions() != 0 || h.roots.held.Load() != 0 {
			t.Fatal("sessions or roots left", h.authority.Sessions(), h.roots.held.Load())
		}
	})
}

// AC-31: with NodeLink down for more than 15 min a running download and a
// running extract stop at 120 s with authorization_unavailable (download
// reset, operation cleaning → failed); new requests are refused; the
// revocation committed during the outage is applied from the next Hello
// before any request is accepted, and old-av tokens are then rejected.
// AC: SPEC-0003 AC-31
func TestLinkDownStopsTransfersAndOperationsAtTheOfflineBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		p := h.pipe()
		defer drainBubble()
		h.write("big.bin", strings.Repeat("x", 8<<20))
		h.write("a.zip", string(zipBytes(t)))
		h.reconcile()
		release := make(chan struct{})
		final := make(chan *store.FileOperation, 1)
		h.ops.Hook = func(point string, op *store.FileOperation) error {
			switch point {
			case "started":
				<-release // the extraction is running when the bound passes
			case "final":
				final <- op
			}
			return nil
		}
		res, err := p.client().Do(downloadRequest(t, h, readToken(h), "big.bin"))
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatal(err)
		}
		ex, err := p.client().Do(mustRequest(t, http.MethodPost, "http://daemon/api/servers/"+h.serverID+"/fs/extractions", writeToken(h), `{"path":"a.zip","destination":"out"}`))
		if err != nil {
			t.Fatal(err)
		}
		op := decodeJSON[daemonapi.FileOperation](t, mustRead(t, ex))
		_ = ex.Body.Close()
		if ex.StatusCode != http.StatusAccepted || op.State != "queued" {
			t.Fatal("extract", ex.StatusCode, op)
		}
		synctest.Wait()
		down := time.Now()
		h.authority.Disconnected(time.Now())
		synctest.Sleep(revocation.Grace - time.Second)
		select {
		case <-final:
			t.Fatal("operation ended within the grace")
		default:
		}
		synctest.Sleep(time.Second)
		if _, err = io.Copy(io.Discard, res.Body); err == nil {
			t.Fatal("download survived the offline bound")
		}
		_ = res.Body.Close()
		if d := time.Since(down); d != revocation.Grace {
			t.Fatal("stopped at", d)
		}
		close(release)
		done := <-final
		if done.State != store.OpFailed || done.ErrorType != "authorization_unavailable" {
			t.Fatal("extract", done.State, done.ErrorType)
		}
		synctest.Sleep(15 * time.Minute)
		res, err = p.client().Do(mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/entries?path=.", h.token(tokens.ScopeFilesRead), ""))
		if err != nil {
			t.Fatal(err)
		}
		b := mustRead(t, res)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "authorization_unavailable") || res.Header.Get("Retry-After") == "" {
			t.Fatal("new request while stale", res.StatusCode, string(b))
		}
		// The next Hello: its revocations are applied, then the state is fresh.
		if err = h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 1, nil); err != nil {
			t.Fatal(err)
		}
		h.authority.HelloApplied()
		res, err = p.client().Do(mustRequest(t, http.MethodGet, "http://daemon/api/servers/"+h.serverID+"/fs/entries?path=.", h.token(tokens.ScopeFilesRead), ""))
		if err != nil {
			t.Fatal(err)
		}
		b = mustRead(t, res)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), "session_revoked") {
			t.Fatal("old av after the Hello", res.StatusCode, string(b))
		}
	})
}

func mustRead(t testing.TB, res *http.Response) []byte {
	t.Helper()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// AC-30: the console is registered after auth (IgnoreStale, D27 (4): the
// revocation unit test shows staleness leaves it open) and closed with
// session_revoked (4401) by a matching revocation; register-then-check at
// console auth refuses an old av.
// AC: SPEC-0003 AC-30
func TestConsoleClosedByRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		db, err := store.Open(context.Background(), t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		authority, err := revocation.New(context.Background(), db, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer authority.Close()
		h.handler.Authority = authority
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, nil)
		if authority.Sessions() != 1 {
			t.Fatal("console not registered")
		}
		if err = authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		m := read(t, c)
		if e, ok := m.(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeSessionRevoked {
			t.Fatal(m)
		}
		if _, _, err = c.Read(context.Background()); websocket.CloseStatus(err) != 4401 {
			t.Fatal("close code", err)
		}
		// A new connection with the old av is refused at auth.
		c2 := h.dial(t)
		defer func() { _ = c2.CloseNow() }()
		send(t, c2, ws.ClientAuth{Token: h.token(t, nil).Reveal()})
		if e, ok := read(t, c2).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeSessionRevoked {
			t.Fatal("old av accepted at console auth")
		}
	})
}
