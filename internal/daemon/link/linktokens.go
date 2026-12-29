package link

import (
	"context"
	"log/slog"
	"math"
	"regexp"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const (
	actionLinkToken = "link-token"
	// linkTokenSlots is how many GrantLinkToken commands of one server may
	// wait. They have a queue of their own and count toward no other limit, so
	// links never hold back a power command, nor a link of another server.
	linkTokenSlots = 16
)

// downloadJTI is the token_jti of a PrepareBackupDownload.
var downloadJTI = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

// LinkTokenStore keeps the state of link tokens (internal/daemon/store).
type LinkTokenStore interface {
	AddLinkToken(ctx context.Context, t store.LinkToken, now time.Time) error
}

// LinkTokens answers GrantLinkToken (SPEC-0016 D27). The commands need no
// journal: a repeated one changes nothing.
type LinkTokens struct {
	Store  LinkTokenStore
	NodeID string
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
	// Logger names a clock that is wrong as the reason of a refusal; nil uses
	// slog.Default.
	Logger *slog.Logger
}

// WithLinkTokens returns next with GrantLinkToken answered by l.
func WithLinkTokens(next Backend, l *LinkTokens) Backend {
	return linkTokenBackend{Backend: next, links: l}
}

type linkTokenBackend struct {
	Backend
	links *LinkTokens
}

func (b linkTokenBackend) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	if _, ok := c.GetAction().(*daemonv1.Command_GrantLinkToken); ok {
		return b.links.submit(ctx, c)
	}
	return b.Backend.Submit(ctx, c)
}

// validateCommand is server.ValidateCommand plus GrantLinkToken, which the
// server manager does not know.
func validateCommand(c *daemonv1.Command) (id, action string, err error) {
	g, ok := c.GetAction().(*daemonv1.Command_GrantLinkToken)
	if !ok {
		id, action, _, err := server.ValidateCommand(c)
		return id, action, err
	}
	if !ids.Valid(ids.Command, c.GetCommandId()) || !ids.Valid(ids.Server, g.GrantLinkToken.GetServerId()) {
		return "", "", runtime.Failure("validation_failed")
	}
	return g.GrantLinkToken.GetServerId(), actionLinkToken, nil
}

func (l *LinkTokens) submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	at := now()
	if e := c.GetExpiresAt(); e.CheckValid() != nil || !at.Before(e.AsTime()) {
		l.clockLog(c, at).Warn("link refused: it arrived too late, or the clock of this node is ahead of the panel's; check the time synchronization of both")
		return nil, runtime.Failure("command_expired")
	}
	g := c.GetGrantLinkToken()
	if e := g.GetExpiresAt(); e.CheckValid() == nil && e.AsTime().After(latestLinkExpiry(at)) {
		l.clockLog(c, at).Warn("link refused: the clock of this node is behind the panel's; check the time synchronization of both")
	}
	if !validLinkToken(g, at) {
		return nil, runtime.Failure("validation_failed")
	}
	if g.GetNodeId() != l.NodeID {
		return nil, runtime.Failure("not_found")
	}
	err := l.Store.AddLinkToken(ctx, store.LinkToken{
		Hash: tokens.OpaqueHash(g.GetTokenSha256()), NodeID: g.GetNodeId(), ServerID: g.GetServerId(), UserID: g.GetUserId(),
		Operation: g.GetOperation(), Path: g.GetPath(), Replace: g.GetReplace(), BackupID: g.GetBackupId(), DownloadJTI: g.GetDownloadJti(),
		ExpiresAt: g.GetExpiresAt().AsTime(), AuthVersion: g.GetAuthVersion(), GrantGeneration: g.GetGrantGeneration(),
	}, at)
	if err != nil {
		return nil, err
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
		CommandId: c.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.New(at)}}}, nil
}

// latestLinkExpiry is the end of the longest link made now, with the clock
// difference that is allowed.
func latestLinkExpiry(now time.Time) time.Time {
	return now.Add(tokens.LinkLifetime + tokens.LinkClockSkew)
}

// clockLog tells the operator what to repair; the panel only learns that the
// node refused the link. The record has no hash and no path.
func (l *LinkTokens) clockLog(c *daemonv1.Command, now time.Time) *slog.Logger {
	log := l.Logger
	if log == nil {
		log = slog.Default()
	}
	grant := c.GetGrantLinkToken()
	return log.With("command_id", c.GetCommandId(), "server_id", grant.GetServerId(),
		"node_time", now.UTC(), "command_expires_at", c.GetExpiresAt().AsTime(), "link_expires_at", grant.GetExpiresAt().AsTime())
}

// validLinkToken checks the bounds of the contract. Fields of another operation
// are refused, not ignored.
func validLinkToken(g *daemonv1.GrantLinkToken, now time.Time) bool {
	expires := g.GetExpiresAt()
	if len(g.GetTokenSha256()) != len(tokens.OpaqueHash{}) || !ids.Valid(ids.Node, g.GetNodeId()) || !ids.Valid(ids.Server, g.GetServerId()) || !ids.Valid(ids.User, g.GetUserId()) ||
		g.GetAuthVersion() == 0 || g.GetGrantGeneration() == 0 || max(g.GetAuthVersion(), g.GetGrantGeneration()) > math.MaxInt64 ||
		expires.CheckValid() != nil || !now.Before(expires.AsTime()) || expires.AsTime().After(latestLinkExpiry(now)) {
		return false
	}
	backup := g.GetBackupId() != "" || g.GetDownloadJti() != ""
	switch g.GetOperation() {
	case daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD:
		return !backup && !g.GetReplace() && fs.ValidatePath(g.GetPath()) == nil
	case daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD:
		return !backup && (g.GetPath() == "." || fs.ValidatePath(g.GetPath()) == nil)
	case daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD:
		return g.GetPath() == "" && !g.GetReplace() && ids.Valid(ids.Backup, g.GetBackupId()) && downloadJTI.MatchString(g.GetDownloadJti())
	}
	return false
}
