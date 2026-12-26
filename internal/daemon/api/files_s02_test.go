package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/datapath"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// endpointRequest builds a well-formed request for an endpoint of
// gen/datapath, carrying token as its credential.
func endpointRequest(t testing.TB, h *filesHarness, ep datapath.Endpoint, token string) *http.Request {
	t.Helper()
	p := strings.ReplaceAll(ep.Path, "{server_id}", h.serverID)
	p = strings.ReplaceAll(p, "{operation_id}", ids.New(ids.FileOperation))
	p = strings.ReplaceAll(p, "{backup_id}", ids.New(ids.Backup))
	var body io.Reader
	contentType := "application/json"
	query := ""
	switch ep.OperationID {
	case "listEntries":
		query = "?path=."
	case "readContent":
		query = "?path=a.txt"
	case "getConsoleLog":
		query = "?tail=100"
	case "writeContent":
		query = "?path=new.txt&mode=create"
		body, contentType = strings.NewReader("hello"), "application/octet-stream"
	case "downloadBackup":
		body, contentType = strings.NewReader(url.Values{"token": {token}}.Encode()), "application/x-www-form-urlencoded"
	case "downloadFile":
		body, contentType = strings.NewReader(url.Values{"token": {token}, "path": {"a.txt"}}.Encode()), "application/x-www-form-urlencoded"
	// SPEC-0014 D34, D47 (TASK-0128, coordinator msg_168f567408fe): the two
	// new form-token routes.
	case "createDownloadSession":
		body, contentType = strings.NewReader(url.Values{"token": {token}, "path": {"a.txt"}}.Encode()), "application/x-www-form-urlencoded"
	case "downloadArchive":
		body, contentType = strings.NewReader(url.Values{"token": {token}, "root": {"."}, "paths": {"a.txt"}}.Encode()), "application/x-www-form-urlencoded"
	case "moveEntries":
		body = strings.NewReader(`{"items":[{"from":"a.txt","to":"b.txt"}]}`)
	case "deleteEntries":
		body = strings.NewReader(`{"paths":["a.txt"]}`)
	case "createDirectory":
		body = strings.NewReader(`{"path":"dir"}`)
	case "changeMode":
		body = strings.NewReader(`{"path":"a.txt","mode":"0600"}`)
	case "createArchive":
		body = strings.NewReader(`{"paths":["a.txt"],"destination":"a.zip","format":"zip"}`)
	case "extractArchive":
		body = strings.NewReader(`{"path":"a.zip","destination":"out"}`)
	}
	req, err := http.NewRequestWithContext(context.Background(), ep.Method, h.start().URL+p+query, body)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if ep.CredentialFormField == "" && token != "" {
		req.Header["Authorization"] = []string{"Bearer " + token}
	}
	return req
}

// sendReq writes req as raw HTTP/1.1 over TCP, so tokens with bytes no HTTP
// client would send (control characters) still reach the server.
func sendReq(t testing.TB, h *filesHarness, req *http.Request) (int, string) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", h.start().Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: daemon\r\nConnection: close\r\n", req.Method, req.URL.RequestURI())
	for k, vs := range req.Header {
		for _, v := range vs {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	if req.Method != http.MethodGet {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("\r\n")
	if _, err = conn.Write(append([]byte(b.String()), body...)); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func headerSafe(v string) bool {
	for _, c := range []byte(v) {
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

func TestTASK0508ConsoleTailBounds(t *testing.T) {
	fx, err := tokens.NegativeCases(tokens.ScopeConsoleRead)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, ok := datapath.Lookup("getConsoleLog")
	if !ok {
		t.Fatal("missing console log endpoint")
	}
	h := newFilesHarness(t, withFixture(fx))
	h.console().Line("console output")
	for _, query := range []string{"tail=0", "tail=-1", "tail=101", "tail=1000000", "tail=abc", "tail=", "tail=%zz", "tail=1&tail=2"} {
		req := endpointRequest(t, h, endpoint, fx.Valid.Reveal())
		req.URL.RawQuery = query
		status, body := sendReq(t, h, req)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, `"validation_failed"`) || !strings.Contains(body, `"/tail"`) {
			t.Errorf("%s: got %d %s, want 422 validation_failed at /tail", query, status, body)
		}
	}
	for _, query := range []string{"", "tail=1", "tail=100"} {
		req := endpointRequest(t, h, endpoint, fx.Valid.Reveal())
		req.URL.RawQuery = query
		if status, body := sendReq(t, h, req); status != http.StatusOK || body != `{"lines":["console output"]}` {
			t.Errorf("%q: got %d %s, want the retained line", query, status, body)
		}
	}
}

func withFixture(f tokens.NegativeFixture) harnessOption {
	return func(h *filesHarness) {
		h.fixture = &f
	}
}

// AC-23 (S-02): every endpoint of gen/datapath × every NegativeCases case of
// its scope (every other scope, perms not allowed for the scope, av and gg
// missing, 0, negative, non-integer, string, …) is 401 with zero root
// acquisitions, zero file opens and zero content bytes; no endpoint but
// downloadFile reads a body byte, and downloadFile reads at most its form.
// Every missing perm is 403, also without any acquisition.
// AC: SPEC-0003 AC-23
func TestS02NegativeTableFromGeneratedEndpoints(t *testing.T) {
	for _, ep := range datapath.Endpoints() {
		t.Run(ep.OperationID, func(t *testing.T) {
			fixture, err := tokens.NegativeCases(tokens.Scope(ep.Scope))
			if err != nil {
				t.Fatal(err)
			}
			h := newFilesHarness(t, withFixture(fixture))
			h.write("a.txt", "secret content")
			h.console().Line("secret content")
			if len(fixture.Cases) < 10 {
				t.Fatalf("only %d negative cases", len(fixture.Cases))
			}
			for _, c := range fixture.Cases {
				if ep.CredentialFormField == "" && !headerSafe(c.Token.Reveal()) {
					// A header cannot carry CR, LF or other control bytes
					// (the HTTP parser splits or refuses them); such a token
					// can only arrive in the download form, tested there.
					if _, err := h.files.Verifier.Verify(c.Token.Reveal(), tokens.Scope(ep.Scope), h.serverID); err == nil {
						t.Fatalf("%s: verifier accepted it", c.Name)
					}
					continue
				}
				h.bodyBytes.Store(0)
				status, body := sendReq(t, h, endpointRequest(t, h, ep, c.Token.Reveal()))
				want := `"token_invalid"`
				if c.Expired {
					want = `"token_expired"`
				}
				if status != http.StatusUnauthorized || !strings.Contains(body, want) {
					t.Fatalf("%s: %d %s, want 401 %s", c.Name, status, body, want)
				}
				if strings.Contains(body, "secret content") {
					t.Fatalf("%s: content leaked", c.Name)
				}
				if n := h.roots.acquisitions.Load(); n != 0 {
					t.Fatalf("%s: %d root acquisitions before verification", c.Name, n)
				}
				read := h.bodyBytes.Load()
				if ep.CredentialFormField == "" && read != 0 {
					t.Fatalf("%s: %d body bytes read before verification", c.Name, read)
				}
				if read > FormBodyLimit {
					t.Fatalf("%s: %d form bytes read", c.Name, read)
				}
			}
			// The control token is accepted: the fixture is wired correctly.
			status, body := sendReq(t, h, endpointRequest(t, h, ep, fixture.Valid.Reveal()))
			if ep.OperationID == "getConsoleLog" {
				if status != http.StatusOK || !strings.Contains(body, "secret content") || h.roots.acquisitions.Load() != 0 {
					t.Fatalf("console tail: %d %s, root acquisitions %d", status, body, h.roots.acquisitions.Load())
				}
				return
			}
			if singleUse(ep.OperationID) {
				// SPEC-0003 D52: the single-use form routes take only fresh
				// tokens (≤ DownloadTokenLifetime); the fixture's control
				// token lives the data-path lifetime, so the route refuses
				// it while the verifier accepts it (the wiring is right).
				if _, err := h.files.Verifier.Verify(fixture.Valid.Reveal(), tokens.Scope(ep.Scope), h.serverID); err != nil {
					t.Fatalf("control token not valid: %v", err)
				}
				if status != http.StatusUnauthorized || !strings.Contains(body, `"token_invalid"`) {
					t.Fatalf("long-lived control token on a single-use route: %d %s", status, body)
				}
				return
			}
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				t.Fatalf("valid control token refused: %d %s", status, body)
			}
		})
	}
}

func TestS02EveryMissingPermIsForbiddenBeforeAnyAccess(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "x")
	for _, ep := range datapath.Endpoints() {
		required := ep.Perms
		if ep.PermsParam != "" {
			required = ep.ParamPerms[0].Perms // mode=create in the request builder
		}
		for _, missing := range required {
			var perms []string
			for _, p := range tokens.AllowedPerms(tokens.Scope(ep.Scope)) {
				if p != string(missing) {
					perms = append(perms, p)
				}
			}
			h.roots.acquisitions.Store(0)
			h.bodyBytes.Store(0)
			req := tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: tokens.Scope(ep.Scope), Perms: perms, AuthVersion: 1, GrantGeneration: 1}
			if singleUse(ep.OperationID) {
				req.Lifetime = DownloadTokenLifetime
			}
			status, body := sendReq(t, h, endpointRequest(t, h, ep, h.tokenFor(req)))
			if status != http.StatusForbidden || !strings.Contains(body, `"forbidden"`) {
				t.Fatalf("%s without %s: %d %s", ep.OperationID, missing, status, body)
			}
			if h.roots.acquisitions.Load() != 0 || (ep.CredentialFormField == "" && h.bodyBytes.Load() != 0) {
				t.Fatalf("%s without %s: work before the perm check", ep.OperationID, missing)
			}
		}
	}
}
