package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// A node notices that the database of its panel was restored from an older dump
// when the panel names an event below one that it confirmed (Resume). That works
// only if the node sent an event after the last thing it took from the panel:
// EventAfter makes one if there is none (TASK-0717).
//
// What the node took and still has then is the spec of each server. It can be
// from after the dump, and the panel gives its generation again to another one.
// So the specs are marked, and each server asks the panel once. The settings of
// the node can have a higher revision than those of the panel: they lose it.

// EventAfter makes sure that an event above seq is on its way to the panel. If
// there is none yet, it stores one with the present state of a server, which
// tells the panel nothing new. A node without a server has no such event.
func (s *Store) EventAfter(ctx context.Context, seq uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last, waiting uint64
	if err := s.db.QueryRowContext(ctx, "SELECT seq,(SELECT count(*) FROM events) FROM meta WHERE id=1").Scan(&last, &waiting); err != nil {
		return err
	}
	if last > seq || waiting >= AdmissionLimit {
		return nil
	}
	servers, err := s.readServers(ctx, s.db)
	if err != nil {
		return err
	}
	event, err := presentState(servers)
	if event == nil || err != nil {
		return err
	}
	return s.commit(ctx, nil, nil, event, false)
}

// presentState is the event for the first server that the panel knows by its
// Hello. A server that is up comes first: its event is the smaller one for the
// panel.
func presentState(servers []*Server) (*daemonv1.ServerStateChanged, error) {
	var of *Server
	for _, server := range servers {
		if len(server.Spec) == 0 || server.State == daemonv1.ServerState_SERVER_STATE_UNSPECIFIED {
			continue
		}
		if server.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			of = server
			break
		}
		if of == nil {
			of = server
		}
	}
	if of == nil {
		return nil, nil
	}
	spec, err := of.ServerSpec()
	if err != nil {
		return nil, err
	}
	return &daemonv1.ServerStateChanged{ServerId: of.ID, State: of.State, ObservedGeneration: spec.GetGeneration(), OccurredAt: timestamppb.Now()}, nil
}

// Adopt gives the server a spec that the panel sent when the store had noticed
// this many restores (Restores).
func (s *Server) Adopt(spec []byte, restores uint64) {
	s.Spec, s.SpecStale, s.restores = spec, false, restores
}

// Restores counts the restores of the panel that were noticed since the store
// was opened. Who asks the panel for a spec reads it before.
func (s *Store) Restores() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restores
}

// SpecStale reports whether the panel was restored since the server got its spec.
func (s *Store) SpecStale(server *Server) bool {
	return len(server.Spec) > 0 && (server.SpecStale || server.restores < s.Restores())
}

// PanelRestored marks the spec of every server, lets the next settings of the
// node count, and starts the revocation log again (RestartRevocations). All of it
// is one transaction: the stored revision can be the only thing that shows the
// restore, so nothing would do the rest later. A server that is just being
// changed keeps the mark with its next commit.
func (s *Store) PanelRestored(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.markSpecs(ctx, tx); err != nil {
		return err
	}
	if err = forgetSettingsRevision(ctx, tx); err != nil {
		return err
	}
	if err = restartRevocations(ctx, tx, s.epoch); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.restores++
	return nil
}

// forgetSettingsRevision takes the revision from the stored settings of the
// node: the next ones of the panel count, whatever their revision is. Until then
// the stored values stay in force.
func forgetSettingsRevision(ctx context.Context, tx *sql.Tx) error {
	settings, err := readNodeSettings(ctx, tx)
	if err != nil || settings.GetSettingsRevision() == 0 {
		return err
	}
	settings.SettingsRevision = 0
	return writeNodeSettings(ctx, tx, settings)
}

func (s *Store) markSpecs(ctx context.Context, tx *sql.Tx) error {
	servers, err := s.readServers(ctx, tx)
	if err != nil {
		return err
	}
	for _, server := range servers {
		if len(server.Spec) == 0 || server.SpecStale {
			continue
		}
		server.SpecStale = true
		data, err := json.Marshal(server)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE servers SET data=? WHERE id=?", data, server.ID); err != nil {
			return err
		}
	}
	return nil
}
