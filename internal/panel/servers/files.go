package servers

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Data-path credentials of SPEC-0003 (§ Behavior 2, 5.3, 5.8, D18, D25,
// D28, D43, D47, D49): files and console tokens and SFTP grants. Every
// credential is signed or granted inside one transaction that holds the
// server row and then the user row FOR SHARE (lock order, doc.go), re-reads
// the versions and re-evaluates the permissions there.

// Limits (SPEC-0003 § Limits, D49).
const (
	// ReadTokenLifetime is the lifetime of an access: read files token. The
	// download form posts a files.read token, and D49 requires a fresh one
	// with TTL 60 s per download; the contract has no separate download
	// request, so every read token gets this lifetime.
	ReadTokenLifetime = 60 * time.Second
	// SftpLease is the panel lease of an SFTP grant or renewal.
	SftpLease = 10 * time.Minute
	// SftpMaxAge is the lifetime of an SFTP session.
	SftpMaxAge = 24 * time.Hour
	// MaxSftpLeases bounds one RenewSftpSessions call.
	MaxSftpLeases = 1000
)

// Files token accesses (FilesTokenRequest.access).
const (
	AccessRead  = "read"
	AccessWrite = "write"
)

// fileWritePerms maps the server write permissions to the token perms of a
// files.write token (D25), in a fixed order.
var fileWritePerms = []struct {
	perm  permissions.Permission
	token string
}{
	{permissions.ServerFilesCreate, tokens.PermFilesCreate},
	{permissions.ServerFilesUpdate, tokens.PermFilesUpdate},
	{permissions.ServerFilesDelete, tokens.PermFilesDelete},
	{permissions.ServerFilesArchive, tokens.PermFilesArchive},
}

// ErrForbidden is the 403 of a missing permission.
var ErrForbidden = problem.New(apierrors.Forbidden, "You lack the permission for this action.")

// FilesToken is an issued files token.
type FilesToken struct {
	Token     secret.Secret
	ExpiresAt time.Time
	Access    string
	Perms     []string
	BaseURL   string
	// UploadLimitMiB is the node's limit for one uploaded file, 0 without one
	// or when the node does not apply the stored value (TASK-0578).
	UploadLimitMiB int32
	// EditorMaxBytes is the largest file the node returns to the editor
	// (TASK-0691); 0 for a node that does not know the setting and keeps 4 MiB.
	EditorMaxBytes int64
}

// filesPerms evaluates D18 and D25 for access on res: server.files.read is
// required, write additionally one write permission; the result is the
// token perms. A missing permission is ErrForbidden.
func (s *Service) filesPerms(c lockedCheck, subj authz.Subject, res authz.Resource, access string) ([]string, error) {
	if err := c.check(subj, permissions.ServerFilesRead, res); err != nil {
		return nil, denied(err)
	}
	readContent := false
	switch err := c.check(subj, permissions.ServerFilesReadContent, res); {
	case err == nil:
		readContent = true
	case !errors.Is(err, authz.ErrDenied):
		return nil, err
	}
	perms := []string{}
	if access == AccessWrite {
		for _, w := range fileWritePerms {
			switch err := c.check(subj, w.perm, res); {
			case err == nil:
				perms = append(perms, w.token)
			case !errors.Is(err, authz.ErrDenied):
				return nil, err
			}
		}
		if len(perms) == 0 {
			return nil, ErrForbidden
		}
	}
	if readContent {
		perms = append(perms, tokens.PermFilesReadContent)
	}
	return perms, nil
}

// lockedServer is the server row as an issuing transaction holds it.
type lockedServer struct {
	ID, NodeID, OwnerID, Provisioning string
	GrantGeneration                   int64
	Suspended, Deleting               bool // SPEC-0005 D15
	Restoring                         bool
	// SPEC-0011 D29: a non-terminal transfer (files 409, SFTP read-only,
	// console without commands).
	Transferring bool
	// Maintenance: the server's node is in maintenance mode (SPEC-0014
	// D70): no client credential is issued or renewed. Only the node row
	// holds it back, so it is stale after a later lock wait unless the
	// transaction holds that row (an SFTP grant does, Fence).
	Maintenance bool
}

// lockServerShare takes the server row FOR SHARE in tx.
func lockServerShare(ctx context.Context, tx pgx.Tx, serverID string) (lockedServer, error) {
	row, err := store.New(tx).LockServerForShare(ctx, serverID)
	if db.IsNoRows(err) {
		return lockedServer{}, errNotFound
	}
	if err != nil {
		return lockedServer{}, dbErr("lock server", err)
	}
	var restoring bool
	if err := tx.QueryRow(ctx, `SELECT restore_state IS NOT NULL FROM servers.servers WHERE id=$1`, serverID).Scan(&restoring); err != nil {
		return lockedServer{}, err
	}
	transferring, err := transferstate.Active(ctx, tx, serverID)
	if err != nil {
		return lockedServer{}, err
	}
	maintenance, err := nodemaint.ServerOn(ctx, tx, serverID)
	if err != nil {
		return lockedServer{}, err
	}
	return lockedServer{ID: row.ID, NodeID: row.NodeID, OwnerID: row.OwnerID, Provisioning: row.Provisioning, GrantGeneration: row.GrantGeneration,
		Suspended: row.SuspendedAt != nil, Deleting: row.DeletionState != nil, Restoring: restoring, Transferring: transferring, Maintenance: maintenance}, nil
}

// signLocked signs a data-path token in one transaction (D28, D43): the
// server row FOR SHARE, then the user row FOR SHARE with the session or API
// key re-validated (LockIssuer); build re-evaluates the request on the locked
// rows with c, the transaction's fresh grants without the request cache (a
// reduction that committed while the request waited for the lock is seen,
// S-01, S-03); av and gg come from the locked rows, so only what was checked
// under the lock is stamped. A stale or deleted session is ErrUnauthorized
// and nothing is signed.
func (s *Service) signLocked(ctx context.Context, subj authz.Subject, serverID string,
	build func(srv lockedServer, c lockedCheck) (tokens.DataPathRequest, error),
) (secret.Secret, tokens.DataPathClaims, error) {
	if _, ok := issuer(ctx, subj.UserID); !ok {
		return secret.Secret{}, tokens.DataPathClaims{}, auth.ErrUnauthorized
	}
	if s.Signer == nil {
		return secret.Secret{}, tokens.DataPathClaims{}, errors.New("servers: no signing key")
	}
	var tok secret.Secret
	var claims tokens.DataPathClaims
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// The server before the user, as an SFTP grant and an account
		// deletion (lock order, internal/panel/doc.go).
		srv, err := lockServerShare(ctx, tx, serverID)
		if err != nil {
			return err
		}
		av, err := LockIssuer(ctx, tx, s.Auth, subj.UserID)
		if err != nil {
			return err
		}
		// The server row does not hold back the maintenance mode, a column
		// of the node: it may have been switched on during the wait for the
		// user row (SPEC-0014 D70).
		if srv.Maintenance, err = nodemaint.ServerOn(ctx, tx, srv.ID); err != nil {
			return err
		}
		req, err := build(srv, s.lockedCheck(ctx, tx))
		if err != nil {
			return err
		}
		req.UserID, req.ServerID, req.NodeID = subj.UserID, srv.ID, srv.NodeID
		req.AuthVersion = uint64(av)                      //nolint:gosec // auth_version >= 1 (check constraint)
		req.GrantGeneration = uint64(srv.GrantGeneration) //nolint:gosec // grant_generation >= 1 (check constraint)
		s.Hooks.Run(ctx, hook.TokenLocked)
		tok, claims, err = s.Signer.Sign(req, s.Clock.Now())
		return err
	})
	if err != nil {
		return secret.Secret{}, tokens.DataPathClaims{}, err
	}
	return tok, claims, nil
}

// issuer returns the user of the request's credential when it is userID's:
// the session's user, or an account key's user (SPEC-0009 D18, AC-13: API
// key subjects reach every client handler; an application key never
// reaches the client API).
func issuer(ctx context.Context, userID string) (auth.User, bool) {
	if key, ok := auth.APIKeyFrom(ctx); ok {
		return key.User, key.User.ID == userID && key.Kind == auth.KeyAccount
	}
	sess, ok := auth.SessionFrom(ctx)
	return sess.User, ok && sess.User.ID == userID
}

// LockIssuer locks and re-validates the request's credential for a
// data-path credential of userID inside tx (SPEC-0003 D28, SPEC-0009 D40,
// D41): a session through auth.LockForIssue, an account key through
// auth.LockForIssueKey (the user and key rows FOR SHARE, the key still
// valid, the user compliant), so a concurrent key deletion either waits
// for the issuance, whose token then dies at the auth_version bump, or
// refuses it. It returns the auth_version to stamp; a credential of
// another user is ErrUnauthorized.
func LockIssuer(ctx context.Context, tx pgx.Tx, a *auth.Service, userID string) (int64, error) {
	if key, ok := auth.APIKeyFrom(ctx); ok {
		if key.User.ID != userID || key.Kind != auth.KeyAccount {
			return 0, auth.ErrUnauthorized
		}
		return a.LockForIssueKey(ctx, tx, key)
	}
	sess, ok := auth.SessionFrom(ctx)
	if !ok || sess.User.ID != userID {
		return 0, auth.ErrUnauthorized
	}
	return a.LockForIssue(ctx, tx, sess)
}

// visibleLocked repeats the visibility check on the locked row.
func (s *Service) visibleLocked(c lockedCheck, subj authz.Subject, srv lockedServer) (authz.Resource, error) {
	res := srv.resource()
	switch err := c.check(subj, permissions.ServerDetailsRead, res); {
	case errors.Is(err, authz.ErrDenied):
		return authz.Resource{}, errNotFound
	case err != nil:
		return authz.Resource{}, err
	}
	if srv.Suspended {
		return authz.Resource{}, errSuspended // SPEC-0005 D30, on the locked row
	}
	return res, nil
}

// IssueFilesToken signs a files token (§ Behavior 2): without
// server.details.read 404, without server.files.read 403, write without a
// write permission 403, node offline 409 node_offline, not provisioned 409
// server_not_ready; then the signing transaction.
func (s *Service) IssueFilesToken(ctx context.Context, subj authz.Subject, serverID, access string) (FilesToken, error) {
	if access != AccessRead && access != AccessWrite {
		return FilesToken{}, problem.Validation(problem.Field("/access", apierrors.ValidationFailed))
	}
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return FilesToken{}, err
	}
	if _, err := s.filesPerms(s.requestCheck(ctx), subj, srv.resource(), access); err != nil {
		return FilesToken{}, err
	}
	// SPEC-0014 D70: no files token while the node is in maintenance mode.
	if err := nodemaint.Check(ctx, s.Pool, srv.ID); err != nil {
		return FilesToken{}, err
	}
	// SPEC-0011 D29: createFilesToken is in the transfer conflict state.
	if err := transferstate.Conflict(ctx, s.Pool, srv.ID); err != nil {
		return FilesToken{}, err
	}
	if access == AccessWrite {
		if err := restoreConflict(ctx, s.Pool, srv.ID, false); err != nil {
			return FilesToken{}, err
		}
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return FilesToken{}, err
	}
	if !node.Online(s.Clock.Now()) {
		return FilesToken{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	}
	if srv.Provisioning != ProvisioningReady {
		return FilesToken{}, problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
	}
	var limit int32
	if access == AccessWrite {
		if limit, err = s.uploadLimit(ctx, node); err != nil {
			return FilesToken{}, err
		}
	}
	var editorMax int64
	if s.EditorMaxBytes != nil && node.SupportsEditorLimit() {
		if editorMax, err = s.EditorMaxBytes(ctx, nil); err != nil {
			return FilesToken{}, err
		}
	}
	s.Hooks.Run(ctx, hook.TokenChecked)
	var perms []string
	tok, claims, err := s.signLocked(ctx, subj, srv.ID, func(row lockedServer, c lockedCheck) (tokens.DataPathRequest, error) {
		res, err := s.visibleLocked(c, subj, row)
		if err != nil {
			return tokens.DataPathRequest{}, err
		}
		if row.Transferring {
			return tokens.DataPathRequest{}, transferstate.ErrTransferring
		}
		if row.Maintenance {
			return tokens.DataPathRequest{}, nodemaint.ErrMaintenance
		}
		if access == AccessWrite && row.Restoring {
			return tokens.DataPathRequest{}, problem.New(apierrors.ServerRestoring, "The server is restoring.")
		}
		if perms, err = s.filesPerms(c, subj, res, access); err != nil {
			return tokens.DataPathRequest{}, err
		}
		if row.Provisioning != ProvisioningReady {
			return tokens.DataPathRequest{}, problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
		}
		req := tokens.DataPathRequest{Scope: tokens.ScopeFilesWrite, Perms: perms}
		if access == AccessRead {
			req.Scope, req.Lifetime = tokens.ScopeFilesRead, ReadTokenLifetime
		}
		// SPEC-0014 D36, D66 (TASK-0136): the denylist bypass, decided on
		// the locked rows.
		if req.DenylistBypass, err = s.denylistBypass(ctx, c, subj, row.NodeID, node.Supported()); err != nil {
			return tokens.DataPathRequest{}, err
		}
		return req, nil
	})
	if err != nil {
		return FilesToken{}, err
	}
	return FilesToken{Token: tok, ExpiresAt: claims.ExpiresAt, Access: access, Perms: claims.Perms, BaseURL: FilesBaseURL(node.PublicURL, srv.ID),
		UploadLimitMiB: limit, EditorMaxBytes: editorMax}, nil
}

// uploadLimit is the upload limit the node applies in MiB, 0 for none. It only
// saves the browser an upload that the daemon would refuse. A node below v1.12
// does not know the setting, one that reports it as unsupported ignores it, and
// one that locks it has a value of its own.
func (s *Service) uploadLimit(ctx context.Context, node infra.Node) (int32, error) {
	if !node.SupportsUploadSFTP() {
		return 0, nil
	}
	if fields, _ := s.Infra.UnsupportedNodeSettings(node); slices.Contains(fields, nodesettings.UploadLimitField) {
		return 0, nil
	}
	rt, err := s.Infra.NodeRuntimeOf(ctx, s.Pool, node.ID)
	if err != nil || slices.Contains(rt.LockedFields, nodesettings.UploadLimitField) {
		return 0, err
	}
	stored, err := nodesettings.ReadUploadSFTP(ctx, s.Pool, node.ID)
	return stored.UploadLimitMiB, err
}

// FilesBaseURL is <public_url>/api/servers/{id}/fs.
func FilesBaseURL(publicURL, serverID string) string {
	return strings.TrimSuffix(publicURL, "/") + "/api/servers/" + serverID + "/fs"
}

// SftpDetails is what the SFTP panel shows (D37).
type SftpDetails struct {
	Enabled            bool
	Host               *string
	Port               *int32
	Username           string
	HostKeyFingerprint *string
}

// SftpDetails returns the SFTP connection details of a server for the
// caller (server.files.sftp; 404 before 403). enabled is false while the
// node reports no SFTP; the host is the node's SFTP alias, else the
// public_url host parsed with net/url (an IPv6 literal without brackets).
func (s *Service) SftpDetails(ctx context.Context, subj authz.Subject, serverID string) (SftpDetails, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return SftpDetails{}, err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerFilesSftp, srv.resource()); err != nil {
		return SftpDetails{}, denied(err)
	}
	u, ok := issuer(ctx, subj.UserID)
	if !ok {
		return SftpDetails{}, auth.ErrUnauthorized
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return SftpDetails{}, err
	}
	d := SftpDetails{Username: u.Username + "." + srv.ID}
	if node.SftpPort == nil || node.SftpHostKeyFingerprint == nil {
		return d, nil
	}
	host, ok := SftpHost(node.PublicURL)
	if alias := node.Profile.SftpAlias; alias != nil {
		host, ok = *alias, true
	}
	if !ok {
		s.Logger.WarnContext(ctx, "node public URL has no host; SFTP shown as disabled", "node_id", node.ID)
		return d, nil
	}
	d.Enabled, d.Host, d.Port, d.HostKeyFingerprint = true, &host, node.SftpPort, node.SftpHostKeyFingerprint
	return d, nil
}

// SftpHost is the host of a node public URL as net/url parses it: a DNS
// name, an IPv4 literal or an IPv6 literal without brackets (D37).
func SftpHost(publicURL string) (string, bool) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	return u.Hostname(), true
}

// Fence binds a NodeLink credential transaction to the asserted node and
// enrollment epoch; it runs first in the transaction and fails it when the
// node's key was replaced (nodelink).
type Fence func(ctx context.Context, tx pgx.Tx) error

// SftpGrantInput is one AuthenticateSftp request of a node.
type SftpGrantInput struct {
	Username string
	ServerID string
	Password secret.Secret
	ClientIP netip.Addr
}

// SftpKeyGrantInput is one AuthenticateSftpKey request of a node
// (SPEC-0009 D22, D42): the daemon verified the client's signature before
// it asked.
type SftpKeyGrantInput struct {
	Username string
	ServerID string
	KeyType  string
	KeyBlob  []byte
	ClientIP netip.Addr
}

// SftpGrant is a successful SFTP authentication. A key grant carries the
// matched key's ID and fingerprint (SPEC-0009 D42); both are empty for a
// password grant.
type SftpGrant struct {
	UserID          string
	Perms           []string
	AuthenticatedAt time.Time
	LeaseExpiresAt  time.Time
	AuthVersion     int64
	GrantGeneration int64
	PublicKey       bool
	SSHKeyID        string
	KeyFingerprint  string
}

// SFTP grant perms (AuthenticateSftpResponse.perms).
const (
	SftpPermRead = "files.read"
)

var sftpPerms = []struct {
	perm  permissions.Permission
	token string
}{
	{permissions.ServerFilesRead, SftpPermRead},
	{permissions.ServerFilesReadContent, tokens.PermFilesReadContent},
	{permissions.ServerFilesCreate, tokens.PermFilesCreate},
	{permissions.ServerFilesUpdate, tokens.PermFilesUpdate},
	{permissions.ServerFilesDelete, tokens.PermFilesDelete},
}

// sftpGrantPerms evaluates the grant of an SFTP session on res: visible
// (server.details.read) and server.files.sftp, else ok is false; perms are
// the held file permissions of the grant.
func (s *Service) sftpGrantPerms(ctx context.Context, subj authz.Subject, res authz.Resource) (perms []string, ok bool, err error) {
	for _, p := range []permissions.Permission{permissions.ServerDetailsRead, permissions.ServerFilesSftp} {
		switch err := s.Authz.Check(ctx, subj, p, res); {
		case errors.Is(err, authz.ErrDenied):
			return nil, false, nil
		case err != nil:
			return nil, false, err
		}
	}
	perms = []string{}
	for _, p := range sftpPerms {
		switch err := s.Authz.Check(ctx, subj, p.perm, res); {
		case err == nil:
			perms = append(perms, p.token)
		case !errors.Is(err, authz.ErrDenied):
			return nil, false, err
		}
	}
	return perms, true, nil
}

// AuthenticateSftp answers NodeLink.AuthenticateSftp for the calling node
// (§ Behavior 5.3): the password check of the auth module (shared lockout,
// dummy hash, auth_version snapshot, response floor), then in its grant
// transaction the server row FOR SHARE, the server on the calling node
// (S-04), visible, server.files.sftp held. Every refusal is
// auth.ErrInvalidCredentials.
//
// fence binds the grant to the asserted node and epoch: it runs first in the
// grant transaction and takes the node row FOR SHARE, so a re-enrollment
// cannot commit between it and the grant. The server row is locked in the
// grant's pre-user phase (auth.SftpInput.LockTarget), before the user row,
// as the account deletion and every subuser transaction take the server
// before the user (lock order: node, server, user; SPEC-0009 TASK-0151
// rv0151 F1); authorize then decides on the locked row.
//
// A node that is set to SSH keys only gets no grant for a password, also when it
// asks for one: an older daemon does not know the setting (TASK-0674). Like the
// refusal for maintenance, it does not count toward the lockout.
func (s *Service) AuthenticateSftp(ctx context.Context, nodeID string, fence Fence, in SftpGrantInput) (SftpGrant, error) {
	lockTarget, authorize, grant := s.sftpGrantSteps("AuthenticateSftp", nodeID, in.ServerID)
	unlessKeyOnly := func(ctx context.Context, tx pgx.Tx, u auth.SftpUser) error {
		if err := authorize(ctx, tx, u); err != nil {
			return err
		}
		node, err := nodesettings.ReadUploadSFTP(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if node.SFTPKeyOnly {
			s.Logger.InfoContext(ctx, "AuthenticateSftp refused: the node accepts SSH keys only", "node_id", nodeID, "server_id", in.ServerID)
			return auth.ErrGrantUnavailable
		}
		return nil
	}
	ai := auth.SftpInput{Username: in.Username, Password: in.Password, ClientIP: in.ClientIP, Fence: fence, LockTarget: lockTarget}
	if _, err := s.Auth.AuthenticateSftp(ctx, ai, unlessKeyOnly); err != nil {
		return SftpGrant{}, err
	}
	return *grant, nil
}

// AuthenticateSftpKey answers NodeLink.AuthenticateSftpKey for the calling
// node (SPEC-0009 D22, D42, T-A03): the key grant of the auth module (the
// lockout shared with passwords, the key matched by fingerprint among the
// user's own keys, the key row FOR SHARE, compliance; a second factor does
// not refuse a key login), with the same pre-user phase and authorization
// as AuthenticateSftp: the server row FOR SHARE before the user row, the
// server on the calling node (S-04), visible, server.files.sftp held. Every
// refusal is auth.ErrInvalidCredentials. The grant carries the key's ID and
// fingerprint, which the daemon sends with every renewal.
func (s *Service) AuthenticateSftpKey(ctx context.Context, nodeID string, fence Fence, in SftpKeyGrantInput) (SftpGrant, error) {
	lockTarget, authorize, grant := s.sftpGrantSteps("AuthenticateSftpKey", nodeID, in.ServerID)
	ki := auth.SftpKeyInput{Username: in.Username, KeyType: in.KeyType, KeyBlob: in.KeyBlob, ClientIP: in.ClientIP, Fence: fence, LockTarget: lockTarget}
	u, err := s.Auth.AuthenticateSftpKey(ctx, ki, authorize)
	if err != nil {
		return SftpGrant{}, err
	}
	g := *grant
	g.PublicKey, g.SSHKeyID, g.KeyFingerprint = true, u.SSHKeyID, u.KeyFingerprint
	return g, nil
}

// sftpGrantSteps returns the pre-user phase (the server row FOR SHARE, on
// the calling node) and the authorization of one SFTP grant (of the RPC
// rpc) for serverID; authorize fills *grant.
func (s *Service) sftpGrantSteps(rpc, nodeID, serverID string) (lockTarget func(context.Context, pgx.Tx) error, authorize auth.SftpAuthorize, grant *SftpGrant) {
	grant = &SftpGrant{}
	var srv lockedServer
	lockTarget = func(ctx context.Context, tx pgx.Tx) error {
		if !ids.Valid(ids.Server, serverID) {
			return auth.ErrInvalidCredentials
		}
		var err error
		srv, err = lockServerShare(ctx, tx, serverID)
		if errors.Is(err, errNotFound) {
			return auth.ErrInvalidCredentials
		}
		if err != nil {
			return err
		}
		if srv.NodeID != nodeID {
			s.Logger.WarnContext(ctx, rpc+" for a server of another node refused", "node_id", nodeID, "server_id", serverID)
			return auth.ErrInvalidCredentials
		}
		return nil
	}
	authorize = func(ctx context.Context, tx pgx.Tx, u auth.SftpUser) error {
		subj := authz.Subject{UserID: u.User.ID, RootAdmin: u.User.RootAdmin}
		perms, ok, err := s.sftpGrantPerms(ctx, subj, srv.resource())
		if err != nil {
			return err
		}
		if !ok {
			return auth.ErrInvalidCredentials
		}
		// SPEC-0014 D70, D73: no SFTP grant while the node is in maintenance
		// mode (every user, root included); the daemon sees a refused login,
		// which never counts toward the S-09 lockout.
		if srv.Maintenance {
			s.Logger.InfoContext(ctx, rpc+" refused: the node is in maintenance mode", "node_id", nodeID, "server_id", serverID)
			return auth.ErrGrantUnavailable
		}
		if srv.Restoring || srv.Transferring {
			perms = readOnlySFTP(perms) // SPEC-0011 D29: no SFTP writes while transferring
		}
		now := s.Clock.Now()
		*grant = SftpGrant{UserID: u.User.ID, Perms: perms, AuthenticatedAt: now, LeaseExpiresAt: now.Add(SftpLease),
			AuthVersion: u.AuthVersion, GrantGeneration: srv.GrantGeneration}
		return nil
	}
	return lockTarget, authorize, grant
}

// SftpLeaseInput is one live SFTP session to renew.
type SftpLeaseInput struct {
	SessionID       string
	UserID          string
	ServerID        string
	AuthenticatedAt time.Time
	AuthVersion     uint64
	GrantGeneration uint64
	// PublicKey marks a lease of a key grant (SPEC-0009 D42); SSHKeyID and
	// KeyFingerprint are the first grant's values. false is a password
	// lease (also SFTP_AUTH_METHOD_UNSPECIFIED).
	PublicKey      bool
	SSHKeyID       string
	KeyFingerprint string
}

// SftpRenewal is the answer for one lease.
type SftpRenewal struct {
	SessionID      string
	Valid          bool
	Perms          []string
	LeaseExpiresAt time.Time
}

// RenewSftp answers NodeLink.RenewSftpSessions for the calling node
// (§ Behavior 5.8), one renewal per lease in order, from one snapshot: a
// lease is invalid when its server is unknown or on another node (logged,
// S-04), the user is gone, auth_version or grant_generation changed (D47),
// the session is older than 24 h, the user no longer complies with the
// MFA policy (SPEC-0009 D40), or the user lost visibility or
// server.files.sftp. A password lease is also invalid when the user has a
// second factor (D33) or switched password SFTP off (SPEC-0009 D23); a key
// lease only while the key (ID and fingerprint) still belongs to the user
// (SPEC-0009 D42), and a second factor does not end it. A valid renewal
// carries the current perms and a lease of 10 min (never beyond the 24 h
// lifetime). While the node is in maintenance mode every lease is invalid
// (SPEC-0014 D70).
//
// fence runs first in the transaction (node row FOR SHARE, epoch check).
func (s *Service) RenewSftp(ctx context.Context, nodeID string, fence Fence, leases []SftpLeaseInput) ([]SftpRenewal, error) {
	userIDs := make([]string, 0, len(leases))
	serverIDs := make([]string, 0, len(leases))
	for _, l := range leases {
		userIDs = append(userIDs, l.UserID)
		serverIDs = append(serverIDs, l.ServerID)
	}
	var out []SftpRenewal
	err := db.InSnapshotTx(ctx, s.Pool, func(tx pgx.Tx) error {
		out = make([]SftpRenewal, 0, len(leases))
		if err := fence(ctx, tx); err != nil {
			return err
		}
		users, err := s.Auth.UserVersions(ctx, tx, userIDs)
		if err != nil {
			return err
		}
		rows, err := store.New(tx).ServerGrants(ctx, serverIDs)
		if err != nil {
			return dbErr("server grants", err)
		}
		srvs := make(map[string]store.ServerGrantsRow, len(rows))
		for _, r := range rows {
			srvs[r.ID] = r
		}
		// SPEC-0014 D70: while the calling node is in maintenance mode no
		// lease is renewed (every user, root included), so its sessions end.
		maintenance, err := nodemaint.NodeOn(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		c := renewCache{second: map[string]bool{}, password: map[string]bool{}, compliant: map[string]bool{}}
		for _, l := range leases {
			if maintenance {
				out = append(out, SftpRenewal{SessionID: l.SessionID, Perms: []string{}})
				continue
			}
			r, err := s.renewOne(ctx, tx, nodeID, l, users, srvs, c, now)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// renewCache memoizes the per-user answers of one renewal batch.
type renewCache struct {
	second, password, compliant map[string]bool
}

// cached returns m[userID], computing it once with fn.
func cached(m map[string]bool, userID string, fn func() (bool, error)) (bool, error) {
	if v, ok := m[userID]; ok {
		return v, nil
	}
	v, err := fn()
	if err != nil {
		return false, err
	}
	m[userID] = v
	return v, nil
}

func (s *Service) renewOne(ctx context.Context, tx pgx.Tx, nodeID string, l SftpLeaseInput, users map[string]auth.UserVersion,
	srvs map[string]store.ServerGrantsRow, c renewCache, now time.Time,
) (SftpRenewal, error) {
	invalid := SftpRenewal{SessionID: l.SessionID, Perms: []string{}}
	srv, ok := srvs[l.ServerID]
	if !ok {
		return invalid, nil
	}
	if srv.NodeID != nodeID {
		s.Logger.WarnContext(ctx, "RenewSftpSessions lease for a server of another node refused", "node_id", nodeID, "server_id", l.ServerID)
		return invalid, nil
	}
	u, ok := users[l.UserID]
	if !ok || uint64(u.AuthVersion) != l.AuthVersion || uint64(srv.GrantGeneration) != l.GrantGeneration { //nolint:gosec // versions >= 1
		return invalid, nil
	}
	expires := l.AuthenticatedAt.Add(SftpMaxAge)
	if !now.Before(expires) || l.AuthenticatedAt.After(now) {
		return invalid, nil
	}
	if ok, err := s.leaseCredential(ctx, tx, l, c); err != nil || !ok {
		return invalid, err
	}
	compliant, err := cached(c.compliant, l.UserID, func() (bool, error) {
		return s.Auth.Compliant(ctx, tx, auth.User{ID: u.UserID, RootAdmin: u.RootAdmin})
	})
	if err != nil || !compliant {
		return invalid, err
	}
	res := authz.ServerState(srv.ID, srv.OwnerID, srv.SuspendedAt != nil, srv.DeletionState != nil)
	perms, ok, err := s.sftpGrantPerms(ctx, authz.Subject{UserID: u.UserID, RootAdmin: u.RootAdmin}, res)
	if err != nil || !ok {
		return invalid, err
	}
	var restoring bool
	if err := tx.QueryRow(ctx, `SELECT restore_state IS NOT NULL FROM servers.servers WHERE id=$1`, srv.ID).Scan(&restoring); err != nil {
		return invalid, err
	}
	if restoring {
		perms = readOnlySFTP(perms)
	}
	return SftpRenewal{SessionID: l.SessionID, Valid: true, Perms: perms, LeaseExpiresAt: minTime(now.Add(SftpLease), expires)}, nil
}

// leaseCredential applies the credential rule of a lease (SPEC-0009 D42,
// D23, SPEC-0003 D33). A key lease renews only while the key still
// belongs to the user with the asserted ID and fingerprint (both are
// daemon-asserted, so a password lease cannot be relabeled as a key lease
// of an MFA user). A password lease renews only for a user without a
// second factor whose password SFTP is on.
func (s *Service) leaseCredential(ctx context.Context, tx pgx.Tx, l SftpLeaseInput, c renewCache) (bool, error) {
	if l.PublicKey {
		if !ids.Valid(ids.SSHKey, l.SSHKeyID) || l.KeyFingerprint == "" {
			return false, nil
		}
		exists, err := s.Auth.SSHKeys().Exists(ctx, tx, l.UserID, l.SSHKeyID)
		if err != nil || !exists {
			return false, err
		}
		key, found, err := s.Auth.SSHKeys().Lookup(ctx, tx, l.UserID, l.KeyFingerprint)
		return found && key.ID == l.SSHKeyID, err
	}
	second, err := cached(c.second, l.UserID, func() (bool, error) { return s.Auth.HasSecondFactor(ctx, tx, l.UserID) })
	if err != nil || second {
		return false, err
	}
	return cached(c.password, l.UserID, func() (bool, error) { return s.Auth.SftpPasswordLogin(ctx, tx, l.UserID) })
}

func readOnlySFTP(perms []string) []string {
	out := []string{}
	for _, p := range perms {
		if p == tokens.PermFilesReadContent || p == SftpPermRead {
			out = append(out, p)
		}
	}
	return out
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// BumpGrantGeneration locks the server row FOR UPDATE in tx and increments
// its grant_generation (authz.RevokeServer, D47). It returns the server's
// node and the new generation.
func (s *Service) BumpGrantGeneration(ctx context.Context, tx pgx.Tx, serverID string) (string, int64, error) {
	q := store.New(tx)
	if _, err := q.LockServer(ctx, serverID); err != nil {
		if db.IsNoRows(err) {
			return "", 0, errNotFound
		}
		return "", 0, dbErr("lock server", err)
	}
	row, err := q.BumpGrantGeneration(ctx, serverID)
	if err != nil {
		return "", 0, dbErr("bump grant generation", err)
	}
	return row.NodeID, row.GrantGeneration, nil
}

// SnapshotUsers implements authz.SnapshotSource: the auth_version of every
// user with access to a server of the node, one keyset page by user ID: the
// owners of the node's servers, the subusers with a membership on one of
// them (authz.Subusers.NodeUserIDs, SPEC-0005 D54; never a membership on
// another node's server) and every root admin.
func (s *Service) SnapshotUsers(ctx context.Context, dbtx db.DBTX, nodeID, after string, limit int) ([]authz.UserVersion, error) {
	owners, err := store.New(dbtx).NodeServerOwners(ctx, nodeID)
	if err != nil {
		return nil, dbErr("node server owners", err)
	}
	if s.Subusers != nil {
		// The first limit members after the cursor are enough: the page
		// holds at most limit users after it, so no member beyond them can
		// be on it.
		members, err := s.Subusers.NodeUserIDs(ctx, dbtx, nodeID, after, limit)
		if err != nil {
			return nil, err
		}
		owners = append(owners, members...)
	}
	rows, err := s.Auth.SnapshotUserVersions(ctx, dbtx, owners, after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]authz.UserVersion, 0, len(rows))
	for _, r := range rows {
		out = append(out, authz.UserVersion{UserID: r.UserID, AuthVersion: r.AuthVersion})
	}
	return out, nil
}

// SnapshotServers implements authz.SnapshotSource: the grant_generation of
// every server of the node, one keyset page.
func (s *Service) SnapshotServers(ctx context.Context, dbtx db.DBTX, nodeID, after string, limit int) ([]authz.ServerVersion, error) {
	rows, err := store.New(dbtx).NodeServerGenerations(ctx, store.NodeServerGenerationsParams{
		NodeID: nodeID, After: after, Max: int32(limit), //nolint:gosec // limit ≤ 10 001
	})
	if err != nil {
		return nil, dbErr("node server generations", err)
	}
	out := make([]authz.ServerVersion, 0, len(rows))
	for _, r := range rows {
		out = append(out, authz.ServerVersion{ServerID: r.ID, GrantGeneration: r.GrantGeneration})
	}
	return out, nil
}
