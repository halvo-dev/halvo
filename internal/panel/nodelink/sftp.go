package nodelink

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The SPEC-0003 NodeLink RPCs (§ Behavior 5.3, 5.8, 6.4; § Contract delta
// NodeLink): AuthenticateSftp, RenewSftpSessions and GetRevocationSnapshot.
// Every one is bound to the asserted node and its current enrollment epoch
// and answers only about that node's servers (S-04).

// Limits (SPEC-0003 § Limits, § Contract delta).
const (
	// SftpAuthRate and SftpAuthBurst are the per-node AuthenticateSftp
	// budget (requests per second, burst).
	SftpAuthRate  = 20
	SftpAuthBurst = 50
	// MaxSftpUsernameBytes and MaxSftpPasswordBytes bound the request.
	MaxSftpUsernameBytes = 32
	MaxSftpPasswordBytes = 1024
	// MaxSftpKeyTypeBytes and MaxSftpKeyBlobBytes bound an
	// AuthenticateSftpKey request (SPEC-0009 § Contract delta, S-07).
	MaxSftpKeyTypeBytes = 64
	MaxSftpKeyBlobBytes = 16 << 10
	maxClientIPBytes    = 64
	maxSessionIDBytes   = 128
	// maxRevocationSeq bounds revocation_cursor (a PostgreSQL bigint).
	maxRevocationSeq = 1 << 62
)

var fingerprintPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// helloSftp validates Hello.sftp: unset is SFTP disabled (nil); set needs a
// port 1–65535 and a SHA256 fingerprint of an Ed25519 key.
func helloSftp(s *daemonv1.SftpInfo) (*infra.SftpInfo, error) {
	if s == nil {
		return nil, nil
	}
	if s.GetPort() < 1 || s.GetPort() > 65535 || !fingerprintPattern.MatchString(s.GetHostKeyFingerprint()) {
		return nil, errors.New("nodelink: invalid sftp info")
	}
	return &infra.SftpInfo{Port: int32(s.GetPort()), HostKeyFingerprint: s.GetHostKeyFingerprint()}, nil //nolint:gosec // ≤ 65535
}

// updateResult is res for the daemon updates. They store the code as it is, so a
// code that this panel does not know is replaced in a copy.
func updateResult(res *daemonv1.CommandResult) *daemonv1.CommandResult {
	if res.GetErrorCode() == "" || servers.KnownCode(res.GetErrorCode()) {
		return res
	}
	res = proto.CloneOf(res)
	res.ErrorCode = servers.NodeCode(res.GetErrorCode())
	return res
}

// updateStatus is updateResult for a command entry of Hello.
func updateStatus(st *daemonv1.CommandStatus) *daemonv1.CommandStatus {
	if res := updateResult(st.GetResult()); res != st.GetResult() {
		st = proto.CloneOf(st)
		st.Result = res
	}
	return st
}

// resultCode is the catalog code of a failed result, nil for success.
func resultCode(res *daemonv1.CommandResult) *string {
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		return nil
	}
	c := servers.NodeCode(res.GetErrorCode())
	return &c
}

// applyRevocationStatus applies a Hello command entry to a revocation
// command of the node; found is false for every other command.
func (h *Handler) applyRevocationStatus(ctx context.Context, tx pgx.Tx, nodeID string, st *daemonv1.CommandStatus) (bool, error) {
	if !st.GetOpen() {
		return h.Revocations.ApplyResult(ctx, tx, nodeID, st.GetCommandId(), resultCode(st.GetResult()))
	}
	var deadline *time.Time
	if d := st.GetExecutionDeadline(); d != nil {
		t := d.AsTime()
		deadline = &t
	}
	return h.Revocations.ApplyAccepted(ctx, tx, nodeID, st.GetCommandId(), deadline)
}

// epochFence binds a credential transaction to the asserted node and the
// epoch of the key that signed the assertion: it takes the node row FOR
// SHARE first (lock order, internal/panel/doc.go), so a re-enrollment waits
// for the transaction or the transaction sees the new epoch and fails
// (D19/D27 fencing, as GetServer and message processing).
func (h *Handler) epochFence(id Identity) servers.Fence {
	return func(ctx context.Context, tx pgx.Tx) error {
		live, err := h.Infra.LockLiveness(ctx, tx, id.NodeID)
		if err != nil {
			return err
		}
		if live.Epoch != id.Epoch {
			return errEpoch
		}
		return nil
	}
}

// fenced reports whether err is an epoch fence failure (or the node is gone).
func fenced(err error) bool {
	return errors.Is(err, errEpoch) || errors.Is(err, infra.ErrNodeNotFound) || errors.Is(err, infra.ErrEpochMismatch)
}

// linkIdentity returns the asserted identity of the call.
func linkIdentity(ctx context.Context) (Identity, error) {
	id, ok := identityFrom(ctx)
	if !ok {
		return Identity{}, errNodeAuth()
	}
	return id, nil
}

func errInvalidCredentials() error {
	return linkError(connect.CodeUnauthenticated, apierrors.InvalidCredentials, "invalid credentials")
}

func errRateLimited() error {
	return linkError(connect.CodeResourceExhausted, apierrors.RateLimited, "rate limited")
}

// AuthenticateSftp implements NodeLink.AuthenticateSftp (§ Behavior 5.3):
// the per-node budget, then the password check with the shared lockout and
// the grant for a server of the calling node. Every refusal is
// unauthenticated + invalid_credentials (or resource_exhausted +
// rate_limited) and answers after the response floor since the call began
// (refuseCredentials), also when the request is refused before the auth service;
// the password is a secret.Secret from here on and never logged (S-13).
func (h *Handler) AuthenticateSftp(ctx context.Context, req *daemonv1.AuthenticateSftpRequest) (*daemonv1.AuthenticateSftpResponse, error) {
	start := h.Servers.Auth.Now()
	id, err := h.sftpPreflight(ctx)
	if err != nil {
		return nil, err
	}
	password := secret.New(req.GetPassword())
	if len(req.GetUsername()) > MaxSftpUsernameBytes || password.Len() > MaxSftpPasswordBytes ||
		len(req.GetServerId()) > 64 || len(req.GetClientIp()) > maxClientIPBytes {
		return nil, invalidArgument("field too long")
	}
	ip, perr := netip.ParseAddr(req.GetClientIp())
	if perr != nil {
		return nil, invalidArgument("client_ip must be an IP address")
	}
	if auth.ValidateUsername(req.GetUsername()) != nil || !ids.Valid(ids.Server, req.GetServerId()) || !utf8.ValidString(password.Reveal()) {
		// The daemon filters these before calling; a node that does not is
		// answered like a wrong password, without a lookup.
		return nil, h.refuseCredentials(ctx, start)
	}
	g, err := h.Servers.AuthenticateSftp(ctx, id.NodeID, h.epochFence(id), servers.SftpGrantInput{
		Username: req.GetUsername(), ServerID: req.GetServerId(), Password: password, ClientIP: ip.Unmap().WithZone(""),
	})
	if err != nil {
		return nil, h.sftpGrantError(ctx, id, start, "AuthenticateSftp", err)
	}
	return sftpGrantResponse(g), nil
}

// AuthenticateSftpKey implements NodeLink.AuthenticateSftpKey (SPEC-0009
// D22, D42, T-A03): the daemon asks only after it verified the client's
// signature (VerifiedPublicKeyCallback, D67). The same per-node budget and
// node binding as AuthenticateSftp (S-04), the request bounds (a request
// outside them fails like a wrong key, without a lookup), then the key
// grant with the lockout shared with passwords (S-09). Every refusal is
// unauthenticated + invalid_credentials (or resource_exhausted +
// rate_limited) after the response floor since the call began; the grant
// carries auth_method PUBLIC_KEY, the key's sshk_ ID and fingerprint.
func (h *Handler) AuthenticateSftpKey(ctx context.Context, req *daemonv1.AuthenticateSftpKeyRequest) (*daemonv1.AuthenticateSftpKeyResponse, error) {
	start := h.Servers.Auth.Now()
	id, err := h.sftpPreflight(ctx)
	if err != nil {
		return nil, err
	}
	if len(req.GetClientIp()) > maxClientIPBytes {
		return nil, invalidArgument("field too long")
	}
	ip, perr := netip.ParseAddr(req.GetClientIp())
	if perr != nil {
		return nil, invalidArgument("client_ip must be an IP address")
	}
	if len(req.GetUsername()) > MaxSftpUsernameBytes || len(req.GetKeyType()) > MaxSftpKeyTypeBytes || len(req.GetKeyBlob()) > MaxSftpKeyBlobBytes ||
		len(req.GetKeyBlob()) == 0 || auth.ValidateUsername(req.GetUsername()) != nil || !ids.Valid(ids.Server, req.GetServerId()) {
		return nil, h.refuseCredentials(ctx, start)
	}
	g, err := h.Servers.AuthenticateSftpKey(ctx, id.NodeID, h.epochFence(id), servers.SftpKeyGrantInput{
		Username: req.GetUsername(), ServerID: req.GetServerId(), KeyType: req.GetKeyType(), KeyBlob: req.GetKeyBlob(), ClientIP: ip.Unmap().WithZone(""),
	})
	if err != nil {
		return nil, h.sftpGrantError(ctx, id, start, "AuthenticateSftpKey", err)
	}
	return &daemonv1.AuthenticateSftpKeyResponse{Grant: sftpGrantResponse(g)}, nil
}

// sftpPreflight binds an SFTP credential call to the asserted node and
// takes one unit of the per-node budget. A cheap unlocked preflight keeps a
// replaced key from costing a credential check or touching the lockout
// counters; the binding itself is the transactional fence of the grant.
func (h *Handler) sftpPreflight(ctx context.Context) (Identity, error) {
	id, err := linkIdentity(ctx)
	if err != nil {
		return Identity{}, err
	}
	if node, err := h.Infra.GetNode(ctx, nil, id.NodeID); err != nil || node.Epoch != id.Epoch {
		return Identity{}, errNodeAuth()
	}
	// The per-node budget is a token bucket in PostgreSQL (ADR-0026).
	switch ok, err := h.sftpBudget.Take(ctx, id.NodeID); {
	case err != nil:
		return Identity{}, h.internal(ctx, "sftp budget", err)
	case !ok:
		return Identity{}, errRateLimited()
	}
	return id, nil
}

// sftpGrantError maps a failed grant to its NodeLink error.
func (h *Handler) sftpGrantError(ctx context.Context, id Identity, start time.Time, what string, err error) error {
	switch {
	case fenced(err):
		h.Logger.WarnContext(ctx, what+" of a replaced node key fenced", "node_id", id.NodeID)
		return errNodeAuth()
	case errors.Is(err, auth.ErrInvalidCredentials):
		return h.refuseCredentials(ctx, start)
	case problem.CodeOf(err) == apierrors.RateLimited:
		return errRateLimited()
	default:
		return h.internal(ctx, what, err)
	}
}

// refuseCredentials answers invalid_credentials after the response floor
// since start (the transport-level floor of TASK-0151 rv0151 F2): a request
// refused before the auth service costs what a refused lookup costs. The
// wait's own error (a canceled call) does not change the answer.
func (h *Handler) refuseCredentials(ctx context.Context, start time.Time) error {
	_ = h.Servers.Auth.WaitFloor(ctx, start)
	return errInvalidCredentials()
}

// sftpGrantResponse is the wire form of a grant; auth_method is
// PUBLIC_KEY for a key grant, else PASSWORD (SPEC-0009 D42).
func sftpGrantResponse(g servers.SftpGrant) *daemonv1.AuthenticateSftpResponse {
	method := daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD
	if g.PublicKey {
		method = daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY
	}
	return &daemonv1.AuthenticateSftpResponse{
		UserId: g.UserID, Perms: g.Perms,
		AuthenticatedAt: timestamppb.New(g.AuthenticatedAt), LeaseExpiresAt: timestamppb.New(g.LeaseExpiresAt),
		AuthVersion: uint64(g.AuthVersion), GrantGeneration: uint64(g.GrantGeneration), //nolint:gosec // versions >= 1
		AuthMethod: method, SshKeyId: g.SSHKeyID, KeyFingerprint: g.KeyFingerprint,
	}
}

// RenewSftpSessions implements NodeLink.RenewSftpSessions (§ Behavior 5.8):
// 1–1 000 leases, one renewal per lease in request order.
func (h *Handler) RenewSftpSessions(ctx context.Context, req *daemonv1.RenewSftpSessionsRequest) (*daemonv1.RenewSftpSessionsResponse, error) {
	id, err := linkIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.takeUnaryBudget(ctx, id, "RenewSftpSessions"); err != nil {
		return nil, err
	}
	leases := req.GetLeases()
	if len(leases) < 1 || len(leases) > servers.MaxSftpLeases {
		return nil, invalidArgument("1 to 1000 leases")
	}
	in := make([]servers.SftpLeaseInput, 0, len(leases))
	for _, l := range leases {
		if len(l.GetSessionId()) > maxSessionIDBytes {
			return nil, invalidArgument("session_id too long")
		}
		li := servers.SftpLeaseInput{SessionID: l.GetSessionId(), AuthVersion: l.GetAuthVersion(), GrantGeneration: l.GetGrantGeneration()}
		// SPEC-0009 D42: the first grant's method and key travel with every
		// renewal; UNSPECIFIED (and any unknown value) is a password lease.
		if l.GetAuthMethod() == daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY {
			li.PublicKey, li.SSHKeyID = true, l.GetSshKeyId()
			// Any other text names no key. A NUL byte in it would fail the
			// renewal of every lease.
			if fingerprintPattern.MatchString(l.GetKeyFingerprint()) {
				li.KeyFingerprint = l.GetKeyFingerprint()
			}
		}
		// A malformed lease is never valid: its IDs match nothing and a
		// missing or invalid authenticated_at is older than 24 h.
		if ids.Valid(ids.User, l.GetUserId()) && ids.Valid(ids.Server, l.GetServerId()) {
			li.UserID, li.ServerID = l.GetUserId(), l.GetServerId()
		}
		if ts := l.GetAuthenticatedAt(); ts != nil && ts.IsValid() {
			li.AuthenticatedAt = ts.AsTime()
		}
		in = append(in, li)
	}
	renewals, err := h.Servers.RenewSftp(ctx, id.NodeID, h.epochFence(id), in)
	switch {
	case fenced(err):
		return nil, errNodeAuth()
	case err != nil:
		return nil, h.internal(ctx, "renew sftp", err)
	}
	out := &daemonv1.RenewSftpSessionsResponse{Renewals: make([]*daemonv1.SftpLeaseRenewal, 0, len(renewals))}
	for _, r := range renewals {
		x := &daemonv1.SftpLeaseRenewal{SessionId: r.SessionID, Valid: r.Valid, Perms: r.Perms}
		if r.Valid {
			x.LeaseExpiresAt = timestamppb.New(r.LeaseExpiresAt)
		}
		out.Renewals = append(out.Renewals, x)
	}
	return out, nil
}

// GetRevocationSnapshot implements NodeLink.GetRevocationSnapshot
// (§ Behavior 6.4) for the calling node only; a page token of another node
// is invalid_argument.
func (h *Handler) GetRevocationSnapshot(ctx context.Context, req *daemonv1.GetRevocationSnapshotRequest) (*daemonv1.GetRevocationSnapshotResponse, error) {
	id, err := linkIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.takeUnaryBudget(ctx, id, "GetRevocationSnapshot"); err != nil {
		return nil, err
	}
	res, err := h.Revocations.Snapshot(ctx, id.NodeID, req.GetPageToken(), h.epochFence(id))
	switch {
	case fenced(err):
		return nil, errNodeAuth()
	case errors.Is(err, authz.ErrSnapshotToken):
		h.Logger.WarnContext(ctx, "GetRevocationSnapshot with an invalid or foreign page token", "node_id", id.NodeID)
		return nil, invalidArgument("invalid page_token")
	case err != nil:
		return nil, h.internal(ctx, "revocation snapshot", err)
	}
	return res, nil
}
