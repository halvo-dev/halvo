package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
)

// AC: SPEC-0006 AC-50
func TestAttackRestoreRefusesEveryOldWriteTokenBeforeRoot(t *testing.T) {
	for _, ep := range datapath.Endpoints() {
		if ep.Scope != datapath.ScopeFilesWrite {
			continue
		}
		t.Run(ep.OperationID, func(t *testing.T) {
			h := newFilesHarness(t)
			token := writeToken(h) // issued before the fence
			h.files.WriteFenced = func(_ context.Context, id string) bool { return id == h.serverID }
			code, body := sendReq(t, h, endpointRequest(t, h, ep, token))
			if code != http.StatusConflict || !strings.Contains(body, "server_restoring") || h.roots.acquisitions.Load() != 0 {
				t.Fatalf("%d %s roots=%d", code, body, h.roots.acquisitions.Load())
			}
		})
	}
}

// AC: SPEC-0006 AC-50
func TestRestoreFenceAllowsReadsAndCompletionReusesToken(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "original")
	fenced := true
	h.files.WriteFenced = func(context.Context, string) bool { return fenced }
	res, body := h.do(http.MethodGet, "/content?path=a.txt", readToken(h), nil)
	if res.StatusCode != http.StatusOK || string(body) != "original" {
		t.Fatal(res.StatusCode, string(body))
	}
	token := writeToken(h)
	fenced = false
	res, body = h.do(http.MethodPut, "/content?path=new.txt&mode=create", token, strings.NewReader("x"), header("Content-Type", "application/octet-stream"))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, string(body))
	}
}
