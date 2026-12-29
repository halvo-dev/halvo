package api

import (
	"context"
	"errors"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Bounds of an upload form (contracts/openapi/daemon.yaml, S-07).
const (
	LinkUploadFiles = 100
	// linkUploadOther is how many parts may be something else than a file.
	linkUploadOther = 100
	// linkUploadPart bounds the header of a part, and a part that is no file.
	linkUploadPart = 64 << 10
)

var errLinkForm = errors.New("api: invalid upload form")

// linkUpload checks an upload before its token is used up and before a byte of
// its body is read.
func (f *Files) linkUpload(req *request, t *store.LinkToken, query url.Values) (func(), func(), bool) {
	refuse := func(code apierrors.Code) (func(), func(), bool) {
		f.problem(req.w, req.r, code, nil, true)
		return nil, nil, false
	}
	dir, valid, inside := linkDirectory(t.Path, query)
	if !valid {
		f.validation(req.w, req.r, "/directory")
		return nil, nil, false
	}
	if !inside {
		return refuse(apierrors.TokenInvalid)
	}
	media, params, err := mime.ParseMediaType(req.r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" || req.r.ContentLength < 0 || len(req.r.TransferEncoding) > 0 {
		return refuse(apierrors.BadRequest)
	}
	if f.Links.UploadLimit != nil {
		limit, err := f.Links.UploadLimit(req.ctx)
		if err != nil {
			f.linkFailed(req, err)
			return nil, nil, false
		}
		if limit > 0 && req.r.ContentLength > limit {
			return refuse(apierrors.FileTooLarge)
		}
	}
	if f.TransferFenced != nil && f.TransferFenced(req.ctx, req.serverID) {
		return refuse(apierrors.ServerTransferring)
	}
	if f.WriteFenced != nil && f.WriteFenced(req.ctx, req.serverID) {
		return refuse(apierrors.ServerRestoring)
	}
	release, ok := f.slot(f.writes, &f.writesAll, req.serverID, WritesPerServer, WritesPerNode)
	if !ok {
		f.limited(req)
		return nil, nil, false
	}
	return func() { f.receiveUpload(req, dir, t.Replace, params["boundary"]) }, release, true
}

// receiveUpload writes the files of the form one after another. The first
// failure ends the request; what was written before it stays and is recorded.
func (f *Files) receiveUpload(req *request, dir string, replace bool, boundary string) {
	root, release, ok := f.acquire(req)
	if !ok {
		return
	}
	defer release()
	body := &uploadBody{r: req.r.Body}
	form := multipart.NewReader(body, boundary)
	var paths []string
	entries := []daemonapi.Entry{}
	defer func() {
		// Also when a revocation ended the request: these files are written.
		f.Activity.Files(context.WithoutCancel(req.ctx), gen.ServerFileWrite, req.serverID, req.claims.UserID, clientAddr(req), paths)
	}()
	refuse := func(err error) {
		var invalid *uploadNameError
		switch {
		case f.ended(req):
		case errors.As(err, &invalid):
			f.validation(req.w, req.r, "/files")
		case errors.Is(body.err, os.ErrDeadlineExceeded):
			f.problem(req.w, req.r, apierrors.FileOperationTimeout, nil, true)
		case body.err != nil || errors.Is(err, errLinkForm):
			f.problem(req.w, req.r, apierrors.BadRequest, nil, true)
		default:
			req.w.Header().Set("Connection", "close") // the rest is not read
			f.fsError(req, err)
		}
	}
	for other := 0; ; {
		part, err := body.next(form)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			refuse(err)
			return
		}
		if part.FormName() != "files" || part.FileName() == "" {
			if other++; other > linkUploadOther {
				refuse(errLinkForm)
				return
			}
			continue // body.next skips its bytes within the bound of a part
		}
		if len(paths) == LinkUploadFiles {
			refuse(&uploadNameError{})
			return
		}
		if len(paths) == 0 && dir != "." {
			if err = root.MkdirAll(req.ctx, dir, 0); err != nil {
				refuse(err)
				return
			}
		}
		entry, name, err := f.receiveFile(req.ctx, root, dir, replace, body.content(part), part.FileName())
		if err != nil {
			refuse(err)
			return
		}
		paths, entries = append(paths, name), append(entries, entry)
	}
	if len(paths) == 0 {
		refuse(&uploadNameError{})
		return
	}
	f.writeJSON(req, http.StatusOK, daemonapi.LinkUpload{Files: entries})
}

// receiveFile writes one file into dir through the checks of writeContent. Of
// name only the last segment counts, with either separator.
func (f *Files) receiveFile(ctx context.Context, root *fs.Root, dir string, replace bool, content io.Reader, name string) (daemonapi.Entry, string, error) {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	if !validPath(name, false) {
		return daemonapi.Entry{}, "", &uploadNameError{}
	}
	target := path.Join(dir, name)
	var err error
	if replace {
		current, e := lstat(ctx, root, target)
		switch {
		case e != nil && !errors.Is(e, fs.ErrNotFound):
			return daemonapi.Entry{}, "", e
		case e == nil && !contentFile(current):
			return daemonapi.Entry{}, "", fs.ErrNotRegular
		}
		err = root.WriteFile(ctx, target, content, fs.SizeUnknown, 0)
	} else {
		err = root.Create(ctx, target, content, fs.SizeUnknown, 0)
	}
	if err != nil {
		return daemonapi.Entry{}, "", err
	}
	e, err := lstat(ctx, root, target)
	return toEntry(name, e), target, err
}

// uploadNameError is a form whose files are not acceptable: no file, too many
// or a name that is none.
type uploadNameError struct{}

func (*uploadNameError) Error() string { return "api: invalid file in the upload form" }

// uploadBody is the body below the multipart reader. That reader would hold up
// to 10 MiB of part headers in memory, so everything but the content of a file
// is read under a budget. It keeps the error that ended the form.
type uploadBody struct {
	r      io.Reader
	budget int64
	err    error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.budget <= 0 {
		b.err = errLinkForm
		return 0, b.err
	}
	if int64(len(p)) > b.budget {
		p = p[:b.budget]
	}
	n, err := b.r.Read(p)
	b.budget -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}

// next reads the header of the next part, after the rest of the one before.
// io.EOF is the regular end of the form.
func (b *uploadBody) next(form *multipart.Reader) (*multipart.Part, error) {
	b.budget = linkUploadPart
	part, err := form.NextRawPart()
	if err != nil && !errors.Is(err, io.EOF) {
		err = errLinkForm
	}
	return part, err
}

// content returns the content of a file part, which only the quota, the disk
// reserve and Content-Length bound.
func (b *uploadBody) content(part *multipart.Part) io.Reader {
	b.budget = math.MaxInt64
	return partContent{part: part, body: b}
}

type partContent struct {
	part *multipart.Part
	body *uploadBody
}

func (c partContent) Read(p []byte) (int, error) {
	n, err := c.part.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && c.body.err == nil {
		c.body.err = errLinkForm // the form ends inside the part
	}
	return n, err
}

// ReadContext honors the fs stream context; the route's read deadline bounds a
// blocked read.
func (c partContent) ReadContext(ctx context.Context, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return c.Read(p)
}
