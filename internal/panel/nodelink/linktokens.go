package nodelink

import (
	"context"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// LinkTokens is the panel's link token service (internal/panel/linktokens). It
// takes an answer only from the node and enrollment the link was sent to
// (S-04).
type LinkTokens interface {
	ApplyResultTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, res *daemonv1.CommandResult) (bool, error)
}
