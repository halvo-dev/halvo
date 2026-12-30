package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Download sessions (SPEC-0014 D34, D61; T-R03).
const (
	// DownloadSessionCookie is the session cookie: Secure, HttpOnly,
	// SameSite=Lax, no Domain, Path = the session's URL (D61).
	DownloadSessionCookie = "__Secure-halvo_dl"
	// DownloadSessionLifetime bounds a session (D34: at most 10 minutes).
	DownloadSessionLifetime = 10 * time.Minute
	// DownloadSessionsPerServer and DownloadSessionsPerUser bound the live
	// sessions of one server and of one user (S-09: never only a global
	// key); DownloadSessionsPerNode is the backstop. A full bound refuses
	// the exchange with rate_limited.
	DownloadSessionsPerServer = 64
	DownloadSessionsPerUser   = 32
	DownloadSessionsPerNode   = 4096
	// DownloadSessionReadFactor and DownloadSessionReadAllowance bound the
	// bytes one session serves over all its GETs: factor × the file size
	// plus the allowance (enough for many resumes), so repeated Range
	// requests cannot turn one session into unbounded disk reads. Past the
	// budget the session is invalid (the uniform 404).
	DownloadSessionReadFactor    = 4
	DownloadSessionReadAllowance = 64 << 20
)

// downloadSession is one exchanged download token: bound to the user, the
// server, the path, the file identity, the jti, auth_version and the grant
// generation of the token that created it.
type downloadSession struct {
	id              string
	secret          [sha256.Size]byte // SHA-256 of the cookie value
	serverID        string
	userID          string
	path            string
	identity        fs.Identity
	jti             string
	authVersion     uint64
	grantGeneration uint64
	bypass          bool // the token's verified dlb claim (D36)
	expires         time.Time
	// backup is set for the session of a backup export (SPEC-0006 D124); it
	// has no path, and neither kind of session opens the other's route.
	backup *backupSession

	mu         sync.Mutex
	invalid    bool
	recorded   bool
	served     int64 // bytes admitted over all GETs
	running    int   // running GETs of a backup session
	ip         string
	unregister func()
	timer      *time.Timer
}

func (s *downloadSession) revocation(closeFn func(error)) revocation.Session {
	return revocation.Session{UserID: s.userID, ServerID: s.serverID, AuthVersion: s.authVersion, GrantGeneration: s.grantGeneration, Close: closeFn}
}

func (s *downloadSession) valid(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.invalid && now.Before(s.expires)
}

func (s *downloadSession) invalidate() {
	s.mu.Lock()
	s.invalid = true
	s.mu.Unlock()
}

// sessionTable holds the live sessions (in memory only: a session never
// outlives the daemon process, ADR-0026 keeps no domain state here).
type sessionTable struct {
	mu       sync.Mutex
	sessions map[string]*downloadSession
}

func (t *sessionTable) add(s *downloadSession) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = map[string]*downloadSession{}
	}
	if len(t.sessions) >= DownloadSessionsPerNode {
		return false
	}
	perServer, perUser := 0, 0
	for _, o := range t.sessions {
		if o.serverID == s.serverID {
			perServer++
		}
		if o.userID == s.userID {
			perUser++
		}
	}
	if perServer >= DownloadSessionsPerServer || perUser >= DownloadSessionsPerUser {
		return false
	}
	t.sessions[s.id] = s
	return true
}

func (t *sessionTable) get(id string) *downloadSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[id]
}

func (t *sessionTable) remove(id string) {
	t.mu.Lock()
	s := t.sessions[id]
	delete(t.sessions, id)
	t.mu.Unlock()
	if s != nil {
		s.invalidate()
		s.mu.Lock()
		unregister := s.unregister
		s.unregister = nil
		s.mu.Unlock()
		if unregister != nil {
			unregister()
		}
		if s.backup != nil {
			s.backup.release()
		}
	}
}

// DownloadSessions reports the number of live sessions (leak tests).
func (f *Files) DownloadSessions() int {
	f.sessions.mu.Lock()
	defer f.sessions.mu.Unlock()
	return len(f.sessions.sessions)
}

func (f *Files) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func sessionPath(serverID, id string) string {
	return "/api/servers/" + serverID + "/fs/download-sessions/" + id
}

// createDownloadSession exchanges a fresh single-use files.read token (the
// jti is consumed by Files.serve) for a session and redirects to it with
// the session cookie. Not recorded (D64): the session records
// server:file.download at its first byte.
func (f *Files) createDownloadSession(req *request) {
	p := req.form.Get("path")
	if !validPath(p, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	e, err := lstat(req.ctx, root, p)
	if err != nil {
		f.fsError(req, err)
		return
	}
	if !contentFile(e) {
		f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
		return
	}
	// The denylist (D15): Lstat is metadata and never refused, the read is.
	if err = root.CheckDenied(req.ctx, p, false); err != nil {
		f.fsError(req, err)
		return
	}
	f.startSession(req, &downloadSession{path: p, identity: e.Identity, bypass: req.claims.DenylistBypass}, func(id string) string { return sessionPath(req.serverID, id) })
}

// startSession registers s for the token of req and redirects to it with the
// session cookie; the token was already consumed. Only a page of the panel gets
// the cookie (T-D12). Files.serve refuses the others before it reads the token;
// the check here holds for an operation that startsSession does not name.
func (f *Files) startSession(req *request, s *downloadSession, path func(id string) string) {
	discard := func() {
		if s.backup != nil {
			s.backup.release()
		}
	}
	if origin := req.r.Header.Get("Origin"); origin != "" && origin != "null" && !allowedPanelOrigin(f.Origins, f.Origin, origin) {
		discard()
		f.problem(req.w, req.r, apierrors.CrossOriginRejected, nil, true)
		return
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		discard()
		f.problem(req.w, req.r, apierrors.Internal, nil, false)
		return
	}
	value := base64.RawURLEncoding.EncodeToString(raw[:])
	now := f.now()
	s.id, s.secret, s.expires = ids.New(ids.DownloadSession), sha256.Sum256([]byte(value)), now.Add(DownloadSessionLifetime)
	s.serverID, s.userID, s.jti = req.serverID, req.claims.UserID, req.claims.ID
	s.authVersion, s.grantGeneration, s.ip = req.claims.AuthVersion, req.claims.GrantGeneration, clientAddr(req)
	if !f.sessions.add(s) {
		discard()
		req.w.Header().Set("Retry-After", "1")
		f.problem(req.w, req.r, apierrors.RateLimited, nil, false)
		return
	}
	// S-03: a revocation (permission change, subuser removal, deletion,
	// staleness) ends the session at once.
	unregister := f.Authority.Register(s.revocation(func(error) { f.sessions.remove(s.id) }))
	s.mu.Lock()
	s.unregister = unregister
	s.timer = time.AfterFunc(DownloadSessionLifetime, func() { f.sessions.remove(s.id) })
	s.mu.Unlock()
	if err := f.Authority.Check(s.revocation(nil)); err != nil {
		f.sessions.remove(s.id)
		f.revoked(req.w, req.r, err)
		return
	}
	location := path(s.id)
	http.SetCookie(req.w, &http.Cookie{Name: DownloadSessionCookie, Value: value, Path: location, Expires: s.expires, MaxAge: int(DownloadSessionLifetime / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	req.w.Header().Set("Location", location)
	req.w.WriteHeader(http.StatusSeeOther)
}

// registerSessions mounts the download-session reads of
// datapath.SessionEndpoints (D34, D61): authorized by the
// __Secure-halvo_dl cookie only, never by a token, so they bypass
// Files.serve.
func (f *Files) registerSessions(mux *http.ServeMux) {
	for _, ep := range datapath.SessionEndpoints() {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serveSession(w, r) })
		if ep.Scope == datapath.ScopeBackupDownload {
			h = f.serveBackupSession
		}
		var routed http.Handler
		if ep.RouteClass == datapath.RouteTransfer {
			routed = httpserver.Transfer()(h)
		} else {
			routed = httpserver.REST(httpserver.RouteLimits{MaxBodyBytes: RESTBodyLimit, Deadline: f.restDeadline()})(h)
		}
		mux.Handle(ep.Method+" "+ep.Path, routed)
	}
}

// lookupSession verifies the cookie against the session before any server
// state is read; every failure is the same nil (D61: no oracle).
func (f *Files) lookupSession(r *http.Request) *downloadSession {
	id := r.PathValue("session_id")
	if !ids.Valid(ids.DownloadSession, id) {
		return nil
	}
	s := f.sessions.get(id)
	if s == nil {
		return nil
	}
	match := 0
	for _, c := range r.CookiesNamed(DownloadSessionCookie) {
		sum := sha256.Sum256([]byte(c.Value))
		match |= subtle.ConstantTimeCompare(sum[:], s.secret[:])
	}
	backupID := ""
	if s.backup != nil {
		backupID = s.backup.id
	}
	if match != 1 || s.serverID != r.PathValue("server_id") || backupID != r.PathValue("backup_id") || !s.valid(f.now()) {
		return nil
	}
	return s
}

// openSession authorizes a request of a download session and counts it for the
// user of the session (RequestsPerUser). Its context ends
// with the session's revocation, which also unblocks a running transfer
// (S-03), as in Files.serve. A refusal was answered when s is nil; else the
// caller runs done.
func (f *Files) openSession(w http.ResponseWriter, r *http.Request) (ctx context.Context, s *downloadSession, done func()) {
	baseHeaders(w)
	if origin := r.Header.Get("Origin"); origin != "" && origin != "null" && origin != f.Origin {
		f.problem(w, r, apierrors.CrossOriginRejected, nil, true)
		return nil, nil, nil
	}
	s = f.lookupSession(r)
	if s == nil {
		f.problem(w, r, apierrors.DownloadSessionInvalid, nil, true)
		return nil, nil, nil
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	unregister := f.Authority.Register(s.revocation(func(reason error) {
		cancel(reason)
		f.sessions.remove(s.id)
	}))
	rc := http.NewResponseController(w)
	stopAbort := context.AfterFunc(ctx, func() {
		if cause := context.Cause(ctx); errors.Is(cause, revocation.ErrRevoked) || errors.Is(cause, revocation.ErrStale) || errors.Is(cause, revocation.ErrRestoring) {
			_ = rc.SetReadDeadline(time.Now())
			_ = rc.SetWriteDeadline(time.Now())
		}
	})
	done = func() { stopAbort(); unregister(); cancel(nil) }
	if err := f.Authority.Check(s.revocation(nil)); err != nil || !f.Authority.Fresh() {
		done()
		f.sessions.remove(s.id)
		f.problem(w, r, apierrors.DownloadSessionInvalid, nil, true)
		return nil, nil, nil
	}
	release, ok := f.userSlot(s.userID)
	if !ok {
		done()
		w.Header().Set("Retry-After", "1")
		f.problem(w, r, apierrors.RateLimited, nil, true)
		return nil, nil, nil
	}
	connlimit.KeepForUser(ctx, s.userID)
	end := done
	return ctx, s, func() { release(); end() }
}

// serveSession answers getDownloadSession and headDownloadSession: the
// session's file in full or one bytes= range, with Accept-Ranges, ETag,
// Last-Modified and If-Range. Every refusal is the same 404
// download_session_invalid (D61).
func (f *Files) serveSession(w http.ResponseWriter, r *http.Request) {
	ctx, s, done := f.openSession(w, r)
	if s == nil {
		return
	}
	defer done()
	invalid := func() { f.problem(w, r, apierrors.DownloadSessionInvalid, nil, true) }
	if s.bypass {
		ctx = fs.BypassDenylist(ctx)
	}
	head := r.Method == http.MethodHead
	if !head {
		release, ok := f.slot(&f.downs, s.serverID, s.userID)
		if !ok {
			w.Header().Set("Retry-After", "1")
			f.problem(w, r, apierrors.RateLimited, nil, true)
			return
		}
		defer release()
	}
	root, releaseRoot, err := f.Roots.Acquire(ctx, s.serverID)
	if err != nil {
		switch runtime.Code(err) {
		case "server_not_ready":
			f.problem(w, r, apierrors.ServerNotReady, nil, true)
		case "storage_failed", "storage_migration_required":
			f.problem(w, r, apierrors.StorageFailed, nil, true)
		default:
			// The server is gone or being deleted (D61: the deletion
			// included), the request was revoked.
			invalid()
		}
		return
	}
	defer releaseRoot()
	e, err := lstat(ctx, root, s.path)
	if err != nil || !contentFile(e) || e.Identity != s.identity {
		invalid()
		return
	}
	reader, err := root.Open(ctx, s.path, 1<<62)
	if err != nil {
		if errors.Is(err, fs.ErrNotFound) || errors.Is(err, fs.ErrDenied) || errors.Is(err, fs.ErrNotRegular) || errors.Is(err, fs.ErrHardlinkRefused) || errors.Is(err, fs.ErrSymlinkRefused) {
			invalid()
			return
		}
		f.requestLogger(r).Error("download session read failed", "server_id", s.serverID, "error", err.Error())
		f.problem(w, r, apierrors.Internal, nil, true)
		return
	}
	defer func() { _ = reader.Close() }()
	st := reader.Stat()
	if st.Identity != s.identity {
		invalid()
		return
	}
	size := st.Size
	tag := etag(st)
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", tag)
	h.Set("Last-Modified", st.ModTime.UTC().Format(http.TimeFormat))
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(baseName(s.path)))
	h.Set("Content-Type", "application/octet-stream")
	if head {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusOK)
		return
	}
	admit, refuse := f.readBudget(s, size, invalid)
	// SPEC-0008 D60, SPEC-0014 D61: one server:file.download per session at
	// its first byte, never one per Range request.
	writeRanged(ctx, w, r, reader, size, tag, admit, refuse, func() { f.recordSession(ctx, s) })
}

// readBudget is the read budget of a session (M1 of the TASK-0133 review):
// every GET takes its length from it before any header; past it the session
// is over.
func (f *Files) readBudget(s *downloadSession, size int64, invalid func()) (admit func(int64) bool, refuse func()) {
	budget := DownloadSessionReadFactor*size + f.sessionReadAllowance()
	admit = func(length int64) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.served+length > budget {
			return false
		}
		s.served += length
		return true
	}
	return admit, func() {
		f.sessions.remove(s.id)
		invalid()
	}
}

func (f *Files) sessionReadAllowance() int64 {
	if f.SessionReadAllowance > 0 {
		return f.SessionReadAllowance
	}
	return DownloadSessionReadAllowance
}

// writeRanged answers a GET with the whole body or one bytes= range of src
// (size bytes): 206 with Content-Range, 416 with "bytes */size" for an
// unsatisfiable range, 200 for several ranges or an If-Range that is not
// tag. A range is read at its offset (ReadAt), never by reading the bytes
// before it. admit, when not nil, takes the body length before any header;
// a refusal calls refuse instead of answering. sent runs once at the first
// body byte (also for an empty body). A failed copy resets the stream, so a
// client never sees a short body as complete. A HEAD gets the same status and
// headers without a body, admit or sent.
func writeRanged(ctx context.Context, w http.ResponseWriter, r *http.Request, src io.ReaderAt, size int64, tag string, admit func(int64) bool, refuse func(), sent func()) {
	h := w.Header()
	start, length, status := int64(0), size, http.StatusOK
	if rh := r.Header.Get("Range"); rh != "" && ifRangeMatches(r.Header.Get("If-Range"), tag) {
		first, n, kind := parseRange(rh, size)
		switch kind {
		case rangeOne:
			start, length, status = first, n, http.StatusPartialContent
			h.Set("Content-Range", "bytes "+strconv.FormatInt(first, 10)+"-"+strconv.FormatInt(first+n-1, 10)+"/"+strconv.FormatInt(size, 10))
		case rangeUnsatisfiable:
			h.Del("Content-Type")
			h.Del("Content-Disposition")
			h.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			h.Set("Content-Length", "0")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
	}
	if r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(status)
		return
	}
	if admit != nil && !admit(length) {
		h.Del("Content-Range")
		refuse()
		return
	}
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(status)
	out := &firstByte{w: w, sent: sent}
	if _, err := io.Copy(out, ctxReader{ctx: ctx, r: io.NewSectionReader(src, start, length)}); err != nil {
		panic(http.ErrAbortHandler)
	}
	if out.n != length {
		panic(http.ErrAbortHandler)
	}
	out.done()
	connlimit.Answered(ctx, w)
}

func (f *Files) recordSession(ctx context.Context, s *downloadSession) {
	s.mu.Lock()
	first := !s.recorded
	s.recorded = true
	s.mu.Unlock()
	if first {
		f.Activity.Files(ctx, gen.ServerFileDownload, s.serverID, s.userID, s.ip, []string{s.path})
	}
}

// ifRangeMatches is RFC 9110 § 13.1.5: no If-Range keeps the range; an
// If-Range that is not the current strong ETag (a date included) answers
// the full body.
func ifRangeMatches(ifRange, tag string) bool {
	return ifRange == "" || ifRange == tag
}

type rangeKind int

const (
	rangeFull rangeKind = iota // no usable single range: the full body
	rangeOne
	rangeUnsatisfiable
)

// parseRange reads one bytes= range (RFC 9110 § 14.1.2). Several ranges,
// another unit or a malformed value answer the full body; a syntactically
// valid single range that selects no byte is unsatisfiable.
func parseRange(header string, size int64) (int64, int64, rangeKind) {
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, 0, rangeFull
	}
	spec = strings.TrimSpace(spec)
	firstText, lastText, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, 0, rangeFull
	}
	if firstText == "" {
		// A suffix range: the last n bytes.
		n, err := strconv.ParseInt(lastText, 10, 64)
		if err != nil || n < 0 || !digits(lastText) {
			return 0, 0, rangeFull
		}
		if n == 0 || size == 0 {
			return 0, 0, rangeUnsatisfiable
		}
		n = min(n, size)
		return size - n, n, rangeOne
	}
	first, err := strconv.ParseInt(firstText, 10, 64)
	if err != nil || first < 0 || !digits(firstText) {
		return 0, 0, rangeFull
	}
	last := size - 1
	if lastText != "" {
		l, err := strconv.ParseInt(lastText, 10, 64)
		if err != nil || !digits(lastText) || l < first {
			return 0, 0, rangeFull
		}
		last = min(l, size-1)
	}
	if first >= size {
		return 0, 0, rangeUnsatisfiable
	}
	return first, last - first + 1, rangeOne
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
