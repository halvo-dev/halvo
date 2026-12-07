package api

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// SPEC-0003 D52 invariant: every route that accepts Origin: null is a form
// route bound to one use: in singleUse (a fresh single-use token of at most
// DownloadTokenLifetime) or downloadBackup (the jti of its prepared backup
// grant). The list is explicit; no other route takes null.
func TestNullOriginRoutesAreBoundToOneUse(t *testing.T) {
	want := []string{"createDownloadSession", "downloadArchive", "downloadBackup", "downloadFile"}
	var got []string
	for _, ep := range append(datapath.Endpoints(), datapath.SessionEndpoints()...) {
		if !nullOrigin(ep.OperationID) {
			continue
		}
		got = append(got, ep.OperationID)
		if ep.CredentialFormField == "" || ep.Method != http.MethodPost {
			t.Errorf("%s takes Origin: null but is no form POST", ep.OperationID)
		}
		if !singleUse(ep.OperationID) && ep.OperationID != "downloadBackup" {
			t.Errorf("%s takes Origin: null without a single-use binding", ep.OperationID)
		}
	}
	slices.Sort(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("null-origin routes %v, want %v", got, want)
	}
}

// Each single-use null route accepts Origin: null with a fresh single-use
// token and refuses a reused, expired, over-long-lived or missing one; a
// foreign origin is refused everywhere.
func TestNullOriginSingleUseRoutes(t *testing.T) {
	for _, id := range []string{"downloadFile", "createDownloadSession", "downloadArchive"} {
		t.Run(id, func(t *testing.T) {
			h := newFilesHarness(t)
			h.write("a.txt", "content")
			ep, _ := datapath.Lookup(id)
			send := func(token, origin string) (int, string) {
				req := endpointRequest(t, h, ep, token)
				if origin != "" {
					req.Header.Set("Origin", origin)
				}
				return sendReq(t, h, req)
			}
			token := readToken(h)
			if status, body := send(token, "null"); status >= 400 {
				t.Fatalf("fresh token with Origin: null: %d %s", status, body)
			}
			if status, body := send(token, "null"); status != http.StatusUnauthorized || !strings.Contains(body, "token_invalid") {
				t.Fatalf("reused token: %d %s", status, body)
			}
			long := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesRead,
				Perms: []string{tokens.PermFilesReadContent}, AuthVersion: 1, GrantGeneration: 1, Lifetime: 2 * DownloadTokenLifetime})
			if status, body := send(long, "null"); status != http.StatusUnauthorized || !strings.Contains(body, "token_invalid") {
				t.Fatalf("token issued for longer than 60 s: %d %s", status, body)
			}
			expired, _, err := h.signer.Sign(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeFilesRead,
				Perms: []string{tokens.PermFilesReadContent}, AuthVersion: 1, GrantGeneration: 1, Lifetime: DownloadTokenLifetime}, time.Now().Add(-10*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if status, body := send(expired.Reveal(), "null"); status != http.StatusUnauthorized || !strings.Contains(body, "token_expired") {
				t.Fatalf("expired token: %d %s", status, body)
			}
			if status, body := send("", "null"); status != http.StatusUnauthorized && status != http.StatusBadRequest {
				t.Fatalf("missing token: %d %s", status, body)
			}
			if status, body := send(readToken(h), "https://evil.example"); status != http.StatusForbidden || !strings.Contains(body, "cross_origin_rejected") {
				t.Fatalf("foreign origin: %d %s", status, body)
			}
		})
	}
}

// grantBackend serves only the prepared grant's jti (downloadBackup's
// one-use binding, SPEC-0006 D57/D82).
type grantBackend struct{ jti string }

func (b grantBackend) Download(_ context.Context, _, _, jti string, w io.Writer, header func(string), _ func()) error {
	if jti != b.jti {
		return runtime.Failure("not_found")
	}
	header("backup.tar.gz")
	_, err := io.WriteString(w, "snapshot")
	return err
}

func TestNullOriginBackupDownloadIsBoundToItsGrant(t *testing.T) {
	h := newFilesHarness(t)
	tok, claims, err := h.signer.Sign(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.ScopeBackupDownload, AuthVersion: 1, GrantGeneration: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.files.Backups = grantBackend{jti: claims.ID}
	ep, _ := datapath.Lookup("downloadBackup")
	send := func(token, origin string) (int, string) {
		req := endpointRequest(t, h, ep, token)
		req.Header.Set("Origin", origin)
		return sendReq(t, h, req)
	}
	if status, body := send(tok.Reveal(), "null"); status != http.StatusOK {
		t.Fatalf("grant token with Origin: null: %d %s", status, body)
	}
	if status, body := send(h.token(tokens.ScopeBackupDownload), "null"); status != http.StatusNotFound {
		t.Fatalf("token without the grant: %d %s", status, body)
	}
	if status, body := send(tok.Reveal(), "https://evil.example"); status != http.StatusForbidden || !strings.Contains(body, "cross_origin_rejected") {
		t.Fatalf("foreign origin: %d %s", status, body)
	}
}
