package paneltest

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
)

// TxGuard proves that NodeLink commands are never sent inside a database
// transaction (SPEC-0001/0005/0007/0008 § Do not adopt; parity D2-06,
// FT-R2). Check looks for a session of the test database that is idle in
// a transaction: a caller that sends while its own transaction is open
// holds exactly such a session while it is blocked in Send. The test must
// not run other database work concurrently with the sends it guards.
type TxGuard struct {
	// Pool is the test database; it is read with autocommit statements only.
	Pool *pgxpool.Pool

	mu         sync.Mutex
	checks     int
	violations []string
}

// Check records a violation named what if a session of the test database
// is in a transaction.
func (g *TxGuard) Check(ctx context.Context, what string) {
	open, err := OpenTransactions(context.WithoutCancel(ctx), g.Pool)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks++
	switch {
	case err != nil:
		g.violations = append(g.violations, fmt.Sprintf("%s: cannot read pg_stat_activity: %v", what, err))
	case len(open) > 0:
		g.violations = append(g.violations, fmt.Sprintf("%s while a transaction is open: %q", what, open))
	}
}

// Checks is the number of guarded sends so far.
func (g *TxGuard) Checks() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checks
}

// Violations returns the recorded violations and clears them.
func (g *TxGuard) Violations() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	v := g.violations
	g.violations = nil
	return v
}

// OpenTransactions returns the last statement of every other session of
// pool's database that is idle inside a transaction.
func OpenTransactions(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	if pool == nil {
		return nil, fmt.Errorf("no pool")
	}
	rows, err := pool.Query(ctx, `SELECT coalesce(query, '') FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
		AND state IN ('idle in transaction', 'idle in transaction (aborted)')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []string
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			return nil, err
		}
		open = append(open, q)
	}
	return open, rows.Err()
}

// NoTxRegistry is the in-process registry whose Send and SendEpoch first
// run the guard, so every command a panel component hands to a node
// stream is checked. Pass it as Options.Registry and set Guard.Pool to
// Panel.Pool.
type NoTxRegistry struct {
	*nodelink.MemRegistry
	Guard *TxGuard
}

// NewNoTxRegistry returns an empty guarded registry.
func NewNoTxRegistry() *NoTxRegistry {
	return &NoTxRegistry{MemRegistry: nodelink.NewMemRegistry(), Guard: &TxGuard{}}
}

// Send implements nodelink.Registry.
func (r *NoTxRegistry) Send(ctx context.Context, nodeID string, cmd *daemonv1.Command) error {
	r.Guard.Check(ctx, "Send "+cmd.GetCommandId())
	return r.MemRegistry.Send(ctx, nodeID, cmd)
}

// SendEpoch implements nodelink.Registry.
func (r *NoTxRegistry) SendEpoch(ctx context.Context, nodeID string, epoch int64, cmd *daemonv1.Command) error {
	r.Guard.Check(ctx, "SendEpoch "+cmd.GetCommandId())
	return r.MemRegistry.SendEpoch(ctx, nodeID, epoch, cmd)
}
