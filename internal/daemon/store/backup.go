package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"google.golang.org/protobuf/proto"
)

// BackupAttempt contains no command credentials. Result is a serialized,
// secret-free CommandResult, written before any terminal report is sent.
type BackupAttempt struct {
	ID, RepositoryID, LeaseID string
	Epoch                     uint64
	Deadline                  time.Time
	Fenced                    bool
	Result                    []byte
	// LeaseEndKind records execution's terminal classification before
	// fencing/settlement can cross its deadline. Zero denotes older attempts.
	LeaseEndKind daemonv1.LeaseEventKind `json:",omitempty"`
	// ExitStatus is the kernel wait status, including a terminating signal;
	// ExitCode is also sent in a failed backup's receipt (D107).
	ExitCode   *int    `json:",omitempty"`
	ExitStatus *uint32 `json:",omitempty"`
	// Export marks a download that waits for an export file (SPEC-0006
	// D124): after a restart it ends as operation_interrupted.
	Export bool `json:",omitempty"`
}

// progressLimit is the number of unacknowledged operation events from which on
// further export progress is dropped. The first progress of a download comes
// with its command and is never dropped.
const progressLimit = 256

const backupSchema = `CREATE TABLE IF NOT EXISTS backup_repositories (id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS operation_meta (id INTEGER PRIMARY KEY CHECK(id=1),epoch INTEGER NOT NULL,seq INTEGER NOT NULL,ack INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS operation_events (seq INTEGER PRIMARY KEY,data BLOB NOT NULL);`

func (s *Store) RegisterBackupRepository(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO backup_repositories VALUES (?)", id)
	return err
}

// UnregisterBackupRepository forgets a node-local repository whose
// directory was removed (a reverted or failed transfer's repository), so
// later management commands for it are refused as another node's.
func (s *Store) UnregisterBackupRepository(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM backup_repositories WHERE id=?", id)
	return err
}
func (s *Store) BackupRepositories(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM backup_repositories ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) initializeBackups(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, backupSchema+backupExportsSchema); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO operation_meta VALUES (1,?,0,0)", s.epoch); err != nil {
		return err
	}
	var epoch uint64
	if err := s.db.QueryRowContext(ctx, "SELECT epoch FROM operation_meta WHERE id=1").Scan(&epoch); err != nil {
		return err
	}
	if epoch > s.epoch {
		return errors.New("store: operation epoch moved backwards")
	}
	if epoch == s.epoch {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "DELETE FROM operation_events"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE operation_meta SET epoch=?,seq=0,ack=0 WHERE id=1", s.epoch); err != nil {
		return err
	}
	return tx.Commit()
}

// CommitOperation atomically journals the attempt and its lease proof in the
// independent D96 sequence. No state-event acknowledgment can remove it.
func (s *Store) CommitOperation(ctx context.Context, c *Command, event *daemonv1.OperationEvent) error {
	return s.CommitOperations(ctx, c, event)
}

// CommitOperations keeps a stream outcome and its terminal lease proof atomic.
func (s *Store) CommitOperations(ctx context.Context, c *Command, events ...*daemonv1.OperationEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, event := range events {
		if event != nil {
			var count int
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM operation_events").Scan(&count); err != nil {
				return err
			}
			lease := event.GetLease()
			terminal := event.GetDownload() != nil || event.GetExportReady() != nil || lease != nil && lease.GetProcessEnded() && (lease.GetKind() == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED || lease.GetKind() == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE)
			if c == nil && event.GetExportProgress() != nil && count >= progressLimit {
				// Only informative: a node without its panel must not fill
				// the buffer every command needs with it.
				event = nil
			} else if count >= EventLimit && lease.GetKind() == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED {
				// A full partition buffer must not prevent fencing or startup.
				// STARTED already carries the immutable hard deadline; skip a
				// redundant renewal without changing sequence/ack semantics.
				event = nil
			} else if count >= EventLimit && !terminal {
				return runtime.Failure("event_buffer_full")
			}
		}
		if event != nil {
			if err = tx.QueryRowContext(ctx, "UPDATE operation_meta SET seq=seq+1 WHERE id=1 RETURNING seq").Scan(&event.Seq); err != nil {
				return err
			}
			event.Epoch = s.epoch
			b, e := proto.Marshal(event)
			if e != nil {
				return e
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO operation_events VALUES (?,?)", event.Seq, b); err != nil {
				return err
			}
		}
	}
	if c != nil {
		if err = writeCommand(ctx, tx, c); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) OperationEvents(ctx context.Context, after uint64, limit int) ([]*daemonv1.OperationEvent, error) {
	if limit < 1 || limit > 128 {
		return nil, errors.New("store: invalid operation page")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT data FROM operation_events WHERE seq>? ORDER BY seq LIMIT ?", after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*daemonv1.OperationEvent
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		e := new(daemonv1.OperationEvent)
		if err = proto.Unmarshal(b, e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AckOperation(ctx context.Context, epoch, seq uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return runtime.Failure("node_auth_failed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var last, ack uint64
	if err = tx.QueryRowContext(ctx, "SELECT seq,ack FROM operation_meta WHERE id=1").Scan(&last, &ack); err != nil {
		return err
	}
	if seq > last {
		return fmt.Errorf("store: operation ack exceeds last event")
	}
	if seq <= ack {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM operation_events WHERE seq<=?", seq); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE operation_meta SET ack=? WHERE id=1", seq); err != nil {
		return err
	}
	return tx.Commit()
}
