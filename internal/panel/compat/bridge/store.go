package bridge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/compat/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Store keeps the tickets in PostgreSQL, so that a restart of the panel does
// not lose them (ADR-0026).
type Store struct{ Pool *pgxpool.Pool }

var _ Tickets = Store{}

// Issue stores a ticket (Tickets).
func (s Store) Issue(ctx context.Context, hash Hash, t Ticket, now time.Time) error {
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.LockWebsocketTickets(ctx, store.LockWebsocketTicketsParams{KeyID: t.KeyID, ServerID: t.ServerID}); err != nil {
			return err
		}
		if _, err := q.DeleteExpiredWebsocketTickets(ctx, store.DeleteExpiredWebsocketTicketsParams{Now: now, Max: pruneBatch}); err != nil {
			return err
		}
		if err := q.InsertWebsocketTicket(ctx, store.InsertWebsocketTicketParams{
			TokenSha256: hash[:], KeyID: t.KeyID, UserID: t.UserID, ServerID: t.ServerID, CreatedAt: now, ExpiresAt: t.ExpiresAt,
		}); err != nil {
			return err
		}
		return q.DeleteOldestWebsocketTickets(ctx, store.DeleteOldestWebsocketTicketsParams{KeyID: t.KeyID, ServerID: t.ServerID, Now: now, Keep: MaxTickets})
	})
	if err != nil {
		return fmt.Errorf("compat: store a ticket: %w", err)
	}
	return nil
}

// pruneBatch is how many expired tickets one statement deletes.
const pruneBatch = 1000

// PruneTickets deletes every expired ticket, also when nobody asks for a new
// one any more. The maintenance job of the panel runs it.
func PruneTickets(ctx context.Context, q db.DBTX, now time.Time) error {
	for {
		n, err := store.New(q).DeleteExpiredWebsocketTickets(ctx, store.DeleteExpiredWebsocketTicketsParams{Now: now, Max: pruneBatch})
		if err != nil {
			return fmt.Errorf("compat: delete expired tickets: %w", err)
		}
		if n < pruneBatch {
			return nil
		}
	}
}

// Use returns a ticket and deletes it (Tickets).
func (s Store) Use(ctx context.Context, hash Hash, now time.Time) (Ticket, bool, error) {
	row, err := store.New(s.Pool).UseWebsocketTicket(ctx, store.UseWebsocketTicketParams{TokenSha256: hash[:], Now: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, false, nil
	}
	if err != nil {
		return Ticket{}, false, fmt.Errorf("compat: use a ticket: %w", err)
	}
	return Ticket{KeyID: row.KeyID, UserID: row.UserID, ServerID: row.ServerID, ExpiresAt: row.ExpiresAt}, true, nil
}
