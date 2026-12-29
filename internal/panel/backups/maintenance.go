package backups

import (
	"container/heap"
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

type largestIDs []string

func (h largestIDs) Len() int           { return len(h) }
func (h largestIDs) Less(i, j int) bool { return h[i] > h[j] }
func (h largestIDs) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *largestIDs) Push(x any)        { *h = append(*h, x.(string)) }
func (h *largestIDs) Pop() any          { old := *h; n := len(old); x := old[n-1]; *h = old[:n-1]; return x }

// ScanSnapshots enumerates at most 1000 metadata objects per run, with a
// persisted ID cursor. A repository lookup never settles a backup (D84).
func (s *Service) ScanSnapshots(ctx context.Context, id string) error {
	return s.scanSnapshots(ctx, id, ids.New(ids.Command))
}

func (s *Service) scanSnapshots(ctx context.Context, id, runID string) error {
	r, err := s.Repository(ctx, nil, id)
	if err != nil {
		return err
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if t.View.Kind == "node_local" {
		return s.nodeScanSnapshots(ctx, r, runID)
	}
	if s.Runner == nil {
		return unavailable()
	}
	repo, err := s.FullAccess(ctx, r)
	if err != nil {
		return err
	}
	defer repo.Close()
	lease, err := s.beginRead(ctx, r, "snapshots")
	if err != nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, ExclusiveDuration("snapshots"))
	defer cancel()
	defer func() {
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_, _ = s.Pool.Exec(finish, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now())
	}()
	ctx = run

	var cursor string
	err = s.Pool.QueryRow(ctx, `SELECT cursor FROM backups.snapshot_cursors WHERE repository_id=$1`, id).Scan(&cursor)
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	var selected largestIDs
	heap.Init(&selected)
	err = s.Runner.ListSnapshotIDs(ctx, repo, func(snapshot string) error {
		if !snapshotID(snapshot) {
			return unavailable()
		}
		if snapshot <= cursor {
			return nil
		}
		if len(selected) < 1000 {
			heap.Push(&selected, snapshot)
		} else if snapshot < selected[0] {
			selected[0] = snapshot
			heap.Fix(&selected, 0)
		}
		return nil
	})
	if err != nil {
		return unavailable()
	}
	sort.Strings(selected)
	var damaged []string
	for _, snapshot := range selected {
		// A deleted backup does not know a snapshot that is still here damaged
		// (storeDamagedSnapshot); storeSuspicious skips a readable one.
		var known bool
		if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.backups WHERE repository_id=$1 AND snapshot_id=$2 AND deleted_at IS NULL)`, id, snapshot).Scan(&known); err != nil {
			return err
		}
		if known {
			continue
		}
		info, err := s.Runner.CatSnapshot(ctx, repo, snapshot)
		if errors.Is(err, restic.ErrSnapshot) || err == nil && info.ID != snapshot {
			damaged = append(damaged, snapshot)
			continue
		}
		if err != nil {
			return unavailable()
		}
		if !storableTags(info.Tags) {
			info.Tags = nil
		}
		if err := s.storeSuspicious(ctx, s.Pool, id, snapshot, info.Time, info.Tags); err != nil {
			return err
		}
	}
	if err := s.storeDamaged(ctx, repo, id, damaged); err != nil {
		return err
	}
	next := ""
	if len(selected) == 1000 {
		next = selected[len(selected)-1]
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO backups.snapshot_cursors(repository_id,cursor,updated_at) VALUES($1,$2,$3) ON CONFLICT(repository_id) DO UPDATE SET cursor=excluded.cursor,updated_at=excluded.updated_at`, id, next, s.Clock.Now())
	if err != nil {
		return err
	}
	return s.readMissingDigests(ctx, repo, id, selected)
}

// storableTags bounds the tags kept as evidence. A snapshot with more or longer
// ones is readable all the same and is kept without them.
func storableTags(tags []string) bool {
	return len(tags) <= 32 && !slices.ContainsFunc(tags, func(tag string) bool { return len(tag) > 512 })
}

// storeDamaged keeps the snapshots that restic could not describe as evidence
// by their IDs alone, with no tags and the zero time. The repository has to
// answer once more first: otherwise the fault may be the backend's, and the
// scan fails. A snapshot that is gone by then was only forgotten meanwhile.
func (s *Service) storeDamaged(ctx context.Context, repo Repo, repository string, damaged []string) error {
	if len(damaged) == 0 {
		return nil
	}
	var listed []string
	if err := s.Runner.ListSnapshotIDs(ctx, repo, func(snapshot string) error {
		if _, found := slices.BinarySearch(damaged, snapshot); found {
			listed = append(listed, snapshot)
		}
		return nil
	}); err != nil {
		return unavailable()
	}
	for _, snapshot := range listed {
		if err := s.storeDamagedSnapshot(ctx, s.Pool, repository, snapshot, s.Clock.Now()); err != nil {
			return err
		}
	}
	if len(listed) > 0 {
		s.Logger.WarnContext(ctx, "Backup repository has snapshots that cannot be read", "repository_id", repository, "count", len(listed))
	}
	return nil
}

// Measure records real backend bytes and unknown paths. An unreviewed path that
// vanishes by the next complete scan expires (upstream temporary upload files);
// existing paths and explicit admin decisions remain evidence.
// Gateway admission enforces the bound independently of this monitor (D102).
func (s *Service) Measure(ctx context.Context, id string) error {
	r, err := s.Repository(ctx, nil, id)
	if err != nil {
		return err
	}
	t, err := s.Target(ctx, nil, r.TargetID)
	if err != nil {
		return err
	}
	if t.View.Kind == "node_local" {
		return s.nodeWork(ctx, r, "measure", s.Clock.Now().UTC().Format("200601021504"))
	}
	return s.measureTarget(ctx, r.TargetID)
}

type repositoryMeasurement struct {
	repo    Repository
	used    int64
	unknown []UnknownPath
}

func (s *Service) measurementWatermark(ctx context.Context, t Target) (gatewayproxy.Watermark, error) {
	if accounting, ok := s.Gateway.(interface {
		Capture(context.Context, Target) (gatewayproxy.Watermark, error)
	}); ok {
		watermark, err := accounting.Capture(ctx, t)
		if err != nil {
			return gatewayproxy.Watermark{}, unavailable()
		}
		return watermark, nil
	}
	return gatewayproxy.Watermark{Uploaded: map[string]int64{}}, nil
}

func (s *Service) readRepositoryMeasurement(ctx context.Context, t Target, r Repository) (repositoryMeasurement, error) {
	if s.Backend == nil {
		return repositoryMeasurement{}, unavailable()
	}
	if stats, ok := s.Runner.(interface {
		RawStats(context.Context, Repo) (int64, error)
	}); ok {
		if err := s.measureRaw(ctx, r, stats); err != nil {
			return repositoryMeasurement{}, err
		}
	}
	used, unknown, err := s.Backend.Measure(ctx, t, r)
	if err != nil || used < 0 {
		return repositoryMeasurement{}, unavailable()
	}
	return repositoryMeasurement{r, used, unknown}, nil
}

func (s *Service) recordRepositoryMeasurement(ctx context.Context, tx pgx.Tx, sample repositoryMeasurement, uploaded int64) error {
	id := sample.repo.ID
	if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET used_bytes=$2,used_measured_at=$3,uploaded_at_measure_start=$4 WHERE id=$1`, id, sample.used, s.Clock.Now(), uploaded); err != nil {
		return err
	}
	paths := make([]string, 0, len(sample.unknown))
	for _, p := range sample.unknown {
		paths = append(paths, p.Path)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM backups.suspicious_paths WHERE repository_id=$1 AND decision IS NULL AND NOT(path=ANY($2::text[]))`, id, paths); err != nil {
		return err
	}
	for _, p := range sample.unknown {
		if _, err := tx.Exec(ctx, `INSERT INTO backups.suspicious_paths(repository_id,path,bytes,first_seen_at) VALUES($1,$2,$3,$4) ON CONFLICT(repository_id,path) DO UPDATE SET bytes=excluded.bytes`, id, p.Path, p.Bytes, s.Clock.Now()); err != nil {
			return err
		}
	}
	if sample.used > sample.repo.Bound {
		if _, err := tx.Exec(ctx, `UPDATE backups.backups SET warning='backup_storage_limit' WHERE repository_id=$1 AND state IN ('pending','running','uncertain')`, id); err != nil {
			return err
		}
	}
	return nil
}

// Verification keeps its immediate repository evidence refresh, without
// visiting siblings. Target overhead and publication join the durable queue.
func (s *Service) measureRepository(ctx context.Context, t Target, r Repository) error {
	watermark, err := s.measurementWatermark(ctx, t)
	if err != nil {
		return err
	}
	sample, err := s.readRepositoryMeasurement(ctx, t, r)
	if err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.recordRepositoryMeasurement(ctx, tx, sample, watermark.Uploaded[r.ID]); err != nil {
			return err
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: r.TargetID}); err != nil {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "measure", RepositoryID: r.ID})
	})
}

func (s *Service) measureTarget(ctx context.Context, target string) error {
	t, err := s.Target(ctx, nil, target)
	if err != nil {
		return err
	}
	if t.View.Kind == "node_local" {
		return unavailable()
	}
	// The statistics need every repository of the target. One that is held
	// would end the run after all the others were measured, on S3 with paid
	// requests, and the job comes back every few seconds.
	if err := s.targetHeld(ctx, target); err != nil {
		return err
	}
	if err := s.ImportGatewayRefusals(ctx, target); err != nil {
		return err
	}
	if s.Backend == nil {
		return unavailable()
	}
	watermark, err := s.measurementWatermark(ctx, t)
	if err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM backups.repositories WHERE target_id=$1 ORDER BY id LIMIT 10001`, target)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(ids) > 10000 {
		return unavailable()
	}
	var samples []repositoryMeasurement
	var total int64
	for _, id := range ids {
		repo, err := s.Repository(ctx, nil, id)
		if err != nil {
			return err
		}
		sample, err := s.readRepositoryMeasurement(ctx, t, repo)
		if err != nil {
			return err
		}
		if total > math.MaxInt64-sample.used {
			return unavailable()
		}
		total += sample.used
		samples = append(samples, sample)
	}
	// Count target-wide content as well, including sidecars and repositories
	// that an operator planted outside Halvo's database records.
	if targetBackend, ok := s.Backend.(interface {
		MeasureTarget(context.Context, Target) (int64, error)
	}); ok {
		total, err = targetBackend.MeasureTarget(ctx, t)
		if err != nil || total < 0 {
			return unavailable()
		}
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, sample := range samples {
			if err := s.recordRepositoryMeasurement(ctx, tx, sample, watermark.Uploaded[sample.repo.ID]); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE backups.targets SET used_bytes=$2,used_measured_at=$3,uploaded_at_measure_start=$4,gateway_revision=gateway_revision+1 WHERE id=$1`, target, total, s.Clock.Now(), watermark.TotalUploaded)
		if err != nil {
			return err
		}
		return s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: target})
	})
	if err != nil {
		return err
	}
	return s.SyncGateway(ctx, target)
}

// SweepArgs schedules measurements and monthly verification; jobs remain durable.
type SweepArgs struct{}

// Kind implements river.JobArgs.
func (SweepArgs) Kind() string { return "backups.maintenance" }

// SweepWorker schedules the bounded maintenance sweep.
type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Service *Service
}

// Work implements river.Worker.
func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	return w.Service.Sweep(ctx)
}

// Sweep visits at most 1000 repositories and 1000 nonempty gateway targets.
// Durable visit sequence numbers advance independently of measurement success;
// monthly tasks retain their separate outcome records. Empty targets have no
// repository refusal evidence to import (SPEC-0006 D107).
func (s *Service) Sweep(ctx context.Context) error {
	if err := s.SweepOperations(ctx); err != nil {
		return err
	}
	if err := s.scheduleMaintenance(ctx); err != nil {
		return err
	}
	return s.PruneHistory(ctx)
}

// scheduleMaintenance adds the jobs of a sweep.
func (s *Service) scheduleMaintenance(ctx context.Context) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Concurrent sweep workers must not repeatedly select the same page.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('backups.maintenance.sweep',0))`); err != nil {
			return err
		}
		// The visits need their repositories (foreign key) and the jobs are
		// unique, while others hold a repository and add the same jobs. So
		// the sweep never waits for a repository: it takes the free ones
		// here, before the first job, and leaves the others to its next run.
		targets, err := tx.Query(ctx, `SELECT t.id,r.id FROM backups.targets t
 JOIN backups.repositories r ON r.id=(SELECT id FROM backups.repositories WHERE target_id=t.id ORDER BY id LIMIT 1)
 LEFT JOIN backups.maintenance_results m ON m.repository_id=r.id AND m.operation='sweep_target'
 WHERE t.kind<>'node_local' ORDER BY coalesce(m.event_seq,0),t.id LIMIT 1000 FOR KEY SHARE OF r SKIP LOCKED`)
		if err != nil {
			return err
		}
		type targetVisit struct{ id, repository string }
		var targetIDs []targetVisit
		for targets.Next() {
			var target targetVisit
			if err := targets.Scan(&target.id, &target.repository); err != nil {
				targets.Close()
				return err
			}
			targetIDs = append(targetIDs, target)
		}
		err = targets.Err()
		targets.Close()
		if err != nil {
			return err
		}
		for _, target := range targetIDs {
			if err := s.enqueue(ctx, tx, JobArgs{Operation: "gateway_refusals", TargetID: target.id}); err != nil {
				return err
			}
			if err := s.recordSweepVisit(ctx, tx, target.repository, "sweep_target"); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT r.id,r.used_measured_at,EXISTS(SELECT 1 FROM backups.backups b WHERE b.repository_id=r.id AND b.state='running')
 FROM backups.repositories r LEFT JOIN backups.maintenance_results m ON m.repository_id=r.id AND m.operation='sweep_repository'
 WHERE r.state='ready' ORDER BY coalesce(m.event_seq,0),r.id LIMIT 1000 FOR KEY SHARE OF r SKIP LOCKED`)
		if err != nil {
			return err
		}
		type candidate struct {
			id       string
			measured *time.Time
			active   bool
		}
		var candidates []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.measured, &c.active); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, c := range candidates {
			if err := s.recordSweepVisit(ctx, tx, c.id, "sweep_repository"); err != nil {
				return err
			}
			if err := s.pruneIfDueTx(ctx, tx, c.id); err != nil {
				return err
			}
			interval := time.Hour
			if c.active {
				interval = time.Minute
			}
			if c.measured == nil || !c.measured.Add(interval).After(s.Clock.Now()) {
				if err := s.enqueue(ctx, tx, JobArgs{Operation: "measure", RepositoryID: c.id}); err != nil {
					return err
				}
			}
			for _, op := range []string{"check", "sample"} {
				var recent bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.maintenance_results WHERE repository_id=$1 AND operation=$2 AND checked_at>$3)`, c.id, op, s.Clock.Now().Add(-30*24*time.Hour)).Scan(&recent); err != nil {
					return err
				}
				if !recent {
					if err := s.enqueue(ctx, tx, JobArgs{Operation: op, RepositoryID: c.id}); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// The existing unbounded operation key provides separate scheduling markers
// without altering verification outcomes or measurement timestamps. A sequence
// (rather than wall time) also makes progress with a fixed or regressing clock.
func (s *Service) recordSweepVisit(ctx context.Context, q db.DBTX, repository, operation string) error {
	_, err := q.Exec(ctx, `INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,$2,$3,true)
 ON CONFLICT(repository_id,operation) DO UPDATE SET checked_at=excluded.checked_at,event_seq=excluded.event_seq`, repository, operation, s.Clock.Now())
	return err
}

// Register installs the module's River workers.
func Register(workers *river.Workers, s *Service) {
	river.AddWorker(workers, &Worker{Service: s})
	river.AddWorker(workers, &SweepWorker{Service: s})
	river.AddWorker(workers, &ProfileWorker{Service: s})
}

// Periodic returns the sixty-second maintenance scheduler and the
// one-minute panel profile job (SPEC-0006 D119).
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, nil), profilePeriodic()}
}

func (s *Service) measureRaw(ctx context.Context, r Repository, stats interface {
	RawStats(context.Context, Repo) (int64, error)
}) error {
	repo, err := s.FullAccess(ctx, r)
	if err != nil {
		return err
	}
	defer repo.Close()
	lease, err := s.beginRead(ctx, r, "stats")
	if err != nil {
		return err
	}
	run, cancel := context.WithTimeout(ctx, ExclusiveDuration("stats"))
	defer cancel()
	size, runErr := stats.RawStats(run, repo)
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	_, endErr := s.Pool.Exec(finish, `UPDATE backups.repository_leases SET state='ended',ended_at=$2 WHERE id=$1`, lease, s.Clock.Now())
	if runErr != nil || size < 0 {
		return unavailable()
	}
	if endErr != nil {
		return endErr
	}
	_, err = s.Pool.Exec(ctx, `UPDATE backups.repositories SET raw_bytes=$2,raw_bytes_measured_at=$3 WHERE id=$1`, r.ID, size, s.Clock.Now())
	return err
}
