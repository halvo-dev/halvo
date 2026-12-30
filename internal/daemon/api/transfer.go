package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/transfer"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// TransferReceiver is the target side of the SPEC-0011 stream
// (internal/daemon/transfer.Service).
type TransferReceiver interface {
	// Claimed returns the server and token jti of a claimed attempt that
	// waits for its stream.
	Claimed(transferID string) (serverID, jti string, ok bool)
	// Receive runs the attempt's one stream request; a refusal is a
	// transfer.StreamError with its catalog code.
	// abort interrupts a blocked body read when the stream ends early.
	Receive(ctx context.Context, transferID string, body io.Reader, abort func()) error
}

// peerHandlers are the node-to-node endpoints of gen/datapath.
func (f *Files) peerHandlers() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"streamTransfer": f.streamTransfer,
	}
}

// streamTransfer receives a transfer stream (POST
// /api/transfers/{transfer_id}/stream; SPEC-0011 D3–D5, D11, D30, D35(3),
// D47). Node to node only: any Origin is refused and no CORS header is
// sent. Before the first body byte the token is checked exactly once
// (scope transfer, S-02; aud this node, srv the claimed server, jti the
// claim's), so a stream may outlast the token's lifetime; the attempt
// deadline bounds it. An unknown transfer, another transfer's server or
// another jti is token_invalid.
func (f *Files) streamTransfer(w http.ResponseWriter, r *http.Request) {
	baseHeaders(w)
	if r.Header.Get("Origin") != "" {
		f.problem(w, r, apierrors.CrossOriginRejected, nil, true)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	id := r.PathValue("transfer_id")
	if !ids.Valid(ids.Transfer, id) {
		f.validation(w, r, "/transfer_id")
		return
	}
	if f.Transfers == nil {
		f.problem(w, r, apierrors.NotImplemented, nil, true)
		return
	}
	serverID, jti, ok := f.Transfers.Claimed(id)
	if !ok {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	claims, err := f.Verifier.Verify(token, tokens.Scope(datapath.ScopeTransfer), serverID)
	if err != nil {
		code := apierrors.TokenInvalid
		if errors.Is(err, tokens.ErrExpired) {
			code = apierrors.TokenExpired
		}
		f.problem(w, r, code, nil, true)
		return
	}
	if subtle.ConstantTimeCompare([]byte(claims.ID), []byte(jti)) != 1 {
		f.problem(w, r, apierrors.TokenInvalid, nil, true)
		return
	}
	if f.Hook != nil {
		f.Hook("verified")
	}
	connlimit.KeepForNode(r.Context()) // one stream for each transfer
	// The attempt's deadline or a cancel ends a stalled read. The transfer
	// route re-arms its read deadline before every read, so the abort keeps
	// setting the deadline to now until Receive has returned (L3).
	rc := http.NewResponseController(w)
	received := make(chan struct{})
	var aborting sync.Once
	abort := func() {
		aborting.Do(func() {
			go func() {
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for {
					_ = rc.SetReadDeadline(time.Now())
					select {
					case <-received:
						return
					case <-tick.C:
					}
				}
			}()
		})
	}
	err = f.Transfers.Receive(r.Context(), id, r.Body, abort)
	close(received)
	if err != nil {
		var se transfer.StreamError
		code := apierrors.Internal
		if errors.As(err, &se) {
			code = apierrors.Code(se.Code)
		}
		f.requestLogger(r).Warn("transfer stream refused", "transfer_id", id, "server_id", serverID, "error_code", string(code))
		f.problem(w, r, code, nil, true)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// registerPeer mounts every node-to-node endpoint of gen/datapath with its
// route class (D40); they carry no CORS preflight (no browser calls them).
func (f *Files) registerPeer(mux *http.ServeMux) {
	handlers := f.peerHandlers()
	for _, ep := range datapath.PeerEndpoints() {
		h, ok := handlers[ep.OperationID]
		if !ok {
			panic("api: no handler for " + ep.OperationID)
		}
		if ep.RouteClass != datapath.RouteTransfer {
			panic("api: peer endpoint " + ep.OperationID + " is not a transfer route")
		}
		mux.Handle(ep.Method+" "+ep.Path, httpserver.Transfer()(h))
	}
}
