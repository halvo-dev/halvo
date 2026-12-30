package replay_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

// node is the daemon of a node: it finishes what the panel asks of it, at the
// times that the world gives it.
type node struct {
	w      *world
	daemon *paneltest.Daemon
	// silent is a node without a daemon, as the second one of the recording.
	silent bool
	seq    uint64
}

// enroll starts the daemon of the node that was created last. The first
// contact gives a node addresses that the recorded panel did not have.
func (w *world) enroll() error {
	ctx := context.Background()
	list, err := w.column(`SELECT id FROM infra.nodes ORDER BY id DESC LIMIT 1`)
	if err != nil {
		return err
	}
	enrollment, err := w.App.Infra.IssueEnrollmentToken(ctx, list[0])
	if err != nil {
		return err
	}
	d, _, err := w.EnrollWith(enrollment.Token)
	if err != nil {
		return err
	}
	pin := sha256.Sum256([]byte(d.NodeID))
	d.Contract, d.SPKI, d.SystemInfo = infra.DeleteFilesContractVersion, pin[:], paneltest.System()
	d.SystemInfo.MemoryBytes = 4 << 30 // as the recorder says when it creates the node
	n := &node{w: w, daemon: d, silent: len(w.nodes) > 0}
	if _, err := d.HelloWith(&daemonv1.SftpInfo{Port: 2022, HostKeyFingerprint: "SHA256:" + strings.Repeat("A", 43)}, 0); err != nil {
		return err
	}
	w.nodes = append(w.nodes, n)
	if err := n.report(&daemonv1.ResourceReport{}); err != nil {
		return err
	}
	// The settings of the recorded panels have a range for the addresses that
	// a user adds; in Halvo every node has its own.
	return errors.Join(
		w.exec(`DELETE FROM infra.allocations WHERE node_id = $1`, d.NodeID),
		w.exec(`UPDATE infra.nodes SET auto_allocation_enabled = true, auto_allocation_port_start = 25600, auto_allocation_port_end = 25610 WHERE id = $1`, d.NodeID),
	)
}

// beat is the sign of life of a node; the silent one has none.
func (n *node) beat() error {
	seen := n.w.Clock.Now()
	if n.silent {
		seen = seen.Add(-24 * time.Hour)
	}
	return n.w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id = $1`, n.daemon.NodeID, seen)
}

func (n *node) send(m *daemonv1.ConnectRequest) error {
	_, err := n.w.App.NodeLink.Process(context.Background(), n.daemon.NodeID, int64(n.daemon.Epoch), m) //nolint:gosec // a small number
	return err
}

func (n *node) report(r *daemonv1.ResourceReport) error {
	const disk = 20 << 30
	r.SampledAt, r.Epoch = timestamppb.New(n.w.Clock.Now()), n.daemon.Epoch
	r.Node = &daemonv1.NodeResources{MemoryTotalBytes: n.daemon.SystemInfo.GetMemoryBytes(), MemoryAvailableBytes: n.daemon.SystemInfo.GetMemoryBytes(),
		DataCapacityBytes: disk, DataFreeBytes: disk}
	return n.send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: r}})
}

func (w *world) node(id string) (*node, error) {
	i := slices.IndexFunc(w.nodes, func(n *node) bool { return n.daemon.NodeID == id })
	if i < 0 {
		return nil, fmt.Errorf("no daemon of the node %s", id)
	}
	return w.nodes[i], nil
}

// settle lets the nodes and the jobs work off what there is. While a request
// is on its way they do only what an answer waits for: the recorded answers to
// an installation or a backup say that it has just begun.
func (w *world) settle(all bool) error {
	for range 10 {
		n, err := w.commands(all)
		if err != nil || n == 0 {
			return errors.Join(err, w.jobs(all))
		}
	}
	return errors.New("the panel asks for more and more")
}

// commands answers the open commands of the nodes that have a daemon.
func (w *world) commands(all bool) (int, error) {
	done := 0
	rows, err := w.column(`SELECT concat_ws(' ', id, node_id, server_id, action) FROM servers.commands WHERE status IN ('pending', 'sent', 'accepted') ORDER BY id`)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		var id, nodeID, server, action string
		if _, err := fmt.Sscan(row, &id, &nodeID, &server, &action); err != nil {
			return 0, err
		}
		n, err := w.node(nodeID)
		if err != nil {
			return 0, err
		}
		slow := action == "create" || action == "install" || action == "reinstall"
		if n.silent || slow && !all || strings.HasPrefix(action, "transfer_") {
			continue // the transfer of the recording is canceled before it gets anywhere
		}
		if err := n.finish(id, server, action); err != nil {
			return 0, fmt.Errorf("%s: %w", action, err)
		}
		done++
	}
	links, err := w.column(`SELECT concat_ws(' ', command_id, node_id) FROM linktokens.link_tokens WHERE state = 'pending' ORDER BY command_id`)
	if err != nil {
		return 0, err
	}
	for _, row := range links {
		id, nodeID, _ := strings.Cut(row, " ")
		n, err := w.node(nodeID)
		if err != nil {
			return 0, err
		}
		if err := n.send(paneltest.Result(id, "")); err != nil {
			return 0, err
		}
		done++
	}
	return done, nil
}

// finish does what a command says, successfully.
func (n *node) finish(id, server, action string) error {
	result := paneltest.ResultMsg(id, "")
	result.CompletedAt = timestamppb.New(n.w.Clock.Now())
	var state daemonv1.ServerState
	switch action {
	case "update_resources":
		result.ResourceUpdate = &daemonv1.ResourceUpdateOutcome{}
	case "console":
		result.Console = &daemonv1.ConsoleCommandOutcome{State: daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, BytesWritten: 1}
	case "start", "restart":
		state = daemonv1.ServerState_SERVER_STATE_RUNNING
	case "stop", "kill", "create":
		state = daemonv1.ServerState_SERVER_STATE_OFFLINE
	}
	if err := n.send(paneltest.Accepted(id, n.w.Clock.Now().Add(time.Minute))); err != nil {
		return err
	}
	if err := n.send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
		return err
	}
	if state == daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
		return nil
	}
	n.seq++
	if err := n.send(paneltest.Event(n.daemon.Epoch, n.seq, server, state)); err != nil {
		return err
	}
	if state != daemonv1.ServerState_SERVER_STATE_RUNNING {
		return nil
	}
	if err := n.w.exec(`UPDATE servers.servers SET applied_resources = jsonb_build_object('container_running', true, 'container_started_at', $2::timestamptz)
 WHERE id = $1`, server, n.w.Clock.Now()); err != nil {
		return err
	}
	n.w.Clock.Advance(time.Second)
	disk := uint64(4096)
	return n.report(&daemonv1.ResourceReport{Servers: []*daemonv1.ServerResources{{ServerId: server, WindowSeconds: 1, MemoryCurrentBytes: 400 << 10,
		DiskUsedBytes: &disk, DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_QUOTA, NetworkRxBytes: 1000, NetworkTxBytes: 1000,
		CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_DISABLED}}})
}

// backupSize is the one of every backup.
const backupSize = 1024

// jobs ends what the panel does in the background. The database server and
// the backup storage have their own tests; here their work succeeds at once.
func (w *world) jobs(all bool) error {
	now := w.Clock.Now()
	list, err := w.column(`SELECT id FROM databases.databases WHERE state IN ('creating', 'rotating')`)
	if err != nil {
		return err
	}
	for _, id := range list {
		sealed, err := keys.Seal(w.App.Databases.Master, "database/"+id, secret.New("password-of-a-database"))
		if err != nil {
			return err
		}
		// In one transaction, as in the panel: the request that waits looks at both.
		if err := db.InTx(context.Background(), w.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE databases.operations SET state = 'succeeded', phase = 'verified', finished_at = $2 WHERE database_id = $1 AND finished_at IS NULL`, id, now)
			if err == nil {
				_, err = tx.Exec(context.Background(), `UPDATE databases.databases SET state = 'ready', password = $2, user_owned = true, schema_owned = true WHERE id = $1`, id, sealed)
			}
			return err
		}); err != nil {
			return err
		}
	}
	if err := w.exec(`UPDATE backups.downloads SET state = 'ready' WHERE state = 'preparing'`); err != nil || !all {
		return err
	}
	digest := strings.Repeat("a", 64)
	return errors.Join(
		w.repositories(),
		w.exec(`UPDATE servers.transfers SET state = 'canceled', cancel_outcome = NULL, finished_at = $1 WHERE state = 'canceling'`, now),
		w.exec(`UPDATE databases.operations SET state = 'succeeded', phase = 'schema_dropped', finished_at = $1 WHERE kind = 'delete' AND finished_at IS NULL`, now),
		w.exec(`DELETE FROM databases.databases WHERE state = 'deleting'`),
		w.exec(`UPDATE backups.backups SET state = 'succeeded', snapshot_id = encode(sha256(id::bytea), 'hex'), total_bytes = $2, archive_sha256 = $1, archive_sha256_at = $3, finished_at = $3
 WHERE state NOT IN ('succeeded', 'failed')`, digest, backupSize, now),
		w.exec(`UPDATE backups.backups SET deleted_at = $1 WHERE deletion_state IS NOT NULL AND deleted_at IS NULL`, now),
		w.exec(`UPDATE servers.servers SET restore_state = NULL, restore_id = NULL, restore_progress = NULL WHERE restore_state IN ('pending', 'running')
 AND EXISTS (SELECT 1 FROM backups.restores r WHERE r.id = restore_id)`),
		w.exec(`UPDATE backups.restores SET state = 'succeeded' WHERE state IN ('pending', 'running')`),
	)
}
