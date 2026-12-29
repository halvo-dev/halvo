package link

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/sftp"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SPEC-0003 bounds of the NodeLink revocation catch-up and SFTP RPCs.
const (
	// HelloRevocationLimit bounds HelloResponse.revocations.
	HelloRevocationLimit = 10000
	// SnapshotPageLimit bounds one GetRevocationSnapshot page.
	SnapshotPageLimit = 10000
	// SnapshotMaxPages bounds the pages of one snapshot sequence.
	SnapshotMaxPages = 1000
	// LeaseBatch bounds one RenewSftpSessions call.
	LeaseBatch = 1000
)

// restored reports whether the panel was restored from an older dump since the
// last session (TASK-0713): it has fewer events of this node than it confirmed,
// a shorter revocation log than the node applied, or an older revision of the
// node settings than settings, which the node had before the Hello. The panel
// never lowers one of the three. The revocation log of the node then starts
// again, every server asks for its spec once, and the node settings of the panel
// count (TASK-0717).
// This comes before the events go back: if halvod ends in between, the next
// session finds the same and does it again.
func (c *Client) restored(ctx context.Context, hello *daemonv1.HelloResponse, settings uint64) (bool, error) {
	_, confirmed, err := c.Store.Cursor(ctx)
	if err != nil {
		return false, ackError(err)
	}
	head := hello.GetRevocationHead()
	revision := hello.GetNodeSettings().GetSettingsRevision()
	if hello.GetAckedEventSeq() >= confirmed && (c.Revocations == nil || !c.Revocations.Ahead(head)) && (revision == 0 || revision >= settings) {
		return false, nil
	}
	c.logger().Warn("the panel was restored from an older database; events and revocations go on from there, and the open file, SFTP and console sessions end",
		"acked_event_seq", hello.GetAckedEventSeq(), "confirmed_event_seq", confirmed, "revocation_head", head,
		"received_settings_revision", revision, "stored_settings_revision", settings)
	if err = c.Store.PanelRestored(ctx); err != nil {
		return false, connect.NewError(connect.CodeUnavailable, "server specs not marked").WithCause(err)
	}
	if c.Revocations != nil {
		if err = c.restartRevocations(ctx); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (c *Client) restartRevocations(ctx context.Context) error {
	if err := c.Revocations.Restart(ctx); err != nil {
		return connect.NewError(connect.CodeUnavailable, "revocation state not applied").WithCause(err)
	}
	return nil
}

// catchUp applies the revocations of a HelloResponse (D42, § 6.4): the
// entries cursor < seq ≤ head, ascending, and then head as the processed
// cursor; or, when the gap cannot be served or the panel was restored, a paged
// snapshot. Only then is the state fresh again. Malformed batches end the
// session (retried).
func (c *Client) catchUp(ctx context.Context, cursor uint64, hello *daemonv1.HelloResponse, restored bool) error {
	if restored || hello.GetSnapshotRequired() {
		return c.snapshot(ctx)
	}
	head := hello.GetRevocationHead()
	if len(hello.GetRevocations()) > HelloRevocationLimit {
		return connect.NewError(connect.CodeFailedPrecondition, "invalid revocation batch")
	}
	entries, err := revocation.Batch(hello.GetRevocations())
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, "invalid revocation batch")
	}
	for _, e := range entries {
		if e.Seq <= cursor || e.Seq > head {
			return connect.NewError(connect.CodeFailedPrecondition, "invalid revocation batch")
		}
	}
	if err = c.Revocations.Apply(ctx, entries, head, nil); err != nil {
		return connect.NewError(connect.CodeUnavailable, "revocation state not applied").WithCause(err)
	}
	c.logger().Info("revocations caught up", "entries", len(entries), "revocation_head", head)
	return nil
}

// snapshot pages through GetRevocationSnapshot and applies every page; the
// snapshot head becomes the processed cursor after the last page.
func (c *Client) snapshot(ctx context.Context) error {
	token := ""
	for page := 0; page < SnapshotMaxPages; page++ {
		callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		authCtx, err := c.authenticated(callCtx)
		if err != nil {
			cancel()
			return err
		}
		res, err := c.unary.GetRevocationSnapshot(authCtx, &daemonv1.GetRevocationSnapshotRequest{PageToken: token})
		cancel()
		if err != nil {
			return err
		}
		if res == nil || len(res.GetUsers())+len(res.GetServers()) > SnapshotPageLimit || len(res.GetNextPageToken()) > 4096 {
			return connect.NewError(connect.CodeFailedPrecondition, "invalid revocation snapshot")
		}
		entries, err := revocation.SnapshotPage(res)
		if err != nil {
			return connect.NewError(connect.CodeFailedPrecondition, "invalid revocation snapshot")
		}
		last := res.GetNextPageToken() == ""
		head := uint64(0)
		if last {
			head = res.GetHead()
		}
		if err = c.Revocations.Apply(ctx, entries, head, nil); err != nil {
			return connect.NewError(connect.CodeUnavailable, "revocation state not applied").WithCause(err)
		}
		if last {
			c.logger().Info("revocation snapshot applied", "pages", page+1, "revocation_head", head)
			return nil
		}
		token = res.GetNextPageToken()
	}
	return connect.NewError(connect.CodeFailedPrecondition, "revocation snapshot too long")
}

// Authenticator implements sftp.Authenticator over NodeLink AuthenticateSftp,
// AuthenticateSftpKey and RenewSftpSessions with fresh node assertions (S-04:
// only the server ID the client named is sent).
type Authenticator struct{ Client *Client }

var _ sftp.Authenticator = Authenticator{}

// Authenticate maps every refusal to ErrAuthFailed or ErrRateLimited. A
// password grant must not carry key fields; UNSPECIFIED is PASSWORD
// (SPEC-0003 grants).
func (a Authenticator) Authenticate(ctx context.Context, cr sftp.Credentials) (sftp.Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx, err := a.Client.authenticated(ctx)
	if err != nil {
		return sftp.Grant{}, sftp.ErrUnavailable
	}
	res, err := a.Client.unary.AuthenticateSftp(ctx, &daemonv1.AuthenticateSftpRequest{Username: cr.Username, ServerId: cr.ServerID, Password: cr.Password.Reveal(), ClientIp: clientIP(cr.ClientIP)})
	if err != nil {
		return sftp.Grant{}, sftpAuthError(err)
	}
	method := res.GetAuthMethod()
	if (method != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_UNSPECIFIED && method != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD) || res.GetSshKeyId() != "" || res.GetKeyFingerprint() != "" {
		a.Client.logger().Warn("panel returned a malformed SFTP grant", "server_id", cr.ServerID)
		return sftp.Grant{}, sftp.ErrAuthFailed
	}
	g, ok := a.grant(res, cr.ServerID)
	if !ok {
		return sftp.Grant{}, sftp.ErrAuthFailed
	}
	g.AuthMethod = sftp.AuthPassword
	return g, nil
}

// AuthenticateKey sends one verified public-key attempt (SPEC-0009 D22,
// D42). The grant must be PUBLIC_KEY with a valid sshk_ ID and the
// fingerprint of the key that was sent.
func (a Authenticator) AuthenticateKey(ctx context.Context, kc sftp.KeyCredentials) (sftp.Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ctx, err := a.Client.authenticated(ctx)
	if err != nil {
		return sftp.Grant{}, sftp.ErrUnavailable
	}
	res, err := a.Client.unary.AuthenticateSftpKey(ctx, &daemonv1.AuthenticateSftpKeyRequest{Username: kc.Username, ServerId: kc.ServerID, KeyType: kc.KeyType, KeyBlob: kc.KeyBlob, ClientIp: clientIP(kc.ClientIP)})
	if err != nil {
		return sftp.Grant{}, sftpAuthError(err)
	}
	gr := res.GetGrant()
	if gr.GetAuthMethod() != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY || !ids.Valid(ids.SSHKey, gr.GetSshKeyId()) || gr.GetKeyFingerprint() != kc.Fingerprint {
		a.Client.logger().Warn("panel returned a malformed SFTP grant", "server_id", kc.ServerID, "auth_method", "public_key")
		return sftp.Grant{}, sftp.ErrAuthFailed
	}
	g, ok := a.grant(gr, kc.ServerID)
	if !ok {
		return sftp.Grant{}, sftp.ErrAuthFailed
	}
	g.AuthMethod, g.SSHKeyID, g.KeyFingerprint = sftp.AuthPublicKey, gr.GetSshKeyId(), gr.GetKeyFingerprint()
	return g, nil
}

// grant checks the fields common to password and key grants.
func (a Authenticator) grant(res *daemonv1.AuthenticateSftpResponse, serverID string) (sftp.Grant, bool) {
	perms, ok := sftpPerms(res.GetPerms())
	if !ok || !ids.Valid(ids.User, res.GetUserId()) || res.GetAuthVersion() < 1 || res.GetGrantGeneration() < 1 || res.GetAuthenticatedAt().CheckValid() != nil || res.GetLeaseExpiresAt().CheckValid() != nil {
		a.Client.logger().Warn("panel returned a malformed SFTP grant", "server_id", serverID)
		return sftp.Grant{}, false
	}
	return sftp.Grant{UserID: res.GetUserId(), ServerID: serverID, Perms: perms, AuthenticatedAt: res.GetAuthenticatedAt().AsTime(), LeaseExpiresAt: res.GetLeaseExpiresAt().AsTime(), AuthVersion: res.GetAuthVersion(), GrantGeneration: res.GetGrantGeneration()}, true
}

func clientIP(ip netip.Addr) string {
	if ip.IsValid() {
		return ip.Unmap().String()
	}
	return ""
}

// sftpAuthError maps a NodeLink refusal of AuthenticateSftp(Key).
func sftpAuthError(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeUnauthenticated, connect.CodePermissionDenied, connect.CodeNotFound, connect.CodeInvalidArgument:
		return sftp.ErrAuthFailed
	case connect.CodeResourceExhausted:
		return sftp.ErrRateLimited
	default:
		return sftp.ErrUnavailable
	}
}

// leaseMethod is the NodeLink form of a session's method; a session without
// one (none exist) is sent as PASSWORD, the more restricted renewal rule.
func leaseMethod(m sftp.AuthMethod) daemonv1.SftpAuthMethod {
	if m == sftp.AuthPublicKey {
		return daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY
	}
	return daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD
}

// Renew renews up to LeaseBatch leases per call; the answer is matched by
// session ID and position.
func (a Authenticator) Renew(ctx context.Context, leases []sftp.Lease) ([]sftp.Renewal, error) {
	out := make([]sftp.Renewal, 0, len(leases))
	for start := 0; start < len(leases); start += LeaseBatch {
		batch := leases[start:min(len(leases), start+LeaseBatch)]
		req := &daemonv1.RenewSftpSessionsRequest{}
		for _, l := range batch {
			req.Leases = append(req.Leases, &daemonv1.SftpLease{SessionId: l.SessionID, UserId: l.UserID, ServerId: l.ServerID, AuthenticatedAt: timestamppb.New(l.AuthenticatedAt), AuthVersion: l.AuthVersion, GrantGeneration: l.GrantGeneration,
				AuthMethod: leaseMethod(l.AuthMethod), SshKeyId: l.SSHKeyID, KeyFingerprint: l.KeyFingerprint})
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		authCtx, err := a.Client.authenticated(callCtx)
		if err != nil {
			cancel()
			return nil, sftp.ErrUnavailable
		}
		res, err := a.Client.unary.RenewSftpSessions(authCtx, req)
		cancel()
		if err != nil || len(res.GetRenewals()) != len(batch) {
			return nil, sftp.ErrUnavailable
		}
		for i, r := range res.GetRenewals() {
			renewal := sftp.Renewal{SessionID: batch[i].SessionID}
			if r.GetSessionId() == batch[i].SessionID && r.GetValid() {
				perms, ok := sftpPerms(r.GetPerms())
				if ok && r.GetLeaseExpiresAt().CheckValid() == nil {
					renewal.Valid, renewal.Perms, renewal.LeaseExpiresAt = true, perms, r.GetLeaseExpiresAt().AsTime()
				}
			}
			out = append(out, renewal)
		}
	}
	return out, nil
}

// sftpPerms maps the grant perms; an unknown or repeated perm is refused.
func sftpPerms(perms []string) (sftp.Perms, bool) {
	var p sftp.Perms
	seen := map[string]bool{}
	for _, perm := range perms {
		if seen[perm] {
			return sftp.Perms{}, false
		}
		seen[perm] = true
		switch perm {
		case "files.read":
			p.Read = true
		case "files.read_content":
			p.ReadContent = true
		case "files.create":
			p.Create = true
		case "files.update":
			p.Update = true
		case "files.delete":
			p.Delete = true
		default:
			return sftp.Perms{}, false
		}
	}
	return p, true
}

// SftpAuthorizer adapts the revocation Authority to sftp.Authorizer.
type SftpAuthorizer struct{ Authority *revocation.Authority }

var _ sftp.Authorizer = SftpAuthorizer{}

func (z SftpAuthorizer) Register(s sftp.SessionInfo) func() {
	return z.Authority.Register(revocation.Session{UserID: s.UserID, ServerID: s.ServerID, AuthVersion: s.AuthVersion, GrantGeneration: s.GrantGeneration, Close: func(reason error) {
		if s.Close != nil {
			s.Close(sftpReason(reason))
		}
	}})
}

func (z SftpAuthorizer) Check(s sftp.SessionInfo) error {
	return sftpReason(z.Authority.Check(revocation.Session{UserID: s.UserID, ServerID: s.ServerID, AuthVersion: s.AuthVersion, GrantGeneration: s.GrantGeneration}))
}

func sftpReason(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, revocation.ErrRevoked):
		return sftp.ErrRevoked
	default:
		return sftp.ErrStale
	}
}

// SftpInfo builds HelloRequest.sftp from the bound listener address.
func SftpInfo(addr netip.AddrPort, fingerprint string) *daemonv1.SftpInfo {
	return &daemonv1.SftpInfo{Port: uint32(addr.Port()), HostKeyFingerprint: fingerprint}
}
