package databases

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
)

// SPEC-0008 D6, D56 (TASK-0072): the databases module records its catalog
// events through the Recorder in the change's transaction. A nil Recorder
// records nothing.

func (s *Service) record(ctx context.Context, tx pgx.Tx, ev genactivity.Event) error {
	if s.Recorder == nil {
		return nil
	}
	return s.Recorder.Record(ctx, tx, ev)
}

// recordDatabase records a server:database.* event of d on host by sub;
// an admin outside the server (createAdminDatabase and its siblings) is
// actor_is_admin (D4, D56).
func (s *Service) recordDatabase(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string, name genactivity.Name, d Database) error {
	if s.Recorder == nil {
		return nil
	}
	base, err := serverOrigin(ctx, tx, sub, server)
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.With(base, name, map[string]any{"schema": d.Schema},
		genactivity.Subject{Type: "database", ID: d.ID}, genactivity.Subject{Type: "database_host", ID: d.HostID}))
}

func serverOrigin(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string) (genactivity.Event, error) {
	var owner string
	if err := tx.QueryRow(ctx, `SELECT owner_id FROM servers.servers WHERE id=$1`, server).Scan(&owner); err != nil {
		return genactivity.Event{}, err
	}
	return activity.ServerOrigin(ctx, tx, sub, server, owner)
}

// maxViewedNames is how many databases a server:database.view-password event
// names (max_items of its schemas); its count has all of them.
const maxViewedNames = 20

// recordViewed records that sub reads the passwords of these databases of one
// server (TASK-0740, TASK-0743). Without a Recorder it fails: nobody reads a password
// unseen.
func (s *Service) recordViewed(ctx context.Context, tx pgx.Tx, sub authz.Subject, server string, list []Database) error {
	if s.Recorder == nil {
		return errors.New("databases: no activity recorder for the read of a password")
	}
	ev, err := serverOrigin(ctx, tx, sub, server)
	if err != nil {
		return err
	}
	named := list[:min(len(list), maxViewedNames)]
	schemas, subjects := make([]string, len(named)), make([]genactivity.Subject, len(named))
	for i, d := range named {
		schemas[i], subjects[i] = d.Schema, genactivity.Subject{Type: "database", ID: d.ID}
	}
	return s.record(ctx, tx, activity.With(ev, genactivity.ServerDatabaseViewPassword, map[string]any{"schemas": schemas, "count": len(list)}, subjects...))
}

// recordAdmin records an admin-scope event by sub.
func (s *Service) recordAdmin(ctx context.Context, tx pgx.Tx, sub authz.Subject, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	return s.record(ctx, tx, activity.With(activity.Origin(ctx, sub), name, props, subjects...))
}

func hostSubject(id string) genactivity.Subject {
	return genactivity.Subject{Type: "database_host", ID: id}
}

// hostChanged names the host fields next changes against cur (D3: never a
// value; a new admin password is named, not shown).
func hostChanged(cur, next HostInput) []string {
	access := func(h HostInput) string {
		raw, _ := json.Marshal(h.ContainerAccess) //nolint:errchkjson // plain generated struct
		return string(raw)
	}
	return activity.Changed(activity.Field("name", cur.Name != next.Name), activity.Field("host", cur.Host != next.Host),
		activity.Field("port", cur.Port != next.Port), activity.Field("display_address", cur.DisplayAddress != next.DisplayAddress),
		activity.Field("admin_user", cur.AdminUser != next.AdminUser), activity.Field("admin_password", !next.Password.IsZero()),
		activity.Field("max_databases", !eqInt32(cur.MaxDatabases, next.MaxDatabases)), activity.Field("tls_mode", cur.TLSMode != next.TLSMode),
		activity.Field("ca_pem", !sameCA(cur.CAPEM, next.CAPEM)), activity.Field("allow_private_network", cur.AllowPrivate != next.AllowPrivate),
		activity.Field("node_ids", !slices.Equal(sortedCopy(cur.NodeIDs), sortedCopy(next.NodeIDs))),
		activity.Field("container_access", access(cur) != access(next)))
}

func eqInt32(a, b *int32) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}
