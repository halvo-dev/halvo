package api

import (
	"bytes"
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// File API limits of SPEC-0003 § Limits.
const (
	RESTBodyLimit   = 64 << 10
	FormBodyLimit   = 32 << 10
	FormTokenLimit  = 4 << 10
	PathLimit       = 4096
	PreParseTimeout = 2 * time.Second
	PreParsePerIP   = 8
	PreParsePerNode = 64
	// RequestsPerUser is how many requests a user has at a time, over all
	// tokens, download sessions, servers and addresses (S-08): the panel makes
	// the calls of all its users from one address, and none of them may take
	// the places of the others (S-09). One address is bounded by its share of
	// the listener (internal/daemon/connlimit).
	RequestsPerUser = 64
	TokenRate       = 20
	TokenBurst      = 40
	// MaxLiveTokensPerServer bounds the per-jti buckets one server holds at
	// once (DAEMON-04); a new token beyond it is rate limited until older
	// tokens expire. Data-path tokens live at most 10 min, so this is ~7
	// fresh tokens per second per server, sustained.
	MaxLiveTokensPerServer = 4096
	WritesPerServer        = 4
	WritesPerNode          = 32
	DownloadsPerServer     = 8
	DownloadsPerNode       = 64
	ListLimit              = 5000
	// ContentReadLimit is the largest file readContent returns without
	// NodeSettings.editor_max_bytes, MaxContentReadLimit with any (TASK-0691).
	ContentReadLimit      = 4 << 20
	MaxContentReadLimit   = 16 << 20
	ContentReadsPerServer = 8
	ContentReadsPerNode   = 64
	BatchLimit            = 100
	DeleteDeadline        = 30 * time.Second
	restDeadline          = 45 * time.Second
)

// FileRoots is the root registry (internal/daemon/roots).
type FileRoots interface {
	Acquire(ctx context.Context, serverID string) (*fs.Root, func(), error)
	Usage(serverID string) (used, quota int64, reconciledAt time.Time, ok bool)
}

// FileOperations is the file-operation manager (internal/daemon/fileops).
type FileOperations interface {
	Submit(ctx context.Context, op *store.FileOperation) error
	Get(ctx context.Context, serverID, id string) (*store.FileOperation, error)
	List(ctx context.Context, serverID string) ([]*store.FileOperation, error)
	Cancel(ctx context.Context, serverID, id string) (*store.FileOperation, error)
	// StartPull and Wait serve createPull (SPEC-0014 D13).
	StartPull(ctx context.Context, p fileops.PullRequest) (*store.FileOperation, error)
	Wait(ctx context.Context, id string)
}

// Authorizer is the revocation authority (internal/daemon/revocation).
type Authorizer interface {
	Fresh() bool
	Register(revocation.Session) func()
	Check(revocation.Session) error
}

// Files is the daemon File API (SPEC-0003 § 3) on the data-path listener.
type Files struct {
	Backups interface {
		Download(context.Context, string, string, string, io.Writer, func(string), func()) error
	}
	// Exports serves resumable backup downloads (SPEC-0006 D124); without it
	// every backup download streams.
	Exports interface {
		// ExchangeExport consumes the token (server, backup, jti) of a
		// resumable download; the function ends the use of the export. A nil
		// export without an error is a token of a streamed one.
		ExchangeExport(ctx context.Context, server, backup, jti string) (*backup.Export, func(), error)
		OpenExport(id string) (backup.ExportReader, error)
	}
	WriteFenced func(context.Context, string) bool
	// TransferFenced reports a server write-fenced by a transfer on this
	// source node (SPEC-0011 D35(5): server_transferring).
	TransferFenced func(context.Context, string) bool
	// Transfers receives the node-to-node transfer stream (SPEC-0011).
	Transfers TransferReceiver
	// Console holds the retained console lines (getConsoleLog); nil knows
	// no server.
	Console interface {
		Pipeline(serverID string) (*console.Pipeline, bool)
	}
	Verifier  *tokens.DataPathVerifier
	Authority Authorizer
	Roots     FileRoots
	Ops       FileOperations
	// Origin is the panel origin from enrollment (D17).
	Origin  string
	Origins *OriginSet
	// SingleUse records download token IDs (D49, D51).
	SingleUse tokens.SingleUseStore
	Logger    *slog.Logger
	// Links serves the link endpoints (SPEC-0016 D27); nil has none.
	Links *Links
	// Activity records the server:file.* event of each successful write
	// request and download (SPEC-0008 D10). Nil records nothing.
	Activity *activity.Recorder
	// ArchiveLimits bound the archive download (D47); zero is
	// archive.DefaultLimits() (tests shorten it).
	ArchiveLimits archive.Limits
	// PullDisabled reports --no-remote-download or NodeSettings.pull_disabled
	// (SPEC-0014 D13, D67); nil never disables.
	PullDisabled func() bool
	// UploadLimit is the node's limit for one written file in bytes, 0 for none
	// (NodeSettings.upload_limit_mib, TASK-0578); an error refuses the write.
	// Nil is no limit.
	UploadLimit func(context.Context) (int64, error)
	// EditorMaxBytes is NodeSettings.editor_max_bytes, 0 when the panel sent
	// none (TASK-0691); nil is always 0.
	EditorMaxBytes func() uint32
	// PullHTTP reports whether a pull URL may use plain http now: with the
	// node's setting (D78) or the test origins of a halvo_e2e build (D76).
	// The pull client checks every request again; nil refuses http.
	PullHTTP func(context.Context) bool
	// InstallLogDir is --install-log-dir (SPEC-0014 D19: getInstallLog).
	InstallLogDir string
	// SearchSkip returns --search-skip (SPEC-0014 D11) or the value of the
	// panel (SPEC-0017 D9). A nil function or list is
	// fs.DefaultSearchSkip().
	SearchSkip func() []string
	// PreParseTimeout and DeleteDeadline override the § Limits values (tests).
	PreParseTimeout time.Duration
	DeleteDeadline  time.Duration
	// Hook pauses at "verified" (after the token check, before the request is
	// registered) in tests.
	Hook func(point string)
	// deleteStep, when set (tests), replaces the wall-clock DeleteDeadline of
	// a delete request: it runs between the bounded steps of a tree removal,
	// and calling end there ends the request as its deadline would.
	deleteStep func(end context.CancelFunc)

	// RESTDeadline overrides the 45 s REST route deadline (tests).
	RESTDeadline time.Duration
	// SessionReadAllowance overrides DownloadSessionReadAllowance (tests).
	SessionReadAllowance int64
	// Now is the session clock (tests); nil is time.Now.
	Now func() time.Time

	sessions sessionTable

	mu      sync.Mutex
	forms   []*waitingForm // and links, the oldest one first
	active  map[string]int // requests per user
	buckets map[string]*jtiBucket
	// expiry orders buckets by expiry for bounded pruning; serverTokens
	// counts the buckets per server (DAEMON-04).
	expiry       jtiHeap
	serverTokens map[string]int
	writes       places
	downs        places
	reads        places
	archives     places // SPEC-0014 D47
}

// places counts the transfers of one kind that run at the moment: content
// reads and writes, downloads or archive downloads.
type places struct {
	perServer, perNode int
	node               int
	servers, users     map[string]int
}

func newPlaces(perServer, perNode int) places {
	return places{perServer: perServer, perNode: perNode, servers: map[string]int{}, users: map[string]int{}}
}

type jtiBucket struct {
	bucket  console.Bucket
	expires time.Time
	id      string
	server  string
}

// jtiPruneBudget is the most expired buckets one admission removes. Each
// admission adds at most one bucket, so pruning keeps up with any load.
const jtiPruneBudget = 32

// jtiHeap is a min-heap of buckets by expiry (container/heap).
type jtiHeap []*jtiBucket

func (h jtiHeap) Len() int           { return len(h) }
func (h jtiHeap) Less(i, j int) bool { return h[i].expires.Before(h[j].expires) }
func (h jtiHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *jtiHeap) Push(x any)        { *h = append(*h, x.(*jtiBucket)) }
func (h *jtiHeap) Pop() any {
	old := *h
	b := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return b
}

func (f *Files) logger() *slog.Logger {
	if f.Logger == nil {
		return slog.Default()
	}
	return f.Logger
}

func (f *Files) init() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active == nil {
		f.active, f.buckets = map[string]int{}, map[string]*jtiBucket{}
		f.serverTokens = map[string]int{}
		f.writes, f.downs = newPlaces(WritesPerServer, WritesPerNode), newPlaces(DownloadsPerServer, DownloadsPerNode)
		f.reads, f.archives = newPlaces(ContentReadsPerServer, ContentReadsPerNode), newPlaces(ArchiveDownloadsPerServer, ArchiveDownloadsPerNode)
	}
}

// request is one verified File API request.
type request struct {
	w        http.ResponseWriter
	r        *http.Request
	ctx      context.Context
	ep       datapath.Endpoint
	claims   tokens.DataPathClaims
	serverID string
	form     url.Values
	ip       string
}

type opHandler func(*request)

// Register mounts every File API operation of gen/datapath on mux with its
// route class (D40) and the CORS preflight.
func (f *Files) Register(mux *http.ServeMux) {
	f.init()
	handlers := f.handlers()
	for _, ep := range datapath.Endpoints() {
		h, ok := handlers[ep.OperationID]
		if !ok {
			panic("api: no handler for " + ep.OperationID)
		}
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(w, r, ep, h) })
		var routed http.Handler
		if ep.RouteClass == datapath.RouteTransfer {
			routed = httpserver.Transfer()(inner)
		} else {
			routed = httpserver.REST(httpserver.RouteLimits{MaxBodyBytes: RESTBodyLimit, Deadline: f.restDeadline()})(inner)
		}
		mux.Handle(ep.Method+" "+ep.Path, routed)
	}
	for _, path := range []string{"fs/", "console/log", "install/log"} {
		mux.Handle("OPTIONS /api/servers/{server_id}/"+path, f.preflight(allowedOrigin))
	}
	for _, path := range []string{"fs/download-sessions", "fs/download-sessions/{session_id}"} {
		mux.Handle("OPTIONS /api/servers/{server_id}/"+path, f.preflight(allowedPanelOrigin))
	}
	// SPEC-0011 D21 (TASK-0103): the node-to-node transfer stream.
	f.registerPeer(mux)
	// SPEC-0014 D29, D61 (TASK-0128): the download-session reads.
	f.registerSessions(mux)
	// SPEC-0016 D27 (TASK-0615): the link endpoints.
	f.registerLinks(mux)
}

func (f *Files) handlers() map[string]opHandler {
	handlers := map[string]opHandler{
		"listEntries":     f.listEntries,
		"readContent":     f.readContent,
		"writeContent":    f.writeContent,
		"downloadFile":    f.downloadFile,
		"downloadBackup":  f.downloadBackup,
		"moveEntries":     f.moveEntries,
		"deleteEntries":   f.deleteEntries,
		"createDirectory": f.createDirectory,
		"changeMode":      f.changeMode,
		"createArchive":   f.createArchive,
		"extractArchive":  f.extractArchive,
		"listOperations":  f.listOperations,
		"getOperation":    f.getOperation,
		"cancelOperation": f.cancelOperation,
		// SPEC-0014 (TASK-0133).
		"copyFile":              f.copyFile,
		"searchFiles":           f.searchFiles,
		"createDownloadSession": f.createDownloadSession,
		"downloadArchive":       f.downloadArchive,
		"getInstallLog":         f.getInstallLog,
		"getConsoleLog":         f.getConsoleLog,
		"createPull":            f.createPull,
	}
	return handlers
}

// Bounds of getConsoleLog (contracts/openapi/daemon.yaml).
const (
	consoleTailLines = 100
	consoleTailBytes = 1 << 20
)

// getConsoleLog answers the last retained console lines, oldest first
// (TASK-0560; the token is exactly console.read without perms). What is
// retained is the console backlog, so it also answers after a stop. Not
// recorded.
func (f *Files) getConsoleLog(req *request) {
	query, err := url.ParseQuery(req.r.URL.RawQuery)
	if err != nil {
		f.validation(req.w, req.r, "/tail")
		return
	}
	count := consoleTailLines
	if tail, present := query["tail"]; present {
		count, err = strconv.Atoi(query.Get("tail"))
		if len(tail) != 1 || err != nil || count < 1 || count > consoleTailLines {
			f.validation(req.w, req.r, "/tail")
			return
		}
	}
	var pipeline *console.Pipeline
	found := false
	if f.Console != nil {
		pipeline, found = f.Console.Pipeline(req.serverID)
	}
	if !found {
		f.problem(req.w, req.r, apierrors.NotFound, nil, false)
		return
	}
	body, err := consoleTail(pipeline.Tail(count))
	if err != nil {
		f.problem(req.w, req.r, apierrors.Internal, nil, false)
		return
	}
	req.w.Header().Set("Content-Type", "application/json")
	_, _ = req.w.Write(body)
}

// consoleTail encodes the newest of lines that fit in consoleTailBytes. The
// bound is on the encoded answer: escapes make a line up to six times longer.
func consoleTail(lines []string) ([]byte, error) {
	const head, end = `{"lines":[`, `]}`
	size, first := len(head)+len(end), len(lines)
	encoded := make([][]byte, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		b, err := json.Marshal(lines[i])
		if err != nil {
			return nil, err
		}
		if size += len(b) + 1; size > consoleTailBytes {
			break
		}
		encoded[i], first = b, i
	}
	return slices.Concat([]byte(head), bytes.Join(encoded[first:], []byte(",")), []byte(end)), nil
}

func baseHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

const exposedHeaders = "Content-Length, Last-Modified, ETag, X-Halvo-File-Mode"

// serve is the common order of § 3 before any work: Origin → (download:
// bounded form pre-parse) → token → freshness → register → watermark →
// perms → rate and concurrency limits; the handler then looks up the
// server, acquires the root and reads the body.
func (f *Files) serve(w http.ResponseWriter, r *http.Request, ep datapath.Endpoint, h opHandler) {
	baseHeaders(w)
	origin := r.Header.Get("Origin")
	if origin == "null" && nullOrigin(ep.OperationID) {
		// SPEC-0003 D52: a download form is a cross-origin POST navigation,
		// which carries "Origin: null" under the panel's Referrer-Policy:
		// same-origin. Only the form routes the SPA submits top-level take
		// it (nullOrigin), and each one is bound to a token used once: a
		// fresh single-use token (singleUse) or, for downloadBackup, the jti
		// of its prepared backup grant. Every other route rejects null.
		origin = ""
	}
	allowed := allowedOrigin
	if startsSession(ep.OperationID) {
		allowed = allowedPanelOrigin
	}
	if origin != "" && !allowed(f.Origins, f.Origin, origin) {
		f.problem(w, r, apierrors.CrossOriginRejected, nil, true)
		return
	}
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Expose-Headers", exposedHeaders)
	}
	ip, err := limitKey(requestOrigin(r).Client)
	if err != nil {
		f.problem(w, r, apierrors.BadRequest, nil, true)
		return
	}
	req := &request{w: w, r: r, ep: ep, serverID: r.PathValue("server_id"), ip: ip}
	var credential secret.Secret
	if ep.CredentialFormField != "" {
		form, code := f.preparse(w, r, ip, ep.OperationID)
		if code != "" {
			f.problem(w, r, code, nil, true)
			return
		}
		req.form = form
		credential = secret.New(form.Get(ep.CredentialFormField))
	} else {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			f.problem(w, r, apierrors.TokenInvalid, nil, true)
			return
		}
		credential = secret.New(token)
	}
	var claims tokens.DataPathClaims
	if singleUse(ep.OperationID) {
		// Single use (D49, D51) and fresh: a token issued for longer than
		// DownloadTokenLifetime is refused (SPEC-0003 D52, SPEC-0014 D34).
		claims, err = f.Verifier.VerifySingleUse(r.Context(), credential.Reveal(), tokens.Scope(ep.Scope), req.serverID, DownloadTokenLifetime, f.SingleUse)
	} else {
		claims, err = f.Verifier.Verify(credential.Reveal(), tokens.Scope(ep.Scope), req.serverID)
	}
	if err != nil {
		code := apierrors.TokenInvalid
		if errors.Is(err, tokens.ErrExpired) {
			code = apierrors.TokenExpired
		}
		f.problem(w, r, code, nil, true)
		return
	}
	req.claims = claims
	if f.Hook != nil {
		f.Hook("verified")
	}
	if !f.Authority.Fresh() {
		w.Header().Set("Retry-After", "30")
		f.problem(w, r, apierrors.AuthorizationUnavailable, nil, true)
		return
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	session := revocation.Session{UserID: claims.UserID, ServerID: claims.ServerID, AuthVersion: claims.AuthVersion, GrantGeneration: claims.GrantGeneration, Close: func(reason error) { cancel(reason) }}
	unregister := f.Authority.Register(session)
	defer unregister()
	// A revocation or staleness must stop a transfer that is blocked in a
	// body read or a response write at once (§ 6.5: within 1 s), not only at
	// its next I/O: the connection's deadlines are set to now. A normal end
	// of the request (cause context.Canceled) changes nothing.
	rc := http.NewResponseController(w)
	stopAbort := context.AfterFunc(ctx, func() {
		if cause := context.Cause(ctx); errors.Is(cause, revocation.ErrRevoked) || errors.Is(cause, revocation.ErrStale) || errors.Is(cause, revocation.ErrRestoring) {
			_ = rc.SetReadDeadline(time.Now())
			_ = rc.SetWriteDeadline(time.Now())
		}
	})
	defer stopAbort()
	if err = f.Authority.Check(session); err != nil {
		f.revoked(w, r, err)
		return
	}
	if claims.DenylistBypass {
		// SPEC-0014 D36: only a verified dlb claim (files.* scopes only, the
		// tokens package refuses it elsewhere) bypasses the egg file
		// denylist, and only in the File API; SFTP enforces it always.
		ctx = fs.BypassDenylist(ctx)
	}
	req.ctx = ctx
	if code := f.checkPerms(req); code != "" {
		f.problem(w, r, code, nil, true)
		return
	}
	if ep.Scope == datapath.ScopeFilesWrite && f.TransferFenced != nil && f.TransferFenced(ctx, req.serverID) {
		f.problem(w, r, apierrors.ServerTransferring, nil, true)
		return
	}
	if ep.Scope == datapath.ScopeFilesWrite && f.WriteFenced != nil && f.WriteFenced(ctx, req.serverID) {
		f.problem(w, r, apierrors.ServerRestoring, nil, true)
		return
	}
	release, ok := f.admit(claims)
	if !ok {
		w.Header().Set("Retry-After", "1")
		f.problem(w, r, apierrors.RateLimited, nil, true)
		return
	}
	defer release()
	connlimit.KeepForUser(ctx, claims.UserID)
	h(req)
	connlimit.Answered(ctx, w) // still one of the requests of the user
}

// DownloadTokenLifetime bounds the issued lifetime of a single-use form
// token (SPEC-0003 D49: download tokens live 60 s; the panel issues files.read
// tokens with that lifetime).
const DownloadTokenLifetime = 60 * time.Second

// nullOrigin lists the form-POST routes the SPA submits top-level, which
// therefore arrive with Origin: null (SPEC-0003 D52): the file download,
// the backup download, the download-session exchange and the archive
// download. TestNullOriginRoutesAreBoundToOneUse checks that each is in
// singleUse or is downloadBackup (bound to its prepared grant's jti).
func nullOrigin(operationID string) bool {
	switch operationID {
	case "downloadFile", "downloadBackup", "createDownloadSession", "downloadArchive":
		return true
	}
	return false
}

func (f *Files) restDeadline() time.Duration {
	if f.RESTDeadline > 0 {
		return f.RESTDeadline
	}
	return restDeadline
}

// singleUse lists the operations whose token's jti is consumed (SPEC-0003
// D49, D51; SPEC-0014 D34: the session exchange, D47: the archive
// download).
func singleUse(operationID string) bool {
	switch operationID {
	case "downloadFile", "createDownloadSession", "downloadArchive":
		return true
	}
	return false
}

// revoked answers a failed watermark or freshness check.
func (f *Files) revoked(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, revocation.ErrRevoked) {
		f.problem(w, r, apierrors.SessionRevoked, nil, true)
		return
	}
	w.Header().Set("Retry-After", "30")
	f.problem(w, r, apierrors.AuthorizationUnavailable, nil, true)
}

// checkPerms checks the endpoint's perms (x-halvo-data-perms or by param).
func (f *Files) checkPerms(req *request) apierrors.Code {
	perms := req.ep.Perms
	if req.ep.PermsParam != "" {
		value := req.r.URL.Query().Get(req.ep.PermsParam)
		perms = nil
		found := false
		for _, p := range req.ep.ParamPerms {
			if p.Value == value {
				perms, found = p.Perms, true
			}
		}
		if !found {
			return apierrors.ValidationFailed
		}
	}
	for _, p := range perms {
		if !req.claims.HasPerm(string(p)) {
			return apierrors.Forbidden
		}
	}
	return ""
}

// admit takes the per-jti rate and one of the requests of the user (D19). Its
// work is bounded: at most jtiPruneBudget expired buckets are pruned, and a
// server holds at most MaxLiveTokensPerServer buckets (DAEMON-04).
func (f *Files) admit(claims tokens.DataPathClaims) (func(), bool) {
	now := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneBucketsLocked(now)
	if f.active[claims.UserID] >= RequestsPerUser {
		return nil, false
	}
	b := f.buckets[claims.ID]
	if b == nil {
		if f.serverTokens[claims.ServerID] >= MaxLiveTokensPerServer {
			return nil, false
		}
		b = &jtiBucket{bucket: console.NewBucket(TokenRate, TokenBurst, now), expires: claims.ExpiresAt.Add(tokens.DataPathLeeway), id: claims.ID, server: claims.ServerID}
		f.buckets[claims.ID] = b
		f.serverTokens[claims.ServerID]++
		heap.Push(&f.expiry, b)
	}
	if !b.bucket.Allow(now) {
		return nil, false
	}
	return f.userSlotLocked(claims.UserID)
}

// userSlot takes one of the RequestsPerUser requests of a user.
func (f *Files) userSlot(user string) (func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.userSlotLocked(user)
}

func (f *Files) userSlotLocked(user string) (func(), bool) {
	if f.active[user] >= RequestsPerUser {
		return nil, false
	}
	f.active[user]++
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			decrement(f.active, user)
		})
	}, true
}

// pruneBucketsLocked removes up to jtiPruneBudget buckets expired at now.
func (f *Files) pruneBucketsLocked(now time.Time) {
	for range jtiPruneBudget {
		if len(f.expiry) == 0 || !now.After(f.expiry[0].expires) {
			return
		}
		b := heap.Pop(&f.expiry).(*jtiBucket)
		delete(f.buckets, b.id)
		decrement(f.serverTokens, b.server)
	}
}

// slot takes one of the places p for a transfer. A server and the node have
// their caps, and one user has at most half of the node's places, over all
// servers, tokens, download sessions and addresses. The other half is there for
// everybody else, however long the transfers of that user take (S-08, S-09).
func (f *Files) slot(p *places, server, user string) (func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.servers[server] >= p.perServer || p.node >= p.perNode || p.users[user] >= p.perNode/2 {
		return nil, false
	}
	p.servers[server]++
	p.users[user]++
	p.node++
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			decrement(p.servers, server)
			decrement(p.users, user)
			p.node--
		})
	}, true
}

// Active reports the held counters (leak tests).
func (f *Files) Active() (preparse, requests, writes, downloads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.active {
		requests += n
	}
	return len(f.forms), requests, f.writes.node, f.downs.node
}

// waitingForm is a request that has one of the places from before the check of
// its token: a download form whose body the node still reads, or a link whose
// token it looks up. lost is closed when a newer request has the place. It is nil
// for a link: that one does not wait for its client, so it keeps its place.
type waitingForm struct {
	address string
	lost    chan struct{}
}

// formPlace takes one of the PreParsePerIP places of an address and the
// PreParsePerNode of the node for a form, until done runs. If none is free, the
// new form takes the place of the oldest one of the address that has most of
// them: a form shows its token at once, and nobody needs an identity to leave
// one open (S-08). So no address keeps the forms of others out (S-09), unless it
// sends new ones faster than theirs arrive. ok is false when only links have the
// places.
func (f *Files) formPlace(address string) (lost <-chan struct{}, done func(), ok bool) {
	form := &waitingForm{address: address, lost: make(chan struct{})}
	done, ok = f.preAuthPlace(form)
	return form.lost, done, ok
}

// linkPlace is formPlace for a link. It takes the place of a form in the same
// way, but no newer request takes its own.
func (f *Files) linkPlace(address string) (done func(), ok bool) {
	return f.preAuthPlace(&waitingForm{address: address})
}

func (f *Files) preAuthPlace(form *waitingForm) (done func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := map[string]int{}
	for _, w := range f.forms {
		count[w.address]++
	}
	if own := count[form.address] >= PreParsePerIP; own || len(f.forms) >= PreParsePerNode {
		from := -1
		for i, w := range f.forms { // the oldest one first
			if w.lost == nil || own && w.address != form.address {
				continue
			}
			if from < 0 || count[w.address] > count[f.forms[from].address] {
				from = i
			}
		}
		if from < 0 {
			return nil, false
		}
		close(f.forms[from].lost)
		f.forms = slices.Delete(f.forms, from, from+1)
	}
	f.forms = append(f.forms, form)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.forms = slices.DeleteFunc(f.forms, func(w *waitingForm) bool { return w == form })
	}, true
}

// preparse reads the download form before verification (D30): at most
// 32 KiB within the pre-parse deadline, under its own pre-auth limits of 8
// per client IP (IPv6 /64) and 64 per node (formPlace); token exactly once, plus path
// exactly once for downloadFile and createDownloadSession, root exactly once
// and paths 1 to 100 times for downloadArchive (SPEC-0014 D34, D47).
// downloadBackup accepts token only.
func (f *Files) preparse(w http.ResponseWriter, r *http.Request, ip, operationID string) (url.Values, apierrors.Code) {
	lost, done, ok := f.formPlace(ip)
	if !ok {
		w.Header().Set("Retry-After", "1")
		return nil, apierrors.RateLimited
	}
	defer done()
	if f.Hook != nil {
		f.Hook("preparse")
	}
	if mt := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]); !strings.EqualFold(mt, "application/x-www-form-urlencoded") {
		return nil, apierrors.BadRequest
	}
	if r.ContentLength > FormBodyLimit {
		return nil, apierrors.BadRequest
	}
	timeout := f.PreParseTimeout
	if timeout <= 0 {
		timeout = PreParseTimeout
	}
	type result struct {
		body []byte
		err  error
	}
	read := make(chan result, 1)
	go func() {
		buf := make([]byte, 0, 4096)
		chunk := make([]byte, 4096)
		for {
			n, err := r.Body.Read(chunk)
			buf = append(buf, chunk[:n]...)
			if len(buf) > FormBodyLimit {
				read <- result{err: errFormTooLarge}
				return
			}
			if err != nil {
				if errors.Is(err, errEOF) {
					err = nil
				}
				read <- result{body: buf, err: err}
				return
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var res result
	select {
	case res = <-read:
	case <-lost:
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		w.Header().Set("Retry-After", "1")
		return nil, apierrors.RateLimited
	case <-timer.C:
		// Unblock the reader; the connection closes after the answer.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		return nil, apierrors.BadRequest
	case <-r.Context().Done():
		return nil, apierrors.BadRequest
	}
	if res.err != nil {
		return nil, apierrors.BadRequest
	}
	form, err := url.ParseQuery(string(res.body))
	if err != nil || len(form["token"]) != 1 {
		return nil, apierrors.BadRequest
	}
	// Every form route uses the same bounded parser. File downloads and the
	// download-session exchange also require path; backup identity comes
	// from the route, never the body.
	switch operationID {
	case "downloadFile", "createDownloadSession":
		if len(form) != 2 || len(form["path"]) != 1 {
			return nil, apierrors.BadRequest
		}
	case "downloadArchive":
		if len(form) != 3 || len(form["root"]) != 1 || len(form["paths"]) < 1 || len(form["paths"]) > 100 {
			return nil, apierrors.BadRequest
		}
	default:
		if len(form) != 1 {
			return nil, apierrors.BadRequest
		}
	}
	// A token over FormTokenLimit (4 KiB) is left to the verifier, which
	// bounds every token to the same 4 KiB: it is then token_invalid like
	// every other rejected token (AC-23), still before any file access.
	for _, key := range []string{"path", "root", "paths"} {
		for _, value := range form[key] {
			if len(value) > PathLimit {
				return nil, apierrors.BadRequest
			}
		}
	}
	return form, ""
}

var errFormTooLarge = errors.New("api: form too large")

// problem writes an RFC 9457 problem with a catalog code; closing marks a
// request rejected before any work (Connection: close).
func (f *Files) problem(w http.ResponseWriter, _ *http.Request, code apierrors.Code, fields []daemonapi.FieldError, closing bool) {
	writeProblem(w, code, fields, closing)
}

func writeProblem(w http.ResponseWriter, code apierrors.Code, fields []daemonapi.FieldError, closing bool) {
	def, ok := apierrors.Describe(code)
	if !ok {
		code = apierrors.Internal
		def, _ = apierrors.Describe(code)
	}
	p := daemonapi.Problem{Type: daemonapi.ProblemType(def.Type), Title: def.Title, Status: daemonapi.ProblemStatus(def.Status), Code: code}
	if len(fields) > 0 {
		p.Errors = &fields
	}
	if closing {
		w.Header().Set("Connection", "close")
	}
	// Same headers as the panel's problem writer, independent of whether
	// baseHeaders already ran on this path (GA-07).
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(def.Status)
	_ = json.NewEncoder(w).Encode(p)
}

func (f *Files) validation(w http.ResponseWriter, r *http.Request, pointers ...string) {
	fields := make([]daemonapi.FieldError, 0, len(pointers))
	for _, p := range pointers {
		fields = append(fields, daemonapi.FieldError{Code: apierrors.ValidationFailed, Pointer: p})
	}
	f.problem(w, r, apierrors.ValidationFailed, fields, false)
}

// Handler serves the console route and the File API on one mux.
func Handler(console *Console, files *Files) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /api/servers/{server_id}/console", console)
	// SPEC-0014 D60: the install output stream (scope install.read).
	mux.Handle("GET /api/servers/{server_id}/install/stream", console.InstallStream())
	if files != nil {
		files.Register(mux)
	}
	// TASK-0258: panel cookies of the same host never pass the edge.
	return StripForeignCookies(mux)
}
