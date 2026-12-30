package core

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
)

// A connection ends within watchInterval and watchTimeout after its key: less
// than the five seconds of S-03.
const (
	watchInterval = 2500 * time.Millisecond
	watchTimeout  = 2 * time.Second
	// watchFailures is how many checks in a row may fail without an answer
	// before the connections end as well.
	watchFailures = 4
)

// ErrKeyEnded is the cause of a context that Watch ended.
var ErrKeyEnded = errors.New("compat: the key of the connection ended")

// Watch ends the connections that outlive the request in which their key was
// checked (D29), once that key would be refused: deleted, expired, its owner
// suspended, demoted or with a new password (S-03). One check covers all
// connections of a key.
type Watch struct {
	logger *slog.Logger
	check  func(context.Context, auth.APIKey) error

	mu   sync.Mutex
	keys map[watchedKey]*watched
}

type watchedKey struct {
	id          string
	authVersion int64
}

type watched struct {
	ended   context.Context //nolint:containedctx // it is the signal of the holders, not a request
	end     context.CancelCauseFunc
	holders int
}

// NewWatch returns a Watch that asks check whether a key still works.
func NewWatch(logger *slog.Logger, check func(context.Context, auth.APIKey) error) *Watch {
	return &Watch{logger: logger, check: check, keys: map[watchedKey]*watched{}}
}

// KeyCheck checks a key as at the start of a request, in the state that is
// committed now. It also refuses every key while compat.enabled or one of
// switches is off: compat.websocket.enabled for the console, whose connections
// end with it (D37).
func KeyCheck(pool *pgxpool.Pool, service *auth.Service, values *settings.Service, switches ...gensettings.Key) func(context.Context, auth.APIKey) error {
	return func(ctx context.Context, key auth.APIKey) error {
		return db.InTx(ctx, pool, func(tx pgx.Tx) error {
			for _, s := range append([]gensettings.Key{gensettings.CompatEnabled}, switches...) {
				if on, err := values.Bool(ctx, tx, s); err != nil {
					return err
				} else if !on {
					return errUnauthenticated
				}
			}
			_, err := service.LockForIssueKey(ctx, tx, key)
			return err
		})
	}
}

// Hold returns a context that ends with ctx, or with ErrKeyEnded once the key
// does. The caller calls release when its connection is closed.
func (w *Watch) Hold(ctx context.Context, key auth.APIKey) (held context.Context, release func()) {
	id := watchedKey{key.ID, key.AuthVersion}
	w.mu.Lock()
	entry := w.keys[id]
	if entry == nil || entry.ended.Err() != nil {
		entry = &watched{}
		// Not the request's context: a check must not see the grants that the
		// request cached, and it outlives the first connection.
		entry.ended, entry.end = context.WithCancelCause(context.Background())
		w.keys[id] = entry
		go w.run(entry, key)
	}
	entry.holders++
	w.mu.Unlock()

	held, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(entry.ended, func() { cancel(context.Cause(entry.ended)) })
	return held, sync.OnceFunc(func() {
		stop()
		cancel(context.Canceled)
		w.mu.Lock()
		defer w.mu.Unlock()
		if entry.holders--; entry.holders > 0 {
			return
		}
		entry.end(context.Canceled)
		if w.keys[id] == entry {
			delete(w.keys, id)
		}
	})
}

func (w *Watch) run(entry *watched, key auth.APIKey) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for failures := 0; ; {
		select {
		case <-entry.ended.Done():
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(entry.ended, watchTimeout)
		err := w.check(ctx, key)
		cancel()
		switch {
		case err == nil:
			failures = 0
			continue
		case problem.CodeOf(err) == apierrors.Internal:
			if failures++; failures < watchFailures {
				continue
			}
			w.logger.Error("compat connections ended: their key cannot be checked", slog.String("key_id", key.ID), slog.String("error", err.Error()))
		}
		entry.end(ErrKeyEnded)
		return
	}
}
