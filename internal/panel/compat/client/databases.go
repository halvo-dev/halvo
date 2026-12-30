package client

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A database is created and gets a new password in the background, and the
// clients expect the result in the answer: a request waits for it for at most
// operationWait (SPEC-0016 D30) and looks every operationPause.
const (
	operationWait  = 30 * time.Second
	operationPause = 500 * time.Millisecond
)

// The states of a database that is on its way out: for the clients it is gone
// as soon as its deletion was accepted.
const (
	databaseReady    = "ready"
	databaseDeleting = "deleting"
)

// The states in which an operation has ended.
const (
	operationSucceeded = "succeeded"
	operationFailed    = "failed"
	operationCanceled  = "canceled"
)

// ListDatabases is C24, GET /api/client/servers/{server}/databases.
func (h *Handler) ListDatabases(ctx context.Context, call *core.Call) (core.Reply, error) {
	list, err := h.Databases.ListDatabases(ctx, call.Subject, call.Server.ID, false)
	if err != nil {
		return core.Reply{}, err
	}
	nativeIDs := make([]string, 0, len(list))
	for _, d := range list {
		nativeIDs = append(nativeIDs, d.ID)
	}
	assigned, err := h.Identity.Assign(ctx, identity.Database, nativeIDs...)
	if err != nil {
		return core.Reply{}, err
	}
	out := compat.ClientDatabaseList{Data: []compat.ClientDatabaseItem{}}
	for _, d := range list {
		if d.State == databaseDeleting {
			continue
		}
		item := databaseItem(d, assigned[d.ID])
		password, err := core.Relate(ctx, call.Query.Include.On(call.Server), "password", func(ctx context.Context, _ core.Includes) (compat.DatabasePasswordItem, error) {
			if d.State != databaseReady {
				return compat.DatabasePasswordItem{}, core.ErrWithheld // there is none to log in with yet
			}
			return h.databasePassword(ctx, call, d.ID)
		})
		if err != nil {
			return core.Reply{}, err
		}
		if password != nil {
			item.Attributes.Relationships = &compat.ClientDatabaseRelationships{Password: password}
		}
		out.Data = append(out.Data, item)
	}
	return core.Reply{Body: out}, nil
}

// CreateDatabase is C25, POST /api/client/servers/{server}/databases.
func (h *Handler) CreateDatabase(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.ClientDatabaseRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	done, err := h.Wait(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	defer done()
	started, err := h.Databases.StartCreate(ctx, call.Subject, call.Server.ID, databases.CreateInput{Name: in.Database.Value, Remote: in.Remote.Value})
	if err != nil {
		return core.Reply{}, core.RefuseField(err, map[string]string{"/name": "database", "/remote": "remote"})
	}
	created, err := h.finished(ctx, call, started)
	if err != nil {
		return core.Reply{}, err
	}
	// The answer to a creation names no limit where the later ones say 0.
	if n := created.Attributes.MaxConnections; n != nil && *n == 0 {
		created.Attributes.MaxConnections = nil
	}
	return core.Reply{Body: created}, nil
}

// RotateDatabasePassword is C26, POST /api/client/servers/{server}/databases/{database}/rotate-password.
func (h *Handler) RotateDatabasePassword(ctx context.Context, call *core.Call) (core.Reply, error) {
	nativeID, err := h.databaseOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	if err := h.Databases.CheckRotation(ctx, call.Subject, call.Server.ID, nativeID); err != nil {
		return core.Reply{}, err // before the wait, which tells that there is one
	}
	done, err := h.Wait(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	defer done()
	started, err := h.Databases.StartRotation(ctx, call.Subject, call.Server.ID, nativeID)
	if err != nil {
		return core.Reply{}, err
	}
	rotated, err := h.finished(ctx, call, started)
	return core.Reply{Body: rotated}, err
}

// DeleteDatabase is C27, DELETE /api/client/servers/{server}/databases/{database}.
// The answer comes when the deletion is accepted: it goes on, and is tried
// again, without the client.
func (h *Handler) DeleteDatabase(ctx context.Context, call *core.Call) (core.Reply, error) {
	nativeID, err := h.databaseOf(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.Databases.ChangeDatabase(ctx, call.Subject, call.Server.ID, nativeID, "delete", false)
	return core.Reply{}, err
}

// databaseOf is the native ID of the database that the path names: a random
// identifier for clients of Pterodactyl, a number for those of Pelican. The
// native service decides whether it is one of the server.
func (h *Handler) databaseOf(ctx context.Context, call *core.Call) (string, error) {
	if call.Dialect == compat.Pelican {
		return h.nativeID(ctx, identity.Database, call.Params["database"])
	}
	id, ok, err := h.Identity.ByShort(ctx, identity.Database, call.Params["database"])
	if err != nil {
		return "", err
	}
	if !ok {
		return "", problem.New(apierrors.NotFound, "")
	}
	return id, nil
}

// finished waits for an operation and answers with its database and the
// password, which is there only for a key that may read it. What takes longer
// than the wait goes on; the client learns that with operation_pending.
func (h *Handler) finished(ctx context.Context, call *core.Call, started databases.Started) (compat.ClientDatabaseItem, error) {
	var none compat.ClientDatabaseItem
	deadline := h.Clock.Now().Add(operationWait)
	for range operationWait / operationPause {
		progress, err := h.Databases.ProgressOf(ctx, call.Subject, started)
		if err != nil {
			return none, err
		}
		switch progress.State {
		case operationSucceeded:
			return h.databaseWithPassword(ctx, call, progress.Database)
		case operationFailed, operationCanceled:
			return none, operationError(progress)
		}
		now := h.Clock.Now()
		if !now.Before(deadline) {
			break
		}
		if err := h.Servers.WaitFloor(ctx, now, operationPause); err != nil {
			return none, err
		}
	}
	return none, problem.New(apierrors.OperationPending, "")
}

// operationError is the problem of an operation that did not succeed.
func operationError(p databases.Progress) error {
	if p.ErrorType != nil {
		if _, name, ok := strings.Cut(*p.ErrorType, "urn:halvo:problem:"); ok {
			if _, known := apierrors.Describe(apierrors.Code(name)); known {
				return problem.New(apierrors.Code(name), "")
			}
		}
	}
	return problem.New(apierrors.DatabaseBusy, "") // a deletion came in between
}

func (h *Handler) databaseWithPassword(ctx context.Context, call *core.Call, d databases.Database) (compat.ClientDatabaseItem, error) {
	assigned, err := h.Identity.Assign(ctx, identity.Database, d.ID)
	if err != nil {
		return compat.ClientDatabaseItem{}, err
	}
	item, password := databaseItem(d, assigned[d.ID]), compat.Withheld[compat.DatabasePasswordItem]()
	err = call.Require(ctx, permissions.ServerDatabasesViewPassword)
	if err == nil {
		var shown compat.DatabasePasswordItem
		if shown, err = h.databasePassword(ctx, call, d.ID); err == nil {
			password = compat.Included(shown)
		}
	}
	if err != nil && !errors.Is(err, core.ErrWithheld) && problem.CodeOf(err) != apierrors.Forbidden {
		return compat.ClientDatabaseItem{}, err
	}
	item.Attributes.Relationships = &compat.ClientDatabaseRelationships{Password: password}
	return item, nil
}

// databasePassword reads a password through the native service, which asks for
// server.databases.view_password again. A database that is busy since the list
// was read has none to show.
func (h *Handler) databasePassword(ctx context.Context, call *core.Call, nativeID string) (compat.DatabasePasswordItem, error) {
	password, err := h.Databases.DatabasePassword(ctx, call.Subject, call.Server.ID, nativeID)
	if code := problem.CodeOf(err); code == apierrors.DatabaseBusy || code == apierrors.NotFound {
		return compat.DatabasePasswordItem{}, core.ErrWithheld
	}
	if err != nil {
		return compat.DatabasePasswordItem{}, err
	}
	return compat.DatabasePasswordItem{Attributes: compat.DatabasePassword{Password: compat.NewSecret(password.Reveal())}}, nil
}

func databaseItem(d databases.Database, id identity.ID) compat.ClientDatabaseItem {
	limit := int64(d.MaxConnections)
	return compat.ClientDatabaseItem{Attributes: compat.ClientDatabase{
		IDPterodactyl: id.Short, IDPelican: id.Number,
		Host: compat.DatabaseAddress{Address: d.HostAddress, Port: d.Port},
		Name: d.Schema, Username: d.Username, ConnectionsFrom: d.Remote, MaxConnections: &limit,
	}}
}
