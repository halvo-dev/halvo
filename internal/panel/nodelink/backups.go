package nodelink

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// ProcessOperation acknowledges only the contiguous durable operation prefix,
// independently of ServerStateChanged and EventAck (SPEC-0006 D96).
func (h *Handler) ProcessOperation(ctx context.Context, node string, epoch int64, event *daemonv1.OperationEvent) (*daemonv1.OperationEventAck, error) {
	if h.Backups == nil {
		return nil, nil // consumer unavailable: keep the event for replay.
	}
	if event == nil || event.GetSeq() == 0 || event.GetSeq() > math.MaxInt64 || epoch < 1 {
		h.rejectOperation(ctx, node)
		return nil, nil // no usable sequence to acknowledge.
	}
	seq := int64(event.GetSeq()) //nolint:gosec // checked <= MaxInt64 above
	var ack int64
	_, download := event.GetEvent().(*daemonv1.OperationEvent_Download)
	unavailable := download && h.BackupDownloadOutcome == nil
	err := h.inEpoch(ctx, node, epoch, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO nodelink.operation_event_cursors(node_id,epoch,seq) VALUES($1,$2,0) ON CONFLICT DO NOTHING`, node, epoch); err != nil {
			return err
		}
		var storedEpoch int64
		if err := tx.QueryRow(ctx, `SELECT epoch,seq FROM nodelink.operation_event_cursors WHERE node_id=$1 FOR UPDATE`, node).Scan(&storedEpoch, &ack); err != nil {
			return err
		}
		if storedEpoch != epoch {
			ack = 0
			if _, err := tx.Exec(ctx, `UPDATE nodelink.operation_event_cursors SET epoch=$2,seq=0 WHERE node_id=$1`, node, epoch); err != nil {
				return err
			}
		}
		if seq != ack+1 {
			return nil
		}
		if unavailable {
			return nil // consumer unavailable: do not acknowledge or discard.
		}
		// A savepoint keeps a rejected consumer's partial writes out of the
		// durable projection while still committing its rejection cursor.
		apply, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		err = h.applyOperation(ctx, apply, node, epoch, seq, event)
		if err != nil {
			if rollbackErr := apply.Rollback(ctx); rollbackErr != nil {
				return rollbackErr
			}
			definition, domain := apierrors.Describe(problem.CodeOf(err))
			if (!domain || definition.Status < 400 || definition.Status >= 500) && connect.CodeOf(err) != connect.CodeInvalidArgument {
				return err
			}
			h.rejectOperation(ctx, node)
		} else if err := apply.Commit(ctx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE nodelink.operation_event_cursors SET seq=$2 WHERE node_id=$1`, node, seq); err != nil {
			return err
		}
		ack = seq
		return nil
	})
	if err != nil {
		return nil, err
	}
	if unavailable && seq == ack+1 {
		return nil, nil
	}
	return &daemonv1.OperationEventAck{Seq: uint64(ack), Epoch: uint64(epoch)}, nil //nolint:gosec // nonnegative DB sequence and authenticated positive epoch
}

func (h *Handler) applyOperation(ctx context.Context, tx pgx.Tx, node string, epoch, seq int64, event *daemonv1.OperationEvent) error {
	if event.GetEpoch() != uint64(epoch) { //nolint:gosec // authenticated positive epoch
		return invalidArgument("operation payload epoch mismatch")
	}
	switch ev := event.GetEvent().(type) {
	case *daemonv1.OperationEvent_Lease:
		if err := h.Backups.ApplyLeaseEventTx(ctx, tx, node, epoch, seq, ev.Lease); err != nil {
			return err
		}
	case *daemonv1.OperationEvent_Download:
		if err := h.BackupDownloadOutcome(ctx, tx, node, epoch, ev.Download); err != nil {
			return err
		}
	case *daemonv1.OperationEvent_ExportProgress:
		if err := h.Backups.ApplyExportProgressTx(ctx, tx, node, epoch, ev.ExportProgress); err != nil {
			return err
		}
	case *daemonv1.OperationEvent_ExportReady:
		if err := h.Backups.ApplyExportReadyTx(ctx, tx, node, epoch, ev.ExportReady); err != nil {
			return err
		}
	default:
		return invalidArgument("invalid operation event")
	}
	return nil
}

func (h *Handler) rejectOperation(ctx context.Context, node string) {
	if suppressed, ok := h.operationLog.allow(node, h.Clock, time.Minute); ok {
		// No payload, raw consumer error or secret-bearing fields enter the log.
		h.Logger.WarnContext(ctx, "invalid OperationEvent rejected", "node_id", node, "rejected", suppressed+1)
	}
}

func (h *Handler) backupsDir(ctx context.Context, node string, epoch int64, u *daemonv1.BackupsDirUsage) error {
	if u == nil || u.GetUsedBytes() > math.MaxInt64 || u.GetMaxBytes() > math.MaxInt64 || u.GetFreeBytes() > math.MaxInt64 || u.GetRepositoryCount() > 1000000 || !u.GetMeasuredAt().IsValid() {
		return invalidArgument("invalid backup directory usage")
	}
	data, err := json.Marshal(map[string]any{"used_bytes": u.GetUsedBytes(), "max_bytes": u.GetMaxBytes(), "free_bytes": u.GetFreeBytes(), "repository_count": u.GetRepositoryCount(), "quota_enforced": u.GetQuotaEnforced(), "measured_at": u.GetMeasuredAt().AsTime()})
	if err != nil {
		return err
	}
	return h.inEpochNodeWrite(ctx, node, epoch, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE infra.nodes SET backups_dir=$2 WHERE id=$1`, node, data)
		return err
	})
}
