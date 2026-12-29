package store

import (
	"context"
	"database/sql"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

// The panel confirms the events of a node with a number, and the store deletes
// them. If the database of the panel is restored from an older dump, its number
// goes back. It then refuses the next event of the node as a gap, on every
// connection, and nobody has the events in between any more. So the events that
// are left go on from the number of the panel. What the lost ones said about the
// servers is in Hello, which has the present state of all of them.
//
// Within an enrollment only a restored panel can name a number below one that it
// confirmed: it confirms an event after its transaction.

// sequence is one numbered queue of events with the statements for it.
type sequence struct {
	cursor, list, clear, insert, set string
	// number returns the stored event with another number.
	number func(data []byte, seq uint64) ([]byte, error)
}

var stateEvents = sequence{
	cursor: "SELECT ack FROM meta WHERE id=1",
	list:   "SELECT data FROM events ORDER BY seq",
	clear:  "DELETE FROM events",
	insert: "INSERT INTO events VALUES (?,?)",
	set:    "UPDATE meta SET seq=?,ack=? WHERE id=1",
	number: func(data []byte, seq uint64) ([]byte, error) {
		var event daemonv1.ServerStateChanged
		if err := proto.Unmarshal(data, &event); err != nil {
			return nil, err
		}
		event.Seq = seq
		return proto.Marshal(&event)
	},
}

var operationEvents = sequence{
	cursor: "SELECT ack FROM operation_meta WHERE id=1",
	list:   "SELECT data FROM operation_events ORDER BY seq",
	clear:  "DELETE FROM operation_events",
	insert: "INSERT INTO operation_events VALUES (?,?)",
	set:    "UPDATE operation_meta SET seq=?,ack=? WHERE id=1",
	number: func(data []byte, seq uint64) ([]byte, error) {
		var event daemonv1.OperationEvent
		if err := proto.Unmarshal(data, &event); err != nil {
			return nil, err
		}
		event.Seq = seq
		return proto.Marshal(&event)
	},
}

// Resume takes the number of the last event that the panel has, from its answer
// to Hello. It reports whether the panel went back.
func (s *Store) Resume(ctx context.Context, epoch, seq uint64) (bool, error) {
	back, err := s.goBack(ctx, stateEvents, epoch, seq)
	if back || err != nil {
		return back, err
	}
	return false, s.Ack(ctx, epoch, seq)
}

// ResumeOperations is Resume for the events of the operations. Hello has no
// number for them: the panel answers every event with the number of the last one
// it has, also when it does not take the event. If it went back, the events have
// to be sent again from seq+1 on.
func (s *Store) ResumeOperations(ctx context.Context, epoch, seq uint64) (bool, error) {
	back, err := s.goBack(ctx, operationEvents, epoch, seq)
	if back || err != nil {
		return back, err
	}
	return false, s.AckOperation(ctx, epoch, seq)
}

// goBack gives the events that are left the numbers from seq+1 on, all of them
// or none, if seq is below the last confirmed number.
func (s *Store) goBack(ctx context.Context, q sequence, epoch, seq uint64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return false, runtime.Failure("node_auth_failed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var ack uint64
	if err = tx.QueryRowContext(ctx, q.cursor).Scan(&ack); err != nil || seq >= ack {
		return false, err
	}
	left, err := readData(ctx, tx, q.list)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, q.clear); err != nil {
		return false, err
	}
	last := seq
	for _, data := range left {
		last++
		if data, err = q.number(data, last); err != nil {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, q.insert, last, data); err != nil {
			return false, err
		}
	}
	if _, err = tx.ExecContext(ctx, q.set, last, seq); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func readData(ctx context.Context, tx *sql.Tx, list string) ([][]byte, error) {
	rows, err := tx.QueryContext(ctx, list)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][]byte
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, rows.Err()
}
