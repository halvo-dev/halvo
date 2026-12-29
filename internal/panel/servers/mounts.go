package servers

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/units"
)

// Mounts of servers (SPEC-0011 D15, D17, D19, D29, D32, D47(4); TASK-0106,
// P-INFRA-07, P-UI-12). infra owns the mount rows; this file owns their
// assignment to servers (servers.server_mounts), the user toggle and
// ServerSpec.mounts. A mount is applied at a server's next start: every
// change of a server's effective mount set bumps its generation, so a
// running server shows config_pending_restart (D15).
//
// A mount is effective on a server when it is enabled there, fits the
// server's node and egg, and an admin enabled it or it is still
// user_mountable (effective). Only effective mounts reach the daemon and the
// views. A row that is not effective (stale) is never revived: a server
// that transfers keeps the rows that are effective on the source or on the
// target while a mount is narrowed (D29, D49), and those that are not
// effective on the node where it stays are pruned when the transfer leaves
// the conflict state (pruneMounts from Advance); an egg change prunes as well
// and names "mounts" in admin:server.startup (TASK-0106 negative case 2); a
// mount change deletes the stale rows it finds (review F3).

// Who enabled a mount on a server (servers.server_mounts.enabled_by).
const (
	mountByAdmin = "admin"
	mountByUser  = "user"
)

var errMountUnknown = problem.New(apierrors.NotFound, "The mount does not exist.")

// effective reports whether a row of m enabled by by applies to a server on
// nodeID with eggID (review F2: a user's row needs user_mountable).
func effective(m infra.Mount, by, nodeID, eggID string) bool {
	return m.Fits(nodeID, eggID) && (by == mountByAdmin || m.UserMountable)
}

// ServerMount is a mount as a server sees it (ServerMount): never its host
// path.
type ServerMount struct {
	Mount   infra.Mount
	Enabled bool
	// SkippedReason is why the last start of the server left the enabled mount
	// out; empty when it did not, or when nothing is known.
	SkippedReason string
}

// MountsInput is the ID list of setServerMounts.
type MountsInput struct {
	MountIDs []string
}

// mountTargets is what a node accepts as the target of a mount (SPEC-0017 D6).
type mountTargets struct {
	// outside is false on a node below NodeLink v1.13, whose daemon skips
	// every target that is not below /mnt/.
	outside bool
	// data is the consent of the node's operator to targets below the data
	// directory of the server.
	data bool
}

func (s *Service) mountTargetsOf(ctx context.Context, dbtx db.DBTX, nodeID string) (mountTargets, error) {
	node, err := s.Infra.GetNode(ctx, dbtx, nodeID)
	if err != nil {
		return mountTargets{}, err
	}
	consent, err := s.Infra.Consent(ctx, dbtx, node)
	return mountTargets{outside: node.SupportsNetworkModes(), data: consent.DataMountTargets}, err
}

// inDataDir reports whether target is below the data directory of a server.
func inDataDir(target string) bool { return strings.HasPrefix(target, infra.MountDataDir+"/") }

func (t mountTargets) accept(target string) bool {
	switch {
	case strings.HasPrefix(target, "/mnt/"):
		return true
	case inDataDir(target):
		return t.data
	}
	return t.outside
}

// check refuses to enable m on a server of the node (409 mount_not_allowed).
func (t mountTargets) check(m infra.Mount) error {
	switch {
	case t.accept(m.TargetPath):
		return nil
	case inDataDir(m.TargetPath):
		return problem.New(apierrors.MountNotAllowed, fmt.Sprintf("The target path of the mount %q is in the data directory of the server, which the operator of the node does not allow.", m.Name))
	}
	return problem.New(apierrors.MountNotAllowed, fmt.Sprintf("The target path of the mount %q is not below /mnt/, which requires NodeLink %s or later on the node.", m.Name, infra.DeleteFilesContractVersion))
}

func (s *Service) mountCheck(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return adminDecision(nodescope.Independent(ctx, s.Authz, subj, p))
}

// ListMounts lists mounts (admin.mounts.read, node-independent).
func (s *Service) ListMounts(ctx context.Context, subj authz.Subject, after string, limit int) ([]infra.Mount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsRead); err != nil {
		return nil, err
	}
	return s.Infra.ListMounts(ctx, after, limit)
}

// GetMount reads a mount (admin.mounts.read).
func (s *Service) GetMount(ctx context.Context, subj authz.Subject, id string) (infra.Mount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsRead); err != nil {
		return infra.Mount{}, err
	}
	return s.Infra.GetMount(ctx, nil, id, "")
}

// CreateMount creates a mount (admin.mounts.manage).
func (s *Service) CreateMount(ctx context.Context, subj authz.Subject, in infra.MountInput) (infra.Mount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return infra.Mount{}, err
	}
	return s.Infra.CreateMount(ctx, subj, in)
}

// UpdateMount changes a mount (admin.mounts.manage) and applies the change
// to the servers it is enabled on (mountHooks.MountChanged).
func (s *Service) UpdateMount(ctx context.Context, subj authz.Subject, id string, in infra.MountInput) (infra.Mount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return infra.Mount{}, err
	}
	return s.Infra.UpdateMount(ctx, subj, id, in, mountHooks{s})
}

// DeleteMount deletes a mount (admin.mounts.manage, D47(4)).
func (s *Service) DeleteMount(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return err
	}
	return s.Infra.DeleteMount(ctx, subj, id, mountHooks{s})
}

// mountHooks applies mount changes to servers inside the mount's
// transaction (infra.MountHooks).
type mountHooks struct{ s *Service }

type mountedServer struct {
	ID         string
	EggID      string
	EnabledBy  string
	Deleting   bool
	Forced     bool // removed from the panel, its node has not confirmed
	Transfers  bool
	Generation int64
	// Nodes is where the server may run next: its node, or the source and the
	// target of its transfer. Until the transfer has left the conflict state
	// the server can end up on either of them, also after the move, because a
	// revert brings it back.
	Nodes []string
}

// effective reports whether m applies to the server on one of its nodes.
func (srv mountedServer) effective(m infra.Mount) bool {
	return slices.ContainsFunc(srv.Nodes, func(nodeID string) bool { return effective(m, srv.EnabledBy, nodeID, srv.EggID) })
}

// lockMountServers locks the servers mount is enabled on (FOR UPDATE, in ID
// order) and reads them with the transfer state.
func lockMountServers(ctx context.Context, tx pgx.Tx, mountID string) ([]mountedServer, error) {
	rows, err := tx.Query(ctx, `SELECT s.id FROM servers.servers s JOIN servers.server_mounts sm ON sm.server_id = s.id
 WHERE sm.mount_id = $1 ORDER BY s.id FOR UPDATE OF s`, mountID)
	if err != nil {
		return nil, dbErr("lock mount servers", err)
	}
	if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, dbErr("lock mount servers", err)
	}
	rows, err = tx.Query(ctx, `SELECT s.id, coalesce(s.egg_id, ''), sm.enabled_by, s.deletion_state IS NOT NULL,
 s.deletion_state IS NOT DISTINCT FROM 'forced', t.nodes IS NOT NULL, s.generation,
 coalesce(t.nodes, ARRAY[s.node_id])
 FROM servers.servers s JOIN servers.server_mounts sm ON sm.server_id = s.id
 LEFT JOIN LATERAL (SELECT ARRAY[t.source_node_id, t.target_node_id] AS nodes FROM servers.transfers t
                    WHERE t.server_id = s.id AND t.state NOT IN `+transferstate.Settled+` LIMIT 1) t ON true
 WHERE sm.mount_id = $1 ORDER BY s.id`, mountID)
	if err != nil {
		return nil, dbErr("mount servers", err)
	}
	defer rows.Close()
	var out []mountedServer
	for rows.Next() {
		var m mountedServer
		if err := rows.Scan(&m.ID, &m.EggID, &m.EnabledBy, &m.Deleting, &m.Forced, &m.Transfers, &m.Generation, &m.Nodes); err != nil {
			return nil, dbErr("mount servers", err)
		}
		out = append(out, m)
	}
	return out, dbErr2("mount servers", rows.Err())
}

// MountChanged (D15): on every server the mount is enabled on, a row that
// was not effective before the change (stale) is deleted and never revived
// by it (review F3); a row that stops being effective (narrowed node_ids or
// egg_ids, user_mountable cleared on a user's row) is deleted. On a server
// with a transfer in the conflict state a row is effective when it is so on
// the source or on the target (TASK-0681); what does not apply on the node
// where the server stays is pruned when the conflict state ends (D29, D49). A
// target that is new on one of these nodes must not overlap another effective
// mount there, and that node must accept it (422 mount_invalid).
// Every change of what the daemon applies (source, target, read_only, the
// mount leaving) bumps the server's generation, also while it transfers
// (review F1): the daemon reuses its cached spec at the same generation, so
// only the bump makes the source or the target re-read the current spec. A
// transferring server is also bumped for any restriction change, which may
// exclude the mount on the target node only.
func (h mountHooks) MountChanged(ctx context.Context, tx pgx.Tx, before, after infra.Mount) error {
	list, err := lockMountServers(ctx, tx, after.ID)
	if err != nil {
		return err
	}
	applied := before.SourcePath != after.SourcePath || before.TargetPath != after.TargetPath || before.ReadOnly != after.ReadOnly
	// A transferring server may run on the target next, where a narrowed
	// restriction can exclude the mount although it still fits the source.
	restricted := !slices.Equal(before.NodeIDs, after.NodeIDs) || !slices.Equal(before.EggIDs, after.EggIDs) || before.UserMountable != after.UserMountable
	q := store.New(tx)
	for _, srv := range list {
		was, is := srv.effective(before), srv.effective(after)
		if !was || !is {
			if _, err := tx.Exec(ctx, `DELETE FROM servers.server_mounts WHERE server_id = $1 AND mount_id = $2`, srv.ID, after.ID); err != nil {
				return dbErr("remove mount", err)
			}
		}
		if !was {
			continue // the effective set is unchanged
		}
		// Each node for itself: a restriction can leave the mount out on one of
		// them, or bring it, with its old path, to the other.
		for _, nodeID := range srv.Nodes {
			if !effective(after, srv.EnabledBy, nodeID, srv.EggID) ||
				before.TargetPath == after.TargetPath && effective(before, srv.EnabledBy, nodeID, srv.EggID) {
				continue // it does not apply there, or as before
			}
			if err := h.checkTarget(ctx, tx, srv, nodeID, after); err != nil {
				return err
			}
		}
		if srv.Deleting || (is && !applied && (!srv.Transfers || !restricted)) {
			continue
		}
		if _, err := q.BumpNodeGeneration(ctx, srv.ID); err != nil {
			return dbErr("bump generation", err)
		}
	}
	return nil
}

// checkTarget refuses the target of m, which becomes effective on srv on
// nodeID, if it overlaps another mount there or the node does not accept it.
func (h mountHooks) checkTarget(ctx context.Context, tx pgx.Tx, srv mountedServer, nodeID string, m infra.Mount) error {
	others, err := h.s.effectiveMounts(ctx, tx, srv.ID, nodeID, srv.EggID)
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID != m.ID && infra.TargetsOverlap(o.TargetPath, m.TargetPath) {
			return mountOverlap(o.Name)
		}
	}
	targets, err := h.s.mountTargetsOf(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	if err := targets.check(m); err != nil {
		return problem.New(apierrors.MountInvalid, "The mount is enabled on a server whose node does not accept the target path; disable it there first.")
	}
	return nil
}

// MountDeleting (D47(4)): refused with 409 server_transferring while a
// server the mount is enabled on has a transfer in the conflict state; every
// other server's generation is bumped (the mount leaves at its next start).
// The state is read under the server rows' locks, which decide: a transfer
// start and every transfer step hold the server row, so no transfer begins or
// ends until this transaction does. The transfers themselves are not locked;
// their rows come after the servers (doc.go).
func (h mountHooks) MountDeleting(ctx context.Context, tx pgx.Tx, m infra.Mount) error {
	list, err := lockMountServers(ctx, tx, m.ID)
	if err != nil {
		return err
	}
	q := store.New(tx)
	for _, srv := range list {
		if srv.Transfers {
			return transferstate.ErrTransferring
		}
		if srv.Deleting {
			continue
		}
		if _, err := q.BumpNodeGeneration(ctx, srv.ID); err != nil {
			return dbErr("bump generation", err)
		}
	}
	return nil
}

func mountOverlap(other string) error {
	return &problem.Error{Code: apierrors.MountInvalid, Detail: fmt.Sprintf("The target path overlaps the target path of the mount %q on this server.", other)}
}

// enabledRow is the row of a mount that is enabled on a server.
type enabledRow struct {
	by      string // mountByAdmin or mountByUser
	skipped string // ServerMount.SkippedReason
}

// enabledRows returns the rows of the server's enabled mounts by mount ID.
func enabledRows(ctx context.Context, dbtx db.DBTX, serverID string) (map[string]enabledRow, error) {
	rows, err := dbtx.Query(ctx, `SELECT mount_id, enabled_by, coalesce(skipped_reason, '') FROM servers.server_mounts WHERE server_id = $1`, serverID)
	if err != nil {
		return nil, dbErr("server mounts", err)
	}
	defer rows.Close()
	out := map[string]enabledRow{}
	for rows.Next() {
		var id string
		var r enabledRow
		if err := rows.Scan(&id, &r.by, &r.skipped); err != nil {
			return nil, dbErr("server mounts", err)
		}
		out[id] = r
	}
	return out, dbErr2("server mounts", rows.Err())
}

// effectiveMounts are the server's effective mounts on nodeID and eggID,
// sorted by name.
func (s *Service) effectiveMounts(ctx context.Context, dbtx db.DBTX, serverID, nodeID, eggID string) ([]infra.Mount, error) {
	all, err := s.Infra.AllMounts(ctx, dbtx)
	if err != nil {
		return nil, err
	}
	enabled, err := enabledRows(ctx, dbtx, serverID)
	if err != nil {
		return nil, err
	}
	var out []infra.Mount
	for _, m := range all {
		if row, ok := enabled[m.ID]; ok && effective(m, row.by, nodeID, eggID) {
			out = append(out, m)
		}
	}
	return out, nil
}

// serverMounts is the server's mount view: every fitting mount with
// userOnly false (admin), else the effective ones and the fitting
// user_mountable ones (client), sorted by name.
func (s *Service) serverMounts(ctx context.Context, dbtx db.DBTX, srv Server, userOnly bool) ([]ServerMount, error) {
	all, err := s.Infra.AllMounts(ctx, dbtx)
	if err != nil {
		return nil, err
	}
	enabled, err := enabledRows(ctx, dbtx, srv.ID)
	if err != nil {
		return nil, err
	}
	out := []ServerMount{}
	for _, m := range all {
		if !m.Fits(srv.NodeID, srv.EggID) {
			continue
		}
		row, on := enabled[m.ID]
		on = on && effective(m, row.by, srv.NodeID, srv.EggID)
		if userOnly && !on && !m.UserMountable {
			continue
		}
		sm := ServerMount{Mount: m, Enabled: on}
		if on {
			sm.SkippedReason = row.skipped
		}
		out = append(out, sm)
	}
	return out, nil
}

// ListAdminServerMounts lists the mounts that fit a server (admin.servers.read
// on its node).
func (s *Service) ListAdminServerMounts(ctx context.Context, subj authz.Subject, serverID string) ([]ServerMount, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersRead, serverID); err != nil {
		return nil, err
	}
	srv, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return nil, err
	}
	return s.serverMounts(ctx, s.Pool, srv, false)
}

// SetServerMounts replaces the server's enabled mounts (admin.mounts.manage;
// the server readable with admin.servers.read on its node, else 404; D15,
// D17, D19, D29). Every mount must fit the server and its target the node (409
// mount_not_allowed), and the targets must not overlap (422 mount_invalid); a changed set bumps
// the generation and records admin:server.mounts.
func (s *Service) SetServerMounts(ctx context.Context, subj authz.Subject, serverID string, in MountsInput) ([]ServerMount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return nil, err
	}
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersRead, serverID); err != nil {
		return nil, err
	}
	var out []ServerMount
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		mounts, err := s.Infra.MountsByID(ctx, tx, in.MountIDs)
		if err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersRead, permissions.AdminMountsManage); err != nil {
			return err
		}
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if cur.DeletionState != nil {
			return errDeleting
		}
		for i, id := range in.MountIDs {
			if _, ok := mounts[id]; !ok {
				return problem.Validation(problem.Field(fmt.Sprintf("/mount_ids/%d", i), apierrors.ValidationFailed))
			}
		}
		targets, err := s.mountTargetsOf(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		want := make([]infra.Mount, 0, len(in.MountIDs))
		for _, id := range in.MountIDs {
			m := mounts[id]
			if !m.Fits(cur.NodeID, cur.EggID) {
				return problem.New(apierrors.MountNotAllowed, fmt.Sprintf("The mount %q is not allowed for this server's node or egg.", m.Name))
			}
			if err := targets.check(m); err != nil {
				return err
			}
			want = append(want, m)
		}
		if err := checkOverlaps(want); err != nil {
			return err
		}
		// The counts compare effective sets; stale rows go silently.
		before, err := s.effectiveMounts(ctx, tx, cur.ID, cur.NodeID, cur.EggID)
		if err != nil {
			return err
		}
		was := map[string]bool{}
		for _, m := range before {
			was[m.ID] = true
		}
		var added, removed int64
		for id := range was {
			if !slices.Contains(in.MountIDs, id) {
				removed++
			}
		}
		for _, id := range in.MountIDs {
			if !was[id] {
				added++
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM servers.server_mounts WHERE server_id = $1 AND NOT (mount_id = ANY($2))`, cur.ID, in.MountIDs); err != nil {
			return dbErr("remove mounts", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at)
 SELECT $1, unnest($2::text[]), 'admin', $3 ON CONFLICT (server_id, mount_id) DO UPDATE SET enabled_by = 'admin'`, cur.ID, in.MountIDs, s.Clock.Now()); err != nil {
			return dbErr("add mounts", err)
		}
		if added+removed > 0 {
			if _, err := store.New(tx).BumpGeneration(ctx, cur.ID); err != nil {
				return dbErr("bump generation", err)
			}
			p, err := activity.Properties(genactivity.AdminServerMountsProperties{Added: added, Removed: removed})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerMounts, p, serverSubject(cur.ID)); err != nil {
				return err
			}
		}
		if out, err = s.serverMounts(ctx, tx, cur, false); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// checkOverlaps refuses targets that equal, contain or lie inside each
// other (D17; 422 mount_invalid).
func checkOverlaps(list []infra.Mount) error {
	for i, a := range list {
		for _, b := range list[i+1:] {
			if infra.TargetsOverlap(a.TargetPath, b.TargetPath) {
				return &problem.Error{Code: apierrors.MountInvalid, Detail: fmt.Sprintf("The target paths of the mounts %q and %q overlap.", a.Name, b.Name)}
			}
		}
	}
	return nil
}

// ListServerMounts lists the server's effective mounts and the fitting
// user_mountable ones (server.details.read; P-UI-12).
func (s *Service) ListServerMounts(ctx context.Context, subj authz.Subject, serverID string) ([]ServerMount, error) {
	srv, err := s.visible(ctx, subj, serverID)
	if err != nil {
		return nil, err
	}
	return s.serverMounts(ctx, s.Pool, srv, true)
}

// SetServerMount enables or disables a user_mountable mount on the server
// (server.mounts.update; P-UI-12, D15, D29). A mount the caller cannot list
// is 404; a listed mount that is not user_mountable, or whose target the node
// does not accept, 409 mount_not_allowed; at most MaxServerMounts effective mounts and no
// overlapping target (422 mount_invalid). A change bumps the generation and
// records server:mount.toggle.
func (s *Service) SetServerMount(ctx context.Context, subj authz.Subject, serverID, mountID string, enable bool) (ServerMount, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return ServerMount{}, err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerMountsUpdate); err != nil {
		return ServerMount{}, err
	}
	var out ServerMount
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		mounts, err := s.Infra.MountsByID(ctx, tx, []string{mountID})
		if err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerMountsUpdate); err != nil {
			return err
		}
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		m, exists := mounts[mountID]
		enabled, err := enabledRows(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		row, on := enabled[mountID]
		on = on && exists && effective(m, row.by, cur.NodeID, cur.EggID)
		if !exists || !m.Fits(cur.NodeID, cur.EggID) || (!on && !m.UserMountable) {
			return errMountUnknown
		}
		if !m.UserMountable {
			return problem.New(apierrors.MountNotAllowed, "This mount cannot be switched on this server.")
		}
		out = ServerMount{Mount: m, Enabled: enable}
		if on == enable {
			if on {
				out.SkippedReason = row.skipped
			}
			return nil
		}
		if enable {
			targets, err := s.mountTargetsOf(ctx, tx, cur.NodeID)
			if err != nil {
				return err
			}
			if err := targets.check(m); err != nil {
				return err
			}
			others, err := s.effectiveMounts(ctx, tx, cur.ID, cur.NodeID, cur.EggID)
			if err != nil {
				return err
			}
			if len(others) >= infra.MaxServerMounts {
				return problem.New(apierrors.MountInvalid, "The server has the maximum of 32 mounts.")
			}
			for _, o := range others {
				if infra.TargetsOverlap(o.TargetPath, m.TargetPath) {
					return mountOverlap(o.Name)
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'user', $3)
 ON CONFLICT (server_id, mount_id) DO UPDATE SET enabled_by = 'user', created_at = EXCLUDED.created_at`,
				cur.ID, m.ID, s.Clock.Now()); err != nil {
				return dbErr("enable mount", err)
			}
		} else if _, err := tx.Exec(ctx, `DELETE FROM servers.server_mounts WHERE server_id = $1 AND mount_id = $2`, cur.ID, m.ID); err != nil {
			return dbErr("disable mount", err)
		}
		if _, err := store.New(tx).BumpGeneration(ctx, cur.ID); err != nil {
			return dbErr("bump generation", err)
		}
		p, err := activity.Properties(genactivity.ServerMountToggleProperties{Enabled: enable})
		if err != nil {
			return err
		}
		if err := s.recordServer(ctx, tx, subj, cur, genactivity.ServerMountToggle, p, subject("mount", m.ID)); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// pruneMounts removes the server's rows that are not effective on nodeID
// with eggID (an egg change, TASK-0106 negative case 2; the end of a
// transfer's conflict state, review F3) and reports how many. The removed
// rows were not effective, so the effective set and the generation stay.
func (s *Service) pruneMounts(ctx context.Context, tx pgx.Tx, serverID, nodeID, eggID string) (int, error) {
	all, err := s.Infra.AllMounts(ctx, tx)
	if err != nil {
		return 0, err
	}
	enabled, err := enabledRows(ctx, tx, serverID)
	if err != nil {
		return 0, err
	}
	known := map[string]bool{}
	var drop []string
	for _, m := range all {
		known[m.ID] = true
		if row, on := enabled[m.ID]; on && !effective(m, row.by, nodeID, eggID) {
			drop = append(drop, m.ID)
		}
	}
	if len(drop) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM servers.server_mounts WHERE server_id = $1 AND mount_id = ANY($2)`, serverID, drop); err != nil {
		return 0, dbErr("prune mounts", err)
	}
	s.Logger.InfoContext(ctx, "mounts that no longer apply removed from a server", "server_id", serverID, "mount_ids", strings.Join(drop, ","))
	return len(drop), nil
}

// pruneAfterTransfer prunes the server's mount rows once its transfer left
// the conflict state (review F3): on the target after committed, on the
// source after a cancel, failure or revert. The server row is locked before
// the mounts are read: a change of a mount decides under the same lock
// whether it removes the row itself or leaves it to this prune.
func (s *Service) pruneAfterTransfer(ctx context.Context, tx pgx.Tx, serverID string) error {
	srv, err := s.lockAndLoad(ctx, tx, serverID)
	if err != nil {
		if problem.CodeOf(err) == apierrors.NotFound {
			return nil
		}
		return err
	}
	_, err = s.pruneMounts(ctx, tx, srv.ID, srv.NodeID, srv.EggID)
	return err
}

// addMounts fills ServerSpec.mounts (D19) with the server's effective
// mounts on srv's node and egg (the target node for a transfer), sorted by
// name, at most MaxServerMounts. A row that is not effective is dropped and
// logged; the daemon re-validates every entry (D16, D31–D34).
func (s *Service) addMounts(ctx context.Context, tx pgx.Tx, spec *daemonv1.ServerSpec, srv Server) error {
	all, err := s.Infra.AllMounts(ctx, tx)
	if err != nil {
		return err
	}
	enabled, err := enabledRows(ctx, tx, srv.ID)
	if err != nil {
		return err
	}
	for _, m := range all {
		row, on := enabled[m.ID]
		if !on {
			continue
		}
		if !effective(m, row.by, srv.NodeID, srv.EggID) {
			s.Logger.WarnContext(ctx, "mount dropped from the server spec: it no longer applies to the server's node, egg or user",
				"server_id", srv.ID, "node_id", srv.NodeID, "mount_id", m.ID)
			continue
		}
		if len(spec.Mounts) >= infra.MaxServerMounts {
			s.Logger.WarnContext(ctx, "mount dropped from the server spec: the server has more than 32 effective mounts",
				"server_id", srv.ID, "mount_id", m.ID)
			continue
		}
		spec.Mounts = append(spec.Mounts, &daemonv1.Mount{MountId: m.ID, SourcePath: m.SourcePath, TargetPath: m.TargetPath, ReadOnly: m.ReadOnly})
	}
	if n := proto.Size(&daemonv1.GetServerResponse{Server: spec, NodeSettings: ProtoSettings(infra.Settings{})}); n+NodeSettingsReserveBytes > MaxSpecBytes {
		return fmt.Errorf("servers: spec of %s with its mounts is %d bytes, over %s", srv.ID, n, units.Bound(MaxSpecBytes))
	}
	return nil
}
