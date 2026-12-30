package servers

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Reads of many servers at once for the compatible application API
// (SPEC-0016 D32, TASK-0528). The number of statements does not depend on the
// number of servers, only on the number of their eggs.

// MaxAdminRecords bounds AdminRecords, where an answer has the definition of the
// egg and all variables of each server, and AdminMembers.
const MaxAdminRecords = 100

// AdminRecord is a server with what its egg and its node add to it.
type AdminRecord struct {
	// Server has the fields of its row and Lifecycle, IOWeight, BackupLimit,
	// DatabaseLimit and Transferring. While a resource update is open, Limits,
	// CPU and IOWeight are the requested ones.
	Server     Server
	Definition format.Definition
	// Image is the image that the server runs, Argv its startup, unrendered: one
	// line if the egg is in shell mode.
	Image    string
	Argv     []string
	Values   map[string]secret.Secret // of every variable of the egg
	NodeTags []string
}

// AdminRecords returns the servers with these IDs that the caller may read
// (admin.servers.read), all as of one moment. A server that does not exist, is
// removed by force or is on a node outside the grant is left out.
func (s *Service) AdminRecords(ctx context.Context, subj authz.Subject, serverIDs []string) (map[string]AdminRecord, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	if len(serverIDs) > MaxAdminRecords {
		return nil, fmt.Errorf("servers: %d servers in one read, at most %d", len(serverIDs), MaxAdminRecords)
	}
	out := make(map[string]AdminRecord, len(serverIDs))
	err = db.InReadSnapshot(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := store.New(tx).GetServersByIDs(ctx, serverIDs)
		if err != nil {
			return dbErr("admin records", err)
		}
		var known, eggIDs, nodeIDs []string
		list := make([]Server, 0, len(rows))
		for _, r := range rows {
			srv := fromRow(store.ListServersByOwnerRow(r))
			if !scope.Covers(srv.NodeID) || srv.DeletionState != nil && *srv.DeletionState == DeletionForced {
				continue
			}
			list = append(list, srv)
			known, eggIDs, nodeIDs = append(known, srv.ID), append(eggIDs, srv.EggID), append(nodeIDs, srv.NodeID)
		}
		facts, err := viewFacts(ctx, tx, known)
		if err != nil {
			return err
		}
		transferring, err := transferstate.ActiveSet(ctx, tx, known)
		if err != nil {
			return err
		}
		open, err := openUpdates(ctx, tx, known)
		if err != nil {
			return err
		}
		weights, err := openIOWeights(ctx, tx, known...)
		if err != nil {
			return err
		}
		values, err := storedVariables(ctx, tx, known)
		if err != nil {
			return err
		}
		tags, err := s.Infra.TagsByNode(ctx, tx, nodeIDs)
		if err != nil {
			return err
		}
		defs, err := s.definitions(ctx, tx, eggIDs)
		if err != nil {
			return err
		}
		for _, srv := range list {
			f := facts[srv.ID]
			srv.BackupLimit, srv.DatabaseLimit, srv.Transferring = f.backupLimit, f.databaseLimit, transferring[srv.ID]
			srv.RestoreState, srv.RestoreID, srv.RestoreProgress = f.restoreState, f.restoreID, f.restoreProgress
			srv.Lifecycle, srv.IOWeight, _ = f.runtime.values()
			if u, ok := open[srv.ID]; ok {
				srv = updateServer(srv, u)
			}
			if w, ok := weights[srv.ID]; ok {
				srv.IOWeight = w
			}
			def := defs[srv.EggID]
			rec := AdminRecord{Server: srv, Definition: def, Image: specImage(def, srv), Argv: startupArgv(def, srv),
				Values: make(map[string]secret.Secret, len(def.Variables)), NodeTags: tags[srv.NodeID]}
			for _, v := range def.Variables {
				value, ok := values[srv.ID][v.EnvName]
				if !ok {
					value = secret.New(v.Default)
				}
				rec.Values[v.EnvName] = value
			}
			out[srv.ID] = rec
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// definitions returns the definitions of eggs by ID.
func (s *Service) definitions(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]format.Definition, error) {
	out := map[string]format.Definition{}
	for _, id := range eggIDs {
		if _, ok := out[id]; ok {
			continue
		}
		e, err := s.Eggs.Load(ctx, dbtx, id)
		switch {
		case err == nil:
			out[id] = e.Definition
		case id == eggs.TestServerEggID:
			out[id] = format.TestServer() // as lockedDefinition
		default:
			return nil, err
		}
	}
	return out, nil
}

// openUpdates returns the open resource update of each server that has one.
func openUpdates(ctx context.Context, dbtx db.DBTX, serverIDs []string) (map[string]store.GetResourceUpdateRow, error) {
	rows, err := dbtx.Query(ctx, `SELECT command_id, server_id, node_id, state, outdated, base_generation, new_generation, memory_mib, cpu_percent,
 disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags,
 error_code, requested_at, finished_at, swap_mib, pids, container_settings, spec_sync
FROM servers.resource_updates WHERE server_id = ANY($1::text[]) AND state IN ('pending', 'uncertain')`, serverIDs)
	if err != nil {
		return nil, dbErr("open resource updates", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.GetResourceUpdateRow])
	if err != nil {
		return nil, dbErr("open resource updates", err)
	}
	out := make(map[string]store.GetResourceUpdateRow, len(list))
	for _, u := range list {
		out[u.ServerID] = u
	}
	return out, nil
}

// storedVariables returns the stored values of the variables of servers.
func storedVariables(ctx context.Context, dbtx db.DBTX, serverIDs []string) (map[string]map[string]secret.Secret, error) {
	rows, err := dbtx.Query(ctx, `SELECT server_id, env_name, value FROM servers.server_variables WHERE server_id = ANY($1::text[])`, serverIDs)
	if err != nil {
		return nil, dbErr("variables of servers", err)
	}
	out := map[string]map[string]secret.Secret{}
	var id, name, value string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name, &value}, func() error {
		if out[id] == nil {
			out[id] = map[string]secret.Secret{}
		}
		out[id][name] = secret.New(value)
		return nil
	}); err != nil {
		return nil, dbErr("variables of servers", err)
	}
	return out, nil
}

// AdminIndexItem is what a list of all servers is filtered, sorted and grouped
// by.
type AdminIndexItem struct {
	ID, Name, Description, NodeID, OwnerID, EggID string
	ExternalID                                    *string
	// Image is set if the index was asked for the images.
	Image string
}

// MaxAdminIndex bounds a page of AdminIndex.
const MaxAdminIndex = 1000

// AdminIndexQuery is a page of AdminIndex: the servers behind the ID After, up
// to Limit, and only those of Owners unless it is nil. Images asks for the
// image of each.
type AdminIndexQuery struct {
	After  string
	Limit  int
	Owners []string
	Images bool
}

// AdminIndex returns a page of the servers that the caller may read
// (admin.servers.read), ordered by ID and without the ones removed by force.
// next is the ID to continue after, "" on the last page.
func (s *Service) AdminIndex(ctx context.Context, subj authz.Subject, q AdminIndexQuery) (list []AdminIndexItem, next string, err error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersRead)
	if err != nil {
		return nil, "", adminDecision(err)
	}
	limit := min(max(q.Limit, 1), MaxAdminIndex)
	filter, args := authz.NodeFilterSQL(scope, "node_id", 4)
	err = db.InReadSnapshot(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, name, description, node_id, owner_id, coalesce(egg_id, ''), external_id, coalesce(image_label, ''), custom_image
FROM servers.servers WHERE id > $1 AND deletion_state IS DISTINCT FROM 'forced' AND ($3::text[] IS NULL OR owner_id = ANY($3)) AND `+filter+` ORDER BY id LIMIT $2`,
			append([]any{q.After, limit + 1, q.Owners}, args...)...)
		if err != nil {
			return dbErr("admin index", err)
		}
		var it AdminIndexItem
		var label string
		var custom *string
		var servers []Server
		if _, err := pgx.ForEachRow(rows, []any{&it.ID, &it.Name, &it.Description, &it.NodeID, &it.OwnerID, &it.EggID, &it.ExternalID, &label, &custom}, func() error {
			if it.EggID == "" {
				it.EggID = eggs.TestServerEggID // as fromRow
			}
			list = append(list, it)
			servers = append(servers, Server{EggID: it.EggID, ImageLabel: label, CustomImage: custom})
			return nil
		}); err != nil {
			return dbErr("admin index", err)
		}
		if len(list) > limit {
			list, servers = list[:limit], servers[:limit]
			next = list[limit-1].ID
		}
		if !q.Images {
			return nil
		}
		eggIDs := make([]string, len(list))
		for i := range list {
			eggIDs[i] = list[i].EggID
		}
		defs, err := s.definitions(ctx, tx, eggIDs)
		if err != nil {
			return err
		}
		for i := range list {
			list[i].Image = specImage(defs[list[i].EggID], servers[i])
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return list, next, nil
}

// AdminMember is a membership of a user in a server. Permissions are as stored,
// also one that a subuser cannot have any more and that has no effect.
type AdminMember struct {
	ID, ServerID, UserID string
	Permissions          []permissions.Permission
	CreatedAt, UpdatedAt time.Time
}

// AdminMembers returns the subusers of the servers with these IDs that the
// caller may read. It needs admin.servers.read for the servers and
// admin.users.read for the users.
func (s *Service) AdminMembers(ctx context.Context, subj authz.Subject, serverIDs []string) (map[string][]AdminMember, error) {
	if err := nodescope.Independent(ctx, s.Authz, subj, permissions.AdminUsersRead); err != nil {
		return nil, adminDecision(err)
	}
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminServersRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	if len(serverIDs) > MaxAdminRecords {
		return nil, fmt.Errorf("servers: members of %d servers in one read, at most %d", len(serverIDs), MaxAdminRecords)
	}
	filter, args := authz.NodeFilterSQL(scope, "s.node_id", 2)
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.server_id, m.user_id, m.permissions, m.created_at, m.updated_at
FROM authz.subusers m JOIN servers.servers s ON s.id = m.server_id
WHERE m.server_id = ANY($1::text[]) AND s.deletion_state IS DISTINCT FROM 'forced' AND `+filter+` ORDER BY m.id`, append([]any{serverIDs}, args...)...)
	if err != nil {
		return nil, dbErr("members of servers", err)
	}
	out := map[string][]AdminMember{}
	var m AdminMember
	var stored []string
	if _, err := pgx.ForEachRow(rows, []any{&m.ID, &m.ServerID, &m.UserID, &stored, &m.CreatedAt, &m.UpdatedAt}, func() error {
		m.Permissions = make([]permissions.Permission, len(stored))
		for i, p := range stored {
			m.Permissions[i] = permissions.Permission(p)
		}
		out[m.ServerID] = append(out[m.ServerID], m)
		return nil
	}); err != nil {
		return nil, dbErr("members of servers", err)
	}
	return out, nil
}

// ServerEgg returns the definition of an egg to a caller who may give it to a
// server; need is the permission for that, admin.servers.create or
// admin.servers.startup. It is to find the label of an image or of a startup
// command, not for an answer: reading an egg needs admin.eggs.read.
func (s *Service) ServerEgg(ctx context.Context, subj authz.Subject, need permissions.Permission, eggID string) (format.Definition, error) {
	if err := nodescope.Held(ctx, s.Authz, subj, need); err != nil {
		return format.Definition{}, adminDecision(err)
	}
	e, err := s.Eggs.Load(ctx, s.Pool, eggID)
	return e.Definition, err
}
