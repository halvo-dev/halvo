// Package linktokens makes single-use links to the data path of a node
// (SPEC-0016 D27): one file download, uploads into one directory or one backup
// download, for a client that can send no header and no form.
//
// The panel checks the caller's permission, stores only the hash of the token
// and brings the node the state with which it verifies the link; the node
// alone redeems it. A link is returned once the node has that state, so it
// works at once and never when the node did not take it.
package linktokens

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/linktokens/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const (
	// The limits count every link that was made and has not expired, whatever
	// became of it: a used, refused, revoked or given up link may still take a
	// place on its node. MaxPerMember is for one user on one server, so nobody
	// takes the places of the others there. MaxPerOwner is for the servers of
	// one owner on one node, so nobody takes the node from the other owners
	// (S-09). All are exact but MaxPerUser, which requests for several servers
	// at the same moment can pass.
	MaxPerServer = 1000
	MaxPerMember = 250
	MaxPerUser   = 2000
	MaxPerOwner  = tokens.LinksPerNode / 4
	// limitRetry is the Retry-After of a full limit.
	limitRetry = time.Minute

	// answerWait is how long a request waits for the node to take a link.
	answerWait = 5 * time.Second
	// prepareWait is how long it waits before that for a prepared backup
	// download, which opens the repository.
	prepareWait = 20 * time.Second
	// pollInterval is the time between two looks at an awaited state.
	pollInterval = 100 * time.Millisecond

	maxPathBytes      = 4096
	maxPathComponents = 64
	maxNameBytes      = 255
)

// Operation is what one link opens.
type Operation string

// The operations, as the table stores them.
const (
	FileDownload   Operation = "file_download"
	FileUpload     Operation = "file_upload"
	BackupDownload Operation = "backup_download"
)

// Target is the one thing a link is made for.
type Target struct {
	Operation Operation
	// Path is the file of a FileDownload or the directory of a FileUpload, "."
	// for the root of the server; relative and clean.
	Path string
	// BackupID is the backup of a BackupDownload.
	BackupID string
}

// Link is a new link. The URL holds the token and is shown once.
type Link struct {
	URL       secret.Secret
	ExpiresAt time.Time
}

// Inserter enqueues a River job inside the transaction (the outbox).
type Inserter interface {
	InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error
}

// CommandSender hands a command to the stream of a node in one enrollment;
// only the delivery job calls it, never inside a transaction.
type CommandSender interface {
	SendEpoch(ctx context.Context, nodeID string, epoch int64, cmd *daemonv1.Command) error
}

// Deps are the collaborators of the service.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Auth     *auth.Service
	Infra    *infra.Service
	Servers  *servers.Service
	Backups  *backups.Service
	Inserter Inserter
	Sender   CommandSender
}

// Service makes links.
type Service struct {
	Deps
	// Longest waits (tests).
	answer, prepare time.Duration
}

// New returns the service.
func New(d Deps) *Service {
	return &Service{Deps: d, answer: answerWait, prepare: prepareWait}
}

// errStale: the access of the user or of the server changed between the check
// and the link.
var errStale = problem.New(apierrors.Conflict, "The permissions changed while the link was made.")

// errUnsupported: the node does not know links.
var errUnsupported = problem.New(apierrors.FeatureUnavailable, "The node does not support links yet.")

// errNoAnswer: the node did not take the link in time.
var errNoAnswer = problem.New(apierrors.NodeOffline, "The node did not answer.")

// Mint makes a link to t on server for subj, the user of the request's session
// or account key. It refuses what the matching native request refuses, with the
// same error, and then a node that knows no links (feature_unavailable). It
// returns once the node has taken the link.
func (s *Service) Mint(ctx context.Context, subj authz.Subject, server string, t Target) (Link, error) {
	if err := t.validate(); err != nil {
		return Link{}, err
	}
	if t.Operation == BackupDownload {
		return s.mintBackup(ctx, subj, server, t)
	}
	link, err := s.mintFile(ctx, subj, server, t)
	if errors.Is(err, errStale) {
		// The second look decides with the new permissions.
		link, err = s.mintFile(ctx, subj, server, t)
	}
	return link, err
}

func (t Target) validate() error {
	valid := false
	switch t.Operation {
	case FileDownload:
		valid = t.BackupID == "" && validPath(t.Path)
	case FileUpload:
		valid = t.BackupID == "" && (t.Path == "." || validPath(t.Path))
	case BackupDownload:
		if t.Path == "" && !ids.Valid(ids.Backup, t.BackupID) {
			return problem.New(apierrors.NotFound, "The backup does not exist.")
		}
		valid = t.Path == ""
	}
	if !valid {
		return problem.Validation(problem.Field("/path", apierrors.ValidationFailed))
	}
	return nil
}

// validPath applies the rules of internal/daemon/fs for a path below the root
// of a server, which decides again and alone knows the file system.
func validPath(p string) bool {
	if len(p) > maxPathBytes || !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	parts := strings.Split(p, "/")
	if parts[0] == ".halvo-tmp" { // the recovery area of the node, never a tenant path
		return false
	}
	return len(parts) <= maxPathComponents && !slices.ContainsFunc(parts, func(name string) bool {
		return name == "" || name == "." || name == ".." || len(name) > maxNameBytes
	})
}

// grant is a checked permission: the versions it was checked with and what the
// node gets to know of it.
type grant struct {
	authVersion, grantGeneration int64
	replace                      bool
	downloadJTI                  string
	expiresAt                    time.Time
}

// mintFile checks as the native files token does, by asking for one and
// dropping it, and makes the link when nothing changed since.
func (s *Service) mintFile(ctx context.Context, subj authz.Subject, server string, t Target) (Link, error) {
	g := grant{expiresAt: s.Clock.Now().Add(tokens.LinkLifetime)}
	// Read before the check: a revocation in between makes the link stale.
	if err := s.Pool.QueryRow(ctx, `SELECT coalesce((SELECT auth_version FROM auth.users WHERE id = $1), 0), coalesce((SELECT grant_generation FROM servers.servers WHERE id = $2), 0)`,
		subj.UserID, server).Scan(&g.authVersion, &g.grantGeneration); err != nil {
		return Link{}, fmt.Errorf("linktokens: read versions: %w", err)
	}
	access, needed := servers.AccessRead, tokens.PermFilesReadContent
	if t.Operation == FileUpload {
		access, needed = servers.AccessWrite, tokens.PermFilesCreate
	}
	token, err := s.Servers.IssueFilesToken(ctx, subj, server, access)
	if err != nil {
		return Link{}, err
	}
	if !slices.Contains(token.Perms, needed) {
		return Link{}, servers.ErrForbidden
	}
	g.replace = t.Operation == FileUpload && slices.Contains(token.Perms, tokens.PermFilesUpdate)
	return s.issue(ctx, subj, server, t, g)
}

// mintBackup prepares a download of the backup as the native request does and
// makes a link to it.
func (s *Service) mintBackup(ctx context.Context, subj authz.Subject, server string, t Target) (_ Link, err error) {
	if err := s.Backups.CheckClient(ctx, subj, server, permissions.ServerBackupsDownload); err != nil {
		return Link{}, err
	}
	// Before the node opens the repository for nothing.
	var nodeID string
	if err := s.Pool.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id = $1`, server).Scan(&nodeID); err != nil {
		return Link{}, fmt.Errorf("linktokens: read node: %w", err)
	}
	if _, err := s.node(ctx, s.Pool, nodeID); err != nil {
		return Link{}, err
	}
	id, err := s.Backups.CreateLinkDownload(ctx, subj, server, t.BackupID)
	if err != nil {
		return Link{}, err
	}
	defer func() {
		if err != nil {
			// The prepared download has no other user.
			if cerr := s.Backups.CancelDownload(context.WithoutCancel(ctx), subj, server, t.BackupID, id); cerr != nil {
				s.Logger.Warn("linktokens: cancel prepared download", "download_id", id, "error", cerr)
			}
		}
	}()
	var g grant
	ready, err := s.poll(ctx, s.prepare, func(ctx context.Context) (bool, error) {
		d, err := s.Backups.LinkDownload(ctx, id)
		if err != nil || !d.Ready {
			return false, err
		}
		g = grant{authVersion: d.AuthVersion, grantGeneration: d.GrantGeneration, downloadJTI: d.TokenJTI, expiresAt: d.ExpiresAt}
		return true, nil
	})
	if err != nil {
		return Link{}, err
	}
	if !ready {
		return Link{}, errNoAnswer
	}
	if latest := s.Clock.Now().Add(tokens.LinkLifetime); g.expiresAt.After(latest) {
		g.expiresAt = latest
	}
	return s.issue(ctx, subj, server, t, g)
}

// node returns a node that can take a link now.
func (s *Service) node(ctx context.Context, q db.DBTX, id string) (infra.Node, error) {
	n, err := s.Infra.GetNode(ctx, q, id)
	switch {
	case err != nil:
		return infra.Node{}, err
	case !n.Online(s.Clock.Now()):
		return infra.Node{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	case !n.SupportsDeleteFiles(): // the minor that knows GrantLinkToken, too
		return infra.Node{}, errUnsupported
	}
	return n, nil
}

// issue stores the hash of a new token with its delivery, waits for the answer
// of the node and returns the link.
func (s *Service) issue(ctx context.Context, subj authz.Subject, server string, t Target, g grant) (Link, error) {
	token, hash, err := tokens.GenerateLink()
	if err != nil {
		return Link{}, err
	}
	id := ids.New(ids.Command)
	var node infra.Node
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		node, err = s.insertTx(ctx, tx, subj, server, store.InsertLinkTokenParams{
			CommandID: id, TokenSha256: hash[:], ServerID: server, UserID: subj.UserID, Operation: string(t.Operation), Path: t.Path, Replace: g.replace,
			BackupID: t.BackupID, DownloadJti: g.downloadJTI, AuthVersion: g.authVersion, GrantGeneration: g.grantGeneration, ExpiresAt: g.expiresAt,
		})
		return err
	})
	if err != nil {
		return Link{}, err
	}
	active, err := s.poll(ctx, s.answer, func(ctx context.Context) (bool, error) {
		row, err := store.New(s.Pool).LinkTokenState(ctx, id)
		switch {
		case db.IsNoRows(err):
			return false, errStale // expired and pruned
		case err != nil:
			return false, fmt.Errorf("linktokens: read state: %w", err)
		case row.State == "ended":
			return false, errStale // revoked before the node answered
		case row.State == "refused":
			return false, refusal(apierrors.Code(*row.ErrorCode))
		}
		return row.State == "active", nil
	})
	if err == nil && !active {
		err = errNoAnswer
	}
	if err != nil {
		// Nobody gets this token: end its delivery, whatever became of ctx. The
		// node may have it already, so the row stays and counts.
		if derr := store.New(s.Pool).EndLinkToken(context.WithoutCancel(ctx), id); derr != nil {
			s.Logger.Warn("linktokens: end link", "command_id", id, "error", derr)
		}
		return Link{}, err
	}
	return Link{URL: linkURL(node.PublicURL, server, t, token), ExpiresAt: g.expiresAt}, nil
}

// insertTx locks the node, the server and the user (lock order,
// internal/panel/doc.go), requires the versions of the check and queues the
// link for the node. The server row is locked exclusively and the share of its
// owner by an advisory lock, so these limits hold for concurrent requests
// (S-11).
func (s *Service) insertTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, server string, p store.InsertLinkTokenParams) (infra.Node, error) {
	var nodeID, locked, owner string
	if err := tx.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id = $1`, server).Scan(&nodeID); err != nil {
		return infra.Node{}, staleRow(err)
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id = $1 FOR SHARE`, nodeID).Scan(&nodeID); err != nil {
		return infra.Node{}, staleRow(err)
	}
	var generation int64
	if err := tx.QueryRow(ctx, `SELECT node_id, owner_id, grant_generation FROM servers.servers WHERE id = $1 FOR NO KEY UPDATE`, server).Scan(&locked, &owner, &generation); err != nil {
		return infra.Node{}, staleRow(err)
	}
	version, err := servers.LockIssuer(ctx, tx, s.Auth, subj.UserID)
	if err != nil {
		return infra.Node{}, err
	}
	if locked != nodeID || version != p.AuthVersion || generation != p.GrantGeneration {
		return infra.Node{}, errStale
	}
	if err := nodemaint.Check(ctx, tx, server); err != nil {
		return infra.Node{}, err
	}
	if err := transferstate.Conflict(ctx, tx, server); err != nil {
		return infra.Node{}, err
	}
	node, err := s.node(ctx, tx, nodeID)
	if err != nil {
		return infra.Node{}, err
	}
	// The last lock: its holder waits for nobody.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || ' ' || $2, 615))`, owner, nodeID); err != nil {
		return infra.Node{}, fmt.Errorf("linktokens: lock share: %w", err)
	}
	now, q := s.Clock.Now(), store.New(tx)
	n, err := q.CountLinkTokens(ctx, store.CountLinkTokensParams{ServerID: server, UserID: subj.UserID, OwnerID: owner, NodeID: nodeID, Now: now})
	if err != nil {
		return infra.Node{}, fmt.Errorf("linktokens: count: %w", err)
	}
	if n.Server >= MaxPerServer || n.OfMember >= MaxPerMember || n.OfUser >= MaxPerUser || n.OfOwner >= MaxPerOwner {
		return infra.Node{}, problem.RateLimited(limitRetry)
	}
	p.NodeID, p.OwnerID, p.Epoch, p.CreatedAt = nodeID, owner, node.Epoch, now
	if err := q.InsertLinkToken(ctx, p); err != nil {
		return infra.Node{}, fmt.Errorf("linktokens: insert: %w", err)
	}
	if err := s.Inserter.InsertTx(ctx, tx, DeliverArgs{CommandID: p.CommandID}, nil); err != nil {
		return infra.Node{}, fmt.Errorf("linktokens: enqueue delivery: %w", err)
	}
	return node, nil
}

// staleRow is errStale for a row that is gone since the check.
func staleRow(err error) error {
	if db.IsNoRows(err) {
		return errStale
	}
	return fmt.Errorf("linktokens: lock: %w", err)
}

// refusal is the error of the caller for the code with which the node refused
// a link.
func refusal(code apierrors.Code) error {
	switch code {
	case apierrors.RateLimited:
		return problem.RateLimited(limitRetry)
	case apierrors.NotFound:
		return problem.New(apierrors.ServerNotReady, "The server is not on its node.")
	}
	return problem.New(apierrors.OperationInterrupted, "The node refused the link.")
}

// poll asks done every pollInterval until it reports true or fails, for at most
// limit. The state is read from the database each time, so an answer that
// arrives around a restart is not missed.
func (s *Service) poll(ctx context.Context, limit time.Duration, done func(context.Context) (bool, error)) (bool, error) {
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		if ok, err := done(ctx); ok || err != nil {
			return ok, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timeout.C:
			return false, nil
		case <-tick.C:
		}
	}
}

func linkURL(base, server string, t Target, token secret.Secret) secret.Secret {
	path := "/files/download"
	switch t.Operation {
	case FileUpload:
		path = "/files/upload"
	case BackupDownload:
		path = "/backups/" + t.BackupID + "/download"
	}
	return secret.New(strings.TrimSuffix(base, "/") + "/api/links/servers/" + server + path + "?" + tokens.LinkQuery + "=" + token.Reveal())
}
