package servers

import (
	"context"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
)

// SPEC-0008 D6 (TASK-0072): the servers module records its catalog events
// through the Recorder in the change's transaction. A nil Recorder (unit
// tests without the app) records nothing.

func (s *Service) record(ctx context.Context, tx pgx.Tx, ev genactivity.Event) error {
	if s.Recorder == nil {
		return nil
	}
	return s.Recorder.Record(ctx, tx, ev)
}

// recordServer records a server-scope event of srv by subj (actor_is_admin
// per D4).
func (s *Service) recordServer(ctx context.Context, tx pgx.Tx, subj authz.Subject, srv Server, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	if s.Recorder == nil {
		return nil
	}
	base, err := activity.ServerOrigin(ctx, tx, subj, srv.ID, srv.OwnerID)
	if err != nil {
		return err
	}
	return s.record(ctx, tx, activity.With(base, name, props, subjects...))
}

// recordAdmin records an admin-scope event by subj. serverID, if set, is
// stored as the event's server (global webhook payloads name it).
func (s *Service) recordAdmin(ctx context.Context, tx pgx.Tx, subj authz.Subject, serverID string, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) error {
	ev := activity.With(activity.Origin(ctx, subj), name, props, subjects...)
	ev.ServerID = serverID
	return s.record(ctx, tx, ev)
}

func serverSubject(id string) genactivity.Subject { return genactivity.Subject{Type: "server", ID: id} }

func subject(typ, id string) genactivity.Subject { return genactivity.Subject{Type: typ, ID: id} }

// recordAllocation records a server:allocation.* event of a; changed is
// set for server:allocation.update only.
func (s *Service) recordAllocation(ctx context.Context, tx pgx.Tx, subj authz.Subject, srv Server, name genactivity.Name, a infra.Allocation, changed []string) error {
	p := map[string]any{"ip": a.IP, "port": int64(a.Port)}
	if name == genactivity.ServerAllocationUpdate {
		p["changed"] = changed
	}
	return s.recordServer(ctx, tx, subj, srv, name, p, subject("allocation", a.ID))
}
