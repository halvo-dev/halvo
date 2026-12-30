package bridge_test

import (
	"crypto/sha256"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/compat/bridge"
	"github.com/halvo/halvo/internal/panel/compat/store"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// The tickets in the database: each opens one connection however many ask for
// it at the same time, none after its end, and a key keeps the newest 20 for a
// server also when it asks for many at once.
//
// Task: TASK-0530 AC-02 (D28)
func TestAttackStoredTickets(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	s := bridge.Store{Pool: p.Pool}
	ctx, now := t.Context(), p.Clock.Now().Truncate(time.Microsecond)
	hash := func(name string) bridge.Hash { return sha256.Sum256([]byte(name)) }
	issue := func(name, key, server string, at time.Time) {
		if err := s.Issue(ctx, hash(name), bridge.Ticket{KeyID: key, UserID: "usr_1", ServerID: server, ExpiresAt: at.Add(bridge.TicketLife)}, at); err != nil {
			t.Error(err)
		}
	}
	use := func(name string, at time.Time) (bridge.Ticket, bool) {
		ticket, ok, err := s.Use(ctx, hash(name), at)
		if err != nil {
			t.Error(err)
		}
		return ticket, ok
	}
	together := func(n int, f func(i int)) {
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { f(i) })
		}
		wg.Wait()
	}

	issue("one", "key_1", "srv_1", now)
	var opened atomic.Int64
	together(16, func(int) {
		ticket, ok := use("one", now)
		if !ok {
			return
		}
		opened.Add(1)
		if ticket.ExpiresAt = ticket.ExpiresAt.UTC(); ticket != (bridge.Ticket{KeyID: "key_1", UserID: "usr_1", ServerID: "srv_1", ExpiresAt: now.Add(bridge.TicketLife).UTC()}) {
			t.Errorf("the ticket is %+v", ticket)
		}
	})
	if opened.Load() != 1 {
		t.Errorf("one ticket opens %d connections", opened.Load())
	}

	issue("late", "key_1", "srv_1", now)
	if _, ok := use("late", now.Add(bridge.TicketLife)); ok {
		t.Error("a ticket opens a connection after its end")
	}
	if _, ok := use("late", now.Add(bridge.TicketLife-time.Microsecond)); !ok {
		t.Error("a ticket opens nothing just before its end")
	}

	// The older ones go, those of another key and of another server stay.
	issue("other key", "key_2", "srv_1", now)
	issue("other server", "key_1", "srv_2", now)
	for i := range 5 {
		issue("old "+strconv.Itoa(i), "key_1", "srv_1", now.Add(time.Duration(i)*time.Second))
	}
	together(2*bridge.MaxTickets, func(i int) { issue("new "+strconv.Itoa(i), "key_1", "srv_1", now.Add(time.Minute)) })
	stored := func(key string) (n int) {
		if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM compat.websocket_tickets WHERE key_id = $1 AND server_id = 'srv_1'`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := stored("key_1"); n != bridge.MaxTickets {
		t.Errorf("%d tickets of a key for a server", n)
	}
	for i := range 5 {
		if _, ok := use("old "+strconv.Itoa(i), now.Add(time.Minute)); ok {
			t.Errorf("old ticket %d is still there", i)
		}
	}
	for _, name := range []string{"other key", "other server"} {
		if _, ok := use(name, now.Add(time.Minute)); !ok {
			t.Errorf("the ticket of the %s is gone", name)
		}
	}

	// A new ticket takes the expired ones of everybody away.
	issue("next", "key_2", "srv_1", now.Add(time.Hour))
	if a, b := stored("key_1"), stored("key_2"); a != 0 || b != 1 {
		t.Errorf("%d expired tickets are left, %d new ones", a, b)
	}
}

// The maintenance job deletes the expired tickets, however many there are, and no
// other one.
//
// Task: TASK-0530 AC-02 (D28)
func TestMaintenancePrunesTickets(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	ctx, now := t.Context(), p.Clock.Now()
	if _, err := p.Pool.Exec(ctx, `INSERT INTO compat.websocket_tickets (token_sha256, key_id, user_id, server_id, created_at, expires_at)
		SELECT sha256(i::text::bytea), 'key_1', 'usr_1', 'srv_1', $1::timestamptz - interval '10 minutes', $1::timestamptz FROM generate_series(1, 2500) i`, now); err != nil {
		t.Fatal(err)
	}
	fresh := bridge.Hash(sha256.Sum256([]byte("fresh")))
	if _, err := p.Pool.Exec(ctx, `INSERT INTO compat.websocket_tickets (token_sha256, key_id, user_id, server_id, created_at, expires_at)
		VALUES ($1, 'key_1', 'usr_1', 'srv_1', $2, $2::timestamptz + interval '1 second')`, fresh[:], now); err != nil {
		t.Fatal(err)
	}
	if err := p.App.Prune(ctx, p.Pool, p.Clock); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM compat.websocket_tickets`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d tickets are left, %v", left, err)
	}
	if _, ok, err := (bridge.Store{Pool: p.Pool}).Use(ctx, fresh, now); err != nil || !ok {
		t.Errorf("the ticket that is not expired is gone: %v", err)
	}
}

// Requests of a key for one server wait for each other, or each would count
// only the tickets that the others have committed and the key would keep more
// than 20. Another key and another server do not wait.
//
// Task: TASK-0530 AC-02 (D28)
func TestAttackTicketsOfAKeyOneAfterTheOther(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	ctx, now := t.Context(), p.Clock.Now()
	// Whoever has to wait gets an error of the database.
	config := p.Pool.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := bridge.Store{Pool: pool}

	err = pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if err := store.New(tx).LockWebsocketTickets(ctx, store.LockWebsocketTicketsParams{KeyID: "key_1", ServerID: "srv_1"}); err != nil {
			return err
		}
		for _, c := range []struct {
			key, server string
			waits       bool
		}{{"key_1", "srv_1", true}, {"key_2", "srv_1", false}, {"key_1", "srv_2", false}} {
			err := s.Issue(ctx, sha256.Sum256([]byte(c.key+c.server)), bridge.Ticket{KeyID: c.key, UserID: "usr_1", ServerID: c.server, ExpiresAt: now.Add(bridge.TicketLife)}, now)
			pgErr, _ := errors.AsType[*pgconn.PgError](err)
			if waits := pgErr != nil && pgErr.Code == "55P03"; waits != c.waits || !waits && err != nil {
				t.Errorf("%s for %s: %v, want it to wait: %t", c.key, c.server, err, c.waits)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
