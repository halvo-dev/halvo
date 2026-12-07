package httpserver

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"time"
)

// RouteLimits are the limits of a REST or unary route.
type RouteLimits struct {
	// MaxBodyBytes bounds the request body; 0 means DefaultBodyLimit. A
	// handler reading past it gets an *http.MaxBytesError (answer it with
	// bad_request; Connect maps it itself).
	MaxBodyBytes int64
	// Deadline bounds the whole request, reading and writing included; 0
	// means DefaultDeadline.
	Deadline time.Duration
}

// REST returns middleware for the REST/unary route class.
func REST(limits RouteLimits) func(http.Handler) http.Handler {
	if limits.MaxBodyBytes <= 0 {
		limits.MaxBodyBytes = DefaultBodyLimit
	}
	if limits.Deadline <= 0 {
		limits.Deadline = DefaultDeadline
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			deadline := time.Now().Add(limits.Deadline)
			rc := http.NewResponseController(w)
			if err := setDeadlines(rc, deadline, deadline); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()
			r = r.WithContext(ctx)
			r.Body = http.MaxBytesReader(w, r.Body, limits.MaxBodyBytes)
			next.ServeHTTP(w, r)
		})
	}
}

// Stream returns middleware for the stream route class (the NodeLink
// Connect stream, D17). It removes the server-wide read and write timeouts
// for this request, adds a rolling read deadline that every complete
// received Connect message renews, and a write deadline per write. Mount the
// Connect handler with StreamOptions for the per-message limit.
func Stream() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			if err := setDeadlines(rc, time.Now().Add(StreamReadDeadline), time.Time{}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			r.Body = &envelopeReader{body: r.Body, rc: rc, limit: StreamMessageLimit}
			next.ServeHTTP(&streamWriter{ResponseWriter: w, rc: rc}, r)
		})
	}
}

// Transfer returns middleware for the transfer route class (SPEC-0003 D40:
// readContent, writeContent, downloadFile). It removes the server-wide read
// and write timeouts and the body limit for this request, so a transfer has
// no total duration. Instead:
//
//   - every body read must deliver a byte within TransferReadDeadline: the
//     deadline is armed before each read and renewed after each read that
//     returned bytes; a stalled body fails with os.ErrDeadlineExceeded;
//   - once the body is done (EOF, error or no body at all) the read deadline
//     is cleared, so the connection's background read cannot cancel a long
//     response;
//   - every write and flush must finish within TransferWriteDeadline; the
//     deadline is armed only while a write is in progress (an expired HTTP/2
//     write deadline resets the stream even when no write is pending);
//   - the final flush after the handler returns is bounded by both deadlines.
//
// The handler bounds the body itself (Content-Length and quota for uploads).
// Because the read deadline is re-armed before every body read, a handler
// cannot shorten it with SetReadDeadline: a tighter bound (SPEC-0003 D30,
// the 2 s pre-parse of downloadFile) needs its own timer that closes or
// cancels the request.
func Transfer() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			read := time.Time{}
			hasBody := r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
			if hasBody {
				read = time.Now().Add(TransferReadDeadline)
			}
			if err := setDeadlines(rc, read, time.Time{}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if hasBody {
				r.Body = &transferReader{body: r.Body, rc: rc}
			}
			next.ServeHTTP(&transferWriter{ResponseWriter: w, rc: rc}, r)
			// The server flushes the last buffered bytes (and may drain an
			// unread body) after the handler returns: bound that too.
			_ = setDeadlines(rc, time.Now().Add(TransferReadDeadline), time.Now().Add(TransferWriteDeadline))
		})
	}
}

// transferReader arms the read deadline for every read and clears it once
// the body has ended.
type transferReader struct {
	body io.ReadCloser
	rc   *http.ResponseController
	done bool
}

func (t *transferReader) Read(p []byte) (int, error) {
	if !t.done && len(p) > 0 {
		_ = t.rc.SetReadDeadline(time.Now().Add(TransferReadDeadline))
	}
	n, err := t.body.Read(p)
	if err != nil && !t.done {
		t.done = true
		_ = t.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (t *transferReader) Close() error { return t.body.Close() }

// transferWriter bounds every write and flush by TransferWriteDeadline.
type transferWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func (w *transferWriter) arm()    { _ = w.rc.SetWriteDeadline(time.Now().Add(TransferWriteDeadline)) }
func (w *transferWriter) disarm() { _ = w.rc.SetWriteDeadline(time.Time{}) }

func (w *transferWriter) Write(p []byte) (int, error) {
	w.arm()
	defer w.disarm()
	return w.ResponseWriter.Write(p)
}

func (w *transferWriter) Flush() {
	w.arm()
	defer w.disarm()
	_ = w.rc.Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *transferWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func setDeadlines(rc *http.ResponseController, read, write time.Time) error {
	if err := rc.SetReadDeadline(read); err != nil {
		return err
	}
	return rc.SetWriteDeadline(write)
}

// ErrMessageTooLarge is returned by a stream route body when a message
// exceeds StreamMessageLimit. Connect normally rejects the message from its
// header first (resource_exhausted); this is the backstop.
var ErrMessageTooLarge = errors.New("httpserver: stream message too large")

// envelopeReader follows the Connect/gRPC envelope framing (1 flag byte,
// 4-byte big-endian length, payload) of a request stream and renews the
// read deadline whenever a complete message has been read.
type envelopeReader struct {
	body  io.ReadCloser
	rc    *http.ResponseController
	limit uint32

	header    [5]byte
	headerLen int    // header bytes seen of the current message
	length    uint32 // payload length of the current message
	remaining uint32 // payload bytes left in the current message
}

func (e *envelopeReader) Read(p []byte) (int, error) {
	n, err := e.body.Read(p)
	for i := 0; i < n; {
		if e.headerLen < len(e.header) {
			e.header[e.headerLen] = p[i]
			e.headerLen++
			i++
			if e.headerLen == len(e.header) {
				e.length = binary.BigEndian.Uint32(e.header[1:])
				e.remaining = e.length
				if e.remaining == 0 {
					e.messageDone()
				}
			}
			continue
		}
		take := min(uint32(n-i), e.remaining) //nolint:gosec // n-i is bounded by len(p)
		if consumed := e.length - e.remaining; e.length > e.limit && consumed+take > e.limit {
			return i, ErrMessageTooLarge
		}
		e.remaining -= take
		i += int(take)
		if e.remaining == 0 {
			e.messageDone()
		}
	}
	return n, err
}

func (e *envelopeReader) messageDone() {
	e.headerLen = 0
	_ = e.rc.SetReadDeadline(time.Now().Add(StreamReadDeadline))
}

func (e *envelopeReader) Close() error { return e.body.Close() }

// streamWriter bounds every write and flush by StreamWriteDeadline and
// clears the deadline afterwards: on HTTP/2 an expired write deadline resets
// the stream even when no write is pending, so it must only be armed while
// a write is in progress.
type streamWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func (w *streamWriter) arm()    { _ = w.rc.SetWriteDeadline(time.Now().Add(StreamWriteDeadline)) }
func (w *streamWriter) disarm() { _ = w.rc.SetWriteDeadline(time.Time{}) }

func (w *streamWriter) Write(p []byte) (int, error) {
	w.arm()
	defer w.disarm()
	return w.ResponseWriter.Write(p)
}

func (w *streamWriter) Flush() {
	w.arm()
	defer w.disarm()
	_ = w.rc.Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
