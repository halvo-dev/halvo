package api

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

type backupUnreadBody struct{ t *testing.T }

func (b backupUnreadBody) Read([]byte) (int, error) {
	b.t.Error("backup handler read the body after middleware")
	return 0, io.ErrUnexpectedEOF
}
func (backupUnreadBody) Close() error { return nil }

func TestBackupDownloadWithoutGrantTouchesNothing(t *testing.T) {
	// No verifier, authority, root registry, store or operation service: the
	// missing-grant refusal must require none and must not read the request.
	f := &Files{}
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	r.Body = backupUnreadBody{t}
	f.downloadBackup(&request{w: w, r: r})
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"not_found"`) {
		t.Fatalf("missing grant: %d %s", w.Code, w.Body)
	}
}

func TestBackupDownloadExactScopeCheck(t *testing.T) {
	h := newFilesHarness(t)
	ep, ok := datapath.Lookup("downloadBackup")
	if !ok {
		t.Fatal("missing endpoint")
	}
	for _, scope := range tokens.Scopes() {
		req := endpointRequest(t, h, ep, h.token(scope, tokens.AllowedPerms(scope)...))
		status, body := sendReq(t, h, req)
		want := http.StatusUnauthorized
		if scope == tokens.ScopeBackupDownload {
			want = http.StatusNotFound
		}
		if status != want {
			t.Errorf("scope %s: %d %s, want %d", scope, status, body, want)
		}
		if h.roots.acquisitions.Load() != 0 {
			t.Fatal("backup handler acquired a file root")
		}
	}
}

type backupDownloadBackend struct {
	block   bool
	entered chan struct{}
}

func backupFormRequest(t *testing.T, h *filesHarness, token string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://daemon/api/servers/"+h.serverID+"/backups/"+ids.New(ids.Backup)+"/download", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func (b backupDownloadBackend) Download(ctx context.Context, server, backup, jti string, w io.Writer, header func(string), _ func()) error {
	if jti == "" || server == "" || backup == "" {
		return io.ErrUnexpectedEOF
	}
	header(server + "-" + backup + ".tar.gz")
	if b.block {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(b.entered)
		<-ctx.Done()
		return ctx.Err()
	}
	gz := gzip.NewWriter(w)
	if _, err := io.WriteString(gz, "snapshot"); err != nil {
		return err
	}
	return gz.Close()
}

// AC: SPEC-0006 AC-52
// AC: SPEC-0006 AC-39
func TestBackupDownloadFormNavigationAndQueryTokenIgnored(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Backups = backupDownloadBackend{}
	ep, _ := datapath.Lookup("downloadBackup")
	req := endpointRequest(t, h, ep, h.token(tokens.ScopeBackupDownload))
	req.Header.Set("Origin", "null")
	req.Header.Set("Range", "bytes=0-3")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/gzip" || !strings.HasSuffix(res.Header.Get("Content-Disposition"), ".tar.gz") || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Accept-Ranges") != "" || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal(res.StatusCode, res.Header)
	}
	gz, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(gz)
	if err != nil || string(got) != "snapshot" {
		t.Fatal(string(got), err)
	}
	_ = gz.Close()
	req = endpointRequest(t, h, ep, "")
	req.URL.RawQuery = "token=" + h.token(tokens.ScopeBackupDownload)
	status, body := sendReq(t, h, req)
	if status != http.StatusUnauthorized || !strings.Contains(body, "token_invalid") {
		t.Fatal(status, body)
	}
}

// AC: SPEC-0006 AC-52
func TestBackupDownloadRevocationAndAuthorizationLease(t *testing.T) {
	for _, kind := range []string{"user", "server", "stale"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newFilesHarness(t)
				entered := make(chan struct{})
				h.files.Backups = backupDownloadBackend{block: true, entered: entered}
				p := h.pipe()
				defer drainBubble()
				req := backupFormRequest(t, h, h.token(tokens.ScopeBackupDownload))
				res, err := p.client().Do(req)
				if err != nil || res.StatusCode != http.StatusOK {
					t.Fatal(res, err)
				}
				<-entered
				start := time.Now()
				if kind == "stale" {
					h.authority.Disconnected(time.Now())
					synctest.Sleep(120 * time.Second)
				} else {
					e := store.RevocationEntry{Seq: 1, UserID: h.userID, AuthVersion: 2}
					if kind == "server" {
						e = store.RevocationEntry{Seq: 1, ServerID: h.serverID, GrantGeneration: 2}
					}
					if err = h.authority.Apply(t.Context(), []store.RevocationEntry{e}, 0, nil); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				if _, err = io.Copy(io.Discard, res.Body); err == nil {
					t.Fatal("revoked backup stream completed")
				}
				_ = res.Body.Close()
				if kind != "stale" && time.Since(start) > time.Second {
					t.Fatal("revocation exceeded 1s")
				}
				if h.authority.Sessions() != 0 {
					t.Fatal("session retained")
				}
			})
		})
	}
}

type backupRefusalBackend struct{ code string }

func (b backupRefusalBackend) Download(context.Context, string, string, string, io.Writer, func(string), func()) error {
	return runtime.Failure(b.code)
}
func TestBackupDownloadAdmissionFailureReturnsProblem(t *testing.T) {
	for _, tt := range []struct {
		code    string
		status  int
		problem string
	}{{"backup_repository_busy", http.StatusConflict, "server_not_ready"}, {"host_requirement_failed", http.StatusInternalServerError, "internal"}, {"backup_failed", http.StatusInternalServerError, "internal"}} {
		t.Run(tt.code, func(t *testing.T) {
			h := newFilesHarness(t)
			h.files.Backups = backupRefusalBackend{tt.code}
			ep, _ := datapath.Lookup("downloadBackup")
			req := endpointRequest(t, h, ep, h.token(tokens.ScopeBackupDownload))
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err != nil || res.StatusCode != tt.status || res.Header.Get("Content-Type") != "application/problem+json" || res.Header.Get("Content-Disposition") != "" || !strings.Contains(string(body), tt.problem) {
				t.Fatal(res.StatusCode, res.Header, string(body), err)
			}
		})
	}
}
