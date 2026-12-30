package application

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// ListDatabases is A38.
func (h *Handler) ListDatabases(ctx context.Context, call *core.Call) (core.Reply, error) {
	server, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return core.Reply{}, err
	}
	list, err := h.Databases.ListDatabases(ctx, call.Subject, server, true)
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.databaseItems(ctx, call, call.Query.Include, list)
	if err != nil {
		return core.Reply{}, err
	}
	data, err := databaseList(call, items, keys(items))
	return core.Reply{Body: compat.ApplicationDatabaseList{Data: data}}, err
}

// GetDatabase is A39.
func (h *Handler) GetDatabase(ctx context.Context, call *core.Call) (core.Reply, error) {
	server, id, err := h.databaseOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	item, err := h.database(ctx, call, server, id)
	return core.Reply{Body: compat.ApplicationDatabaseItem{Attributes: item}}, err
}

// CreateDatabase is A40. It answers when the database is there (D30).
func (h *Handler) CreateDatabase(ctx context.Context, call *core.Call) (core.Reply, error) {
	server, err := h.nativeID(ctx, call, identity.Server, "server")
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Databases.MayManageServer(ctx, call.Subject, server); err != nil {
		return core.Reply{}, err
	}
	in, err := core.Decode[compat.ApplicationDatabaseRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	host, ok, err := h.Identity.NativeID(ctx, identity.DatabaseHost, in.Host.Value)
	if err != nil {
		return core.Reply{}, err
	}
	// A host for other nodes only looks like none, also while the request would
	// have to wait.
	if ok {
		ok, err = h.Databases.HostTakesServer(ctx, call.Subject, server, host)
	}
	if err != nil {
		return core.Reply{}, err
	}
	if !ok {
		return core.Reply{}, core.Refuse(unknownNumber("host"))
	}
	done, err := h.Wait(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	defer done()
	created, err := h.Databases.CreateDatabase(ctx, call.Subject, server, databases.CreateInput{HostID: host, Name: in.Database.Value, Remote: in.Remote.Value}, true)
	if err != nil {
		return core.Reply{}, core.RefuseField(err, map[string]string{"/name": "database", "/host_id": "host"})
	}
	if created.CurrentOperationID != nil {
		if err := h.awaitDatabase(ctx, call, server, created.ID, *created.CurrentOperationID); err != nil {
			return core.Reply{}, err
		}
	}
	item, err := h.database(ctx, call, server, created.ID)
	if err != nil {
		return core.Reply{}, err
	}
	if item.MaxConnections != nil && *item.MaxConnections == 0 {
		item.MaxConnections = nil // null in the answer to the creation, 0 in every other
	}
	meta, err := h.resource(ctx, call, item.ID)
	return core.Reply{Body: compat.ApplicationDatabaseCreated{Attributes: item, Meta: meta}}, err
}

// ResetDatabasePassword is A41. It answers when the new password counts (D30).
func (h *Handler) ResetDatabasePassword(ctx context.Context, call *core.Call) (core.Reply, error) {
	server, id, err := h.databaseOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	// First, so that one that the key may not see looks like none, also while
	// the request would have to wait.
	if _, err := h.Databases.GetDatabase(ctx, call.Subject, server, id, true); err != nil {
		return core.Reply{}, err
	}
	done, err := h.Wait(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	defer done()
	operation, err := h.Databases.ChangeDatabase(ctx, call.Subject, server, id, "rotate", true)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.awaitDatabase(ctx, call, server, id, operation.ID)
}

// DeleteDatabase is A42. The database is no longer in an answer from now on,
// also while its host still removes it.
func (h *Handler) DeleteDatabase(ctx context.Context, call *core.Call) (core.Reply, error) {
	server, id, err := h.databaseOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.Databases.ChangeDatabase(ctx, call.Subject, server, id, "delete", true)
	return core.Reply{}, err
}

// databaseOf returns the native IDs of the server and the database in the
// path. That they belong together, the native service checks.
func (h *Handler) databaseOf(ctx context.Context, call *core.Call) (server, database string, err error) {
	if server, err = h.nativeID(ctx, call, identity.Server, "server"); err != nil {
		return "", "", err
	}
	database, err = h.nativeID(ctx, call, identity.Database, "database")
	return server, database, err
}

const (
	// operationWait is how long a request waits for a job (D30), which it
	// looks at every operationPoll.
	operationWait = 30 * time.Second
	operationPoll = 250 * time.Millisecond
)

// awaitDatabase waits until an operation of a database has ended: nil if it
// succeeded, else its error.
func (h *Handler) awaitDatabase(ctx context.Context, call *core.Call, server, database, operation string) error {
	tick := time.NewTicker(operationPoll)
	defer tick.Stop()
	for end := h.Clock.Now().Add(operationWait); ; {
		o, err := h.Databases.GetOperation(ctx, call.Subject, server, database, operation, true)
		if err != nil {
			return err
		}
		switch o.State {
		case "succeeded":
			return nil
		case "failed", "canceled":
			code := apierrors.DatabaseBusy // canceled by a delete meanwhile
			if o.ErrorType != nil {
				code = apierrors.Code(strings.TrimPrefix(*o.ErrorType, "urn:halvo:problem:"))
			}
			return problem.New(code, "")
		}
		if !h.Clock.Now().Before(end) {
			return problem.New(apierrors.OperationPending, "")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// database returns one database of a server.
func (h *Handler) database(ctx context.Context, call *core.Call, server, id string) (compat.ApplicationDatabase, error) {
	d, err := h.Databases.GetDatabase(ctx, call.Subject, server, id, true)
	if err != nil {
		return compat.ApplicationDatabase{}, err
	}
	items, err := h.databaseItems(ctx, call, call.Query.Include, []databases.Database{d})
	if err != nil {
		return compat.ApplicationDatabase{}, err
	}
	item, ok := items[id]
	if !ok {
		return compat.ApplicationDatabase{}, errNotFound
	}
	return item, nil
}

// databaseList are the databases with the native IDs in the order of their
// numbers.
func databaseList(call *core.Call, items map[string]compat.ApplicationDatabase, nativeIDs []string) ([]compat.ApplicationDatabaseItem, error) {
	list, err := pick(call, items, nativeIDs, func(d compat.ApplicationDatabase) int64 { return d.ID })
	out := make([]compat.ApplicationDatabaseItem, len(list))
	for i, d := range list {
		out[i].Attributes = d
	}
	return out, err
}

// applicationDatabases returns databases by their native ID (see Handler),
// without the envelope: it is not the same in an included list.
func (h *Handler) applicationDatabases(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationDatabase, error) {
	var list []databases.Database
	for chunk := range slices.Chunk(distinct(nativeIDs), databases.MaxDatabasesPerRead) {
		found, err := h.Databases.AdminDatabases(ctx, call.Subject, chunk)
		if err != nil {
			return nil, err
		}
		list = slices.AppendSeq(list, maps.Values(found))
	}
	return h.databaseItems(ctx, call, next, list)
}

func (h *Handler) databaseItems(ctx context.Context, call *core.Call, next core.Includes, list []databases.Database) (map[string]compat.ApplicationDatabase, error) {
	var databaseIDs, serverIDs, hosts []string
	for _, d := range list {
		if d.ServerID != nil && d.State != "deleting" {
			databaseIDs, serverIDs, hosts = append(databaseIDs, d.ID), append(serverIDs, *d.ServerID), append(hosts, d.HostID)
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Database, databaseIDs...)
	if err != nil {
		return nil, err
	}
	serverNumbers, err := h.Identity.Assign(ctx, identity.Server, serverIDs...)
	if err != nil {
		return nil, err
	}
	hostNumbers, err := h.Identity.Assign(ctx, identity.DatabaseHost, hosts...)
	if err != nil {
		return nil, err
	}
	hostItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationDatabaseHostItem, error) {
		return h.applicationDatabaseHosts(ctx, call, next, hosts)
	})
	// All of them at once: that is one event in the activity log for each
	// server, not one for each password (TASK-0740). One is missing while no
	// password counts, before the job of its database has ended.
	passwords := once(func(ctx context.Context, _ core.Includes) (map[string]compat.DatabasePasswordItem, error) {
		list, err := h.Databases.AdminDatabasePasswords(ctx, call.Subject, keys(numbers))
		out := make(map[string]compat.DatabasePasswordItem, len(list))
		for id, password := range list {
			out[id] = compat.DatabasePasswordItem{Attributes: compat.DatabasePassword{Password: compat.NewSecret(password.Reveal())}}
		}
		return out, err
	})
	out := make(map[string]compat.ApplicationDatabase, len(databaseIDs))
	for _, d := range list {
		number, ok := numbers[d.ID]
		if !ok {
			continue
		}
		item := compat.ApplicationDatabase{
			ID: number.Number, Server: serverNumbers[*d.ServerID].Number, Host: hostNumbers[d.HostID].Number,
			Database: d.Schema, Username: d.Username, Remote: d.Remote, MaxConnections: new(int64(d.MaxConnections)),
			CreatedAt: d.CreatedAt, UpdatedAt: d.CreatedAt,
		}
		var rel compat.ApplicationDatabaseRelationships
		if rel.Host, err = core.Relate(ctx, next, "host", one(hostItems, d.HostID)); err != nil {
			return nil, err
		}
		// Last, so that hardly anything can refuse the answer after the event.
		if rel.Password, err = core.Relate(ctx, next, "password", one(passwords, d.ID)); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationDatabaseRelationships{}) {
			item.Relationships = &rel
		}
		out[d.ID] = item
	}
	return out, nil
}
