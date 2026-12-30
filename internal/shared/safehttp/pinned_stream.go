package safehttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
)

// The ceilings of what a caller may ask a Peer for (SPEC-0016 D26, D28).
const (
	// MaxPeerResponseBytes is the largest file that a node hands to an
	// editor. A list of 5000 entries with the longest names needs about half.
	MaxPeerResponseBytes = 16 << 20
	// MaxPeerMessageBytes holds the backlog of a console (1 MiB) if JSON
	// escapes each of its bytes.
	MaxPeerMessageBytes = 8 << 20
)

var (
	// ErrInvalidPeerLimit matches a limit of DoUpTo or DialWebSocket that is
	// not between 1 and its ceiling.
	ErrInvalidPeerLimit = errors.New("safehttp: invalid limit for a pinned peer")
	// ErrEncodedResponse matches a response of DoUpTo that is compressed
	// although the request asked for none: its size says nothing about the
	// size of its content.
	ErrEncodedResponse = errors.New("safehttp: compressed response")
	// ErrUnframedResponse matches a response that ends only with the
	// connection, so nothing says whether it is whole: one of DoUpTo without a
	// length, and any switch to another protocol that nobody asked for.
	ErrUnframedResponse = errors.New("safehttp: response without a length")
)

// HandshakeError is the answer of a peer that did not open a WebSocket.
type HandshakeError struct{ Status int }

func (e *HandshakeError) Error() string {
	return fmt.Sprintf("safehttp: the peer answered the WebSocket handshake with status %d", e.Status)
}

// DoUpTo is Do for a response of up to limit bytes, at most
// MaxPeerResponseBytes. One that announces more fails with ErrResponseTooLarge
// before the caller has it; without an announced length, reading fails with
// that error behind the limit. A response that ends before its announced
// length or its last chunk is an error as well, and so is one that has
// neither, so the body is never cut silently.
//
// The response is not collected here: what the caller does not read stays with
// the peer, except for buffers of a few KiB. The caller bounds the time with
// the request context, which also covers reading the body.
func (p *Peer) DoUpTo(req *http.Request, limit int64) (*http.Response, error) {
	switch {
	case p == nil || p.large == nil:
		if req != nil {
			closeBody(req)
		}
		return nil, errors.New("safehttp: zero Peer")
	case limit < 1 || limit > MaxPeerResponseBytes:
		closeBody(req)
		return nil, fmt.Errorf("%w: %d", ErrInvalidPeerLimit, limit)
	}
	return p.newClient(&peerGuard{peer: p, next: p.large, limit: limit}).Do(req)
}

func checkLarge(resp *http.Response, limit int64) error {
	if resp.ContentLength > limit {
		return ErrResponseTooLarge
	}
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return ErrEncodedResponse
	}
	if resp.ContentLength < 0 && len(resp.TransferEncoding) == 0 {
		return ErrUnframedResponse
	}
	return nil
}

// maxDialError bounds the text of an error of DialWebSocket.
const maxDialError = 200

// dialError is an error of a handshake with little text: the library quotes
// headers of the peer, and net/http the URL.
type dialError struct{ err error }

func (e *dialError) Error() string {
	err := e.err
	if failed, ok := errors.AsType[*url.Error](err); ok {
		err = failed.Err
	}
	text := err.Error()
	return "safehttp: open a WebSocket: " + strings.ToValidUTF8(text[:min(len(text), maxDialError)], "")
}

func (e *dialError) Unwrap() error { return e.err }

// DialWebSocket opens a WebSocket at path, which starts with a slash, with the
// rules of Do for the address, the certificate and redirects. A message of the
// peer beyond limit, at most MaxPeerMessageBytes, ends the connection. ctx
// bounds the handshake only; the caller closes the connection. The error of a
// peer that refuses is a *HandshakeError.
func (p *Peer) DialWebSocket(ctx context.Context, path string, header http.Header, limit int64) (*websocket.Conn, error) {
	switch {
	case p == nil || p.large == nil:
		return nil, errors.New("safehttp: zero Peer")
	case limit < 1 || limit > MaxPeerMessageBytes:
		return nil, fmt.Errorf("%w: %d", ErrInvalidPeerLimit, limit)
	case !strings.HasPrefix(path, "/"):
		return nil, fmt.Errorf("%w: the path must start with a slash", ErrWrongAuthority)
	}
	conn, resp, err := websocket.Dial(ctx, p.base+path, &websocket.DialOptions{ //nolint:bodyclose // the library closes it
		HTTPClient:      p.newClient(&peerGuard{peer: p, next: p.large, upgrade: true}),
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, &HandshakeError{Status: resp.StatusCode}
		}
		return nil, &dialError{err}
	}
	conn.SetReadLimit(limit)
	return conn, nil
}
