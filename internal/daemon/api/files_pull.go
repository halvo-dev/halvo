package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fileops"
)

// PullForeground bounds how long createPull with foreground waits (D13);
// pullAnswerMargin is kept before the REST deadline for the answer.
const (
	PullForeground   = 30 * time.Second
	pullAnswerMargin = 2 * time.Second
)

var pullURLPattern = regexp.MustCompile(`^https?://[^\x00-\x20\x7F]+$`)

// pullBody is PullRequest with presence checks for the required booleans.
type pullBody struct {
	URL           *string `json:"url"`
	Directory     *string `json:"directory"`
	Filename      *string `json:"filename"`
	UseHeaderName *bool   `json:"use_header_name"`
	Foreground    *bool   `json:"foreground"`
}

// createPull starts a pull from a URL (SPEC-0014 D13, D39, D76): refused
// with pull_disabled under --no-remote-download or the instance setting
// (NodeSettings.pull_disabled); plain http only with the node's setting (D78)
// or to the test origins of a halvo_e2e build. The connection, every redirect and the response headers
// are checked before the answer (422 pull_target_forbidden, 413
// pull_too_large, 409 file_exists, 403 file_denied, 429
// pull_limit_reached); the body streams in the background. Records
// server:file.pull with the URL's host and path only (D64, S-13).
func (f *Files) createPull(req *request) {
	if f.PullDisabled != nil && f.PullDisabled() {
		f.problem(req.w, req.r, apierrors.PullDisabled, nil, false)
		return
	}
	var body pullBody
	if !f.decode(req, &body) {
		return
	}
	switch {
	case body.URL == nil:
		f.validation(req.w, req.r, "/url")
		return
	case body.Directory == nil:
		f.validation(req.w, req.r, "/directory")
		return
	case body.UseHeaderName == nil:
		f.validation(req.w, req.r, "/use_header_name")
		return
	case body.Foreground == nil:
		f.validation(req.w, req.r, "/foreground")
		return
	}
	raw := *body.URL
	u, err := url.Parse(raw)
	if len(raw) < 8 || len(raw) > 2048 || !pullURLPattern.MatchString(raw) || err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil {
		f.validation(req.w, req.r, "/url")
		return
	}
	u.Fragment, u.RawFragment = "", ""
	if u.Scheme == "http" && (f.PullHTTP == nil || !f.PullHTTP(req.ctx)) {
		// D76: pulls are https only (TLS verified) unless the node's setting
		// allows more (D78).
		f.problem(req.w, req.r, apierrors.PullTargetForbidden, nil, false)
		return
	}
	if !validPath(*body.Directory, true) {
		f.validation(req.w, req.r, "/directory")
		return
	}
	filename := ""
	if body.Filename != nil {
		if len(*body.Filename) < 1 || len(*body.Filename) > 255 || !validPath(*body.Filename, false) {
			f.validation(req.w, req.r, "/filename")
			return
		}
		filename = *body.Filename
	}
	op, err := f.Ops.StartPull(req.ctx, fileops.PullRequest{ServerID: req.serverID, URL: u, Directory: *body.Directory, Filename: filename, UseHeaderName: *body.UseHeaderName,
		Bypass: req.claims.DenylistBypass, UserID: req.claims.UserID, AuthVersion: req.claims.AuthVersion, Grant: req.claims.GrantGeneration, JTI: req.claims.ID})
	if err != nil {
		var pe *fileops.PullError
		switch {
		case f.ended(req):
		case errors.As(err, &pe):
			code := apierrors.Code(pe.Code)
			if _, ok := apierrors.Describe(code); !ok {
				code = apierrors.Internal
			}
			if code == apierrors.ValidationFailed {
				f.validation(req.w, req.r, "/filename")
				return
			}
			f.problem(req.w, req.r, code, nil, false)
		case errors.Is(err, fileops.ErrDeleting):
			f.problem(req.w, req.r, apierrors.ServerDeleting, nil, false)
		default:
			f.requestLogger(req.r).Error("pull not started", "server_id", req.serverID, "error", err.Error())
			f.problem(req.w, req.r, apierrors.Internal, nil, false)
		}
		return
	}
	f.Activity.Pull(req.ctx, req.serverID, req.claims.UserID, clientAddr(req), u.Hostname(), u.EscapedPath(), *body.Directory)
	if *body.Foreground {
		// D13: wait at most 30 s, and never past the REST write deadline
		// (review L1): the answer is written with pullAnswerMargin left, in
		// the state the pull has then; the state is read on a context of
		// its own, so an ending request context never loses the answer.
		wait := PullForeground
		if deadline, ok := req.ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline)-pullAnswerMargin)
		}
		if wait > 0 {
			ctx, cancel := context.WithTimeout(req.ctx, wait)
			f.Ops.Wait(ctx, op.ID)
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), pullAnswerMargin)
		if current, e := f.Ops.Get(ctx, req.serverID, op.ID); e == nil {
			op = current
		}
		cancel()
	}
	f.writeJSON(req, http.StatusAccepted, toOperation(op))
}
