// Package backups owns backup targets, repositories and durable management jobs.
package backups

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Inserter is River's transactional outbox, bound by the composition root.
type Inserter interface {
	InsertTx(context.Context, pgx.Tx, river.JobArgs, *river.InsertOpts) error
}

// Deps are the service's explicit dependencies. Network effects are injected
// separately and are never performed while a database transaction is open.
type Deps struct {
	Auth   *auth.Service
	Signer interface {
		Sign(tokens.DataPathRequest, time.Time) (secret.Secret, tokens.DataPathClaims, error)
	}
	TxGrants         func(db.DBTX) authz.GrantSource
	ThrottleLimit    int
	ThrottlePeriod   time.Duration
	QueueStopTx      func(context.Context, pgx.Tx, string) error
	Pool             *pgxpool.Pool
	Clock            clock.Clock
	Authz            *authz.Authorizer
	Logger           *slog.Logger
	Master           secret.Secret
	Inserter         Inserter
	Gateway          Gateway
	Runner           Runner
	Recovery         RecoveryCrypto
	Backend          Backend
	AfterEffect      func(string) error
	Sender           CommandSender
	ValidateEndpoint func(context.Context, string, bool) ([]string, error)
	// DiskRootBases are the directories a gateway_disk root must lie below
	// (SPEC-0012 D57); nil is gatewayctl.DiskRootBases (the packaged
	// ReadWritePaths= of halvo.service). Tests and the E2E fixture set
	// their own.
	DiskRootBases []string
	// Recorder records the module's activity events in the change's
	// transaction (SPEC-0008 D6, D57); nil records nothing.
	Recorder genactivity.Recorder
	// ThrottleSettings reads the backup throttle from the settings store
	// (backups.throttle_limit, backups.throttle_period; SPEC-0010 D18,
	// TASK-0092) in the caller's transaction; the bootstrap flags became
	// environment locks of those keys. nil uses ThrottleLimit and
	// ThrottlePeriod.
	ThrottleSettings func(ctx context.Context, q db.DBTX) (limit int, period time.Duration, err error)
}

// Service holds dependencies, never restart-sensitive domain state.
type Service struct {
	Deps
	runtime RuntimeOptions
}

// NewService constructs the infrastructure service. A missing master key does
// not affect reads; attempts to store secret material fail closed in keys.Seal.
func NewService(d Deps) (*Service, error) {
	if d.Pool == nil || d.Authz == nil || d.Inserter == nil {
		return nil, errors.New("backups: pool, authorizer and outbox required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.ThrottleLimit <= 0 {
		d.ThrottleLimit = 2
	}
	if d.ThrottlePeriod <= 0 {
		d.ThrottlePeriod = 10 * time.Minute
	}
	return &Service{Deps: d}, nil
}

// throttleConfig returns the backup throttle in force: the settings store's
// when wired, else the configured fields.
func (s *Service) throttleConfig(ctx context.Context, q db.DBTX) (int, time.Duration, error) {
	if s.ThrottleSettings == nil {
		return s.ThrottleLimit, s.ThrottlePeriod, nil
	}
	limit, period, err := s.ThrottleSettings(ctx, q)
	if err != nil {
		return 0, 0, fmt.Errorf("backups: throttle settings: %w", err)
	}
	return limit, period, nil
}

// Throttle returns how many backups a user of the server may start within which
// period (TASK-0531). It needs server.backups.create.
func (s *Service) Throttle(ctx context.Context, sub authz.Subject, server string) (limit int, period time.Duration, err error) {
	v, err := loadServer(ctx, s.Pool, server, false)
	if err != nil {
		return 0, 0, err
	}
	if err := s.clientCheck(ctx, s.Pool, sub, v, permissions.ServerBackupsCreate); err != nil {
		return 0, 0, err
	}
	return s.throttleConfig(ctx, s.Pool)
}

// ConfigureThrottle pins the backup throttle to these values instead of the
// settings store (the e2e schedule panel's bootstrap flags; serve reads
// the store, SPEC-0010 D18). A zero window disables the backup throttle;
// restore limits stay fixed.
func (s *Service) ConfigureThrottle(limit int, period time.Duration) error {
	if limit < 1 || period < 0 {
		return errors.New("backups: invalid throttle configuration")
	}
	s.ThrottleSettings = nil
	s.ThrottleLimit, s.ThrottlePeriod = limit, period
	return nil
}

// check decides an admin permission before its resource is known
// (SPEC-0010 D4, D27; TASK-0092): a node-scoped key held on at least one
// node, a node-independent key (backup targets) unrestricted. Every
// node-bound caller then decides its backup's, server's or node's own node
// (checkBackup, checkServer, checkNode) or filters its list in SQL.
func (s *Service) check(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return scopeErr(nodescope.Held(ctx, s.Authz, subj, p))
}

// checkUnrestricted decides p on every node (the instance-wide backup
// views: recovery status and suspicious-snapshot evidence).
func (s *Service) checkUnrestricted(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return scopeErr(nodescope.Independent(ctx, s.Authz, subj, p))
}

// checkNode decides p on the node nodeID (404 for another node).
func (s *Service) checkNode(ctx context.Context, subj authz.Subject, p permissions.Permission, nodeID string) error {
	return scopeErr(nodescope.CheckNode(ctx, s.Authz, subj, p, nodeID))
}

// checkBackup decides p on the node of the backup's repository.
func (s *Service) checkBackup(ctx context.Context, subj authz.Subject, p permissions.Permission, backupID string) error {
	return scopeErr(nodescope.Check(ctx, s.Authz, subj, p, func(ctx context.Context) (string, error) {
		var node string
		err := s.Pool.QueryRow(ctx, `SELECT r.node_id FROM backups.backups b JOIN backups.repositories r ON r.id=b.repository_id WHERE b.id=$1`, backupID).Scan(&node)
		if db.IsNoRows(err) {
			return "", missing()
		}
		return node, err
	}))
}

// checkServer decides p on the server's node.
func (s *Service) checkServer(ctx context.Context, subj authz.Subject, p permissions.Permission, serverID string) error {
	return scopeErr(nodescope.Check(ctx, s.Authz, subj, p, func(ctx context.Context) (string, error) {
		var node string
		err := s.Pool.QueryRow(ctx, `SELECT node_id FROM servers.servers WHERE id=$1`, serverID).Scan(&node)
		if db.IsNoRows(err) {
			return "", missing()
		}
		return node, err
	}))
}

func scopeErr(err error) error {
	switch {
	case errors.Is(err, nodescope.ErrOtherNode):
		return missing()
	case errors.Is(err, nodescope.ErrDenied):
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return err
}

func missing() error { return problem.New(apierrors.NotFound, "The resource does not exist.") }
func busy() error    { return problem.New(apierrors.BackupRepositoryBusy, "The repository is busy.") }
func unavailable() error {
	return problem.New(apierrors.BackupTargetUnavailable, "The backup target is unavailable.")
}
func validation(path string) error {
	return problem.Validation(problem.Field(path, apierrors.ValidationFailed))
}

func password() (secret.Secret, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return secret.Secret{}, err
	}
	return secret.New(base64.RawURLEncoding.EncodeToString(b)), nil
}

func (s *Service) seal(identity string, value secret.Secret) ([]byte, error) {
	return keys.Seal(s.Master, identity, value)
}
func (s *Service) open(identity string, value []byte) (secret.Secret, error) {
	return keys.Open(s.Master, identity, value)
}

// JobArgs contains identifiers only, and for opScanOpenAttempt what a listing
// said about a snapshot. Secrets are loaded and decrypted inside the
// worker and never serialized into River's args, metadata, or errors.
type JobArgs struct {
	Operation    string `json:"operation" river:"unique"`
	TargetID     string `json:"target_id,omitempty" river:"unique"`
	RepositoryID string `json:"repository_id,omitempty" river:"unique"`
	SuspiciousID int64  `json:"suspicious_id,omitempty" river:"unique"`
	CommandID    string `json:"command_id,omitempty" river:"unique"`
	RunID        string `json:"run_id,omitempty"`
	// BackupIDs is the closed set of a forget_transferred job (CommandID is
	// its transfer).
	BackupIDs []string `json:"backup_ids,omitempty"`
	// SnapshotTime and SnapshotTags belong to the snapshot of an
	// opScanOpenAttempt job (CommandID is its ID).
	SnapshotTime time.Time `json:"snapshot_time,omitzero"`
	SnapshotTags []string  `json:"snapshot_tags,omitempty"`
}

// Kind implements river.JobArgs.
func (JobArgs) Kind() string { return "backups.infrastructure" }

// enqueue adds a job in the caller's transaction. The jobs are unique, so it
// waits for another transaction that has just added the same one. The jobs of a
// target come from many transactions and in different orders; each of them holds
// the row of the target before its first one (lock order,
// internal/panel/doc.go).
func (s *Service) enqueue(ctx context.Context, tx pgx.Tx, args JobArgs) error {
	if args.Operation == "measure" {
		// All gateway measurements visit the whole target. Canonicalize
		// every caller before River computes its durable uniqueness key.
		var target, kind string
		if err := tx.QueryRow(ctx, `SELECT t.id,t.kind FROM backups.repositories r JOIN backups.targets t ON t.id=r.target_id WHERE r.id=$1`, args.RepositoryID).Scan(&target, &kind); err != nil {
			return domainError(err)
		}
		if kind != "node_local" {
			args.Operation, args.TargetID, args.RepositoryID = "measure_target", target, ""
		}
	}
	if args.TargetID != "" {
		if _, err := tx.Exec(ctx, `SELECT id FROM backups.targets WHERE id=$1 FOR NO KEY UPDATE`, args.TargetID); err != nil {
			return err
		}
	}
	if args.RunID == "" {
		args.RunID = ids.New(ids.Command)
	}
	return s.Inserter.InsertTx(ctx, tx, args, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}}})
}

// lockTargetsTx locks the targets of these repositories in ID order, node-local
// ones too, since the end of a backup adds a job for every kind. A transaction
// that changes several targets or adds jobs for them calls it before the first
// one; it holds the repositories.
func lockTargetsTx(ctx context.Context, tx pgx.Tx, repositories []string) error {
	_, err := tx.Exec(ctx, `SELECT id FROM backups.targets WHERE id IN (SELECT target_id FROM backups.repositories WHERE id=ANY($1)) ORDER BY id FOR NO KEY UPDATE`, repositories)
	return err
}

func domainError(err error) error {
	if db.IsNoRows(err) {
		return missing()
	}
	if db.IsUniqueViolation(err) {
		return problem.New(apierrors.Conflict, "The resource conflicts with an existing resource.")
	}
	return err
}
