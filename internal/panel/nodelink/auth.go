package nodelink

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// PreAuthPerIP bounds concurrent unauthenticated NodeLink and EnrollLink
// requests per client IP (SPEC-0001 § Limits).
const PreAuthPerIP = 16

// linkError is a Connect error with the catalog code as ErrorDetail.
func linkError(code connect.Code, apiCode apierrors.Code, msg string) error {
	e := connect.NewError(code, msg)
	if d, err := connectproto.NewErrorDetail(&daemonv1.ErrorDetail{Code: string(apiCode)}); err == nil {
		e = e.WithDetail(d)
	}
	return e
}

func errNodeAuth() error {
	return linkError(connect.CodeUnauthenticated, apierrors.NodeAuthFailed, "node authentication failed")
}

// replayStore records assertion jti values with an atomic unique insert
// on (node_id, jti) (tokens.ReplayStore contract).
type replayStore struct{ pool db.DBTX }

// Record implements tokens.ReplayStore.
func (r replayStore) Record(ctx context.Context, nodeID, jti string, retainUntil time.Time) error {
	n, err := store.New(r.pool).RecordJTI(ctx, store.RecordJTIParams{NodeID: nodeID, Jti: jti, RetainUntil: retainUntil})
	if err != nil {
		return err
	}
	if n == 0 {
		return tokens.ErrReplay
	}
	return nil
}

// JTIPruneGrace: jti rows are kept until retain_until (exp + 30 s skew) and
// pruned only 30 s later, i.e. no earlier than exp + 60 s.
const JTIPruneGrace = 30 * time.Second

// preAuth limits concurrent unauthenticated requests per IP. The counts are
// in-flight request accounting of this process, like the connection
// registry, not domain state.
type preAuth struct {
	mu       sync.Mutex
	inflight map[string]int
	limit    int
}

func newPreAuth(limit int) *preAuth { return &preAuth{inflight: map[string]int{}, limit: limit} }

// acquire takes a slot for ip; release must be called on every path.
func (p *preAuth) acquire(ip string) (release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight[ip] >= p.limit {
		return nil, false
	}
	p.inflight[ip]++
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.inflight[ip]--; p.inflight[ip] <= 0 {
				delete(p.inflight, ip)
			}
		})
	}, true
}

// peerIP returns the client IP of a Connect call (IPv6 per /64, like the
// login lockout).
func peerIP(ctx context.Context) string {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(info.PeerAddr)
	if err != nil {
		host = info.PeerAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// Identity is what a verified node assertion proves: the node and the
// enrollment epoch of the key that signed it. Every NodeLink RPC and stream
// is bound to both (D19, D27); a request whose key was replaced while it
// ran is fenced even if its body claims the new epoch.
type Identity struct {
	NodeID string
	Epoch  int64
}

type identityKey struct{}

// identityFrom returns the identity the call's assertion proved.
func identityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok && id.NodeID != "" && id.Epoch > 0
}

// preAuthInterceptor bounds concurrent unauthenticated calls per IP for
// EnrollLink; the slot is held for the whole (short, unary) call.
func (h *Handler) preAuthInterceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		release, ok := h.preauth.acquire(peerIP(ctx))
		if !ok {
			return linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "too many concurrent requests")
		}
		defer release()
		return next(ctx, spec, stream)
	}
}

// authInterceptor verifies the node assertion of every NodeLink call before
// any message is read (the interceptor surrounds the call; the body is read
// only by the handler's Receive). The pre-auth slot is released as soon as
// the assertion is decided, on every path.
func (h *Handler) authInterceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		release, ok := h.preauth.acquire(peerIP(ctx))
		if !ok {
			return linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "too many concurrent unauthenticated requests")
		}
		id, err := h.verifyAssertion(ctx)
		release()
		if err != nil {
			if !errors.Is(err, tokens.ErrInvalid) {
				h.Logger.WarnContext(ctx, "node assertion check failed", "error", err.Error())
			}
			return errNodeAuth()
		}
		return next(context.WithValue(ctx, identityKey{}, id), spec, stream)
	}
}

func (h *Handler) verifyAssertion(ctx context.Context) (Identity, error) {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return Identity{}, tokens.ErrInvalid
	}
	values := info.RequestHeader().Values("Authorization")
	if len(values) != 1 {
		return Identity{}, tokens.ErrInvalid
	}
	raw, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok || len(raw) > tokens.MaxTokenBytes {
		return Identity{}, tokens.ErrInvalid
	}
	// One verifier per call, so the key lookup can hand back the epoch of
	// exactly the key that verified the signature.
	var keyEpoch int64
	lookup := func(ctx context.Context, nodeID string) (ed25519.PublicKey, error) {
		key, epoch, err := h.Infra.NodeKey(ctx, nodeID)
		keyEpoch = epoch
		return key, err
	}
	v, err := tokens.NewNodeAssertionVerifier(lookup, replayStore{pool: h.Pool}, h.Clock.Now)
	if err != nil {
		return Identity{}, err
	}
	claims, err := v.Verify(ctx, raw)
	if err != nil {
		return Identity{}, err
	}
	if keyEpoch < 1 {
		return Identity{}, tokens.ErrInvalid
	}
	return Identity{NodeID: claims.NodeID, Epoch: keyEpoch}, nil
}
