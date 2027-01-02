package databases

import (
	"context"
	"strconv"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"
)

// A server lists a killed session until it has cleaned up after it: some
// milliseconds, and longer if it rolls back a transaction. One step of an
// operation waits for that at most killedLimit in total, for all sessions.
const (
	killedLimit = 5 * time.Second
	killedPause = 25 * time.Millisecond
)

// sessions lists every connection of the tenant account. D76: no host
// matching through the panel's DNS; the panel-generated username is unique
// per host (D16), so USER = ? alone selects exactly the account's sessions.
func (r *ddl) sessions(ctx context.Context) ([]uint64, error) {
	rows, err := r.root.QueryContext(ctx, `SELECT ID FROM information_schema.PROCESSLIST WHERE USER=? AND ID<>CONNECTION_ID() ORDER BY ID`, r.d.Username)
	if err != nil {
		return nil, unreachable()
	}
	defer func() { _ = rows.Close() }()
	var ids []uint64
	for rows.Next() {
		var id uint64
		if rows.Scan(&id) != nil {
			return nil, unreachable()
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil {
		return nil, unreachable()
	}
	return ids, nil
}

// Password/account DDL leaves existing sessions alive on both engines. Kill
// the account's sessions after ALTER or DROP USER, before declaring completion.
func (r *ddl) killSessions(ctx context.Context) error {
	left := killedLimit
	for {
		ids, err := r.sessions(ctx)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			if err := r.effect(ctx, "kill_session", "KILL CONNECTION "+strconv.FormatUint(id, 10), func(ctx context.Context) (bool, error) {
				return r.sessionGone(ctx, id, &left)
			}); err != nil {
				return err
			}
		}
	}
}

// sessionGone reports whether the server has stopped listing the session. While
// it is listed, it looks again until left, which it reduces, is used up.
func (r *ddl) sessionGone(ctx context.Context, id uint64, left *time.Duration) (bool, error) {
	var start time.Time
	for {
		var count int
		if err := r.root.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.PROCESSLIST WHERE ID=?`, id).Scan(&count); err != nil {
			return false, unreachable()
		}
		if start.IsZero() {
			start = time.Now()
		}
		waited := time.Since(start)
		if count == 0 || waited+killedPause > *left {
			*left -= waited
			return count == 0, nil
		}
		if !backoff.Wait(ctx, killedPause) {
			return false, unreachable()
		}
	}
}
