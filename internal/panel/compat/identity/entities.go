package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

// entities lists the native ID of every entity by kind. It reads nothing but
// the ID columns of the other modules, for the job alone: what a request sees
// comes from the native services. A deleted server keeps its row until the
// node has removed it, and its number until then.
const entities = `(
	          SELECT 'user' AS kind, id AS native_id FROM auth.users
	UNION ALL SELECT 'server', id FROM servers.servers
	UNION ALL SELECT 'node', id FROM infra.nodes
	UNION ALL SELECT 'allocation', id FROM infra.allocations
	UNION ALL SELECT 'location', tag FROM (SELECT tag FROM infra.node_tags UNION SELECT tag FROM compat.locations) t
	UNION ALL SELECT 'location', '' WHERE EXISTS (SELECT 1 FROM infra.nodes n WHERE NOT EXISTS (SELECT 1 FROM infra.node_tags t WHERE t.node_id = n.id))
	UNION ALL SELECT 'nest', tag FROM (SELECT DISTINCT jsonb_array_elements_text(definition -> 'tags') AS tag FROM eggs.eggs WHERE jsonb_typeof(definition -> 'tags') = 'array') t
	UNION ALL SELECT 'nest', '' WHERE EXISTS (SELECT 1 FROM eggs.eggs WHERE jsonb_typeof(definition -> 'tags') IS DISTINCT FROM 'array' OR definition -> 'tags' = '[]')
	UNION ALL SELECT 'egg', id FROM eggs.eggs
	UNION ALL SELECT 'egg_variable', egg_id || '/' || env_name FROM eggs.egg_variables
	UNION ALL SELECT 'database', id FROM databases.databases
	UNION ALL SELECT 'database_host', id FROM databases.hosts
	UNION ALL SELECT 'schedule', id FROM schedules.schedules
	UNION ALL SELECT 'task', id FROM schedules.tasks
	UNION ALL SELECT 'subuser', id FROM authz.subusers
	UNION ALL SELECT 'mount', id FROM infra.mounts
	UNION ALL SELECT 'role', id FROM authz.roles
	UNION ALL SELECT 'webhook', id FROM webhooks.webhooks
)`

// numberless are the entities of a kind without a number, in the order of
// their creation: a native ID starts with its time. Tags have no time and are
// in the order of their text.
const numberless = `SELECT e.native_id FROM ` + entities + ` e
	WHERE e.kind = $1 AND NOT EXISTS (SELECT 1 FROM compat.legacy_ids l WHERE l.kind = $1 AND l.native_id = e.native_id)
	ORDER BY e.native_id COLLATE "C" LIMIT $2`

const retireDeleted = `UPDATE compat.legacy_ids l SET retired_at = $2
	WHERE l.kind = $1 AND l.retired_at IS NULL AND NOT EXISTS (SELECT 1 FROM ` + entities + ` e WHERE e.kind = $1 AND e.native_id = l.native_id)`

const reviveReturned = `UPDATE compat.legacy_ids l SET retired_at = NULL
	WHERE l.kind = $1 AND l.retired_at IS NOT NULL AND EXISTS (SELECT 1 FROM ` + entities + ` e WHERE e.kind = $1 AND e.native_id = l.native_id)`

// batch is how many entities get their numbers in one statement.
const batch = 5000

// Sync gives a number to every entity without one and ends the numbers of the
// deleted ones (D14).
func (s *Service) Sync(ctx context.Context) error {
	on, err := s.enabled(ctx)
	if err != nil || !on {
		return err
	}
	for _, kind := range Kinds() {
		if err := s.sync(ctx, kind); err != nil {
			return fmt.Errorf("compat: ids of %s: %w", kind, err)
		}
	}
	return nil
}

func (s *Service) sync(ctx context.Context, kind Kind) error {
	for {
		rows, err := s.pool.Query(ctx, numberless, string(kind), batch)
		if err != nil {
			return err
		}
		nativeIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(nativeIDs) > 0 {
			if _, err := s.Assign(ctx, kind, nativeIDs...); err != nil {
				return err
			}
		}
		if len(nativeIDs) < batch {
			break
		}
	}
	if kind.comesBack() {
		if _, err := s.pool.Exec(ctx, reviveReturned, string(kind)); err != nil {
			return err
		}
	}
	_, err := s.pool.Exec(ctx, retireDeleted, string(kind), s.clock.Now())
	return err
}

// SyncInterval is how often the job runs; it also runs when the panel starts.
const SyncInterval = 5 * time.Minute

// SyncArgs is the periodic job.
type SyncArgs struct{}

// Kind implements river.JobArgs.
func (SyncArgs) Kind() string { return "compat.sync_ids" }

type syncWorker struct {
	river.WorkerDefaults[SyncArgs]
	service *Service
}

// Timeout implements river.Worker.
func (*syncWorker) Timeout(*river.Job[SyncArgs]) time.Duration { return SyncInterval }

// Work implements river.Worker.
func (w *syncWorker) Work(ctx context.Context, _ *river.Job[SyncArgs]) error {
	return w.service.Sync(ctx)
}

// Register adds the worker of the job.
func Register(workers *river.Workers, s *Service) { river.AddWorker(workers, &syncWorker{service: s}) }

// Periodic returns the job.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(SyncInterval), func() (river.JobArgs, *river.InsertOpts) {
		return SyncArgs{}, &river.InsertOpts{MaxAttempts: 1} // the next run takes what is still missing
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
