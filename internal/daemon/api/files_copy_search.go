package api

import (
	"errors"
	"net/http"
	"path"

	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
)

// --- SPEC-0014 D10 Copy ---

// copyFile copies a regular file next to itself as "<name> copy<.ext>",
// "<name> copy 2<.ext>", … through fs.CopyFile (no link followed, the space
// reserved before writing, an atomic no-replace publish, the denylist on
// source and target). It takes a content-write slot like writeContent.
func (f *Files) copyFile(req *request) {
	var body daemonapi.CopyRequest
	if !f.decode(req, &body) {
		return
	}
	if !validPath(body.Path, false) {
		f.validation(req.w, req.r, "/path")
		return
	}
	release, ok := f.slot(f.writes, &f.writesAll, req.serverID, WritesPerServer, WritesPerNode)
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
	target, e, err := root.CopyFile(req.ctx, body.Path)
	if err != nil && retryable(err) && !errors.Is(err, fs.ErrDenied) {
		target, e, err = root.CopyFile(req.ctx, body.Path)
	}
	if err != nil {
		f.fsError(req, err)
		return
	}
	req.w.Header().Set("ETag", etag(e))
	f.writeJSON(req, http.StatusCreated, daemonapi.CopyResult{Path: target, Entry: toEntry(path.Base(target), e)})
	f.recordCopy(req, body.Path, target)
}

// recordCopy writes server:file.copy (SPEC-0014 D64).
func (f *Files) recordCopy(req *request, source, target string) {
	f.Activity.Copy(req.ctx, req.serverID, req.claims.UserID, clientAddr(req), source, target)
}

// --- SPEC-0014 D11 Search ---

// searchFiles matches names below root through fs.Search with the D11
// bounds and the --search-skip list; denied entries are left out, a denied
// root is file_denied. Not recorded (D64).
func (f *Files) searchFiles(req *request) {
	q := req.r.URL.Query()
	if len(q["root"]) != 1 || !validPath(q.Get("root"), true) {
		f.validation(req.w, req.r, "/root")
		return
	}
	if len(q["query"]) != 1 {
		f.validation(req.w, req.r, "/query")
		return
	}
	dir := q.Get("root")
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	var skip []string
	if f.SearchSkip != nil {
		skip = f.SearchSkip()
	}
	if skip == nil {
		skip = fs.DefaultSearchSkip()
	}
	res, err := root.Search(req.ctx, dir, fs.SearchOptions{Query: q.Get("query"), Skip: skip})
	if err != nil {
		if errors.Is(err, fs.ErrInvalidArgument) {
			f.validation(req.w, req.r, "/query")
			return
		}
		if errors.Is(err, fs.ErrNotRegular) || errors.Is(err, fs.ErrSymlinkRefused) {
			// The root is not a directory.
			f.problem(req.w, req.r, apierrors.FileTypeUnsupported, nil, false)
			return
		}
		f.fsError(req, err)
		return
	}
	out := daemonapi.SearchResult{Root: dir, Entries: make([]daemonapi.SearchEntry, 0, len(res.Hits)), Truncated: res.Truncated}
	for _, h := range res.Hits {
		out.Entries = append(out.Entries, daemonapi.SearchEntry{Path: h.Path, Type: entryType(h.Entry), Size: h.Entry.Size, ModifiedAt: h.Entry.ModTime.UTC()})
	}
	f.writeJSON(req, http.StatusOK, out)
}
