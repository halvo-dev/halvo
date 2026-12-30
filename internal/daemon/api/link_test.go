package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

type linkHarness struct {
	*filesHarness
	backup string
	limit  int64
}

func newLinkHarness(t testing.TB, options ...harnessOption) *linkHarness {
	t.Helper()
	h := &linkHarness{filesHarness: newFilesHarness(t, options...), backup: ids.New(ids.Backup)}
	if err := h.db.Commit(context.Background(), &store.Server{ID: h.serverID, Spec: []byte{1}, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.files.Activity = &activity.Recorder{Sink: h.db}
	h.files.Backups = linkBackups{}
	h.files.Links = &Links{Store: h.db, NodeID: h.nodeID, UploadLimit: func(context.Context) (int64, error) { return h.limit, nil }}
	h.handler = h.wrap(Handler(NewConsole(h.files.Verifier, nil, panelOrigin), h.files))
	return h
}

// linkBackups streams the jti it is asked for.
type linkBackups struct{}

func (linkBackups) Download(_ context.Context, _, _, jti string, w io.Writer, header func(string), _ func()) error {
	header("backup.tar.gz")
	_, err := io.WriteString(w, jti)
	return err
}

const (
	linkGet    = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD
	linkPut    = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD
	linkBackup = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD
)

var linkOperations = map[string]daemonv1.LinkTokenOperation{"linkDownloadFile": linkGet, "linkUploadFiles": linkPut, "linkDownloadBackup": linkBackup}

// mint stores the state of a new token and returns the token.
func (h *linkHarness) mint(op daemonv1.LinkTokenOperation, path string, changes ...func(*store.LinkToken)) string {
	h.t.Helper()
	token, hash, err := tokens.GenerateLink()
	if err != nil {
		h.t.Fatal(err)
	}
	l := store.LinkToken{Hash: hash, NodeID: h.nodeID, ServerID: h.serverID, UserID: h.userID, Operation: op, Path: path, ExpiresAt: h.files.now().Add(tokens.LinkLifetime), AuthVersion: 1, GrantGeneration: 1}
	if op == linkBackup {
		l.Path, l.BackupID, l.DownloadJTI = "", h.backup, strings.Repeat("j", 22)
	}
	for _, change := range changes {
		change(&l)
	}
	if err = h.db.AddLinkToken(context.Background(), l, h.files.now()); err != nil {
		h.t.Fatal(err)
	}
	return token.Reveal()
}

// slowBackup answers when end is closed.
type slowBackup struct{ started, end chan struct{} }

func (b slowBackup) Download(ctx context.Context, server, backup, jti string, w io.Writer, header func(string), sent func()) error {
	close(b.started)
	<-b.end
	return linkBackups{}.Download(ctx, server, backup, jti, w, header, sent)
}

type formPart struct{ field, name, content string }

func file(name, content string) formPart { return formPart{"files", name, content} }

func form(t testing.TB, parts ...formPart) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, p := range parts {
		var err error
		var part io.Writer
		if p.name == "" {
			part, err = w.CreateFormField(p.field)
		} else {
			part, err = w.CreateFormFile(p.field, p.name)
		}
		if err == nil {
			_, err = io.WriteString(part, p.content)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), w.FormDataContentType()
}

func (h *linkHarness) path(op daemonv1.LinkTokenOperation) string {
	for _, ep := range datapath.LinkEndpoints() {
		if linkOperations[ep.OperationID] == op {
			return strings.NewReplacer("{server_id}", h.serverID, "{backup_id}", h.backup).Replace(ep.Path)
		}
	}
	h.t.Fatal("no endpoint for", op)
	return ""
}

func (h *linkHarness) request(ctx context.Context, op daemonv1.LinkTokenOperation, base, query string, parts ...formPart) *http.Request {
	h.t.Helper()
	method, contentType, body := http.MethodGet, "", io.Reader(nil)
	if op == linkPut {
		b, ct := form(h.t, parts...)
		method, contentType, body = http.MethodPost, ct, bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, base+h.path(op)+"?"+query, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	return r
}

func (h *linkHarness) send(r *http.Request) (response, string) {
	h.t.Helper()
	res, err := h.start().Client().Do(r)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	if res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		h.t.Errorf("%s %d: headers %v", r.URL.Path, res.StatusCode, res.Header)
	}
	h.noHostPath(b)
	if strings.Contains(string(b)+fmt.Sprint(res.Header), "halvo_link_") {
		h.t.Errorf("%s %d: the answer holds the token", r.URL.Path, res.StatusCode)
	}
	return response{StatusCode: res.StatusCode, Header: res.Header}, string(b)
}

func (h *linkHarness) open(op daemonv1.LinkTokenOperation, token, extra string, parts ...formPart) (response, string) {
	h.t.Helper()
	return h.send(h.request(context.Background(), op, h.start().URL, "token="+token+extra, parts...))
}

func (h *linkHarness) want(name string, res response, body string, status int, code string) {
	h.t.Helper()
	if res.StatusCode != status || code != "" && !strings.Contains(body, `"code":"`+code+`"`) {
		h.t.Errorf("%s: %d %s, want %d %s", name, res.StatusCode, body, status, code)
	}
}

func (h *linkHarness) unused(name, token string) {
	h.t.Helper()
	hash, _, err := tokens.ParseLinkQuery("token=" + token)
	if err != nil {
		h.t.Fatal(err)
	}
	if l, err := h.db.LinkToken(context.Background(), hash, h.files.now()); err != nil || l == nil {
		h.t.Errorf("%s: the token is used up (%v)", name, err)
	}
}

// linksOf gives address as many links whose tokens are being checked as it may
// have, until done.
func (h *linkHarness) linksOf(address string) (done func()) {
	h.t.Helper()
	var all []func()
	for range PreParsePerIP {
		one, ok := h.files.linkPlace(address)
		if !ok {
			h.t.Fatal("no place for a link of", address)
		}
		all = append(all, one)
	}
	return func() {
		for _, one := range all {
			one()
		}
	}
}

func (h *linkHarness) content(name string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.data, filepath.FromSlash(name)))
	if err != nil {
		h.t.Error(err)
	}
	return string(b)
}

// Task: TASK-0615 AC-02 AC-05
func TestTASK0615LinkOpensOnce(t *testing.T) {
	h := newLinkHarness(t)
	h.write("logs/größe 1.log", "line")
	h.write("a.txt", "another file")
	h.reconcile()
	for _, c := range []struct {
		op    daemonv1.LinkTokenOperation
		path  string
		extra string
		body  string
		event []recorded
	}{
		// Path parameters of the query are not the link's.
		{linkGet, "logs/größe 1.log", "&path=a.txt&directory=/", "line", []recorded{{"server:file.download", []string{"logs/größe 1.log"}}}},
		{linkBackup, "", "", strings.Repeat("j", 22), nil}, // recorded by the panel
		{linkPut, "world", "", `"name":"b.txt"`, []recorded{{"server:file.write", []string{"world/b.txt"}}}},
	} {
		token := h.mint(c.op, c.path)
		if c.op != linkPut {
			r := h.request(context.Background(), c.op, h.start().URL, "token="+token)
			r.Method = http.MethodHead
			res, _ := h.send(r)
			h.want("HEAD", res, "", http.StatusMethodNotAllowed, "")
			if res.Header.Get("Allow") != http.MethodGet {
				t.Error("Allow", res.Header.Get("Allow"))
			}
			h.unused("HEAD", token)
		}
		res, body := h.open(c.op, token, c.extra, file("b.txt", "b"))
		if h.want(c.op.String(), res, body, http.StatusOK, ""); !strings.Contains(body, c.body) {
			t.Errorf("%s: body %q", c.op, body)
		}
		if c.op != linkPut && !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %v", c.op, res.Header)
		}
		if got := summarize(t, h.filesHarness, drainActivity(t, h.db)); !reflect.DeepEqual(got, append([]recorded{}, c.event...)) {
			t.Errorf("%s: recorded %v, want %v", c.op, got, c.event)
		}
		res, body = h.open(c.op, token, "", file("b.txt", "c"))
		h.want(c.op.String()+" again", res, body, http.StatusUnauthorized, "token_invalid")
	}
	if h.content("world/b.txt") != "b" {
		t.Error("the second upload wrote")
	}
	// Neither a use nor a refusal leaves the token in a log line.
	if logs := h.logs.String(); strings.Contains(logs, "halvo_link_") || strings.Contains(logs, "token=") {
		t.Error("the log holds a token:", logs)
	}
}

// Task: TASK-0615 AC-02
func TestTASK0615LinkExpires(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "a")
	now := time.Unix(1_800_000_000, 0)
	h.files.Now = func() time.Time { return now }
	first, second := h.mint(linkGet, "a.txt"), h.mint(linkGet, "a.txt")
	now = now.Add(tokens.LinkLifetime - 1)
	res, body := h.open(linkGet, first, "")
	h.want("before the end", res, body, http.StatusOK, "")
	now = now.Add(1)
	res, body = h.open(linkGet, second, "")
	h.want("after 15 minutes", res, body, http.StatusUnauthorized, "token_invalid")
}

// Task: TASK-0615 AC-02
func TestAttackLinkUsedAtTheSameTime(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "secret content")
	token := h.mint(linkGet, "a.txt")
	h.start()
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[int]int{}
	for range PreParsePerIP {
		r := h.request(context.Background(), linkGet, h.start().URL, "token="+token)
		wg.Go(func() {
			res, err := h.server.Client().Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if (res.StatusCode == http.StatusOK) != (string(b) == "secret content") {
				t.Errorf("%d %s", res.StatusCode, b)
			}
			mu.Lock()
			defer mu.Unlock()
			got[res.StatusCode]++
		})
	}
	wg.Wait()
	if got[http.StatusOK] != 1 || got[http.StatusUnauthorized] != PreParsePerIP-1 {
		t.Fatalf("answers %v, want one 200", got)
	}
}

// S-02 in both directions: no data-path token of any scope opens a link route,
// in the query or as a bearer token, and a link token opens no native route and
// no other link route. Nothing is read before.
//
// Task: TASK-0615 AC-03 (S-02)
func TestAttackLinkScopes(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "secret content")
	h.write("new.txt", "secret content")
	for _, ep := range datapath.LinkEndpoints() {
		op, ok := linkOperations[ep.OperationID]
		if !ok {
			t.Fatal("untested link endpoint", ep.OperationID)
		}
		for _, scope := range tokens.Scopes() {
			data := h.token(scope, tokens.AllowedPerms(scope)...)
			res, body := h.open(op, data, "", file("b.txt", "b"))
			h.want(ep.OperationID+" with "+string(scope), res, body, http.StatusBadRequest, "bad_request")
			r := h.request(context.Background(), op, h.start().URL, "", file("b.txt", "b"))
			r.Header.Set("Authorization", "Bearer "+data)
			res, body = h.send(r)
			h.want(ep.OperationID+" with bearer "+string(scope), res, body, http.StatusBadRequest, "bad_request")
		}
		for id, other := range linkOperations {
			token := h.mint(other, "a.txt")
			if other == op {
				continue
			}
			res, body := h.open(op, token, "", file("b.txt", "b"))
			h.want(ep.OperationID+" with a token of "+id, res, body, http.StatusUnauthorized, "token_invalid")
			h.unused(id, token)
		}
	}
	h.bodyBytes.Store(0)
	for _, ep := range datapath.Endpoints() {
		for _, op := range linkOperations {
			token := h.mint(op, "a.txt")
			for _, inQuery := range []bool{false, true} {
				req := endpointRequest(t, h.filesHarness, ep, token)
				if inQuery {
					req.Header.Del("Authorization")
					q := req.URL.Query()
					q.Set("token", token)
					req.URL.RawQuery = q.Encode()
				}
				status, body := sendReq(t, h.filesHarness, req)
				if status != http.StatusUnauthorized || !strings.Contains(body, `"token_invalid"`) {
					t.Errorf("%s took a link token (query %v): %d %s", ep.OperationID, inQuery, status, body)
				}
			}
			h.unused(ep.OperationID, token)
		}
	}
	if n := h.roots.acquisitions.Load(); n != 0 {
		t.Errorf("%d roots opened", n)
	}
}

// Every binding of a token is checked against the request, and a refusal uses
// up nothing.
//
// Task: TASK-0615 AC-03 (S-02, S-04)
func TestAttackLinkBindings(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "secret content")
	other := ids.New(ids.Server)
	if err := h.db.Commit(context.Background(), &store.Server{ID: other, Spec: []byte{1}, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, op := range linkOperations {
		for name, change := range map[string]func(*store.LinkToken){
			"node":   func(l *store.LinkToken) { l.NodeID = ids.New(ids.Node) },
			"server": func(l *store.LinkToken) { l.ServerID = other },
			"backup": func(l *store.LinkToken) { l.BackupID = ids.New(ids.Backup) },
		} {
			token := h.mint(op, "a.txt", change)
			res, body := h.open(op, token, "", file("b.txt", "b"))
			h.want(op.String()+" of another "+name, res, body, http.StatusUnauthorized, "token_invalid")
			h.unused(name, token)
		}
	}
	unknown, _, err := tokens.GenerateLink()
	if err != nil {
		t.Fatal(err)
	}
	res, body := h.open(linkGet, unknown.Reveal(), "")
	h.want("an unknown token", res, body, http.StatusUnauthorized, "token_invalid")
	for _, dir := range []string{"/", ".", "worl", "worlds", "/other", "World"} {
		token := h.mint(linkPut, "world")
		res, body := h.open(linkPut, token, "&directory="+url.QueryEscape(dir), file("b.txt", "b"))
		h.want("directory "+dir, res, body, http.StatusUnauthorized, "token_invalid")
		h.unused(dir, token)
	}
	for _, dir := range []string{"", "..", "world/..", "world/../..", "//world", "world//x", "world/", "world/\x00", `world\..\..`} {
		token := h.mint(linkPut, "world")
		res, body := h.open(linkPut, token, "&directory="+url.QueryEscape(dir), file("b.txt", "b"))
		h.want("directory "+dir, res, body, http.StatusUnprocessableEntity, "validation_failed")
		h.unused(dir, token)
	}
	if n := h.roots.acquisitions.Load(); n != 0 {
		t.Errorf("%d roots opened", n)
	}
}

// A query that is no link query is refused before the store and the authority
// are asked.
//
// Task: TASK-0615 AC-03 (S-07)
func TestAttackLinkQueryBeforeLookup(t *testing.T) {
	h := newLinkHarness(t)
	h.files.Links.Store = noLinkStore{t}
	token, _, err := tokens.GenerateLink()
	if err != nil {
		t.Fatal(err)
	}
	raw := token.Reveal()
	for _, op := range linkOperations {
		for name, query := range map[string]string{
			"none": "", "empty": "token=", "repeated": "token=" + raw + "&token=" + raw, "malformed": "token=" + raw[1:], "a checksum": "token=" + raw[:len(raw)-7] + "0000000",
			"oversized": "token=" + raw + "&x=" + strings.Repeat("a", tokens.MaxLinkQueryBytes),
		} {
			res, body := h.send(h.request(context.Background(), op, h.start().URL, query, file("b.txt", "b")))
			h.want(op.String()+" "+name, res, body, http.StatusBadRequest, "bad_request")
		}
	}
}

type noLinkStore struct{ t *testing.T }

func (s noLinkStore) LinkToken(context.Context, tokens.OpaqueHash, time.Time) (*store.LinkToken, error) {
	s.t.Error("a malformed token was looked up")
	return nil, nil
}

func (s noLinkStore) RedeemLinkToken(context.Context, store.LinkToken, time.Time) (bool, error) {
	s.t.Error("a malformed token was redeemed")
	return false, nil
}

// A revocation of the user or of the server after minting refuses the token
// like an unknown one; a node that cannot confirm it answers 503 and keeps it.
//
// Task: TASK-0615 AC-04 (S-03)
func TestAttackLinkAfterRevocation(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "secret content")
	seq := uint64(0)
	for _, op := range linkOperations {
		for name, entry := range map[string]func(version uint64) store.RevocationEntry{
			"user": func(v uint64) store.RevocationEntry { return store.RevocationEntry{UserID: h.userID, AuthVersion: v} },
			"server": func(v uint64) store.RevocationEntry {
				return store.RevocationEntry{ServerID: h.serverID, GrantGeneration: v}
			},
		} {
			auth, grant := h.authority.Watermark(h.userID, h.serverID)
			auth, grant = max(auth, 1), max(grant, 1)
			token := h.mint(op, "a.txt", func(l *store.LinkToken) { l.AuthVersion, l.GrantGeneration = auth, grant })
			seq++
			e := entry(max(auth, grant) + 1)
			e.Seq = seq
			if err := h.authority.Apply(context.Background(), []store.RevocationEntry{e}, 0, nil); err != nil {
				t.Fatal(err)
			}
			res, body := h.open(op, token, "", file("b.txt", "b"))
			h.want(op.String()+" after a revocation of the "+name, res, body, http.StatusUnauthorized, "token_invalid")
		}
	}
	if n := h.roots.acquisitions.Load(); n != 0 {
		t.Errorf("%d roots opened", n)
	}
}

// Task: TASK-0615 AC-04 (S-03)
func TestTASK0615LinkWhileNotFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		h.write("big.bin", strings.Repeat("x", 8<<20))
		p := h.pipe()
		defer drainBubble()
		get := func(token string) *http.Response {
			res, err := p.client().Do(h.request(context.Background(), linkGet, "http://daemon", "token="+token))
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		// A revocation ends a running download at once.
		running := get(h.mint(linkGet, "big.bin"))
		if running.StatusCode != http.StatusOK {
			t.Fatal(running.StatusCode)
		}
		start := time.Now()
		if err := h.authority.Apply(context.Background(), []store.RevocationEntry{{Seq: 1, UserID: h.userID, AuthVersion: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, running.Body); err == nil || time.Since(start) > time.Second {
			t.Error("the download went on", err, time.Since(start))
		}
		_ = running.Body.Close()
		token := h.mint(linkGet, "big.bin", func(l *store.LinkToken) { l.AuthVersion = 2 })
		h.authority.Disconnected(time.Now())
		synctest.Sleep(revocation.Grace)
		res := get(token)
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "authorization_unavailable") || res.Header.Get("Retry-After") == "" {
			t.Error("not fresh:", res.StatusCode, string(b))
		}
		h.unused("not fresh", token)
	})
}

// A state of the server or a full limit answers before the token is used up.
//
// Task: TASK-0615 AC-02 (S-08)
func TestTASK0615LinkLimitsKeepTheToken(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "a")
	yes := func(context.Context, string) bool { return true }
	check := func(name string, op daemonv1.LinkTokenOperation, status int, code string, undo func()) {
		t.Helper()
		token := h.mint(op, "a.txt")
		if op == linkPut {
			token = h.mint(op, ".")
		}
		res, body := h.open(op, token, "", file("b.txt", "b"))
		h.want(name, res, body, status, code)
		h.unused(name, token)
		undo()
		if res, body = h.open(op, token, "", file("b.txt", "b")); res.StatusCode != http.StatusOK {
			t.Errorf("%s: afterwards %d %s", name, res.StatusCode, body)
		}
		_ = os.Remove(filepath.Join(h.data, "b.txt"))
	}
	h.files.TransferFenced = yes
	check("transferring", linkPut, http.StatusConflict, "server_transferring", func() { h.files.TransferFenced = nil })
	h.files.WriteFenced = yes
	check("restoring", linkPut, http.StatusConflict, "server_restoring", func() { h.files.WriteFenced = nil })
	h.limit = 100
	check("upload limit", linkPut, http.StatusRequestEntityTooLarge, "file_too_large", func() { h.limit = 0 })
	set := func(counter map[string]int, key string, n int) func() {
		h.files.mu.Lock()
		counter[key] = n
		h.files.mu.Unlock()
		return func() {
			h.files.mu.Lock()
			delete(counter, key)
			h.files.mu.Unlock()
		}
	}
	const ip = "127.0.0.1"
	check("downloads", linkGet, http.StatusTooManyRequests, "rate_limited", set(h.files.downs.servers, h.serverID, DownloadsPerServer))
	check("writes", linkPut, http.StatusTooManyRequests, "rate_limited", set(h.files.writes.servers, h.serverID, WritesPerServer))
	check("downloads of a user", linkGet, http.StatusTooManyRequests, "rate_limited", set(h.files.downs.users, h.userID, DownloadsPerNode/2))
	check("writes of a user", linkPut, http.StatusTooManyRequests, "rate_limited", set(h.files.writes.users, h.userID, WritesPerNode/2))
	for name, op := range linkOperations {
		check("requests of a user, "+name, op, http.StatusTooManyRequests, "rate_limited", set(h.files.active, h.userID, RequestsPerUser))
	}
	check("unauthorized requests of an address", linkGet, http.StatusTooManyRequests, "rate_limited", h.linksOf(ip))
	if pre, active, writes, downs := h.files.Active(); pre+active+writes+downs != 0 {
		t.Error("slots left", pre, active, writes, downs)
	}
}

// Behind a trusted proxy the limits and the activity of a link are those of the
// client, and a client cannot name another address.
//
// Task: TASK-0615 AC-02 (S-08)
func TestAttackLinkClientBehindAProxy(t *testing.T) {
	h := newLinkHarness(t)
	h.behind(proxies{trusted: []string{"10.0.0.0/8"}})
	h.write("a.txt", "a")
	const full, free, proxy = "198.51.100.7", "198.51.100.8", "10.0.0.2"
	h.linksOf(full)
	for _, c := range []struct {
		name, peer, forwarded string
		status                int
	}{
		{"the client at its limit", proxy, full, http.StatusTooManyRequests},
		{"another client of the proxy", proxy, free, http.StatusOK},
		{"a client that names another one", full, free, http.StatusTooManyRequests},
	} {
		token := h.mint(linkGet, "a.txt")
		r := h.request(context.Background(), linkGet, h.start().URL, "token="+token)
		r.Header.Set(peerHeader, c.peer+":4000")
		r.Header.Set("X-Forwarded-For", c.forwarded)
		res, body := h.send(r)
		h.want(c.name, res, body, c.status, "")
		if c.status != http.StatusOK {
			h.unused(c.name, token)
		}
	}
	events := drainActivity(t, h.db)
	if len(events) != 1 || events[0].GetIp() != free {
		t.Errorf("events %v", events)
	}
}

// A link counts for the user it was made for, like the tokens and the download
// sessions of that user: whatever address opens it, and nobody else waits.
//
// Task: TASK-0727 AC-01, AC-02 (S-08, S-09)
func TestAttackLinksOfOneUser(t *testing.T) {
	h := newLinkHarness(t)
	h.behind(proxies{trusted: []string{"10.0.0.0/8"}})
	h.write("a.txt", "a")
	open := func(token, client string) (response, string) {
		r := h.request(context.Background(), linkGet, h.start().URL, "token="+token)
		r.Header.Set(peerHeader, "10.0.0.2:4000")
		r.Header.Set("X-Forwarded-For", client)
		return h.send(r)
	}
	slow := slowBackup{started: make(chan struct{}), end: make(chan struct{})}
	h.files.Backups = slow
	backup, answered := h.mint(linkBackup, ""), make(chan response, 1)
	go func() {
		res, _ := h.open(linkBackup, backup, "")
		answered <- res
	}()
	select {
	case <-slow.started:
	case res := <-answered:
		t.Fatalf("the backup: %d", res.StatusCode)
	}
	for i := 1; i < RequestsPerUser; i++ {
		release, ok := h.files.userSlot(h.userID)
		if !ok {
			t.Fatal("request", i+1, "refused")
		}
		defer release()
	}
	for _, client := range []string{"198.51.100.7", "198.51.100.8"} {
		token := h.mint(linkGet, "a.txt")
		res, b := open(token, client)
		h.want("the user from "+client, res, b, http.StatusTooManyRequests, "rate_limited")
		h.unused(client, token)
		other := h.mint(linkGet, "a.txt", func(l *store.LinkToken) { l.UserID = ids.New(ids.User) })
		res, b = open(other, client)
		h.want("another user from "+client, res, b, http.StatusOK, "")
	}
	close(slow.end)
	if res := <-answered; res.StatusCode != http.StatusOK {
		t.Errorf("the backup: %d", res.StatusCode)
	}
	h.start().Close() // waits for the handler
	if got := h.files.activeOf(h.userID); got != RequestsPerUser-1 {
		t.Errorf("%d requests of the user are counted after the backup, want %d", got, RequestsPerUser-1)
	}
}

// Only an allowed origin may read the answer in a browser; the Origin decides
// nothing else.
//
// Task: TASK-0615 AC-05
func TestTASK0615LinkOrigins(t *testing.T) {
	h := newLinkHarness(t)
	h.write("a.txt", "a")
	h.files.Origins = withExtra(t, &[]string{extraOrigin})
	for origin, allowed := range map[string]string{"": "", "null": "", "https://evil.example": "", panelOrigin: panelOrigin, extraOrigin: extraOrigin} {
		r := h.request(context.Background(), linkGet, h.start().URL, "token="+h.mint(linkGet, "a.txt"))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		res, body := h.send(r)
		h.want("origin "+origin, res, body, http.StatusOK, "")
		if got := res.Header.Get("Access-Control-Allow-Origin"); got != allowed || res.Header.Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("origin %q may read: %q", origin, got)
		}
	}
}

// Task: TASK-0615 AC-01 AC-03
func TestTASK0615LinkUpload(t *testing.T) {
	h := newLinkHarness(t)
	h.write("world/old.txt", "old")
	h.reconcile()
	res, body := h.open(linkPut, h.mint(linkPut, "world"), "&directory="+url.QueryEscape("/world/new/deep"),
		formPart{"comment", "", "ignored"}, file("a.txt", "first"), formPart{"avatar", "x.png", "ignored"}, file(`C:\Users\me\b.txt`, "second"), file("dir/c.txt", ""))
	h.want("upload", res, body, http.StatusOK, "")
	var out daemonapi.LinkUpload
	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Files) != 3 || out.Files[0].Name != "a.txt" || out.Files[0].Size != 5 || out.Files[2].Name != "c.txt" {
		t.Fatal(body, err)
	}
	if h.content("world/new/deep/a.txt") != "first" || h.content("world/new/deep/b.txt") != "second" || h.content("world/new/deep/c.txt") != "" {
		t.Error("contents")
	}
	res, body = h.open(linkPut, h.mint(linkPut, "."), "&directory=/", file("root.txt", "r"))
	h.want("root", res, body, http.StatusOK, "")
	drainActivity(t, h.db)

	// Without the right to update files nothing is replaced; what was written
	// before the refusal stays and is recorded.
	res, body = h.open(linkPut, h.mint(linkPut, "world"), "", file("1.txt", "1"), file("old.txt", "new"), file("2.txt", "2"))
	h.want("no replacement", res, body, http.StatusConflict, "file_exists")
	if h.content("world/old.txt") != "old" || h.content("world/1.txt") != "1" {
		t.Error("contents after the refusal")
	}
	if _, err := os.Lstat(filepath.Join(h.data, "world/2.txt")); !os.IsNotExist(err) {
		t.Error("the upload went on after a refusal", err)
	}
	if got := summarize(t, h.filesHarness, drainActivity(t, h.db)); !reflect.DeepEqual(got, []recorded{{"server:file.write", []string{"world/1.txt"}}}) {
		t.Error("recorded", got)
	}
	replace := func(l *store.LinkToken) { l.Replace = true }
	res, body = h.open(linkPut, h.mint(linkPut, "world", replace), "", file("old.txt", "new"), file("3.txt", "3"))
	h.want("replacement", res, body, http.StatusOK, "")
	if h.content("world/old.txt") != "new" || h.content("world/3.txt") != "3" {
		t.Error("contents after the replacement")
	}
}

// Task: TASK-0615 AC-03 (S-07)
func TestAttackLinkUploadForm(t *testing.T) {
	h := newLinkHarness(t)
	raw := func(contentType, body string, change func(*http.Request)) (response, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, h.start().URL+h.path(linkPut)+"?token="+h.mint(linkPut, "."), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", contentType)
		if change != nil {
			change(r)
		}
		return h.send(r)
	}
	const boundary = "multipart/form-data; boundary=x"
	part := func(header, content string) string { return "--x\r\n" + header + "\r\n\r\n" + content + "\r\n" }
	named := func(name string) string {
		return `Content-Disposition: form-data; name="files"; filename="` + name + `"`
	}
	for name, c := range map[string]struct {
		contentType, body string
		change            func(*http.Request)
		status            int
		code              string
	}{
		"no form":              {"application/octet-stream", "x", nil, 400, "bad_request"},
		"no boundary":          {"multipart/form-data", "x", nil, 400, "bad_request"},
		"another multipart":    {"multipart/mixed; boundary=x", part(named("a"), "a") + "--x--\r\n", nil, 400, "bad_request"},
		"no length":            {boundary, part(named("a"), "a") + "--x--\r\n", func(r *http.Request) { r.ContentLength = -1 }, 400, "bad_request"},
		"no part":              {boundary, "--x--\r\n", nil, 422, "validation_failed"},
		"garbage":              {boundary, strings.Repeat("garbage", 100), nil, 422, "validation_failed"},
		"an endless preamble":  {boundary, strings.Repeat("a", 1<<20), nil, 400, "bad_request"},
		"no file":              {boundary, part(`Content-Disposition: form-data; name="files"`, "a") + "--x--\r\n", nil, 422, "validation_failed"},
		"a part without end":   {boundary, part(named("cut"), "aaaa"), nil, 400, "bad_request"},
		"a huge header":        {boundary, part(named("a")+"\r\nX-Pad: "+strings.Repeat("a", 1<<20), "a") + "--x--\r\n", nil, 400, "bad_request"},
		"a huge other part":    {boundary, part(`Content-Disposition: form-data; name="other"`, strings.Repeat("a", 1<<20)) + part(named("a"), "a") + "--x--\r\n", nil, 400, "bad_request"},
		"many other parts":     {boundary, strings.Repeat(part(`Content-Disposition: form-data; name="other"`, "a"), 101) + "--x--\r\n", nil, 400, "bad_request"},
		"a name that is up":    {boundary, part(named(".."), "a") + "--x--\r\n", nil, 422, "validation_failed"},
		"a name that ends":     {boundary, part(named("a/.."), "a") + "--x--\r\n", nil, 422, "validation_failed"},
		"a name with NUL":      {boundary, part(named("a\x00b"), "a") + "--x--\r\n", nil, 400, "bad_request"},
		"a name that is long":  {boundary, part(named(strings.Repeat("n", 256)), "a") + "--x--\r\n", nil, 422, "validation_failed"},
		"the recovery area":    {boundary, part(named("../recovery/x"), "a") + "--x--\r\n", nil, 200, ""}, // only the last segment
		"an encoded traversal": {boundary, part(`Content-Disposition: form-data; name="files"; filename*=UTF-8''..%2F..%2Fenc`, "a") + "--x--\r\n", nil, 200, ""},
	} {
		res, body := raw(c.contentType, c.body, c.change)
		h.want(name, res, body, c.status, c.code)
	}
	files := make([]formPart, LinkUploadFiles+1)
	for i := range files {
		files[i] = file(fmt.Sprintf("n%03d", i), "n")
	}
	res, body := h.open(linkPut, h.mint(linkPut, "many"), "", files[:LinkUploadFiles]...)
	h.want("100 files", res, body, http.StatusOK, "")
	res, body = h.open(linkPut, h.mint(linkPut, "more"), "", files...)
	h.want("101 files", res, body, http.StatusUnprocessableEntity, "validation_failed")
	got, err := os.ReadDir(h.data)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"enc", "many", "more", "x"}) {
		t.Errorf("the root holds %v", names)
	}
	if left, err := os.ReadDir(filepath.Join(h.dir, "recovery")); err != nil || len(left) != 0 {
		t.Error("temporary files left", left, err)
	}
}

// An upload stays inside the server's root, its quota, the denylist and the
// node's disk reserve, all enforced by internal/daemon/fs.
//
// Task: TASK-0615 AC-03 (S-06)
func TestAttackLinkUploadStaysInItsBounds(t *testing.T) {
	outside := t.TempDir()
	h := newLinkHarness(t, withQuota(1<<20), func(h *filesHarness) { h.denylist = []string{"secret.yml"} }, beforeOpen(func(data string) {
		if err := os.Symlink(outside, filepath.Join(data, "out")); err != nil {
			t.Fatal(err)
		}
	}))
	h.write("world/kept.txt", "kept")
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(h.data, "world", "link.txt")); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	replace := func(l *store.LinkToken) { l.Replace = true }
	upload := func(name, dir string, status int, code string, parts ...formPart) {
		t.Helper()
		res, body := h.open(linkPut, h.mint(linkPut, dir, replace), "", parts...)
		h.want(name, res, body, status, code)
	}
	upload("through a link", "out", 409, "file_type_unsupported", file("a.txt", "a"))
	upload("below a link", "out/new", 409, "file_type_unsupported", file("a.txt", "a"))
	upload("onto a link", "world", 409, "file_type_unsupported", file("link.txt", "a"))
	upload("a denied file", ".", 403, "file_denied", file("secret.yml", "a"))
	upload("beyond the quota", "world", 507, "quota_exceeded", file("big.bin", strings.Repeat("a", 2<<20)))

	// A node at its disk reserve takes nothing.
	root, err := fs.New(context.Background(), h.data, fs.Config{QuotaBytes: 1 << 30, Options: fs.Options{Owner: testOwner(), MinFreeBytes: 1 << 60}, RecoveryDir: filepath.Join(h.dir, "recovery"), TempManifest: h.db.Manifest(), RootID: h.serverID + "-full"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(context.Background()) })
	if _, err = root.DiskUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.roots.root = root
	upload("beyond the reserve", "world", 507, "disk_reserve_exceeded", file("kept.txt", "a"))
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Error("files outside of the root", left, err)
	}
	if h.content("world/kept.txt") != "kept" {
		t.Error("a refused upload changed a file")
	}
}

// A client that sends its parts with a transfer encoding header gets them
// stored as sent.
//
// Task: TASK-0615 AC-01
func TestTASK0615LinkUploadIsBinary(t *testing.T) {
	h := newLinkHarness(t)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	header := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="q.txt"`}, "Content-Transfer-Encoding": {"quoted-printable"}}
	part, err := w.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("a=3Db"))
	_ = w.Close()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.start().URL+h.path(linkPut)+"?token="+h.mint(linkPut, "."), &b)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", w.FormDataContentType())
	res, body := h.send(r)
	h.want("upload", res, body, http.StatusOK, "")
	if got := h.content("q.txt"); got != "a=3Db" {
		t.Errorf("stored %q", got)
	}
}
