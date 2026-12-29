package servers

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// CompletionStartArgs binds the start to the server state when the initial
// provisioning finished. The stored command ID survives a worker restart.
//
// ConfigGeneration counts the changes made on the server. The number for the
// node would not do: the panel raises it on its own to bring a changed node
// setting there, and the server would stay offline. Its JSON name is the one of
// the jobs that an older panel queued, and both numbers start out equal.
type CompletionStartArgs struct {
	ServerID         string  `json:"server_id"`
	NodeID           string  `json:"node_id"`
	ConfigGeneration int64   `json:"generation"`
	LastCommandID    *string `json:"last_command_id"`
	StartID          string  `json:"start_id"`
}

func (CompletionStartArgs) Kind() string { return "servers.start_on_completion" }

// SettleProvisioningRestoreTx consumes only the intent associated with the
// active initial restore. It is called before the restore fence is cleared.
func SettleProvisioningRestoreTx(ctx context.Context, tx pgx.Tx, outbox Inserter, serverID, restoreID string, succeeded bool) error {
	return settleCompletionStartTx(ctx, tx, outbox, serverID, &restoreID, false, succeeded)
}

func settleCompletionStartTx(ctx context.Context, tx pgx.Tx, outbox Inserter, serverID string, restoreID *string, createSucceeded, succeeded bool) error {
	row, err := store.New(tx).ConsumeStartOnCompletion(ctx, store.ConsumeStartOnCompletionParams{
		ServerID: serverID, RestoreID: restoreID, CreateSucceeded: createSucceeded,
	})
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return dbErr("consume initial start intent", err)
	}
	if !succeeded || row.Provisioning != ProvisioningReady {
		return nil
	}
	// The completion transaction already holds the server row. The job
	// takes the normal node, allocation and server locks in that order.
	return outbox.InsertTx(ctx, tx, CompletionStartArgs{ServerID: serverID, NodeID: row.NodeID,
		ConfigGeneration: row.ConfigGeneration, LastCommandID: row.LastCommandID, StartID: ids.New(ids.Command)}, nil)
}

var errCompletionClosed = errors.New("initial provisioning no longer requires a start")

// StartOnCompletion reuses the ordinary power transaction and its port holds.
func (s *Service) StartOnCompletion(ctx context.Context, args CompletionStartArgs) error {
	_, err := s.power(ctx, authz.Subject{}, args.ServerID, ActionStart, args.StartID, func(tx pgx.Tx) error {
		current, err := store.New(tx).CompletionStartCurrent(ctx, store.CompletionStartCurrentParams{
			ServerID: args.ServerID, NodeID: args.NodeID, ConfigGeneration: args.ConfigGeneration, LastCommandID: args.LastCommandID,
		})
		if err != nil {
			return dbErr("check initial start state", err)
		}
		if !current {
			return errCompletionClosed
		}
		return transferstate.Conflict(ctx, tx, args.ServerID)
	}, true)
	if errors.Is(err, errCompletionClosed) {
		return nil
	}
	switch problem.CodeOf(err) {
	case apierrors.NotFound, apierrors.ServerSuspended, apierrors.ServerTransferring,
		apierrors.ServerRestoring, apierrors.ServerBusy, apierrors.ServerNotReady, apierrors.CrashLocked,
		apierrors.FeatureUnavailable:
		return nil
	}
	return err
}
