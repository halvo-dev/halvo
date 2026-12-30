package servers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The mounts that a server's last start left out (TASK-0677): the node says so
// with a code, and the row of the mount on the server keeps it, so the note goes
// away with the row. The rest of the reason, which can name a path of the host,
// stays in the log of the node.
//
// A node with NodeLink v1.13 reports the list with the runtime state of the
// server, also after a start that it made by itself. An older one has it only in
// the outcome of a start that the panel ordered.

// skipReasons are the codes of SkippedMount.reason.
var skipReasons = []apierrors.Code{apierrors.MountInvalid, apierrors.MountNotAllowed, apierrors.MountSharesFilesystem}

// reportsSkippedMounts reports whether the current enrollment of the node
// negotiated the minor with ServerRuntimeReport.skipped_mounts.
func reportsSkippedMounts(n infra.Node) bool { return n.SupportsHostFacts() }

// skippedMountsFrom is where a list of skipped mounts comes from. One of them
// counts for a node: an older one sends its reports without the list, and what a
// newer one reports can be of a later start than the outcome.
type skippedMountsFrom bool

const (
	fromStart  skippedMountsFrom = false // the outcome of a start that the panel ordered
	fromReport skippedMountsFrom = true  // the runtime state of the server
)

// applySkippedMounts stores what nodeID says about the last start of the server.
// It counts only while the server is on that node, which the lock of the server
// row settles against a transfer (S-04). What does not fit is left out and
// logged, never refused: the rest of the message has to apply. Without a change
// nothing is written.
func (s *Service) applySkippedMounts(ctx context.Context, tx pgx.Tx, nodeID, serverID string, from skippedMountsFrom, list []*daemonv1.SkippedMount) error {
	node, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	if reportsSkippedMounts(node) != bool(from) {
		return nil
	}
	var there bool
	if err := tx.QueryRow(ctx, `SELECT node_id = $2 FROM servers.servers WHERE id = $1 FOR NO KEY UPDATE`, serverID, nodeID).Scan(&there); err != nil && !db.IsNoRows(err) {
		return dbErr("lock server", err)
	}
	if !there {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT mount_id, coalesce(skipped_reason, '') FROM servers.server_mounts WHERE server_id = $1`, serverID)
	if err != nil {
		return dbErr("skipped mounts", err)
	}
	stored := map[string]string{}
	var id, reason string
	if _, err := pgx.ForEachRow(rows, []any{&id, &reason}, func() error {
		stored[id] = reason
		return nil
	}); err != nil {
		return dbErr("skipped mounts", err)
	}

	ignored, unknown := max(0, len(list)-infra.MaxServerMounts), 0
	reported := map[string]string{}
	for _, m := range list[:len(list)-ignored] {
		// The mount can be gone since that start.
		if _, ok := stored[m.GetMountId()]; !ok {
			ignored++
			continue
		}
		code := apierrors.Code(m.GetReason())
		if !slices.Contains(skipReasons, code) {
			unknown++
			code = apierrors.MountInvalid
		}
		reported[m.GetMountId()] = string(code)
	}
	if ignored > 0 || unknown > 0 {
		s.Logger.InfoContext(ctx, "skipped mounts of a node do not fit the server", "node_id", nodeID, "server_id", serverID, "ignored", ignored, "unknown_reasons", unknown)
	}

	for mountID, was := range stored {
		if now := reported[mountID]; now != was {
			if _, err := tx.Exec(ctx, `UPDATE servers.server_mounts SET skipped_reason = nullif($3, '') WHERE server_id = $1 AND mount_id = $2`, serverID, mountID, now); err != nil {
				return dbErr("skipped mounts", err)
			}
		}
	}
	return nil
}

// forgetSkippedMounts runs when the server moves to another node: what the node
// before left out says nothing about a start there.
func forgetSkippedMounts(ctx context.Context, tx pgx.Tx, serverID string) error {
	_, err := tx.Exec(ctx, `UPDATE servers.server_mounts SET skipped_reason = NULL WHERE server_id = $1 AND skipped_reason IS NOT NULL`, serverID)
	return dbErr2("forget skipped mounts", err)
}
