package datapath_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/daemonapi"
	contract "github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// world is a panel with one node: it signs tokens and knows the node.
type world struct {
	t        testing.TB
	clock    *clock.Manual
	signer   *tokens.DataPathSigner
	verifier *tokens.DataPathVerifier
	logs     *paneltest.Logs
	client   *datapath.Client
	server   string
	user     string

	mu     sync.Mutex
	node   infra.Node
	spki   []byte
	tokens []string
	refuse error
}

func newWorld(t testing.TB) *world {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, clock: clock.NewManual(time.Now()), logs: paneltest.NewLogs(), server: ids.New(ids.Server), user: ids.New(ids.User)}
	w.node = infra.Node{ID: ids.New(ids.Node), Epoch: 1, LastSeenAt: new(w.clock.Now()), ContractVersion: new(infra.ContractVersion)}
	if w.signer, err = tokens.NewDataPathSigner("k1", secret.New(string(private))); err != nil {
		t.Fatal(err)
	}
	if w.verifier, err = tokens.NewDataPathVerifier(w.node.ID, tokens.KeySet{"k1": public}, w.clock.Now); err != nil {
		t.Fatal(err)
	}
	w.client = datapath.New(w.logs.Logger(), w.clock, w, w)
	w.client.SetDial(dial)
	return w
}

func (w *world) IssueCallToken(_ context.Context, subj authz.Subject, serverID string, scope tokens.Scope, perms ...string) (servers.CallToken, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.refuse != nil {
		return servers.CallToken{}, w.refuse
	}
	token, claims, err := w.signer.Sign(tokens.DataPathRequest{NodeID: w.node.ID, UserID: subj.UserID, ServerID: serverID, Scope: scope, Perms: perms,
		AuthVersion: 1, GrantGeneration: 1, Lifetime: servers.CallTokenLifetime}, w.clock.Now())
	w.tokens = append(w.tokens, token.Reveal())
	return servers.CallToken{Token: token, NodeID: w.node.ID, ExpiresAt: claims.ExpiresAt}, err
}

func (w *world) GetNode(_ context.Context, _ db.DBTX, nodeID string) (infra.Node, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if nodeID != w.node.ID {
		return infra.Node{}, infra.ErrNodeNotFound
	}
	return w.node, nil
}

func (w *world) DataTLSSPKI(context.Context, db.DBTX, string) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.spki, nil
}

// key is a request with the key id.
func (w *world) key(ctx context.Context, id string) (context.Context, authz.Subject) {
	return keyOf(ctx, w.user, id)
}

func keyOf(ctx context.Context, user, id string) (context.Context, authz.Subject) {
	return auth.WithAPIKey(ctx, auth.APIKey{ID: id, Kind: auth.KeyAccount, User: auth.User{ID: user}}), authz.NewKeySubject(user, id, authz.AccountKey, nil, false)
}

func (w *world) do(call datapath.Call) (*datapath.Answer, error) {
	ctx, subj := w.key(w.t.Context(), "key_1")
	return w.client.Do(ctx, subj, w.server, call)
}

// serve starts a node on the loopback address whose File API is handler, and
// tells the panel about it.
func (w *world) serve(handler http.HandlerFunc) *httptest.Server {
	w.t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.Config.ErrorLog = nil
	s.StartTLS()
	w.t.Cleanup(s.Close)
	spki := sha256.Sum256(s.Certificate().RawSubjectPublicKeyInfo)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.node.PublicURL, w.spki = s.URL, spki[:]
	return s
}

// loopback is the test stand-in for safehttp.PinnedPeer, with its rules for
// the certificate and for redirects.
type loopback struct {
	*http.Client
	base string
}

func (l loopback) BaseURL() string { return l.base }

func (l loopback) DoUpTo(r *http.Request, limit int64) (*http.Response, error) {
	response, err := l.Do(r) //nolint:gosec // the test's own server
	if err == nil && response.ContentLength > limit {
		_ = response.Body.Close()
		return nil, safehttp.ErrResponseTooLarge
	}
	return response, err
}

func (l loopback) DialWebSocket(ctx context.Context, path string, header http.Header, limit int64) (*websocket.Conn, error) {
	conn, response, err := websocket.Dial(ctx, l.base+path, &websocket.DialOptions{HTTPClient: l.Client, HTTPHeader: header}) //nolint:bodyclose // the library closes it
	if err != nil && response != nil && response.StatusCode != http.StatusSwitchingProtocols && !errors.Is(err, safehttp.ErrRedirect) {
		return nil, &safehttp.HandshakeError{Status: response.StatusCode}
	}
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(limit)
	return conn, nil
}

func dial(_ context.Context, rawURL string, spki []byte) (datapath.Peer, error) {
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error { //nolint:gosec // the pin is the identity, as in safehttp.PinnedPeer
		if got := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo); !bytes.Equal(got[:], spki) {
			return safehttp.ErrPeerKeyMismatch
		}
		return nil
	}}}
	return loopback{&http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return safehttp.ErrRedirect }}, rawURL}, nil
}

func read(t testing.TB, a *datapath.Answer) string {
	t.Helper()
	defer func() { _ = a.Close() }()
	body, err := io.ReadAll(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// Every operation that the contract names for a route reaches its endpoint
// with a token of exactly the scope and the permissions of that endpoint.
//
// Task: TASK-0527 AC-05 (D26, S-02)
func TestCalls(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var seen *http.Request
	var body []byte
	w.serve(func(rw http.ResponseWriter, r *http.Request) {
		seen = r
		body, _ = io.ReadAll(r.Body)
		rw.Header().Set("X-Halvo-File-Mode", "0644")
		_, _ = rw.Write([]byte("answer"))
	})
	operations := map[string]bool{"getOperation": true}
	for _, route := range compat.Routes() {
		for _, operation := range route.Daemon {
			operations[operation] = true
		}
	}
	if len(operations) < 12 {
		t.Fatalf("%d operations", len(operations))
	}
	for operation := range operations {
		endpoint, _ := contract.Lookup(operation)
		variants := []datapath.Call{{Operation: operation, Query: url.Values{"path": {"a b/&c=ü"}}}}
		switch {
		case strings.Contains(endpoint.Path, "{operation_id}"):
			variants[0].ID = "fop_1/../x"
		case operation == "writeContent":
			variants = nil
			for mode := range map[string]bool{"create": true, "replace": true} {
				variants = append(variants, datapath.Call{Operation: operation, Query: url.Values{"path": {"a"}, "mode": {mode}}, Content: strings.NewReader("content"), Length: 7})
			}
			variants = append(variants, datapath.Call{Operation: operation, Query: url.Values{"mode": {"create"}}, Content: strings.NewReader(""), Length: 0})
		case endpoint.Method == http.MethodPost:
			variants[0].Body = map[string]any{"paths": []string{"a"}}
		}
		for _, call := range variants {
			answer, err := w.do(call)
			if err != nil {
				t.Fatalf("%s: %v", operation, err)
			}
			if answer.Length != 6 || answer.Header.Get("X-Halvo-File-Mode") != "0644" || read(t, answer) != "answer" {
				t.Errorf("%s: %+v", operation, answer)
			}
			perms := endpoint.Perms
			for _, p := range endpoint.ParamPerms {
				if p.Value == call.Query.Get(endpoint.PermsParam) {
					perms = p.Perms
				}
			}
			token, _ := strings.CutPrefix(seen.Header.Get("Authorization"), "Bearer ")
			claims, err := w.verifier.Verify(token, tokens.Scope(endpoint.Scope), w.server)
			if err != nil {
				t.Fatalf("%s: %v", operation, err)
			}
			path := strings.NewReplacer("{server_id}", w.server, "{operation_id}", url.PathEscape(call.ID)).Replace(endpoint.Path)
			if seen.Method != endpoint.Method || seen.URL.EscapedPath() != path || !slices.Equal(seen.URL.Query()["path"], call.Query["path"]) || seen.Header.Get("Origin") != "" || seen.Header.Get("Cookie") != "" {
				t.Errorf("%s: %s %s", operation, seen.Method, seen.URL)
			}
			if fmt.Sprint(claims.Perms) != fmt.Sprint(perms) || claims.UserID != w.user || claims.ExpiresAt.Sub(claims.IssuedAt) > time.Minute {
				t.Errorf("%s: %+v", operation, claims)
			}
			sent := map[bool]string{true: "application/json " + `{"paths":["a"]}`, false: " "}[call.Body != nil]
			if call.Content != nil {
				sent = "application/octet-stream " + strings.Repeat("content", int(call.Length)/7)
			}
			if got := seen.Header.Get("Content-Type") + " " + string(body); got != sent || seen.ContentLength != int64(len(body)) || len(seen.TransferEncoding) != 0 {
				t.Errorf("%s: sent %q with length %d, want %q", operation, got, seen.ContentLength, sent)
			}
		}
	}
	if busy := w.client.Busy(); busy != [3]int{} {
		t.Errorf("busy: %v", busy)
	}
	// What is no call of the panel sends nothing.
	before := len(w.tokens)
	for _, call := range []datapath.Call{
		{}, {Operation: "nope"}, {Operation: "downloadFile"}, {Operation: "createDownloadSession"}, {Operation: "downloadBackup"}, {Operation: "streamTransfer"},
		{Operation: "getOperation"}, {Operation: "listEntries", ID: "x"}, {Operation: "writeContent"}, {Operation: "writeContent", Query: url.Values{"mode": {"append"}}},
		{Operation: "copyFile", Body: 1, Content: strings.NewReader("a"), Length: 1},
	} {
		if _, err := w.do(call); err == nil || problem.CodeOf(err) != apierrors.Internal || len(w.tokens) != before {
			t.Errorf("%+v: %v", call, err)
		}
	}
	if _, err := w.do(datapath.Call{Operation: "writeContent", Query: url.Values{"mode": {"create"}}, Content: strings.NewReader("a"), Length: -1}); err == nil {
		t.Error("a content without a length was sent")
	}
	// Without a key, or with one of another user, there is no call.
	before = len(w.tokens)
	_, subj := w.key(t.Context(), "key_1")
	if _, err := w.client.Do(t.Context(), subj, w.server, datapath.Call{Operation: "listEntries"}); err == nil {
		t.Error("a call without a key")
	}
	ctx, _ := w.key(t.Context(), "key_1")
	if _, err := w.client.Do(ctx, authz.Subject{UserID: ids.New(ids.User)}, w.server, datapath.Call{Operation: "listEntries"}); err == nil {
		t.Error("a call for another user than the one of the key")
	}
	if len(w.tokens) != before {
		t.Errorf("%d tokens signed", len(w.tokens)-before)
	}
}

// An archive that is extracted over the files that are there replaces them:
// the token says that its user may, and without that there is none. In a new
// directory nothing is replaced, and the token does not say more than needed.
//
// Task: TASK-0531 AC-02 (S-01, S-02)
func TestAttackMergeOfAnArchive(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var token string
	w.serve(func(rw http.ResponseWriter, r *http.Request) {
		token, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		_, _ = rw.Write([]byte("{}"))
	})
	const base = tokens.PermFilesArchive + " " + tokens.PermFilesCreate
	for want, mode := range map[string]*daemonapi.ExtractionMode{
		base:                                new(daemonapi.ExtractionModeNew),
		base + " " + tokens.PermFilesUpdate: new(daemonapi.ExtractionModeMerge),
	} {
		answer, err := w.do(datapath.Call{Operation: "extractArchive", Body: daemonapi.ExtractionRequest{Path: "a.zip", Destination: ".", Mode: mode}})
		if err != nil {
			t.Fatal(err)
		}
		read(t, answer)
		claims, err := w.verifier.Verify(token, tokens.ScopeFilesWrite, w.server)
		if err != nil || strings.Join(claims.Perms, " ") != want {
			t.Errorf("%s: %q (%v)", *mode, claims.Perms, err)
		}
	}
}

// A call goes only to the connected node with the key that it reported: any
// other listener gets no request, and none is sent before the key is checked.
//
// Task: TASK-0527 AC-05 (D26, T-A08)
func TestAttackOtherListeners(t *testing.T) {
	t.Parallel()
	list := datapath.Call{Operation: "listEntries"}
	var requests atomic.Int64
	count := func(rw http.ResponseWriter, _ *http.Request) { requests.Add(1); _, _ = rw.Write([]byte("{}")) }
	offline := func(t *testing.T, w *world) {
		t.Helper()
		if _, err := w.do(list); problem.CodeOf(err) != apierrors.NodeOffline || requests.Load() != 0 {
			t.Errorf("%v after %d requests", err, requests.Load())
		}
		if busy := w.client.Busy(); busy != [3]int{} {
			t.Errorf("busy: %v", busy)
		}
		for _, token := range w.tokens {
			if strings.Contains(w.logs.String(), token) {
				t.Error("a token is in the log")
			}
		}
	}

	w := newWorld(t)
	good := w.serve(count)
	pin := w.spki
	w.spki = bytes.Repeat([]byte{7}, 32)
	offline(t, w) // the certificate of somebody else
	for _, spki := range [][]byte{nil, pin[:31], append(slices.Clone(pin), 0)} {
		w.spki = spki
		offline(t, w) // a node that reported none, or something else
	}
	w.spki = pin

	seen := *w.node.LastSeenAt
	w.node.LastSeenAt = new(seen.Add(-infra.OnlineWindow))
	offline(t, w) // not connected
	w.node.LastSeenAt = nil
	offline(t, w)
	w.node.LastSeenAt, w.node.Epoch = &seen, 0
	offline(t, w) // not enrolled
	w.node.Epoch, w.node.ContractVersion = 1, new("0.1")
	offline(t, w)
	w.node.ContractVersion = new(infra.ContractVersion)

	plain := httptest.NewServer(http.HandlerFunc(count))
	t.Cleanup(plain.Close)
	w.node.PublicURL = "https://" + plain.Listener.Addr().String()
	offline(t, w) // a service without TLS, as in the network of the panel
	w.node.PublicURL = "https://" + closedPort(t)
	offline(t, w)

	// A redirect is not followed, also not to the node itself.
	for _, to := range []string{plain.URL, good.URL} {
		w.serve(func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, to+"/x", http.StatusTemporaryRedirect)
		})
		offline(t, w)
	}
	w.node.PublicURL, w.spki = good.URL, pin
	if answer, err := w.do(list); err != nil || read(t, answer) != "{}" || requests.Load() != 1 {
		t.Errorf("the node itself: %v", err)
	}

	// Nothing is sent when the token is refused.
	requests.Store(0)
	w.refuse = problem.New(apierrors.Forbidden, "")
	w.node.PublicURL = good.URL
	if _, err := w.do(list); problem.CodeOf(err) != apierrors.Forbidden || requests.Load() != 0 {
		t.Errorf("%v", err)
	}
}

func closedPort(t testing.TB) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// nested is a problem of a node whose JSON has a depth.
func nested(depth int) string {
	return `{"code":"not_found","x":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + `}`
}

// The refusal of a node is the native code of the contract, without its texts.
// What only the panel can have caused never looks like a refused key.
//
// Task: TASK-0527 AC-05 (D23)
func TestRefusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var status int
	var body string
	w.serve(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(status)
		_, _ = rw.Write([]byte(body))
	})
	answer := func(code string) string {
		return `{"type":"urn:halvo:problem:x","title":"secret","status":409,"detail":"secret","code":"` + code + `","errors":[{"pointer":"/path","code":"validation_failed"}]}`
	}
	for _, tc := range []struct {
		status int
		body   string
		want   apierrors.Code
		node   bool // the node refused what the user asked for
	}{
		{404, answer("not_found"), apierrors.NotFound, true},
		{409, answer("file_exists"), apierrors.FileExists, true},
		{507, answer("disk_reserve_exceeded"), apierrors.DiskReserveExceeded, true},
		{403, answer("forbidden"), apierrors.Forbidden, true},
		{429, answer("rate_limited"), apierrors.RateLimited, true},
		{422, answer("validation_failed"), apierrors.ValidationFailed, true},
		{401, answer("session_revoked"), apierrors.AuthorizationUnavailable, false},
		{401, answer("token_invalid"), apierrors.Internal, false},
		{401, answer("token_expired"), apierrors.Internal, false},
		{403, answer("cross_origin_rejected"), apierrors.Internal, false},
		{500, answer("internal"), apierrors.Internal, false},
		{401, answer("unauthorized"), apierrors.Internal, false},      // not a code of the endpoint
		{409, answer("account_suspended"), apierrors.Internal, false}, // nor is this one
		{404, "<html>not found</html>", apierrors.Internal, false},
		{500, "", apierrors.Internal, false},
		{400, strings.Repeat("[", 100_000), apierrors.Internal, false},
		{404, nested(datapath.MaxDepth), apierrors.NotFound, true},
		{404, nested(datapath.MaxDepth + 1), apierrors.Internal, false},
		{304, "", apierrors.Internal, false},
	} {
		status, body = tc.status, tc.body
		_, err := w.do(datapath.Call{Operation: "createDirectory", Body: map[string]any{"path": "/a"}})
		var refusal *datapath.Refusal
		if problem.CodeOf(err) != tc.want || errors.As(err, &refusal) != tc.node || strings.Contains(fmt.Sprint(err), "secret") {
			t.Errorf("%d %.80s: %v", tc.status, tc.body, err)
		}
		var p *problem.Error
		if tc.want == apierrors.ValidationFailed && (!errors.As(err, &p) || len(p.Fields) != 1 || p.Fields[0].Pointer != "/path") {
			t.Errorf("fields: %v", err)
		}
	}
	if strings.Contains(w.logs.String(), "secret") {
		t.Error("a text of the node is in the log")
	}
}

// Of the fields that a node refuses, only those of the call are passed on, with
// a code of the catalog: neither is a way for a text of the node.
//
// Task: TASK-0527 AC-05 (D23, S-07)
func TestAttackRefusedFields(t *testing.T) {
	t.Parallel()
	call := datapath.Call{Operation: "createArchive", Query: url.Values{"mode": {"a"}, "path": {"a", "b"}},
		Body: map[string]any{"paths": []string{"a", "b"}, "a/b": map[string]any{"c~d": nil}, "format": "zip"}}
	endpoint, ok := contract.Lookup(call.Operation)
	if !ok {
		t.Fatal(call.Operation)
	}
	refused := func(call datapath.Call, fields ...daemonapi.FieldError) string {
		t.Helper()
		body, err := json.Marshal(daemonapi.Problem{Code: apierrors.ValidationFailed, Errors: &fields})
		if err != nil {
			t.Fatal(err)
		}
		_, err = datapath.RefusalOf(endpoint, call, io.NopCloser(bytes.NewReader(body)))
		var p *problem.Error
		if !errors.As(err, &p) || p.Code != apierrors.ValidationFailed {
			t.Fatal(err)
		}
		var out []string
		for _, f := range p.Fields {
			out = append(out, f.Pointer+"="+string(f.Code))
		}
		return strings.Join(out, " ")
	}
	for pointer, passed := range map[string]bool{
		"/paths": true, "/paths/1": true, "/format": true, "/a~1b/c~0d": true, "/mode": true, "/path/1": true,
		"": false, "/": false, "paths": false, "/paths/2": false, "/paths/01": false, "/paths/-1": false, "/paths/x": false, "/paths/0/x": false,
		"/format/x": false, "/a": false, "/a/b": false, "/a~1b/c": false, "/path/2": false, "/secret of the node": false,
	} {
		want := ""
		if passed {
			want = pointer + "=file_exists"
		}
		if got := refused(call, daemonapi.FieldError{Pointer: pointer, Code: apierrors.FileExists}); got != want {
			t.Errorf("%q: %q, want %q", pointer, got, want)
		}
	}
	if got := refused(call, daemonapi.FieldError{Pointer: "/paths", Code: "secret of the node"}, daemonapi.FieldError{Pointer: "/format", Code: apierrors.ValidationFailed}); got != "/format=validation_failed" {
		t.Errorf("with an unknown code: %s", got)
	}
	if got := refused(datapath.Call{Operation: call.Operation}, daemonapi.FieldError{Pointer: "/paths", Code: apierrors.ValidationFailed}); got != "" {
		t.Errorf("a call without fields: %s", got)
	}
	if got := refused(call, slices.Repeat([]daemonapi.FieldError{{Pointer: "/paths", Code: apierrors.ValidationFailed}}, 1000)...); strings.Count(got, "/paths") != 100 {
		t.Errorf("%d fields", strings.Count(got, "/paths"))
	}
}

// An answer is passed on as it comes. One that is too large or incomplete is
// an error, never a shorter answer.
//
// Task: TASK-0527 AC-05 (S-07)
func TestAnswersAreWhole(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var handler http.HandlerFunc
	w.serve(func(rw http.ResponseWriter, r *http.Request) { handler(rw, r) })
	content := datapath.Call{Operation: "readContent", Query: url.Values{"path": {"a"}}}

	// The first bytes are there while the node still sends.
	more := make(chan struct{})
	handler = func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte("first"))
		_ = http.NewResponseController(rw).Flush()
		<-more
		_, _ = rw.Write([]byte(" second"))
	}
	answer, err := w.do(content)
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 5)
	if _, err := io.ReadFull(answer, first); err != nil || string(first) != "first" || answer.Length != -1 {
		t.Errorf("%q, length %d (%v)", first, answer.Length, err)
	}
	if busy := w.client.Busy(); busy != [3]int{1, 1, 1} {
		t.Errorf("busy: %v", busy)
	}
	close(more)
	if rest := read(t, answer); rest != " second" {
		t.Errorf("%q", rest)
	}

	handler = func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Length", "10")
		_, _ = rw.Write([]byte("half"))
	}
	if answer, err = w.do(content); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(answer); problem.CodeOf(err) != apierrors.NodeOffline {
		t.Errorf("a connection that ends early: %q (%v)", got, err)
	}
	_ = answer.Close()

	handler = func(rw http.ResponseWriter, _ *http.Request) { rw.Header().Set("Content-Length", "1048577") }
	if _, err := w.do(content); problem.CodeOf(err) != apierrors.FileTooLarge {
		t.Errorf("more than 1 MiB: %v", err)
	}

	// JSON of the contract, and nothing else.
	ctx, subj := w.key(t.Context(), "key_1")
	for body, ok := range map[string]bool{
		`{"entries":[{"name":"a"}],"path":"a","truncated":true}`: true, `{"entries":1}`: false, `{"path":"a","path":"b"}`: false, `{}{}`: false, ``: false,
		`{"entries":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}`: false,
	} {
		handler = func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write([]byte(body)) }
		got, err := datapath.Fetch[daemonapi.EntryList](ctx, w.client, subj, w.server, datapath.Call{Operation: "listEntries"})
		if (err == nil) != ok || ok && (len(got.Entries) != 1 || !got.Truncated) {
			t.Errorf("%.60s: %+v (%v)", body, got, err)
		}
	}
	if busy := w.client.Busy(); busy != [3]int{} {
		t.Errorf("busy: %v", busy)
	}
}

// slow is a peer whose requests wait for their end.
type slow struct {
	open  *atomic.Int64
	reply func(*http.Request) (*http.Response, error)
}

func (s slow) BaseURL() string       { return "https://node.example.test" }
func (s slow) CloseIdleConnections() {}
func (s slow) DialWebSocket(ctx context.Context, path string, header http.Header, _ int64) (*websocket.Conn, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL()+path, nil)
	if err != nil {
		return nil, err
	}
	r.Header = header
	_, err = s.DoUpTo(r, 1) //nolint:bodyclose // it opens no connection
	return nil, cmp.Or(err, errors.New("no WebSocket"))
}

func (s slow) DoUpTo(r *http.Request, _ int64) (*http.Response, error) {
	s.open.Add(1)
	defer s.open.Add(-1)
	return s.reply(r)
}

func hang(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func answerWith(status int, body any) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw))}
}

// connected tells the client that the connection stands, as net/http does.
func connected(r *http.Request) {
	httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
}

// A connection has 5 seconds, a call 30, and an archive 300.
//
// Task: TASK-0527 AC-05, AC-07 (D22, D26, S-07)
// Task: TASK-0698 AC-01, AC-02
func TestTimeLimits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.spki = make([]byte, 32)
		open := &atomic.Int64{}
		run := func(name string, reply func(*http.Request) (*http.Response, error), call func() error, want apierrors.Code, took time.Duration) {
			t.Helper()
			w.client.SetDial(func(context.Context, string, []byte) (datapath.Peer, error) { return slow{open, reply}, nil })
			w.node.LastSeenAt = new(w.clock.Now())
			start := time.Now()
			if err := call(); problem.CodeOf(err) != want || time.Since(start) != took {
				t.Errorf("%s: %v after %s", name, err, time.Since(start))
			}
			if busy := w.client.Busy(); busy != [3]int{} {
				t.Errorf("%s: busy: %v", name, busy)
			}
		}
		one := func() error {
			answer, err := w.do(datapath.Call{Operation: "listEntries"})
			if err == nil {
				defer func() { _ = answer.Close() }()
				_, err = io.ReadAll(answer)
			}
			return err
		}
		run("no connection", hang, one, apierrors.NodeOffline, 5*time.Second)
		run("no answer", func(r *http.Request) (*http.Response, error) { connected(r); return hang(r) }, one, apierrors.FileOperationTimeout, 30*time.Second)
		console := func() error {
			ctx, subj := w.key(t.Context(), "key_1")
			_, err := w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example")
			return err
		}
		run("no connection to a console", hang, console, apierrors.NodeOffline, 5*time.Second)
		run("no answer of a console", func(r *http.Request) (*http.Response, error) { connected(r); return hang(r) }, console, apierrors.FileOperationTimeout, 30*time.Second)
		run("an answer that stops", func(r *http.Request) (*http.Response, error) {
			connected(r)
			body, write := io.Pipe()
			context.AfterFunc(r.Context(), func() { _ = write.CloseWithError(r.Context().Err()) })
			return &http.Response{StatusCode: 200, Body: body, ContentLength: -1}, nil
		}, one, apierrors.FileOperationTimeout, 30*time.Second)

		// The panel asks for the archive once and then for its state.
		operation := daemonapi.FileOperation{Id: "fop_1", State: daemonapi.FileOperationRunning}
		var asked []string
		state := func(r *http.Request) (*http.Response, error) {
			connected(r)
			asked = append(asked, r.Method+" "+r.URL.Path)
			return answerWith(http.StatusAccepted, operation), nil
		}
		archive := func() error {
			ctx, subj := w.key(t.Context(), "key_1")
			_, err := w.client.Archive(ctx, subj, w.server, datapath.Call{Operation: "createArchive", Body: struct{}{}})
			return err
		}
		run("an archive without an end", state, archive, apierrors.FileOperationTimeout, 300*time.Second)
		prefix := "/api/servers/" + w.server + "/fs/"
		if len(asked) < 290 || len(asked) > 301 || asked[0] != "POST "+prefix+"archives" || asked[1] != "GET "+prefix+"operations/fop_1" || slices.Contains(asked[1:], asked[0]) {
			t.Errorf("%d requests, first %v", len(asked), asked[:2])
		}
		for end, want := range map[string]apierrors.Code{"disk_reserve_exceeded": apierrors.DiskReserveExceeded, "nonsense": apierrors.StorageFailed, "": apierrors.StorageFailed} {
			failed := daemonapi.FileOperation{Id: "fop_1", State: daemonapi.FileOperationFailed}
			if end != "" {
				failed.ErrorType = &end
			}
			asked = nil
			run("an archive that fails", func(r *http.Request) (*http.Response, error) {
				connected(r)
				if asked = append(asked, ""); len(asked) == 3 {
					return answerWith(http.StatusOK, failed), nil
				}
				return answerWith(http.StatusOK, operation), nil
			}, archive, want, 2*time.Second)
		}
		operation.State = daemonapi.FileOperationSucceeded
		run("an archive", state, func() error {
			if err := archive(); err != nil {
				return err
			}
			return problem.New(apierrors.NotImplemented, "")
		}, apierrors.NotImplemented, 0)
		operation.State = "lost"
		run("an unknown state", state, archive, apierrors.Internal, 0)

		// The client of the API went away.
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(2*time.Second, cancel)
		run("a request that ended", hang, func() error {
			ctx, subj := w.key(ctx, "key_1")
			_, err := w.client.Do(ctx, subj, w.server, datapath.Call{Operation: "listEntries"})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%v", err)
			}
			return err
		}, apierrors.Internal, 2*time.Second)
	})
}

// At most 8 calls of a key, 16 of a user on one node and 64 on a node run at
// the same time. More of them wait five seconds for a free place; other keys,
// users and nodes do not.
//
// Task: TASK-0527 AC-05 (D26, S-09)
func TestConcurrentCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.spki = make([]byte, 32)
		open := &atomic.Int64{}
		finish := make(chan struct{})
		w.client.SetDial(func(context.Context, string, []byte) (datapath.Peer, error) {
			return slow{open, func(r *http.Request) (*http.Response, error) {
				connected(r)
				select {
				case <-finish:
					return answerWith(http.StatusOK, struct{}{}), nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}}, nil
		})
		results := make(chan error, 200)
		users := map[string]string{}
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			users[name] = ids.New(ids.User)
		}
		// call starts n calls of one key and waits until they run or wait.
		call := func(n int, user, key string) {
			t.Helper()
			for range n {
				go func() {
					ctx, subj := keyOf(t.Context(), users[user], user+key)
					_, err := datapath.Fetch[struct{}](ctx, w.client, subj, w.server, datapath.Call{Operation: "listEntries"})
					results <- err
				}()
			}
			synctest.Wait()
		}
		running := func(what string, want int64) {
			t.Helper()
			if got := open.Load(); got != want {
				t.Errorf("%s: %d calls run, want %d", what, got, want)
			}
		}
		limited := func(n int) {
			t.Helper()
			start := time.Now()
			for range n {
				err := <-results
				var p *problem.Error
				if !errors.As(err, &p) || p.Code != apierrors.RateLimited || p.RetryAfter <= 0 {
					t.Errorf("%v", err)
				}
			}
			if len(results) != 0 || time.Since(start) != 5*time.Second {
				t.Errorf("%d more calls ended, refused after %s", len(results), time.Since(start))
			}
		}
		call(10, "a", "1")
		running("one key", 8)
		limited(2)
		// More keys do not give a user more than 16 places on the node, and who
		// waits for one of them keeps nobody else away.
		call(8, "a", "2")
		call(8, "a", "3")
		running("one user", 16)
		// The handshake of a console is one of these calls (D28).
		go func() {
			ctx, subj := keyOf(t.Context(), users["a"], "a4")
			_, err := w.client.Console(ctx, subj, w.node.ID, w.server, "https://panel.example")
			results <- err
		}()
		synctest.Wait()
		running("a console of the user", 16)
		for _, user := range []string{"b", "c", "d"} {
			call(8, user, "1")
			call(8, user, "2")
		}
		running("one node", 64)
		limited(9)
		call(1, "e", "1")
		running("a user beyond the limit of the node", 64)
		limited(1)
		// Another node is free, also for the user with 16 calls on this one.
		w.mu.Lock()
		w.node.ID = ids.New(ids.Node)
		w.mu.Unlock()
		call(1, "a", "3")
		running("two nodes", 65)
		// Who waits gets the place of a call that ends.
		call(1, "a", "1")
		close(finish)
		for range 66 {
			if err := <-results; err != nil {
				t.Errorf("%v", err)
			}
		}
		if busy := w.client.Busy(); busy != [3]int{} {
			t.Errorf("busy: %v", busy)
		}
	})
}
