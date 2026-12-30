package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/strictjson"
	"github.com/halvo/halvo/internal/shared/tokens"
)

var errEOF = io.EOF

// --- shared helpers ---

// acquire looks up the server and acquires its root (after verification).
func (f *Files) acquire(req *request) (*fs.Root, func(), bool) {
	root, release, err := f.Roots.Acquire(req.ctx, req.serverID)
	if err != nil {
		switch runtime.Code(err) {
		case "not_found":
			f.problem(req.w, req.r, apierrors.NotFound, nil, true)
		case "server_not_ready":
			f.problem(req.w, req.r, apierrors.ServerNotReady, nil, true)
		// SPEC-0005 D47 (2), D73: the root of a server being deleted is
		// retired.
		case "server_deleting":
			f.problem(req.w, req.r, apierrors.ServerDeleting, nil, true)
		// SPEC-0004 § 1.9: an unfinished migration, a failed Verify.
		case "storage_migration_required":
			f.problem(req.w, req.r, apierrors.StorageMigrationRequired, nil, true)
		case "storage_failed":
			f.problem(req.w, req.r, apierrors.StorageFailed, nil, true)
		default:
			if f.ended(req) {
				return nil, nil, false
			}
			f.requestLogger(req.r).Error("server root not acquired", "server_id", req.serverID, "error_code", runtime.Code(err))
			f.problem(req.w, req.r, apierrors.Internal, nil, true)
		}
		return nil, nil, false
	}
	return root, release, true
}

// ended answers a request whose context a revocation or staleness ended.
func (f *Files) ended(req *request) bool {
	cause := context.Cause(req.ctx)
	if errors.Is(cause, revocation.ErrRevoked) || errors.Is(cause, revocation.ErrStale) {
		f.revoked(req.w, req.r, cause)
		return true
	}
	return false
}

// fsCode maps an fs error to a catalog code (§ Error cases). The mapping is
// shared with the daemon's own deletions (fileops.FileCode).
func fsCode(err error) (apierrors.Code, string) { return fileops.FileCode(err) }

func (f *Files) fsError(req *request, err error) {
	if f.ended(req) {
		return
	}
	code, retry := fsCode(err)
	if code == apierrors.Internal {
		f.requestLogger(req.r).Error("file operation failed", "server_id", req.serverID, "operation", req.ep.OperationID, "error", err.Error())
	}
	if retry != "" {
		req.w.Header().Set("Retry-After", retry)
	}
	if code == apierrors.ValidationFailed {
		f.validation(req.w, req.r, "/path")
		return
	}
	f.problem(req.w, req.r, code, nil, false)
}

// retryable is the § Error cases rule: ErrIO, ErrUnsupported, ErrPermission
// and ErrClosed are retried once before they are internal.
func retryable(err error) bool {
	return errors.Is(err, fs.ErrIO) || errors.Is(err, fs.ErrUnsupported) || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrClosed)
}

func lstat(ctx context.Context, root *fs.Root, name string) (fs.Entry, error) {
	e, err := root.Lstat(ctx, name)
	if err != nil && retryable(err) {
		e, err = root.Lstat(ctx, name)
	}
	return e, err
}

// validPath checks a tenant path; "." is the root only where rootOK.
func validPath(p string, rootOK bool) bool {
	if p == "." {
		return rootOK
	}
	return fs.ValidatePath(p) == nil
}

func entryType(e fs.Entry) daemonapi.EntryType {
	switch {
	case e.IsDir():
		return "directory"
	case e.IsRegular():
		return "file"
	case e.IsSymlink():
		return "symlink"
	}
	return "other"
}

func modeString(e fs.Entry) string { return fmt.Sprintf("%04o", e.Mode&0o777) }

func toEntry(name string, e fs.Entry) daemonapi.Entry {
	return daemonapi.Entry{Name: name, Type: entryType(e), Size: e.Size, Mode: modeString(e), ModifiedAt: e.ModTime.UTC(), Addressable: e.Addressable}
}

// etag is the opaque validator of D35 over identity, size and mtime (ns).
func etag(e fs.Entry) string {
	sum := sha256.Sum256([]byte(string(e.Identity) + "|" + strconv.FormatInt(e.Size, 10) + "|" + strconv.FormatInt(e.ModTime.UnixNano(), 10)))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func baseName(p string) string { return path.Base(p) }

// contentFile checks that name is a single-link regular file.
func contentFile(e fs.Entry) bool { return e.IsRegular() && e.Links <= 1 }

// decode reads a JSON body (REST limit, no unknown fields).
func (f *Files) decode(req *request, v any) bool {
	dec := json.NewDecoder(req.r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		var syntax *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &tooLarge), errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		case errors.As(err, &typeErr):
			f.validation(req.w, req.r, "/"+strings.ReplaceAll(typeErr.Field, ".", "/"))
		default:
			f.validation(req.w, req.r, "")
		}
		return false
	}
	if dec.More() {
		f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		return false
	}
	return true
}

// decodeExact is decode for a body whose members must mean the same to every
// reader. encoding/json also matches names without case, takes the last of
// several members and reads null as absent. So "mode":"merge","MODE":null
// would run as another operation than the sender named. Here every member is
// one of names, exactly written, at most once and not null, and what strictjson
// refuses is never decoded: it stops at the first fault, so a lone surrogate
// would hide a duplicate behind it.
func (f *Files) decodeExact(req *request, v any, names ...string) bool {
	raw, err := io.ReadAll(req.r.Body)
	if err != nil {
		f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		return false
	}
	refused := strictjson.Check(raw, strictjson.Limits{MaxDepth: 8})
	if refused != nil && json.Valid(raw) {
		pointer := ""
		if e, ok := errors.AsType[*strictjson.Error](refused); ok {
			for _, name := range names {
				if jsontext.Pointer("/" + name).Contains(e.Pointer) {
					pointer = "/" + name
				}
			}
		}
		f.validation(req.w, req.r, pointer)
		return false
	}
	req.r.Body = io.NopCloser(bytes.NewReader(raw))
	if refused != nil {
		// No JSON: decode's to answer. It reads over some of what follows the
		// value, so its yes is not enough.
		if f.decode(req, v) {
			f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		}
		return false
	}
	// JSON that is no object is decode's to answer too.
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) == nil {
		for name, value := range members {
			if !slices.Contains(names, name) {
				f.validation(req.w, req.r, "")
				return false
			}
			if string(bytes.TrimSpace(value)) == "null" {
				f.validation(req.w, req.r, "/"+name)
				return false
			}
		}
	}
	return f.decode(req, v)
}

func (f *Files) writeJSON(req *request, status int, v any) {
	req.w.Header().Set("Content-Type", "application/json")
	req.w.WriteHeader(status)
	_ = json.NewEncoder(req.w).Encode(v)
}

// --- 3.1 List ---

func (f *Files) listEntries(req *request) {
	p := req.r.URL.Query().Get("path")
	if !validPath(p, true) {
		f.validation(req.w, req.r, "/path")
		return
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	if p != "." {
		e, err := lstat(req.ctx, root, p)
		if err != nil {
			f.fsError(req, err)
			return
		}
		if !e.IsDir() {
			f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
			return
		}
	}
	entries, truncated, err := listDir(req.ctx, root, p)
	if err != nil {
		f.fsError(req, err)
		return
	}
	list := daemonapi.EntryList{Path: p, Entries: entries, Truncated: truncated, Usage: f.usage(req.serverID, root)}
	f.writeJSON(req, http.StatusOK, list)
}

// listDir reads OpenDir pages until ListLimit+1 entries or the end and
// returns directories first, then byte order of the name (D7).
func listDir(ctx context.Context, root *fs.Root, p string) ([]daemonapi.Entry, bool, error) {
	dir, err := root.OpenDir(ctx, p)
	if err != nil && retryable(err) {
		dir, err = root.OpenDir(ctx, p)
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = dir.Close() }()
	var all []fs.Entry
	for len(all) <= ListLimit {
		page, err := dir.Next(ctx, 256)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		all = append(all, page...)
		if len(page) == 0 || errors.Is(err, io.EOF) {
			break
		}
	}
	slices.SortFunc(all, func(a, b fs.Entry) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	truncated := len(all) > ListLimit
	if truncated {
		all = all[:ListLimit]
	}
	out := make([]daemonapi.Entry, 0, len(all))
	for _, e := range all {
		out = append(out, toEntry(e.Name, e))
	}
	return out, truncated, nil
}

func (f *Files) usage(serverID string, root *fs.Root) daemonapi.Usage {
	used, quota, at, ok := f.Roots.Usage(serverID)
	if !ok {
		_, used, at = root.UsageState()
		quota = root.QuotaBytes()
	}
	u := daemonapi.Usage{UsedBytes: used, QuotaBytes: quota}
	if !at.IsZero() {
		t := at.UTC()
		u.ReconciledAt = &t
	}
	return u
}

// --- 3.2 Read content ---

// contentReadLimit is the largest file readContent returns now (TASK-0691).
func (f *Files) contentReadLimit() int64 {
	if f.EditorMaxBytes != nil {
		if n := f.EditorMaxBytes(); n > 0 {
			return min(int64(n), MaxContentReadLimit)
		}
	}
	return ContentReadLimit
}

// readContent streams the file through the small buffer of io.CopyN, so a read
// never holds the file in memory; the slot bounds what the reads of one server
// or one user take from the others (S-08).
func (f *Files) readContent(req *request) {
	p := req.r.URL.Query().Get("path")
	if !validPath(p, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	free, ok := f.slot(&f.reads, req.serverID, req.claims.UserID)
	if !ok {
		req.w.Header().Set("Retry-After", "1")
		f.problem(req.w, req.r, apierrors.RateLimited, nil, false)
		return
	}
	defer free()
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	limit := f.contentReadLimit()
	e, err := lstat(req.ctx, root, p)
	if err != nil {
		f.fsError(req, err)
		return
	}
	if !contentFile(e) {
		f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
		return
	}
	if e.Size > limit {
		f.problem(req.w, req.r, apierrors.FileTooLarge, nil, false)
		return
	}
	reader, err := root.Open(req.ctx, p, limit)
	if err != nil {
		if errors.Is(err, fs.ErrLimitExceeded) {
			f.problem(req.w, req.r, apierrors.FileTooLarge, nil, false)
			return
		}
		f.fsError(req, err)
		return
	}
	defer func() { _ = reader.Close() }()
	st := reader.Stat()
	h := req.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(st.Size, 10))
	h.Set("Last-Modified", st.ModTime.UTC().Format(http.TimeFormat))
	h.Set("ETag", etag(st))
	h.Set("X-Halvo-File-Mode", modeString(st))
	req.w.WriteHeader(http.StatusOK)
	if _, err = io.CopyN(req.w, reader, st.Size); err != nil {
		panic(http.ErrAbortHandler) // reset: a partial body must not look complete
	}
	connlimit.Answered(req.ctx, req.w)
}

// --- 3.3 Write content ---

// exactBody yields exactly n bytes of the request body; a shorter body
// fails (nothing is published, § 3.3).
type exactBody struct {
	r         io.Reader
	remaining int64
	short     bool
	timeout   bool
}

func (b *exactBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	if err != nil {
		// net/http reports a body that ends before its Content-Length as
		// io.ErrUnexpectedEOF, not io.EOF: both are a short body (400).
		if errors.Is(err, io.ErrUnexpectedEOF) || (errors.Is(err, io.EOF) && b.remaining > 0) {
			b.short = true
			return n, io.ErrUnexpectedEOF
		}
		if errors.Is(err, io.EOF) {
			return n, io.EOF
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			b.timeout = true
		}
		return n, err
	}
	return n, nil
}

// ReadContext honors the fs stream context; the transfer route's rolling
// read deadline bounds a blocked read (30 s idle).
func (b *exactBody) ReadContext(ctx context.Context, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return b.Read(p)
}

func (f *Files) writeContent(req *request) {
	q := req.r.URL.Query()
	p, mode := q.Get("path"), q.Get("mode")
	if !validPath(p, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	ifMatch := req.r.Header.Get("If-Match")
	if mode == "create" && ifMatch != "" {
		f.validation(req.w, req.r, "/If-Match")
		return
	}
	if req.r.ContentLength < 0 || len(req.r.TransferEncoding) > 0 {
		f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		return
	}
	if mt := strings.TrimSpace(strings.SplitN(req.r.Header.Get("Content-Type"), ";", 2)[0]); mt != "" && !strings.EqualFold(mt, "application/octet-stream") {
		f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		return
	}
	if f.UploadLimit != nil {
		limit, err := f.UploadLimit(req.ctx)
		if err != nil {
			f.logger().Error("upload limit not read", "server_id", req.serverID, "error", err.Error())
			f.problem(req.w, req.r, apierrors.Internal, nil, true)
			return
		}
		if limit > 0 && req.r.ContentLength > limit {
			f.problem(req.w, req.r, apierrors.FileTooLarge, nil, true)
			return
		}
	}
	release, ok := f.slot(&f.writes, req.serverID, req.claims.UserID)
	if !ok {
		req.w.Header().Set("Retry-After", "1")
		f.problem(req.w, req.r, apierrors.RateLimited, nil, true)
		return
	}
	defer release()
	root, releaseRoot, ok := f.acquire(req)
	if !ok {
		return
	}
	defer releaseRoot()
	body := &exactBody{r: req.r.Body, remaining: req.r.ContentLength}
	var err error
	status := http.StatusCreated
	if mode == "create" {
		err = root.Create(req.ctx, p, body, req.r.ContentLength, 0)
	} else {
		status = http.StatusOK
		current, e := lstat(req.ctx, root, p)
		if e != nil && !errors.Is(e, fs.ErrNotFound) {
			f.fsError(req, e)
			return
		}
		if e == nil && !contentFile(current) {
			f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
			return
		}
		if ifMatch != "" && (e != nil || etag(current) != ifMatch) {
			f.problem(req.w, req.r, apierrors.FileChanged, nil, true)
			return
		}
		err = root.WriteFile(req.ctx, p, body, req.r.ContentLength, 0)
	}
	if err != nil {
		switch {
		case f.ended(req):
		case body.short:
			f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		case body.timeout:
			f.problem(req.w, req.r, apierrors.FileOperationTimeout, nil, true)
		default:
			f.fsError(req, err)
		}
		return
	}
	e, err := lstat(req.ctx, root, p)
	if err != nil {
		f.fsError(req, err)
		return
	}
	req.w.Header().Set("ETag", etag(e))
	f.writeJSON(req, status, toEntry(baseName(p), e))
	f.record(req, gen.ServerFileWrite, p)
}

// --- 3.4 Download ---

func (f *Files) downloadFile(req *request) {
	p := req.form.Get("path")
	if !validPath(p, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	release, ok := f.slot(&f.downs, req.serverID, req.claims.UserID)
	if !ok {
		req.w.Header().Set("Retry-After", "1")
		f.problem(req.w, req.r, apierrors.RateLimited, nil, true)
		return
	}
	defer release()
	f.sendFile(req, p)
}

// sendFile streams the file p as an attachment. The caller checked p and holds
// a download slot.
func (f *Files) sendFile(req *request, p string) {
	root, releaseRoot, ok := f.acquire(req)
	if !ok {
		return
	}
	defer releaseRoot()
	e, err := lstat(req.ctx, root, p)
	if err != nil {
		f.fsError(req, err)
		return
	}
	if !contentFile(e) {
		f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
		return
	}
	reader, err := root.Open(req.ctx, p, 1<<62)
	if err != nil {
		f.fsError(req, err)
		return
	}
	defer func() { _ = reader.Close() }()
	st := reader.Stat()
	h := req.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(st.Size, 10))
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(baseName(p)))
	req.w.WriteHeader(http.StatusOK)
	// SPEC-0008 D60: the download is recorded once its first byte is sent,
	// so an aborted or revoked transfer still leaves its event.
	out := &firstByte{w: req.w, sent: func() { f.record(req, gen.ServerFileDownload, p) }}
	if _, err = io.CopyN(out, ctxReader{ctx: req.ctx, r: reader}, st.Size); err != nil {
		if cause := context.Cause(req.ctx); cause != nil {
			f.requestLogger(req.r).Info("download stopped", "server_id", req.serverID, "reason", cause.Error())
		}
		panic(http.ErrAbortHandler) // reset the stream: never a short "complete" file
	}
	out.done() // an empty file has no first byte
	connlimit.Answered(req.ctx, req.w)
}

// firstByte calls sent once, after the first byte reached the response.
type firstByte struct {
	w     io.Writer
	sent  func()
	fired bool
	n     int64 // bytes written
}

func (b *firstByte) Write(p []byte) (int, error) {
	n, err := b.w.Write(p)
	b.n += int64(n)
	if n > 0 {
		b.done()
	}
	return n, err
}

func (b *firstByte) done() {
	if !b.fired {
		b.fired = true
		b.sent()
	}
}

// ctxReader stops a copy once the request's authorization lease ended.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// --- 3.5 Move ---

func (f *Files) moveEntries(req *request) {
	var body daemonapi.MoveRequest
	if !f.decode(req, &body) {
		return
	}
	if len(body.Items) < 1 || len(body.Items) > BatchLimit {
		f.validation(req.w, req.r, "/items")
		return
	}
	for i, it := range body.Items {
		if !validPath(it.From, false) {
			f.validation(req.w, req.r, fmt.Sprintf("/items/%d/from", i))
			return
		}
		if !validPath(it.To, false) {
			f.validation(req.w, req.r, fmt.Sprintf("/items/%d/to", i))
			return
		}
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	results := make([]daemonapi.MoveResult, 0, len(body.Items))
	var moved []string
	for _, it := range body.Items {
		r := daemonapi.MoveResult{From: it.From, To: it.To}
		var code apierrors.Code
		if it.To == it.From || strings.HasPrefix(it.To, it.From+"/") {
			code = apierrors.ValidationFailed
		} else if err := root.Rename(req.ctx, it.From, it.To); err != nil {
			if f.ended(req) {
				return
			}
			code, _ = fsCode(err)
		}
		if code != "" {
			s := string(code)
			r.Error = &s
		} else {
			moved = append(moved, it.From)
		}
		results = append(results, r)
	}
	f.writeJSON(req, http.StatusOK, daemonapi.MoveResults{Results: results})
	f.record(req, gen.ServerFileRename, moved...)
}

// --- 3.6 Delete ---

func (f *Files) deleteEntries(req *request) {
	var body daemonapi.DeleteRequest
	if !f.decode(req, &body) {
		return
	}
	if len(body.Paths) < 1 || len(body.Paths) > BatchLimit {
		f.validation(req.w, req.r, "/paths")
		return
	}
	for i, p := range body.Paths {
		if !validPath(p, false) {
			f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
			return
		}
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	limit := f.DeleteDeadline
	if limit <= 0 {
		limit = DeleteDeadline
	}
	var (
		ctx    context.Context
		cancel context.CancelFunc
		step   func()
	)
	if f.deleteStep != nil {
		ctx, cancel = context.WithCancel(req.ctx)
		step = func() { f.deleteStep(cancel) }
	} else {
		ctx, cancel = context.WithTimeout(req.ctx, limit)
	}
	defer cancel()
	results := make([]daemonapi.DeleteResult, 0, len(body.Paths))
	var removed []string
	for _, p := range body.Paths {
		r := daemonapi.DeleteResult{Path: p}
		count, err := root.RemoveTree(ctx, p, fs.RemoveOptions{Step: step, KeepDenied: true})
		deleted := count.Deleted
		r.DeletedEntries = deleted
		if err != nil {
			if f.ended(req) {
				return
			}
			var code apierrors.Code
			if ctx.Err() != nil {
				code, r.Partial = apierrors.FileLimitExceeded, true
			} else {
				code, _ = fsCode(err)
				r.Partial = deleted > 0 || count.Kept > 0
			}
			if code == apierrors.FileDenied || count.Kept > 0 {
				// SPEC-0014 D77. A tree that lost nothing to the denylist
				// answers without the count, as before.
				r.KeptEntries = &count.Kept
			}
			s := string(code)
			r.Error = &s
		}
		if r.Error == nil || deleted > 0 {
			removed = append(removed, p)
		}
		results = append(results, r)
	}
	f.writeJSON(req, http.StatusOK, daemonapi.DeleteResults{Results: results})
	f.record(req, gen.ServerFileDelete, removed...)
}

// --- 3.7 Directories ---

func (f *Files) createDirectory(req *request) {
	var body daemonapi.DirectoryRequest
	if !f.decode(req, &body) {
		return
	}
	if !validPath(body.Path, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	if err := root.Mkdir(req.ctx, body.Path, 0); err != nil {
		f.fsError(req, err)
		return
	}
	e, err := lstat(req.ctx, root, body.Path)
	if err != nil {
		f.fsError(req, err)
		return
	}
	f.writeJSON(req, http.StatusCreated, toEntry(baseName(body.Path), e))
	f.record(req, gen.ServerFileCreateDirectory, body.Path)
}

// --- 3.8 Modes ---

var modePattern = regexp.MustCompile(`^0?[0-7]{3}$`)

func (f *Files) changeMode(req *request) {
	var body daemonapi.ModeRequest
	if !f.decode(req, &body) {
		return
	}
	if !validPath(body.Path, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	if !modePattern.MatchString(body.Mode) {
		f.validation(req.w, req.r, "/mode")
		return
	}
	bits, _ := strconv.ParseUint(body.Mode, 8, 32)
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	e, err := lstat(req.ctx, root, body.Path)
	if err != nil {
		f.fsError(req, err)
		return
	}
	if !e.IsDir() && !contentFile(e) {
		f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
		return
	}
	if err = root.Chmod(req.ctx, body.Path, iofs.FileMode(bits)); err != nil {
		f.fsError(req, err)
		return
	}
	if e, err = lstat(req.ctx, root, body.Path); err != nil {
		f.fsError(req, err)
		return
	}
	f.writeJSON(req, http.StatusOK, toEntry(baseName(body.Path), e))
	f.record(req, gen.ServerFileChmod, body.Path)
}

// --- 3.9 / 3.10 Archives ---

func (f *Files) createArchive(req *request) {
	var body daemonapi.ArchiveRequest
	if !f.decode(req, &body) {
		return
	}
	if len(body.Paths) < 1 || len(body.Paths) > BatchLimit {
		f.validation(req.w, req.r, "/paths")
		return
	}
	if !body.Format.Valid() {
		f.validation(req.w, req.r, "/format")
		return
	}
	if !validPath(body.Destination, false) {
		f.validation(req.w, req.r, "/destination")
		return
	}
	names := map[string]bool{}
	for i, p := range body.Paths {
		if !validPath(p, false) {
			f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
			return
		}
		if names[baseName(p)] {
			f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
			return
		}
		names[baseName(p)] = true
		for j, q := range body.Paths {
			if i != j && (p == q || strings.HasPrefix(q, p+"/")) {
				f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", j))
				return
			}
		}
		if body.Destination == p || strings.HasPrefix(body.Destination, p+"/") {
			f.validation(req.w, req.r, "/destination")
			return
		}
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	for _, p := range body.Paths {
		if _, err := lstat(req.ctx, root, p); err != nil {
			f.fsError(req, err)
			return
		}
	}
	if !f.destinationFree(req, root, body.Destination) {
		return
	}
	f.submit(req, &store.FileOperation{Kind: "compress", Inputs: body.Paths, Destination: body.Destination, Format: string(body.Format)})
}

func (f *Files) extractArchive(req *request) {
	var body daemonapi.ExtractionRequest
	if !f.decodeExact(req, &body, "path", "destination", "mode") {
		return
	}
	// SPEC-0003 D58. The mode decides what the destination must be, so it is
	// checked first.
	mode := daemonapi.ExtractionModeNew
	if body.Mode != nil {
		mode = *body.Mode
	}
	if !mode.Valid() {
		f.validation(req.w, req.r, "/mode")
		return
	}
	merge := mode == daemonapi.ExtractionModeMerge
	if !validPath(body.Path, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	if !validPath(body.Destination, merge) {
		f.validation(req.w, req.r, "/destination")
		return
	}
	// S-01: a merge replaces existing files, which needs files.update like
	// every other replacement (writeContent), besides the route's own
	// permissions.
	if merge && !req.claims.HasPerm(tokens.PermFilesUpdate) {
		f.problem(req.w, req.r, apierrors.Forbidden, nil, false)
		return
	}
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	e, err := lstat(req.ctx, root, body.Path)
	if err != nil {
		f.fsError(req, err)
		return
	}
	if !contentFile(e) {
		f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
		return
	}
	if merge {
		if err = archive.MergeDestination(req.ctx, root, body.Destination); err != nil {
			f.fsError(req, err)
			return
		}
	} else if !f.destinationFree(req, root, body.Destination) {
		return
	}
	// 7z and rar wait for one of the node's helpers (SPEC-0003 D60). Whatever
	// else is wrong with the file, the operation says so when it reads it.
	format, _ := archive.Detect(req.ctx, root, body.Path)
	f.submit(req, &store.FileOperation{Kind: "extract", Inputs: []string{body.Path}, Destination: body.Destination, Mode: string(mode), Slow: archive.NeedsHelper(format)})
}

func (f *Files) destinationFree(req *request, root *fs.Root, dest string) bool {
	_, err := lstat(req.ctx, root, dest)
	switch {
	case err == nil:
		f.problem(req.w, req.r, apierrors.FileExists, nil, false)
		return false
	case errors.Is(err, fs.ErrNotFound):
		return true
	}
	f.fsError(req, err)
	return false
}

// submit queues op, which names what to do, under the request's credential.
func (f *Files) submit(req *request, op *store.FileOperation) {
	op.ServerID, op.DenylistBypass = req.serverID, req.claims.DenylistBypass
	op.UserID, op.AuthVersion, op.GrantGeneration, op.JTI = req.claims.UserID, req.claims.AuthVersion, req.claims.GrantGeneration, req.claims.ID
	if err := f.Ops.Submit(req.ctx, op); err != nil {
		if errors.Is(err, fileops.ErrBusy) {
			req.w.Header().Set("Retry-After", "1")
			f.problem(req.w, req.r, apierrors.RateLimited, nil, false)
			return
		}
		if errors.Is(err, fileops.ErrDeleting) {
			f.problem(req.w, req.r, apierrors.ServerDeleting, nil, false)
			return
		}
		f.requestLogger(req.r).Error("file operation not journaled", "server_id", req.serverID, "error", err.Error())
		f.problem(req.w, req.r, apierrors.Internal, nil, false)
		return
	}
	f.writeJSON(req, http.StatusAccepted, toOperation(op))
	name := gen.ServerFileCompress
	if op.Kind == "extract" {
		name = gen.ServerFileDecompress
	}
	f.record(req, name, op.Inputs...)
}

// record writes the File API request's activity event (SPEC-0008 D10: one
// event per request, the affected paths as samples). Recording never
// changes the response.
func (f *Files) record(req *request, name gen.Name, paths ...string) {
	f.Activity.Files(req.ctx, name, req.serverID, req.claims.UserID, clientAddr(req), paths)
}

// clientAddr is the request's event IP.
func clientAddr(req *request) string { return eventIP(req.r) }

// --- 3.11 Operations ---

func (f *Files) listOperations(req *request) {
	ops, err := f.Ops.List(req.ctx, req.serverID)
	if err != nil {
		f.problem(req.w, req.r, apierrors.Internal, nil, false)
		return
	}
	out := daemonapi.FileOperationList{Operations: make([]daemonapi.FileOperation, 0, len(ops))}
	for _, op := range ops {
		out.Operations = append(out.Operations, toOperation(op))
	}
	f.writeJSON(req, http.StatusOK, out)
}

func (f *Files) getOperation(req *request) {
	op, err := f.Ops.Get(req.ctx, req.serverID, req.r.PathValue("operation_id"))
	f.operation(req, op, err)
}

func (f *Files) cancelOperation(req *request) {
	op, err := f.Ops.Cancel(req.ctx, req.serverID, req.r.PathValue("operation_id"))
	f.operation(req, op, err)
}

func (f *Files) operation(req *request, op *store.FileOperation, err error) {
	switch {
	case errors.Is(err, fileops.ErrNotFound):
		f.problem(req.w, req.r, apierrors.NotFound, nil, false)
	case err != nil:
		f.problem(req.w, req.r, apierrors.Internal, nil, false)
	default:
		f.writeJSON(req, http.StatusOK, toOperation(op))
	}
}

func toOperation(op *store.FileOperation) daemonapi.FileOperation {
	out := daemonapi.FileOperation{Id: op.ID, Kind: daemonapi.FileOperationKind(op.Kind), State: daemonapi.FileOperationState(op.State), CreatedAt: op.CreatedAt.UTC(), SkippedEntries: op.Skipped,
		Progress: daemonapi.FileOperationProgress{Entries: op.Entries, ProcessedBytes: op.ProcessedBytes}}
	if op.TotalBytes >= 0 {
		t := op.TotalBytes
		out.Progress.TotalBytes = &t
	}
	if op.ErrorType != "" && op.State != store.OpSucceeded {
		code := op.ErrorType
		out.ErrorType = &code
	}
	if !op.FinishedAt.IsZero() {
		t := op.FinishedAt.UTC()
		out.FinishedAt = &t
	}
	if op.Kind == "pull" && op.Target != "" {
		// SPEC-0014 D13: the pull's published path once its name is decided.
		t := op.Target
		out.Target = &t
	}
	if op.Kind == "extract" {
		// SPEC-0003 D58; records of older daemons have no mode and no counts.
		mode := daemonapi.ExtractionModeNew
		if op.Mode != "" {
			mode = daemonapi.ExtractionMode(op.Mode)
		}
		out.Mode = &mode
		if op.Phase != "" {
			phase := daemonapi.ExtractionPhase(op.Phase)
			out.Phase = &phase
		}
		if op.Partial {
			partial := true
			out.Partial = &partial
		}
		if by := op.SkippedBy; by != nil {
			out.SkippedByReason = &daemonapi.SkippedByReason{Links: by.Links, Specials: by.Specials, Conflicts: by.Conflicts, Denied: by.Denied}
		}
	}
	return out
}
