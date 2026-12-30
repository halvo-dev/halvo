// Package datapath is the one client with which the panel itself calls the
// data path of a node: the file routes of the compatible API answer at once,
// where the SPA talks to the node on its own (SPEC-0016 D26).
//
// A call goes only to the public URL of an enrolled node that is connected,
// over a connection whose certificate has the key that the node reported over
// NodeLink; nothing is sent before that is checked, and no redirect is
// followed (internal/shared/safehttp). Each call has a token of its own: for
// the user of the key, with exactly the scope and the permissions of its
// endpoint, for at most 60 seconds (S-02, T-A08).
package datapath

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// The limits of D26.
const (
	connectTimeout = 5 * time.Second
	requestTimeout = 30 * time.Second
	archiveTimeout = 300 * time.Second
	callsPerKey    = 8
	// callsPerUser is for one user on one node: with several keys nobody can
	// take the places that others need there.
	callsPerUser = 16
	callsPerNode = 64

	// slotWait is how long a call waits for the end of another one when its
	// key, its user or the node is at the limit.
	slotWait = connectTimeout
	// pollInterval is the pause between two looks at a running archive.
	pollInterval = time.Second
)

// Tokens signs the token of a call: *servers.Service.
type Tokens interface {
	IssueCallToken(ctx context.Context, subj authz.Subject, serverID string, scope tokens.Scope, perms ...string) (servers.CallToken, error)
}

// Nodes knows the nodes: *infra.Service.
type Nodes interface {
	GetNode(ctx context.Context, q db.DBTX, nodeID string) (infra.Node, error)
	DataTLSSPKI(ctx context.Context, q db.DBTX, nodeID string) ([]byte, error)
}

// peer is a connection to exactly one node: *safehttp.Peer.
type peer interface {
	Do(r *http.Request) (*http.Response, error)
	BaseURL() string
	CloseIdleConnections()
}

// Client calls the File API of the nodes.
type Client struct {
	logger *slog.Logger
	clock  clock.Clock
	tokens Tokens
	nodes  Nodes
	keys   *slots
	users  *slots // by user and node
	busy   *slots
	// dial is safehttp.PinnedPeer; only a test of this package has another
	// one, because that one refuses the loopback address.
	dial func(ctx context.Context, rawURL string, spki []byte) (peer, error)
}

// New returns the client.
func New(logger *slog.Logger, now clock.Clock, issue Tokens, nodes Nodes) *Client {
	return &Client{
		logger: logger, clock: now, tokens: issue, nodes: nodes, keys: newSlots(callsPerKey), users: newSlots(callsPerUser), busy: newSlots(callsPerNode),
		dial: func(ctx context.Context, rawURL string, spki []byte) (peer, error) {
			return safehttp.PinnedPeer(ctx, rawURL, spki)
		},
	}
}

// Call is one request to the File API of a server's node.
type Call struct {
	// Operation is its operation ID in the contract, such as listEntries.
	Operation string
	// ID is the {operation_id} of a call about a running file operation.
	ID    string
	Query url.Values
	// Body is sent as JSON.
	Body any
	// Content is sent as it is, exactly Length bytes. A call has a Body, a
	// Content or neither.
	Content io.Reader
	Length  int64
}

// Answer is what the node answered to a call that it carried out. The call
// ends with Close, and until then it counts as one that runs.
type Answer struct {
	Header http.Header
	// Length is the size of the body, or -1 if the node did not say.
	Length int64
	// Reading it fails with a native error when the rest does not come or is
	// too large; it never ends early without one.
	io.ReadCloser
}

// Refusal is the native error of a node that refused a call.
type Refusal struct{ Err error }

func (r *Refusal) Error() string { return "datapath: the node refused the call: " + r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

// Do sends a call for subj, the subject of the API key in ctx, and returns the
// answer of the node, which the caller closes. The error is a native one:
// node_offline when there is no connection to the right node, a *Refusal with
// the code of the node, file_too_large for an answer beyond the limit of
// safehttp, file_operation_timeout when the call takes longer than 30 seconds.
func (c *Client) Do(ctx context.Context, subj authz.Subject, serverID string, call Call) (*Answer, error) {
	release, err := c.takeKey(ctx, subj)
	if err != nil {
		return nil, err
	}
	answer, err := c.do(ctx, subj, serverID, call, release)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// Fetch is Do for an answer in JSON.
func Fetch[T any](ctx context.Context, c *Client, subj authz.Subject, serverID string, call Call) (T, error) {
	var out T
	answer, err := c.Do(ctx, subj, serverID, call)
	if err != nil {
		return out, err
	}
	return out, decode(answer, &out)
}

// Archive sends a call that starts a file operation and waits for its end, up
// to 300 seconds. Then the operation goes on, and the error is
// file_operation_timeout.
func (c *Client) Archive(ctx context.Context, subj authz.Subject, serverID string, call Call) (daemonapi.FileOperation, error) {
	var op daemonapi.FileOperation
	release, err := c.takeKey(ctx, subj)
	if err != nil {
		return op, err
	}
	defer release()
	ctx, cancel := context.WithTimeoutCause(ctx, archiveTimeout, errTimeout)
	defer cancel()
	pause := time.NewTicker(pollInterval)
	defer pause.Stop()
	for {
		answer, err := c.do(ctx, subj, serverID, call, func() {})
		if err != nil {
			return op, err
		}
		if err := decode(answer, &op); err != nil {
			return op, err
		}
		switch op.State {
		case daemonapi.FileOperationSucceeded:
			return op, nil
		case daemonapi.FileOperationFailed, daemonapi.FileOperationCanceled:
			code := apierrors.OperationCanceled
			if op.State == daemonapi.FileOperationFailed {
				code = apierrors.StorageFailed
			}
			if op.ErrorType != nil {
				if _, ok := apierrors.Describe(apierrors.Code(*op.ErrorType)); ok {
					code = apierrors.Code(*op.ErrorType)
				}
			}
			return op, &Refusal{problem.New(code, "")}
		case daemonapi.FileOperationQueued, daemonapi.FileOperationRunning, daemonapi.FileOperationCleaning:
		default:
			return op, fmt.Errorf("datapath: a file operation has no state %q", op.State)
		}
		select {
		case <-pause.C:
		case <-ctx.Done():
			return op, context.Cause(ctx)
		}
		call = Call{Operation: "getOperation", ID: op.Id}
	}
}

// takeKey takes a slot of the key that the request came with.
func (c *Client) takeKey(ctx context.Context, subj authz.Subject) (release func(), err error) {
	key, ok := auth.APIKeyFrom(ctx)
	if !ok || key.User.ID != subj.UserID {
		return nil, errors.New("datapath: a call needs the API key of its user")
	}
	return c.keys.take(ctx, key.ID)
}

var (
	errTimeout  = problem.New(apierrors.FileOperationTimeout, "")
	errOffline  = problem.New(apierrors.NodeOffline, "")
	errTooLarge = problem.New(apierrors.FileTooLarge, "")
	errConnect  = errors.New("datapath: no connection in time")
)

// do sends a call. release is called when it ends, also with an error.
func (c *Client) do(ctx context.Context, subj authz.Subject, serverID string, call Call, release func()) (answer *Answer, err error) {
	cleanup := []func(){release}
	end := sync.OnceFunc(func() {
		for _, f := range slices.Backward(cleanup) {
			f()
		}
	})
	defer func() {
		if err != nil {
			end()
		}
	}()

	endpoint, perms, err := endpointOf(call)
	if err != nil {
		return nil, err
	}
	token, err := c.tokens.IssueCallToken(ctx, subj, serverID, tokens.Scope(endpoint.Scope), perms...)
	if err != nil {
		return nil, err
	}
	node, spki, err := c.node(ctx, token.NodeID)
	if err != nil {
		return nil, err
	}
	// First the place of the user: who waits for it takes none of the node.
	for _, at := range []struct {
		slots *slots
		name  string
	}{{c.users, subj.UserID + " " + node.ID}, {c.busy, node.ID}} {
		leave, err := at.slots.take(ctx, at.name)
		if err != nil {
			return nil, err
		}
		cleanup = append(cleanup, leave)
	}

	running, stop := context.WithCancelCause(ctx)
	cleanup = append(cleanup, func() { stop(nil) })
	whole := time.AfterFunc(requestTimeout, func() { stop(errTimeout) })
	connecting := time.AfterFunc(connectTimeout, func() { stop(errConnect) })
	cleanup = append(cleanup, func() { whole.Stop(); connecting.Stop() })
	// failed is the error of a call that has no whole answer.
	failed := func(err error) error {
		var tooLarge *http.MaxBytesError
		switch cause := context.Cause(running); {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case errors.As(err, &tooLarge): // the body of the request
			return err
		case errors.Is(err, safehttp.ErrResponseTooLarge):
			return errTooLarge
		case cause != nil:
			err = cause
		}
		c.logger.LogAttrs(ctx, slog.LevelWarn, "a node could not be called", slog.String("node_id", node.ID), slog.String("operation", call.Operation), slog.String("error", err.Error()))
		if errors.Is(err, errTimeout) {
			return errTimeout
		}
		return errOffline
	}

	target, err := c.dial(running, node.PublicURL, spki)
	if err != nil {
		return nil, failed(err)
	}
	cleanup = append(cleanup, target.CloseIdleConnections)
	traced := httptrace.WithClientTrace(running, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connecting.Stop() }})
	request, err := newRequest(traced, target.BaseURL(), serverID, endpoint, call)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token.Token.Reveal())
	response, err := target.Do(request) //nolint:bodyclose // the end of the call closes it, see cleanup
	if err != nil {
		return nil, failed(err)
	}
	cleanup = append(cleanup, func() { _ = response.Body.Close() })
	body := &stream{from: response.Body, failed: failed, end: end}
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		if response.ContentLength > safehttp.MaxResponseBytes {
			return nil, errTooLarge
		}
		return &Answer{Header: response.Header, Length: response.ContentLength, ReadCloser: body}, nil
	}
	fault, refusal := refusalOf(endpoint, call, body)
	if fault != "" {
		c.logger.LogAttrs(ctx, slog.LevelError, "a node refused a call of the panel", slog.String("node_id", node.ID), slog.String("operation", call.Operation),
			slog.Int("status", response.StatusCode), slog.String("reason", fault))
	}
	return nil, refusal
}

// stream is the body of an answer.
type stream struct {
	from   io.Reader
	failed func(error) error
	end    func()
}

func (s *stream) Read(p []byte) (int, error) {
	n, err := s.from.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = s.failed(err)
	}
	return n, err
}

func (s *stream) Close() error {
	s.end()
	return nil
}

// node returns the node that the token is for and the key of its certificate,
// if the node is connected.
func (c *Client) node(ctx context.Context, nodeID string) (infra.Node, []byte, error) {
	node, err := c.nodes.GetNode(ctx, nil, nodeID)
	if err != nil {
		return infra.Node{}, nil, err
	}
	if !node.Online(c.clock.Now()) {
		return infra.Node{}, nil, errOffline
	}
	spki, err := c.nodes.DataTLSSPKI(ctx, nil, nodeID)
	if err != nil {
		return infra.Node{}, nil, err
	}
	if len(spki) != sha256.Size {
		c.logger.LogAttrs(ctx, slog.LevelWarn, "a node reported no key of its data path", slog.String("node_id", node.ID))
		return infra.Node{}, nil, errOffline
	}
	return node, spki, nil
}

// endpointOf returns the endpoint of a call and the token permissions that it
// requires. An endpoint that takes its credential from a form is for browsers.
func endpointOf(call Call) (datapath.Endpoint, []string, error) {
	endpoint, ok := datapath.Lookup(call.Operation)
	if !ok || endpoint.CredentialFormField != "" || strings.Contains(endpoint.Path, "{operation_id}") != (call.ID != "") || call.Body != nil && call.Content != nil {
		return datapath.Endpoint{}, nil, fmt.Errorf("datapath: the panel does not call %q like this", call.Operation)
	}
	required := endpoint.Perms
	if endpoint.PermsParam != "" {
		required = nil
		for _, p := range endpoint.ParamPerms {
			if p.Value == call.Query.Get(endpoint.PermsParam) {
				required = p.Perms
			}
		}
		if len(required) == 0 {
			return datapath.Endpoint{}, nil, fmt.Errorf("datapath: %s needs a known %s", call.Operation, endpoint.PermsParam)
		}
	}
	perms := make([]string, 0, len(required))
	for _, p := range required {
		perms = append(perms, string(p))
	}
	return endpoint, perms, nil
}

func newRequest(ctx context.Context, base, serverID string, endpoint datapath.Endpoint, call Call) (*http.Request, error) {
	content, length, media := call.Content, call.Length, ""
	switch {
	case call.Body != nil:
		raw, err := json.Marshal(call.Body)
		if err != nil {
			return nil, fmt.Errorf("datapath: the body of %s: %w", call.Operation, err)
		}
		content, length, media = bytes.NewReader(raw), int64(len(raw)), "application/json"
	case content != nil:
		media = "application/octet-stream"
		if length < 0 {
			return nil, fmt.Errorf("datapath: the content of %s has no length", call.Operation)
		}
	}
	if length == 0 {
		content = http.NoBody // else net/http reads it as an unknown length
	}
	path := strings.NewReplacer("{server_id}", url.PathEscape(serverID), "{operation_id}", url.PathEscape(call.ID)).Replace(endpoint.Path)
	if len(call.Query) > 0 {
		path += "?" + call.Query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, endpoint.Method, base+path, content)
	if err != nil {
		return nil, fmt.Errorf("datapath: %s: %w", call.Operation, err)
	}
	r.ContentLength = length
	if media != "" {
		r.Header.Set("Content-Type", media)
	}
	return r, nil
}
