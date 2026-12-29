package linktokens

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/linktokens/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

const (
	// deliveryWindow ends the delivery of a link nobody waits for any more,
	// for example after a restart of the panel.
	deliveryWindow = 2 * answerWait
	// commandLifetime is how long the node may take the command. It is longer
	// than the window for the clock difference between panel and node.
	commandLifetime = time.Minute
	// resendAfter is the time between two deliveries without an answer; the
	// node answers a repeated one the same way.
	resendAfter = time.Second
)

// DeliverArgs is the River job that brings one link to its node. It names only
// the row.
type DeliverArgs struct {
	CommandID string `json:"command_id"`
}

// Kind implements river.JobArgs.
func (DeliverArgs) Kind() string { return "linktokens.deliver" }

// Worker runs Service.Deliver until the node answered.
type Worker struct {
	river.WorkerDefaults[DeliverArgs]
	Service *Service
}

// Work implements river.Worker.
func (w *Worker) Work(ctx context.Context, job *river.Job[DeliverArgs]) error {
	done, err := w.Service.Deliver(ctx, job.Args.CommandID)
	if err != nil || done {
		return err
	}
	return river.JobSnooze(resendAfter)
}

// Register adds the delivery worker.
func Register(workers *river.Workers, s *Service) {
	river.AddWorker(workers, &Worker{Service: s})
}

var operations = map[Operation]daemonv1.LinkTokenOperation{
	FileDownload:   daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD,
	FileUpload:     daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD,
	BackupDownload: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD,
}

// Deliver sends a pending link to its node and reports whether the delivery is
// over. A link whose user, server or node changed since it was made is ended and
// not sent again (S-03).
func (s *Service) Deliver(ctx context.Context, id string) (done bool, err error) {
	q := store.New(s.Pool)
	t, err := q.GetLinkToken(ctx, id)
	if db.IsNoRows(err) {
		return true, nil // expired
	}
	if err != nil {
		return false, fmt.Errorf("linktokens: load: %w", err)
	}
	if t.State != "pending" {
		return true, nil // answered, revoked, or given up by the request
	}
	var current bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM servers.servers s
 JOIN infra.nodes n ON n.id = s.node_id
 JOIN auth.users u ON u.id = $1 AND u.auth_version = $2
 WHERE s.id = $3 AND s.grant_generation = $4 AND n.id = $5 AND n.enrollment_epoch = $6)`,
		t.UserID, t.AuthVersion, t.ServerID, t.GrantGeneration, t.NodeID, t.Epoch).Scan(&current); err != nil {
		return false, fmt.Errorf("linktokens: check versions: %w", err)
	}
	if now := s.Clock.Now(); !current || !now.Before(t.CreatedAt.Add(deliveryWindow)) || !now.Before(t.ExpiresAt) {
		return true, q.EndLinkToken(ctx, id)
	}
	cmd := &daemonv1.Command{CommandId: id, ExpiresAt: timestamppb.New(t.CreatedAt.Add(commandLifetime)), Action: &daemonv1.Command_GrantLinkToken{GrantLinkToken: &daemonv1.GrantLinkToken{
		TokenSha256: t.TokenSha256, NodeId: t.NodeID, ServerId: t.ServerID, UserId: t.UserID, Operation: operations[Operation(t.Operation)], Path: t.Path, Replace: t.Replace,
		BackupId: t.BackupID, DownloadJti: t.DownloadJti, ExpiresAt: timestamppb.New(t.ExpiresAt),
		// Both are >= 1 by the constraints of the table; the node refuses a 0.
		AuthVersion: uint64(max(t.AuthVersion, 0)), GrantGeneration: uint64(max(t.GrantGeneration, 0)),
	}}}
	if err := s.Sender.SendEpoch(ctx, t.NodeID, t.Epoch, cmd); err != nil {
		s.Logger.Debug("linktokens: not delivered", "node_id", t.NodeID, "command_id", id, "error", err)
	}
	return false, nil
}

// ApplyResultTx settles a link with the answer of the node and enrollment it
// was sent to (S-04); found is false for any other command.
func (s *Service) ApplyResultTx(ctx context.Context, tx pgx.Tx, node string, epoch int64, res *daemonv1.CommandResult) (found bool, err error) {
	var code *string
	if res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		c := string(apierrors.Internal)
		if _, known := apierrors.Describe(apierrors.Code(res.GetErrorCode())); known {
			c = res.GetErrorCode()
		}
		code = &c
	}
	q := store.New(tx)
	settled, err := q.SettleLinkToken(ctx, store.SettleLinkTokenParams{ErrorCode: code, CommandID: res.GetCommandId(), NodeID: node, Epoch: epoch})
	if err != nil {
		return false, fmt.Errorf("linktokens: settle: %w", err)
	}
	if settled > 0 {
		return true, nil
	}
	// A repeated answer changes nothing.
	found, err = q.HasLinkToken(ctx, store.HasLinkTokenParams{CommandID: res.GetCommandId(), NodeID: node, Epoch: epoch})
	if err != nil {
		return false, fmt.Errorf("linktokens: find: %w", err)
	}
	return found, nil
}

// Prune deletes the expired rows.
func (s *Service) Prune(ctx context.Context) error {
	if _, err := store.New(s.Pool).PruneLinkTokens(ctx, s.Clock.Now()); err != nil {
		return fmt.Errorf("linktokens: prune: %w", err)
	}
	return nil
}
