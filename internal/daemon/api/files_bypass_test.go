package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func (h *filesHarness) bypassToken(scope tokens.Scope, lifetime time.Duration, perms ...string) string {
	return h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: scope, Perms: perms,
		AuthVersion: 1, GrantGeneration: 1, DenylistBypass: true, Lifetime: lifetime})
}

// Review L4, SPEC-0014 D36: the dlb bypass reaches the download session
// (exchange and every GET), the pull target and a queued compress; each
// next to its refusal without dlb.
func TestDenylistBypassSessionPullAndFileOperations(t *testing.T) {
	p := newPullHarness(t, fileops.PullConfig{}, withDenylist("secret.yml", "denied.jar"))
	h := p.filesHarness
	h.write("secret.yml", "token: x")

	// Download session.
	if res, b := h.do(http.MethodPost, "/download-sessions", "", sessionForm(readToken(h), "secret.yml"), header("Content-Type", formContent)); res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "file_denied") {
		t.Fatal("session without dlb", res.StatusCode, string(b))
	}
	bypassRead := h.bypassToken(tokens.ScopeFilesRead, DownloadTokenLifetime, tokens.PermFilesReadContent)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, h.url("/download-sessions"), strings.NewReader(url.Values{"token": {bypassRead}, "path": {"secret.yml"}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", formContent)
	client := h.start().Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || len(res.Cookies()) != 1 {
		t.Fatal("session exchange with dlb", res.StatusCode)
	}
	got, body := h.session(t, http.MethodGet, res.Header.Get("Location"), res.Cookies()[0])
	if got.StatusCode != http.StatusOK || string(body) != "token: x" {
		t.Fatal("session GET with dlb", got.StatusCode, string(body))
	}

	// Pull into a denied name.
	pull := func(token string) (response, []byte) {
		return h.do(http.MethodPost, "/pulls", token, strings.NewReader(fmt.Sprintf(`{"url":"%s/dl/file.jar","directory":".","filename":"denied.jar","use_header_name":false,"foreground":true}`, p.source.URL)))
	}
	if res, b := pull(writeToken(h)); res.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "file_denied") {
		t.Fatal("pull without dlb", res.StatusCode, string(b))
	}
	r, b := pull(h.bypassToken(tokens.ScopeFilesWrite, 0, tokens.PermFilesCreate))
	if op := decodeJSON[daemonapi.FileOperation](t, b); r.StatusCode != http.StatusAccepted || op.State != "succeeded" {
		t.Fatal("pull with dlb", r.StatusCode, string(b))
	}

	// A queued compress of a denied file.
	compress := func(token, dest string) *store.FileOperation {
		res, b := h.do(http.MethodPost, "/archives", token, strings.NewReader(fmt.Sprintf(`{"paths":["secret.yml"],"destination":%q,"format":"zip"}`, dest)))
		if res.StatusCode != http.StatusAccepted {
			t.Fatal("compress", res.StatusCode, string(b))
		}
		return p.wait(t, decodeJSON[daemonapi.FileOperation](t, b).Id)
	}
	if op := compress(writeToken(h), "a.zip"); op.State != store.OpFailed || op.ErrorType != "file_denied" {
		t.Fatalf("compress without dlb %+v", op)
	}
	if op := compress(h.bypassToken(tokens.ScopeFilesWrite, 0, tokens.PermFilesArchive, tokens.PermFilesReadContent, tokens.PermFilesCreate), "b.zip"); op.State != store.OpSucceeded {
		t.Fatalf("compress with dlb %+v", op)
	}
}
