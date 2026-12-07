package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// fakeReceiver is the target service: one claimed transfer.
type fakeReceiver struct {
	transferID, serverID, jti string
	calls                     atomic.Int64
	fn                        func(io.Reader) error
}

func (f *fakeReceiver) Claimed(id string) (string, string, bool) {
	if id != f.transferID {
		return "", "", false
	}
	return f.serverID, f.jti, true
}

func (f *fakeReceiver) Receive(_ context.Context, id string, body io.Reader, _ func()) error {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(body)
	}
	_, err := io.Copy(io.Discard, body)
	return err
}

// jtiOf reads a token's jti (test side only; the daemon verifies first).
func jtiOf(t testing.TB, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("not a JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		ID string `json:"jti"`
	}
	if err = json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func streamRequest(t testing.TB, h *filesHarness, transferID, token string, body io.Reader) *http.Request {
	t.Helper()
	ep := datapath.PeerEndpoints()[0]
	req, err := http.NewRequestWithContext(context.Background(), ep.Method, h.start().URL+strings.ReplaceAll(ep.Path, "{transfer_id}", transferID), body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

// The peer endpoint is a node-to-node transfer route outside the browser
// File API (gen/datapath, TASK-0103).
func TestStreamTransferIsThePeerEndpoint(t *testing.T) {
	peers := datapath.PeerEndpoints()
	if len(peers) != 1 || peers[0].OperationID != "streamTransfer" || peers[0].Scope != datapath.ScopeTransfer || peers[0].RouteClass != datapath.RouteTransfer {
		t.Fatalf("peer endpoints = %+v", peers)
	}
	for _, ep := range datapath.Endpoints() {
		if ep.Scope == datapath.ScopeTransfer {
			t.Fatalf("%s: scope transfer in the browser File API", ep.OperationID)
		}
	}
}

// S-02 (TASK-0103 forward note): every NegativeCases case of scope transfer
// (every other scope and every malformed token) is 401 before any body byte
// is read and before the receiver runs; the control token is accepted.
func TestS02NegativeTableStreamTransfer(t *testing.T) {
	fixture, err := tokens.NegativeCases(tokens.ScopeTransfer)
	if err != nil {
		t.Fatal(err)
	}
	h := newFilesHarness(t, withFixture(fixture))
	recv := &fakeReceiver{transferID: ids.New(ids.Transfer), serverID: fixture.ServerID, jti: jtiOf(t, fixture.Valid.Reveal())}
	h.files.Transfers = recv
	if len(fixture.Cases) < 10 {
		t.Fatalf("only %d negative cases", len(fixture.Cases))
	}
	for _, c := range fixture.Cases {
		if !headerSafe(c.Token.Reveal()) {
			if _, err := h.files.Verifier.Verify(c.Token.Reveal(), tokens.ScopeTransfer, fixture.ServerID); err == nil {
				t.Fatalf("%s: verifier accepted it", c.Name)
			}
			continue
		}
		h.bodyBytes.Store(0)
		status, body := sendReq(t, h, streamRequest(t, h, recv.transferID, c.Token.Reveal(), bytes.NewReader(make([]byte, 4096))))
		want := `"token_invalid"`
		if c.Expired {
			want = `"token_expired"`
		}
		if status != http.StatusUnauthorized || !strings.Contains(body, want) {
			t.Fatalf("%s: %d %s, want 401 %s", c.Name, status, body, want)
		}
		if n := h.bodyBytes.Load(); n != 0 || recv.calls.Load() != 0 {
			t.Fatalf("%s: %d body bytes read, %d receives", c.Name, n, recv.calls.Load())
		}
	}
	status, body := sendReq(t, h, streamRequest(t, h, recv.transferID, fixture.Valid.Reveal(), bytes.NewReader([]byte("x"))))
	if status != http.StatusNoContent || recv.calls.Load() != 1 {
		t.Fatalf("valid control token: %d %s", status, body)
	}
}

// T-X01, D11: the target accepts a stream only for a transfer it claimed,
// only for the claimed server and only with the claim's jti; a browser
// request (any Origin) is refused without CORS; nothing is read before.
func TestStreamTransferBinding(t *testing.T) {
	h := newFilesHarness(t)
	valid := h.token(tokens.ScopeTransfer)
	recv := &fakeReceiver{transferID: ids.New(ids.Transfer), serverID: h.serverID, jti: jtiOf(t, valid)}
	h.files.Transfers = recv
	other := h.tokenFor(tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: ids.New(ids.Server), Scope: tokens.ScopeTransfer, AuthVersion: 1, GrantGeneration: 1})
	for name, tc := range map[string]struct {
		transferID, token, origin, code string
		status                          int
	}{
		"another jti":      {recv.transferID, h.token(tokens.ScopeTransfer), "", `"token_invalid"`, 401},
		"another server":   {recv.transferID, other, "", `"token_invalid"`, 401},
		"another transfer": {ids.New(ids.Transfer), valid, "", `"token_invalid"`, 401},
		"files scope":      {recv.transferID, h.token(tokens.ScopeFilesWrite, tokens.PermFilesCreate), "", `"token_invalid"`, 401},
		"no token":         {recv.transferID, "", "", `"token_invalid"`, 401},
		"browser":          {recv.transferID, valid, panelOrigin, `"cross_origin_rejected"`, 403},
		"bad id":           {"trf_bad", valid, "", `"validation_failed"`, 422},
	} {
		h.bodyBytes.Store(0)
		req := streamRequest(t, h, tc.transferID, tc.token, bytes.NewReader(make([]byte, 1<<20)))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != tc.status || !strings.Contains(string(b), tc.code) {
			t.Fatalf("%s: %d %s", name, res.StatusCode, b)
		}
		if res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s: CORS header on a node-to-node route", name)
		}
		if h.bodyBytes.Load() != 0 || recv.calls.Load() != 0 {
			t.Fatalf("%s: work before the binding check", name)
		}
	}
}

// D35(3), D47(2): the token is checked at request start only, so a data
// section that lasts longer than tokens.DataPathLifetime before the
// repository section starts, in the same request, succeeds.
func TestStreamTransferOutlastsTheToken(t *testing.T) {
	h := newFilesHarness(t)
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	verifier, err := tokens.NewDataPathVerifier(h.nodeID, h.keys, clock)
	if err != nil {
		t.Fatal(err)
	}
	h.files.Verifier = verifier
	token := h.token(tokens.ScopeTransfer)
	dataDone := make(chan struct{})
	resume := make(chan struct{})
	recv := &fakeReceiver{transferID: ids.New(ids.Transfer), serverID: h.serverID, jti: jtiOf(t, token), fn: func(body io.Reader) error {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(body, buf); err != nil || string(buf) != "data:" {
			return transfer.StreamError{Code: "validation_failed"}
		}
		close(dataDone)
		<-resume
		rest, err := io.ReadAll(body)
		if err != nil || string(rest) != "repository" {
			return transfer.StreamError{Code: "validation_failed"}
		}
		return nil
	}}
	h.files.Transfers = recv
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		res, err := http.DefaultClient.Do(streamRequest(t, h, recv.transferID, token, pr))
		if err != nil {
			done <- 0
			return
		}
		_ = res.Body.Close()
		done <- res.StatusCode
	}()
	_, _ = pw.Write([]byte("data:"))
	<-dataDone
	mu.Lock()
	now = now.Add(tokens.DataPathLifetime + time.Minute)
	mu.Unlock()
	if _, err = verifier.Verify(token, tokens.ScopeTransfer, h.serverID); err == nil {
		t.Fatal("the token did not expire on the test clock")
	}
	close(resume)
	_, _ = pw.Write([]byte("repository"))
	_ = pw.Close()
	if status := <-done; status != http.StatusNoContent {
		t.Fatalf("stream past the token lifetime: %d", status)
	}
}

// The receiver's refusal codes reach the source as their catalog statuses.
func TestStreamTransferRefusalStatus(t *testing.T) {
	h := newFilesHarness(t)
	for code, status := range map[string]int{"transfer_target_insufficient": 507, "validation_failed": 422, "transfer_verification_failed": 422, "conflict": 409, "archive_limit_exceeded": 422} {
		token := h.token(tokens.ScopeTransfer)
		h.files.Transfers = &fakeReceiver{transferID: ids.New(ids.Transfer), serverID: h.serverID, jti: jtiOf(t, token), fn: func(io.Reader) error { return transfer.StreamError{Code: code} }}
		recv := h.files.Transfers.(*fakeReceiver)
		res, err := http.DefaultClient.Do(streamRequest(t, h, recv.transferID, token, bytes.NewReader([]byte("x"))))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != status || !strings.Contains(string(b), `"`+code+`"`) {
			t.Fatalf("%s: %d %s", code, res.StatusCode, b)
		}
	}
}

// D35(5): while a transfer fences the source, every files.write request is
// 409 server_transferring before any root is acquired; reads still work.
func TestTransferFenceRefusesWrites(t *testing.T) {
	for _, ep := range datapath.Endpoints() {
		if ep.Scope != datapath.ScopeFilesWrite {
			continue
		}
		t.Run(ep.OperationID, func(t *testing.T) {
			h := newFilesHarness(t)
			h.write("a.txt", "x")
			h.files.TransferFenced = func(_ context.Context, id string) bool { return id == h.serverID }
			code, body := sendReq(t, h, endpointRequest(t, h, ep, writeToken(h)))
			if code != http.StatusConflict || !strings.Contains(body, "server_transferring") || h.roots.acquisitions.Load() != 0 {
				t.Fatalf("%d %s roots=%d", code, body, h.roots.acquisitions.Load())
			}
			if res, b := h.do(http.MethodGet, "/content?path=a.txt", readToken(h), nil); res.StatusCode != http.StatusOK || string(b) != "x" {
				t.Fatal(res.StatusCode, string(b))
			}
		})
	}
}
