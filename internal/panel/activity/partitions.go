package activity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// MaintenanceRole is the NOLOGIN role whose EXECUTE right on the partition
// functions the panel uses through SET ROLE (D55).
const MaintenanceRole = "halvo_maintenance"

// MonthsAhead is how far ahead partitions exist (D1, D40).
const MonthsAhead = 2

// ErrCutoffInsideRetention is the refusal of drop_partitions_before for a
// cutoff inside the retention it reads itself (D55).
var ErrCutoffInsideRetention = errors.New("activity: cutoff lies inside the retention")

// IntSetting reads one int setting (settings.Service.Int) through q; a
// caller inside a transaction passes it, so no second pool connection is
// taken while its locks are held (nil reads through the pool).
type IntSetting func(ctx context.Context, q db.DBTX, key gensettings.Key) (int64, error)

// Pruner removes another module's expired rows with its own retention
// (D8: schedule runs, webhook deliveries) and returns the deleted count.
type Pruner struct {
	Name  string
	Prune func(ctx context.Context, now time.Time) (int64, error)
}

// Maintenance runs the partition functions and the daily retention (D8,
// D40, D55) on a dedicated connection as MaintenanceRole.
type Maintenance struct {
	Pool    *pgxpool.Pool
	Clock   clock.Clock
	Logger  *slog.Logger
	Setting IntSetting
	Pruners []Pruner
}

func firstOfMonth(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// asMaintenance runs fn on one connection between SET ROLE and RESET ROLE;
// a connection whose role could not be reset is closed, never returned to
// the pool with the maintenance role.
func (m *Maintenance) asMaintenance(ctx context.Context, fn func(q *store.Queries) error) (err error) {
	conn, err := m.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("activity: maintenance connection: %w", err)
	}
	if _, err := conn.Exec(ctx, "SET ROLE "+MaintenanceRole); err != nil {
		conn.Release()
		return fmt.Errorf("activity: set role: %w", err)
	}
	defer func() {
		if _, rerr := conn.Exec(context.WithoutCancel(ctx), "RESET ROLE"); rerr != nil {
			_ = conn.Hijack().Close(context.WithoutCancel(ctx))
			err = errors.Join(err, fmt.Errorf("activity: reset role: %w", rerr))
			return
		}
		conn.Release()
	}()
	return fn(store.New(conn))
}

// EnsurePartitions creates the monthly partitions from the oldest retained
// month to now + MonthsAhead (D40): at startup it catches up months missed
// during downtime. It returns how many months were created.
func (m *Maintenance) EnsurePartitions(ctx context.Context) (int, error) {
	now := m.Clock.Now()
	days, err := m.retentionDays(ctx)
	if err != nil {
		return 0, err
	}
	from := firstOfMonth(now.AddDate(0, 0, -int(days)))
	to := firstOfMonth(now).AddDate(0, MonthsAhead, 0)
	created := 0
	err = m.asMaintenance(ctx, func(q *store.Queries) error {
		for month := from; !month.After(to); month = month.AddDate(0, 1, 0) {
			ok, err := q.EnsurePartition(ctx, pgtype.Date{Time: month, Valid: true})
			var pg *pgconn.PgError
			if (month.Equal(from) || month.Equal(to)) && errors.As(err, &pg) && pg.Code == "22023" {
				// F6: the window comes from the database clock; a panel clock a
				// few seconds across a month boundary asks for one month too
				// many at an edge. The next daily run catches up.
				m.logger().WarnContext(ctx, "Activity partition outside the database window; skipped until the next run", "month", month.Format("2006-01"))
				continue
			}
			if err != nil {
				return fmt.Errorf("activity: ensure partition %s: %w", month.Format("2006-01"), err)
			}
			if ok {
				created++
			}
		}
		return nil
	})
	return created, err
}

func (m *Maintenance) retentionDays(ctx context.Context) (int64, error) {
	if m.Setting == nil {
		return 90, nil
	}
	days, err := m.Setting(ctx, nil, gensettings.ActivityRetentionDays)
	if err != nil {
		return 0, fmt.Errorf("activity: retention setting: %w", err)
	}
	return days, nil
}

// Cutoff is the date before which whole monthly partitions are dropped:
// a partition goes when its newest possible occurred_at is older than
// now - retention (D8: retention is rounded up to the month).
func Cutoff(now time.Time, retentionDays int64) time.Time {
	t := now.UTC().AddDate(0, 0, -int(retentionDays))
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// DropExpired drops the partitions that lie entirely before Cutoff.
func (m *Maintenance) DropExpired(ctx context.Context) (int, error) {
	days, err := m.retentionDays(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := Cutoff(m.Clock.Now(), days)
	var dropped int32
	err = m.asMaintenance(ctx, func(q *store.Queries) error {
		n, err := q.DropPartitionsBefore(ctx, pgtype.Date{Time: cutoff, Valid: true})
		dropped = n
		return err
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "22023" {
		return 0, fmt.Errorf("%w: %s", ErrCutoffInsideRetention, cutoff.Format(time.DateOnly))
	}
	if err != nil {
		return 0, fmt.Errorf("activity: drop partitions: %w", err)
	}
	return int(dropped), nil
}

func (m *Maintenance) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

// RunRetention is the daily job (D8): partitions ahead, expired partitions
// dropped, then the other modules' pruners. Every step runs; the errors are
// joined.
func (m *Maintenance) RunRetention(ctx context.Context) error {
	logger := m.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var errs []error
	if _, err := m.EnsurePartitions(ctx); err != nil {
		errs = append(errs, err)
	}
	dropped, err := m.DropExpired(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	now := m.Clock.Now()
	for _, p := range m.Pruners {
		n, err := p.Prune(ctx, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("activity: prune %s: %w", p.Name, err))
			continue
		}
		if n > 0 {
			logger.InfoContext(ctx, "Retention pruned rows", "kind", p.Name, "count", n)
		}
	}
	if dropped > 0 {
		logger.InfoContext(ctx, "Retention dropped activity partitions", "count", dropped)
	}
	return errors.Join(errs...)
}

// RetentionArgs is the daily retention job (D8).
type RetentionArgs struct{}

// Kind implements river.JobArgs.
func (RetentionArgs) Kind() string { return "activity.retention" }

type retentionWorker struct {
	river.WorkerDefaults[RetentionArgs]
	m *Maintenance
}

func (w *retentionWorker) Work(ctx context.Context, _ *river.Job[RetentionArgs]) error {
	return w.m.RunRetention(ctx)
}

// Register adds the retention worker.
func Register(w *river.Workers, m *Maintenance) {
	river.AddWorker(w, &retentionWorker{m: m})
}

// Periodic schedules the retention daily, unique across panel instances.
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), func() (river.JobArgs, *river.InsertOpts) {
		return RetentionArgs{}, &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: 24 * time.Hour}}
	}, &river.PeriodicJobOpts{RunOnStart: true})}
}
