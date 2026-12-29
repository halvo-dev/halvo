package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Links serves the link endpoints (SPEC-0016 D27, TASK-0615): the only routes
// with a token in the URL. Its state comes from the panel (GrantLinkToken) and
// opens one request.
type Links struct {
	Store  LinkStore
	NodeID string
	// UploadLimit returns the largest request body of an upload in bytes; 0 is
	// no limit.
	UploadLimit func(context.Context) (int64, error)
}

// LinkStore holds the state of the link tokens (internal/daemon/store).
type LinkStore interface {
	LinkToken(ctx context.Context, hash tokens.OpaqueHash, now time.Time) (*store.LinkToken, error)
	RedeemLinkToken(ctx context.Context, t store.LinkToken, now time.Time) (bool, error)
}

// linkRoute is what one link endpoint does. prepare runs before the token is
// used up: it refuses what the token does not open and what the limits do not
// allow, and returns the work and the release of what it holds. ok false means
// that it has answered.
type linkRoute struct {
	operation daemonv1.LinkTokenOperation
	prepare   func(f *Files, req *request, t *store.LinkToken, query url.Values) (work func(), release func(), ok bool)
}

var linkRoutes = map[string]linkRoute{
	"linkDownloadFile":   {daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD, (*Files).linkFile},
	"linkUploadFiles":    {daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, (*Files).linkUpload},
	"linkDownloadBackup": {daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD, (*Files).linkBackup},
}

func (f *Files) registerLinks(mux *http.ServeMux) {
	if f.Links == nil {
		return
	}
	for _, ep := range datapath.LinkEndpoints() {
		route, ok := linkRoutes[ep.OperationID]
		if !ok {
			panic("api: no link route for " + ep.OperationID)
		}
		mux.Handle(ep.Method+" "+ep.Path, httpserver.Transfer()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serveLink(w, r, ep, route) })))
		if ep.Method == http.MethodGet {
			// Without it the GET pattern would serve HEAD and use the token up:
			// link checkers and chat previews send HEAD.
			mux.HandleFunc(http.MethodHead+" "+ep.Path, func(w http.ResponseWriter, _ *http.Request) {
				linkHeaders(w)
				w.Header().Set("Allow", http.MethodGet)
				w.WriteHeader(http.StatusMethodNotAllowed)
			})
		}
	}
}

func linkHeaders(w http.ResponseWriter) {
	baseHeaders(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// serveLink is the common order of a link request: the form of the query, the
// node's freshness, the token, its bindings and its versions, the state of the
// server and the limits; then the token is used up and the work starts. A
// refused token has one answer, whatever the reason. The token is in no
// message, no log line and no answer.
func (f *Files) serveLink(w http.ResponseWriter, r *http.Request, ep datapath.Endpoint, route linkRoute) {
	linkHeaders(w)
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Vary", "Origin")
		if allowedOrigin(f.Origins, f.Origin, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", exposedHeaders)
		}
	}
	hash, query, err := tokens.ParseLinkQuery(r.URL.RawQuery)
	if err != nil {
		f.problem(w, r, apierrors.BadRequest, nil, true)
		return
	}
	ip, err := limitKey(requestOrigin(r).Client)
	if err != nil {
		f.problem(w, r, apierrors.BadRequest, nil, true)
		return
	}
	req := &request{w: w, r: r, ep: ep, serverID: r.PathValue("server_id"), ip: ip}
	checked, ok := f.preAuthSlot(ip)
	if !ok {
		f.limited(req)
		return
	}
	defer checked()
	if !f.Authority.Fresh() {
		f.revoked(w, r, revocation.ErrStale)
		return
	}
	token, err := f.Links.Store.LinkToken(r.Context(), hash, f.now())
	if err != nil {
		f.linkFailed(req, err)
		return
	}
	if token == nil || token.NodeID != f.Links.NodeID || token.ServerID != req.serverID || token.Operation != route.operation || token.BackupID != r.PathValue("backup_id") {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	req.claims = tokens.DataPathClaims{ID: token.DownloadJTI, UserID: token.UserID, ServerID: token.ServerID, AuthVersion: token.AuthVersion, GrantGeneration: token.GrantGeneration}
	done, err := f.linkSession(req)
	defer done()
	if errors.Is(err, revocation.ErrRevoked) {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	if err != nil {
		f.revoked(w, r, err)
		return
	}
	releaseIP, ok := f.ipSlot(r)
	if !ok {
		f.limited(req)
		return
	}
	defer releaseIP()
	work, release, ok := route.prepare(f, req, token, query)
	if !ok {
		return
	}
	defer release()
	used, err := f.Links.Store.RedeemLinkToken(r.Context(), *token, f.now())
	if err != nil {
		f.linkFailed(req, err)
		return
	}
	if !used {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	checked()
	work()
}

// linkSession registers the request with the revocation authority and then
// checks its versions, as serve does; done ends it.
func (f *Files) linkSession(req *request) (done func(), err error) {
	ctx, cancel := context.WithCancelCause(req.r.Context())
	req.ctx = ctx
	session := revocation.Session{UserID: req.claims.UserID, ServerID: req.claims.ServerID, AuthVersion: req.claims.AuthVersion, GrantGeneration: req.claims.GrantGeneration, Close: func(reason error) { cancel(reason) }}
	unregister := f.Authority.Register(session)
	rc := http.NewResponseController(req.w)
	stopAbort := context.AfterFunc(ctx, func() {
		if cause := context.Cause(ctx); errors.Is(cause, revocation.ErrRevoked) || errors.Is(cause, revocation.ErrStale) || errors.Is(cause, revocation.ErrRestoring) {
			_ = rc.SetReadDeadline(time.Now())
			_ = rc.SetWriteDeadline(time.Now())
		}
	})
	return func() { stopAbort(); unregister(); cancel(nil) }, f.Authority.Check(session)
}

// preAuthSlot takes one of the slots for requests that are not authorized yet
// (PreParsePerIP, PreParsePerNode), which the download forms share.
func (f *Files) preAuthSlot(ip string) (func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.preIP[ip] >= PreParsePerIP || f.preNode >= PreParsePerNode {
		return nil, false
	}
	f.preIP[ip]++
	f.preNode++
	released := false
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !released {
			released = true
			decrement(f.preIP, ip)
			f.preNode--
		}
	}, true
}

func (f *Files) limited(req *request) {
	req.w.Header().Set("Retry-After", "1")
	f.problem(req.w, req.r, apierrors.RateLimited, nil, true)
}

func (f *Files) linkFailed(req *request, err error) {
	f.requestLogger(req.r).Error("link token not checked", "server_id", req.serverID, "operation", req.ep.OperationID, "error", err.Error())
	f.problem(req.w, req.r, apierrors.Internal, nil, true)
}

// linkFile downloads the one file of the token; the query names none.
func (f *Files) linkFile(req *request, t *store.LinkToken, _ url.Values) (func(), func(), bool) {
	release, ok := f.slot(f.downs, &f.downsAll, req.serverID, DownloadsPerServer, DownloadsPerNode)
	if !ok {
		f.limited(req)
		return nil, nil, false
	}
	return func() { f.sendFile(req, t.Path) }, release, true
}

// linkBackup streams the prepared download of the token. The backup service
// has limits of its own.
func (f *Files) linkBackup(req *request, _ *store.LinkToken, _ url.Values) (func(), func(), bool) {
	return func() { f.downloadBackup(req) }, func() {}, true
}

// linkDirectory resolves the directory of an upload: the one of the token, or
// the one the query names if it is that directory or below it. valid false is
// no directory at all, inside false one the token does not open.
func linkDirectory(bound string, query url.Values) (dir string, valid, inside bool) {
	named, present := query["directory"]
	if !present {
		return bound, true, true
	}
	if len(named) != 1 || named[0] == "" {
		return "", false, false
	}
	dir = strings.TrimPrefix(named[0], "/")
	if dir == "" {
		dir = "."
	}
	if dir != "." && fs.ValidatePath(dir) != nil {
		return "", false, false
	}
	return dir, true, bound == "." || dir == bound || strings.HasPrefix(dir, bound+"/")
}
