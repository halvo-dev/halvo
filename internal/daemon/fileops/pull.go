package fileops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Pull bounds (SPEC-0014 D13, D39).
const (
	PullsPerServer = 3
	PullIdle       = 60 * time.Second
	PullTimeout    = time.Hour
	PullMaxBytes   = 10 << 30
	// PullHeaderTimeout bounds the synchronous part of createPull: the
	// connection, every redirect and the response headers.
	PullHeaderTimeout = 30 * time.Second
)

// Pull catalog codes.
const (
	CodePullDisabled  = "pull_disabled"
	CodePullForbidden = "pull_target_forbidden"
	CodePullTooLarge  = "pull_too_large"
	CodePullTimeout   = "pull_timeout"
	CodePullLimit     = "pull_limit_reached"
)

// Doer sends the pull's request (safehttp, SPEC-0014 D76).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// PullConfig configures pulls on a Manager.
type PullConfig struct {
	// Client fetches the URL: safehttp.NewPublic(...).Stream() with the
	// D65 deny tuples in production, the test-origin client only in
	// halvo_e2e builds (D39, D76). Nil refuses every pull (pull_disabled).
	Client Doer
	// Timeout is --pull-timeout, MaxBytes --pull-max-bytes, Idle the time
	// without a byte; zero selects PullTimeout, PullMaxBytes and PullIdle.
	Timeout, Idle time.Duration
	MaxBytes      int64
	// Limits replaces Timeout and MaxBytes for every new pull (SPEC-0017 D9:
	// the panel may change them); nil keeps them.
	Limits func() (timeout time.Duration, maxBytes int64)
	// Progress receives a pull's state at most once per ProgressEvery while
	// it runs and once at its end (the console's pull_progress). It must
	// not block. Nil drops it.
	Progress func(op *store.FileOperation)
}

func (c PullConfig) timeout() time.Duration {
	if c.Limits != nil {
		c.Timeout, _ = c.Limits()
	}
	if c.Timeout > 0 {
		return c.Timeout
	}
	return PullTimeout
}

func (c PullConfig) idle() time.Duration {
	if c.Idle > 0 {
		return c.Idle
	}
	return PullIdle
}

func (c PullConfig) maxBytes() int64 {
	if c.Limits != nil {
		_, c.MaxBytes = c.Limits()
	}
	if c.MaxBytes > 0 {
		return c.MaxBytes
	}
	return PullMaxBytes
}

// PullError is a pull refused before the operation's 202 answer; Code is
// a catalog code. The operation, if one was journaled, is final with it.
type PullError struct{ Code string }

func (e *PullError) Error() string { return "fileops: pull refused: " + e.Code }

// PullRequest is one createPull. URL stays in memory: the journal holds
// only its host and path (S-13).
type PullRequest struct {
	ServerID      string
	URL           *url.URL
	Directory     string
	Filename      string // "" derives it from the response or the URL
	UseHeaderName bool
	Bypass        bool // the token's verified dlb claim (D36)
	UserID        string
	AuthVersion   uint64
	Grant         uint64
	JTI           string
}

// ErrPullUnavailable: the pull client cannot build a policy it can trust
// (an unusable protected tuple, unreadable node settings); the pull is
// refused with pull_disabled, never sent with a weaker policy.
var ErrPullUnavailable = errors.New("fileops: pull policy unavailable")

var (
	errIdle        = errors.New("fileops: pull idle timeout")
	errPullTooBig  = errors.New("fileops: pull exceeds its maximum")
	errPullTimeout = errors.New("fileops: pull deadline")
)

// StartPull journals a running pull (at most PullsPerServer open per
// server, checked atomically in the store), fetches the response headers
// within PullHeaderTimeout, decides and checks the file name, and then
// streams the body in the background into a temporary file that fs.Create
// publishes atomically (S-06: a known Content-Length is reserved up front,
// an unknown one in ReservationChunkBytes windows). A refusal before the
// stream is a *PullError (the journaled operation is then failed with that
// code; nothing is written), ErrBusy for the slot bound.
func (m *Manager) StartPull(ctx context.Context, p PullRequest) (*store.FileOperation, error) {
	if m.Pull.Client == nil {
		return nil, &PullError{Code: CodePullDisabled}
	}
	if m.Fenced != nil && m.Fenced(ctx, p.ServerID) {
		return nil, &PullError{Code: "server_restoring"}
	}
	m.mu.Lock()
	m.init()
	m.mu.Unlock()
	if m.deletingServer(p.ServerID) {
		return nil, ErrDeleting
	}
	now := time.Now()
	op := &store.FileOperation{ID: ids.New(ids.FileOperation), ServerID: p.ServerID, Kind: "pull", State: store.OpRunning, Destination: p.Directory,
		Inputs: []string{p.URL.Hostname() + p.URL.EscapedPath()}, DenylistBypass: p.Bypass,
		UserID: p.UserID, AuthVersion: p.AuthVersion, GrantGeneration: p.Grant, JTI: p.JTI, TotalBytes: -1, CreatedAt: now, StartedAt: now}
	if err := m.Store.InsertPullOperation(ctx, op, PullsPerServer); err != nil {
		if errors.Is(err, store.ErrOperationSlot) {
			return nil, &PullError{Code: CodePullLimit}
		}
		return nil, err
	}
	if !m.hold(op.ServerID) {
		m.failPull(op, "server_deleting")
		return nil, ErrDeleting
	}
	// The pull outlives the request: its context comes from the manager,
	// bounded by --pull-timeout from now; the request's end only stops the
	// synchronous part.
	base := m.baseCtx
	if base == nil {
		base = context.Background()
	}
	work, stop := context.WithCancelCause(context.WithoutCancel(base))
	deadline := time.AfterFunc(m.Pull.timeout(), func() { stop(errPullTimeout) })
	l := &live{serverID: op.ServerID, cancel: stop, done: make(chan struct{})}
	m.mu.Lock()
	m.ops[op.ID] = l
	m.mu.Unlock()
	id := op.ID
	l.unregister = m.Authority.Register(revocation.Session{UserID: op.UserID, ServerID: op.ServerID, AuthVersion: op.AuthVersion, GrantGeneration: op.GrantGeneration, Close: func(reason error) { m.closeOp(id, reason) }})
	end := func() {
		deadline.Stop()
		stop(nil)
		m.mu.Lock()
		delete(m.ops, id)
		m.mu.Unlock()
		l.unregister()
		m.unhold(op.ServerID)
		l.finished()
	}
	refuse := func(code string) (*store.FileOperation, error) {
		m.failPull(op, code)
		end()
		return nil, &PullError{Code: code}
	}
	if err := m.Authority.Check(revocation.Session{UserID: op.UserID, ServerID: op.ServerID, AuthVersion: op.AuthVersion, GrantGeneration: op.GrantGeneration}); err != nil {
		_, code := pending(err, err)
		return refuse(code)
	}
	if p.Bypass {
		work = fs.BypassDenylist(work)
	}
	work = store.WithTempOwner(work, op.ID)
	root, release, err := m.Roots.Acquire(work, op.ServerID)
	if err != nil {
		return refuse(rootCode(err))
	}
	resp, err := m.fetchHeaders(ctx, work, stop, p.URL)
	if err != nil {
		release()
		return refuse(pullCode(work, err))
	}
	fail := func(code string) (*store.FileOperation, error) {
		_ = resp.Body.Close()
		release()
		return refuse(code)
	}
	limit := m.Pull.maxBytes()
	if resp.ContentLength > limit {
		return fail(CodePullTooLarge)
	}
	name := pullName(p, resp)
	if name == "" {
		return fail("validation_failed")
	}
	target := name
	if p.Directory != "." {
		target = p.Directory + "/" + name
	}
	if fs.ValidatePath(target) != nil {
		return fail("validation_failed")
	}
	if code := m.checkTarget(work, root, p.Directory, target); code != "" {
		return fail(code)
	}
	op.Target = target
	op.TotalBytes = resp.ContentLength
	if op.TotalBytes < 0 {
		op.TotalBytes = -1
	}
	if !m.write(op) {
		return fail("internal")
	}
	m.progress(op)
	snapshot := *op
	m.wg.Go(func() {
		defer end()
		defer release()
		m.streamPull(work, stop, root, op, resp, target, limit)
	})
	return &snapshot, nil
}

// checkTarget is the synchronous target check: an existing directory, no
// existing entry at target, and the denylist on target.
func (m *Manager) checkTarget(ctx context.Context, root *fs.Root, dir, target string) string {
	if dir != "." {
		e, err := root.Lstat(ctx, dir)
		if err != nil {
			return Code(err)
		}
		if !e.IsDir() {
			return "file_type_unsupported"
		}
	}
	if _, err := root.Lstat(ctx, target); err == nil {
		return "file_exists"
	} else if !errors.Is(err, fs.ErrNotFound) {
		return Code(err)
	}
	if err := root.CheckDenied(ctx, target, false); err != nil {
		return Code(err)
	}
	return ""
}

// fetchHeaders sends the GET and waits for the response headers within
// PullHeaderTimeout; the caller's request ending stops it too.
func (m *Manager) fetchHeaders(reqCtx, work context.Context, stop context.CancelCauseFunc, u *url.URL) (*http.Response, error) {
	headerTimer := time.AfterFunc(PullHeaderTimeout, func() { stop(errPullTimeout) })
	defer headerTimer.Stop()
	stopWithRequest := context.AfterFunc(reqCtx, func() { stop(errCanceled) })
	defer stopWithRequest()
	req, err := http.NewRequestWithContext(work, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "halvod")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := m.Pull.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_ = resp.Body.Close()
		return nil, &statusError{status: resp.StatusCode}
	}
	return resp, nil
}

type statusError struct{ status int }

func (e *statusError) Error() string { return "fileops: pull answered HTTP " + strconv.Itoa(e.status) }

// pullCode maps a fetch failure to a catalog code.
func pullCode(work context.Context, err error) string {
	cause := context.Cause(work)
	var tlsErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var dnsErr *net.DNSError
	var status *statusError
	var netErr net.Error
	switch {
	case errors.Is(cause, errPullTimeout), errors.Is(cause, errIdle):
		return CodePullTimeout
	case errors.Is(cause, errCanceled), errors.Is(cause, errDeleted), errors.Is(cause, revocation.ErrRevoked), errors.Is(cause, revocation.ErrStale), errors.Is(cause, revocation.ErrRestoring):
		_, code := pending(cause, err)
		return code
	case errors.Is(err, errPullTooBig):
		return CodePullTooLarge
	case errors.Is(err, ErrPullUnavailable):
		return CodePullDisabled
	case errors.Is(err, safehttp.ErrBlockedAddress), errors.Is(err, safehttp.ErrRedirect), errors.Is(err, safehttp.ErrWrongAuthority),
		errors.As(err, &tlsErr), errors.As(err, &unknownAuthority), errors.As(err, &hostname):
		// T-R01: a private, loopback, link-local, metadata or denied target
		// (also after a redirect), a plain-http hop, or a certificate that
		// does not verify.
		return CodePullForbidden
	case errors.As(err, &status):
		return "not_found"
	case errors.As(err, &dnsErr):
		return "not_found"
	case errors.As(err, &netErr) && netErr.Timeout():
		return CodePullTimeout
	}
	return "not_found"
}

// pullName decides the file name (D13): the filename parameter, else the
// Content-Disposition name with use_header_name, else the URL's last path
// segment; always reduced to its base name. "" when none is usable.
func pullName(p PullRequest, resp *http.Response) string {
	if p.Filename != "" {
		return baseOf(p.Filename)
	}
	if p.UseHeaderName {
		if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
			if name := baseOf(params["filename"]); name != "" {
				return name
			}
		}
	}
	u := p.URL
	if resp.Request != nil && resp.Request.URL != nil {
		u = resp.Request.URL // the final URL after redirects
	}
	segment := path.Base(u.EscapedPath())
	name, err := url.PathUnescape(segment)
	if err != nil {
		return ""
	}
	return baseOf(name)
}

// baseOf reduces a name to its last segment (either slash) and refuses
// what the fs name rules refuse.
func baseOf(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || name == "." || name == ".." || len(name) > 255 || fs.ValidatePath(name) != nil {
		return ""
	}
	return name
}

// streamPull copies the body into target through fs.Create and journals
// the final state.
func (m *Manager) streamPull(work context.Context, stop context.CancelCauseFunc, root *fs.Root, op *store.FileOperation, resp *http.Response, target string, limit int64) {
	defer func() { _ = resp.Body.Close() }()
	idle := time.AfterFunc(m.Pull.idle(), func() { stop(errIdle) })
	defer idle.Stop()
	body := &pullBody{r: resp.Body, max: limit, idle: idle, idleFor: m.Pull.idle(), report: func(n int64) {
		op.ProcessedBytes = n
		m.write(op)
		m.progress(op)
	}}
	reservation := fs.SizeUnknown
	if resp.ContentLength >= 0 {
		reservation = resp.ContentLength
	}
	err := root.Create(work, target, body, reservation, 0)
	if err == nil && work.Err() != nil {
		err = context.Cause(work)
	}
	op.ProcessedBytes = body.total()
	if err == nil {
		op.State, op.FinishedAt, op.Entries = store.OpSucceeded, time.Now(), 1
		m.write(op)
		m.progress(op)
		return
	}
	cause := context.Cause(work)
	if errors.Is(cause, errShutdown) {
		return // the restart moves the operation to cleaning
	}
	op.State = store.OpCleaning
	switch {
	case errors.Is(cause, errPullTimeout), errors.Is(cause, errIdle):
		op.PendingState, op.ErrorType = store.OpFailed, CodePullTimeout
	case body.exceeded():
		op.PendingState, op.ErrorType = store.OpFailed, CodePullTooLarge
	case cause != nil:
		op.PendingState, op.ErrorType = pending(cause, err)
	default:
		op.PendingState, op.ErrorType = store.OpFailed, Code(err)
		if op.ErrorType == "internal" {
			op.ErrorType = pullCode(work, err)
		}
	}
	if !m.write(op) {
		return
	}
	// fs.Create removed its temporary file; the manifest-owned cleanup
	// proves no entry of this operation is left (also after a crash).
	base := m.baseCtx
	if base == nil {
		base = context.Background()
	}
	m.cleanupLoop(base, root, op)
	m.progress(op)
}

// failPull journals a pull that ended before its stream.
func (m *Manager) failPull(op *store.FileOperation, code string) {
	op.State, op.ErrorType, op.FinishedAt = store.OpFailed, code, time.Now()
	if code == CodeCanceled || code == CodeRevoked {
		op.State = store.OpCanceled
	}
	m.write(op)
	m.progress(op)
}

func (m *Manager) progress(op *store.FileOperation) {
	if m.Pull.Progress != nil {
		snapshot := *op
		m.Pull.Progress(&snapshot)
	}
}

// Wait blocks until the operation id ends (its final state, or its
// cleaning state when the cleanup is deferred to a restart) or ctx ends
// (createPull with foreground waits at most 30 s).
func (m *Manager) Wait(ctx context.Context, id string) {
	m.mu.Lock()
	m.init()
	l := m.ops[id]
	m.mu.Unlock()
	if l == nil || l.done == nil {
		return
	}
	select {
	case <-l.done:
	case <-ctx.Done():
	}
}

// pullBody bounds the body to max bytes, resets the idle timer on every
// byte and reports the progress at most once per ProgressEvery.
type pullBody struct {
	r       io.Reader
	max     int64
	idle    *time.Timer
	idleFor time.Duration
	report  func(int64)

	mu   sync.Mutex
	n    int64
	over bool
	last time.Time
}

func (b *pullBody) exceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

func (b *pullBody) total() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

func (b *pullBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.idle.Reset(b.idleFor)
		b.mu.Lock()
		b.n += int64(n)
		total, over := b.n, b.n > b.max
		b.over = b.over || over
		due := time.Since(b.last) >= ProgressEvery
		if due {
			b.last = time.Now()
		}
		b.mu.Unlock()
		if over {
			return 0, errPullTooBig
		}
		if due {
			b.report(total)
		}
	}
	return n, err
}
