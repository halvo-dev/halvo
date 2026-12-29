package servers

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
)

// A mount seen from its own side, as the compatible API shows it (SPEC-0016
// A58 to A71; TASK-0529): its servers, and changes of a single server, node or
// egg that keep what another request changed at the same time.

// MaxMountServers bounds the servers of one AddMountServers: they are all
// locked in one transaction.
const MaxMountServers = 100

// ErrMountInUse refuses to delete a mount that a server has.
var ErrMountInUse = problem.New(apierrors.Conflict, "A server has this mount.")

// errMountLeavesServer refuses a first node or egg that would take the mount
// away from a server: until then the mount was allowed everywhere.
var errMountLeavesServer = problem.New(apierrors.Conflict, "A server on another node or with another egg has this mount and would lose it.")

// MountServers returns the IDs of the servers that have a mount
// (admin.mounts.read), in ID order and only those on the nodes on which subj
// holds admin.servers.read.
func (s *Service) MountServers(ctx context.Context, subj authz.Subject, mountID string) ([]string, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsRead); err != nil {
		return nil, err
	}
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	m, err := s.Infra.GetMount(ctx, nil, mountID, "")
	if err != nil {
		return nil, err
	}
	filter, args := authz.NodeFilterSQL(scope, "s.node_id", 2)
	rows, err := s.Pool.Query(ctx, `SELECT s.id, s.node_id, coalesce(s.egg_id, ''), sm.enabled_by
 FROM servers.server_mounts sm JOIN servers.servers s ON s.id = sm.server_id
 WHERE sm.mount_id = $1 AND s.deletion_state IS DISTINCT FROM 'forced' AND `+filter+` ORDER BY s.id`, append([]any{m.ID}, args...)...)
	if err != nil {
		return nil, dbErr("servers of a mount", err)
	}
	out := []string{}
	var id, node, egg, by string
	if _, err := pgx.ForEachRow(rows, []any{&id, &node, &egg, &by}, func() error {
		if effective(m, by, node, egg) {
			out = append(out, id)
		}
		return nil
	}); err != nil {
		return nil, dbErr("servers of a mount", err)
	}
	return out, nil
}

// AddMountServers enables a mount on at most MaxMountServers servers, all or
// none of them. The rules are those of SetServerMounts for each server, whose
// other mounts stay.
func (s *Service) AddMountServers(ctx context.Context, subj authz.Subject, mountID string, serverIDs []string) error {
	return s.changeMountServers(ctx, subj, mountID, serverIDs, true)
}

// RemoveMountServer disables a mount on a server, whose other mounts stay. A
// server without the mount stays as it is.
func (s *Service) RemoveMountServer(ctx context.Context, subj authz.Subject, mountID, serverID string) error {
	return s.changeMountServers(ctx, subj, mountID, []string{serverID}, false)
}

func (s *Service) changeMountServers(ctx context.Context, subj authz.Subject, mountID string, serverIDs []string, enable bool) error {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return err
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(serverIDs)))
	if len(sorted) > MaxMountServers {
		return problem.Validation(problem.Field("/server_ids", apierrors.ValidationFailed))
	}
	for _, id := range sorted {
		if err := s.adminServerCheck(ctx, subj, permissions.AdminServersRead, id); err != nil {
			return err
		}
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		mounts, err := s.Infra.MountsByID(ctx, tx, []string{mountID})
		if err != nil {
			return err
		}
		m, ok := mounts[mountID]
		if !ok {
			return infra.ErrMountNotFound
		}
		// All servers are locked, in ID order, before the first one changes.
		list := make([]Server, 0, len(sorted))
		for _, id := range sorted {
			cur, err := s.lockAndLoad(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersRead); err != nil {
				return err
			}
			list = append(list, cur)
		}
		if err := adminDecision(nodescope.Independent(uncached{ctx}, s.lockedCheck(ctx, tx).az, subj, permissions.AdminMountsManage)); err != nil {
			return err
		}
		for _, cur := range list {
			if err := s.changeMountServer(ctx, tx, subj, m, cur, enable); err != nil {
				return err
			}
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// changeMountServer enables or disables m on the locked server cur for an
// admin.
func (s *Service) changeMountServer(ctx context.Context, tx pgx.Tx, subj authz.Subject, m infra.Mount, cur Server, enable bool) error {
	if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
		return err
	}
	if cur.DeletionState != nil {
		return errDeleting
	}
	have, err := s.effectiveMounts(ctx, tx, cur.ID, cur.NodeID, cur.EggID)
	if err != nil {
		return err
	}
	on := slices.ContainsFunc(have, func(o infra.Mount) bool { return o.ID == m.ID })
	change := genactivity.AdminServerMountsProperties{Removed: 1}
	if enable {
		change = genactivity.AdminServerMountsProperties{Added: 1}
		if !m.Fits(cur.NodeID, cur.EggID) {
			return problem.New(apierrors.MountNotAllowed, fmt.Sprintf("The mount %q is not allowed for this server's node or egg.", m.Name))
		}
		targets, err := s.mountTargetsOf(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		if err := targets.check(m); err != nil {
			return err
		}
		if !on {
			if len(have) >= infra.MaxServerMounts {
				return problem.New(apierrors.MountInvalid, "The server has the maximum of 32 mounts.")
			}
			if err := checkOverlaps(append(have, m)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO servers.server_mounts (server_id, mount_id, enabled_by, created_at) VALUES ($1, $2, 'admin', $3)
 ON CONFLICT (server_id, mount_id) DO UPDATE SET enabled_by = 'admin'`, cur.ID, m.ID, s.Clock.Now()); err != nil {
			return dbErr("add mount", err)
		}
	} else if _, err := tx.Exec(ctx, `DELETE FROM servers.server_mounts WHERE server_id = $1 AND mount_id = $2`, cur.ID, m.ID); err != nil {
		return dbErr("remove mount", err)
	}
	if on == enable {
		return nil // the effective set is unchanged
	}
	if _, err := store.New(tx).BumpGeneration(ctx, cur.ID); err != nil {
		return dbErr("bump generation", err)
	}
	p, err := activity.Properties(change)
	if err != nil {
		return err
	}
	return s.recordAdmin(ctx, tx, subj, cur.ID, genactivity.AdminServerMounts, p, serverSubject(cur.ID))
}

// ChangeMountLinks adds and removes single nodes and eggs of a mount
// (admin.mounts.manage) and applies the change to its servers like
// UpdateMount. It keeps a mount from opening or closing by accident, because
// an empty list allows every node or egg: the last entry of a list stays, and
// the first one is refused while the mount would leave a server.
func (s *Service) ChangeMountLinks(ctx context.Context, subj authz.Subject, id string, links infra.MountLinks) (infra.Mount, error) {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return infra.Mount{}, err
	}
	return s.Infra.ChangeMountLinks(ctx, subj, id, links, linkHooks{mountHooks{s}})
}

// linkHooks is mountHooks for ChangeMountLinks.
type linkHooks struct{ mountHooks }

func (h linkHooks) MountChanged(ctx context.Context, tx pgx.Tx, before, after infra.Mount) error {
	firstNode, firstEgg := len(before.NodeIDs) == 0 && len(after.NodeIDs) > 0, len(before.EggIDs) == 0 && len(after.EggIDs) > 0
	if firstNode || firstEgg {
		list, err := lockMountServers(ctx, tx, after.ID)
		if err != nil {
			return err
		}
		for _, srv := range list {
			if srv.Forced {
				continue // gone from the panel, so MountServers does not show it
			}
			for _, node := range srv.Nodes { // also where a transfer takes it
				if effective(before, srv.EnabledBy, node, srv.EggID) && !effective(after, srv.EnabledBy, node, srv.EggID) {
					return errMountLeavesServer
				}
			}
		}
	}
	return h.mountHooks.MountChanged(ctx, tx, before, after)
}

// DeleteUnusedMount is DeleteMount for a mount that no server has
// (admin.mounts.manage); otherwise ErrMountInUse.
func (s *Service) DeleteUnusedMount(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.mountCheck(ctx, subj, permissions.AdminMountsManage); err != nil {
		return err
	}
	return s.Infra.DeleteMount(ctx, subj, id, unusedHooks{mountHooks{s}})
}

// unusedHooks is mountHooks for DeleteUnusedMount.
type unusedHooks struct{ mountHooks }

func (unusedHooks) MountDeleting(ctx context.Context, tx pgx.Tx, m infra.Mount) error {
	list, err := lockMountServers(ctx, tx, m.ID)
	if err != nil {
		return err
	}
	for _, srv := range list {
		// A transfer keeps rows that apply only on the other node.
		if !srv.Forced && (srv.Transfers || srv.effective(m)) {
			return ErrMountInUse
		}
	}
	return nil
}
