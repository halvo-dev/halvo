package health

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// Thresholds of the checks (D10).
const (
	SlowDatabase   = 500 * time.Millisecond
	StuckJobAfter  = 15 * time.Minute
	RetryBacklog   = 100
	SchedulerStale = 2 * time.Minute
	OfflineAfter   = 5 * time.Minute
	MinFreeBytes   = 1 << 30
	MinFreePercent = 5
	// GatewayWindow is how far back the backup gateway check looks for
	// the latest finished backup of a gateway target.
	GatewayWindow = 24 * time.Hour
	// SchedulerJobKind is the periodic dispatcher of SPEC-0007
	// (schedules.DispatchArgs).
	SchedulerJobKind = "schedules.dispatch"
)

// Dir is a directory the disk check watches.
type Dir struct {
	// Name is the detail prefix ("data", "log").
	Name string
	// Path is the directory; empty means it is unavailable (for example
	// the log directory could not be created), which fails the check.
	Path string
}

// Deps are the sources of the checks of D10.
type Deps struct {
	Pool  *pgxpool.Pool
	Clock clock.Clock
	// Dirs are the panel's data and log directories.
	Dirs []Dir
	// Statfs reports the free and total bytes of the file system of a
	// directory (tests inject failures).
	Statfs func(path string) (free, total uint64, err error)
	// PanelVersion and ContractVersion are the panel's versions.
	PanelVersion, ContractVersion string
	// Debug reads app.debug; MailConfigured reports an SMTP host and a
	// sender address (SPEC-0008 D46).
	Debug          func(ctx context.Context) (bool, error)
	MailConfigured func(ctx context.Context) (bool, error)
	// AdminsWithoutFactor counts the admins without a second factor
	// (auth.Admin.AdminsWithoutFactor, D50).
	AdminsWithoutFactor func(ctx context.Context) (int, error)
	// JobBudgets are the River job kinds whose worker timeout exceeds
	// River's default, with that timeout: such a job is stuck only after
	// its own budget plus StuckJobAfter (rv0093 F1); every other running
	// job after StuckJobAfter.
	JobBudgets map[string]time.Duration
	// StartedAt is when the process started: until SchedulerStale after
	// it, a dispatcher that has not completed since the start is not
	// reported stale (rv0093 F5).
	StartedAt time.Time
}

func (d Deps) now() time.Time {
	if d.Clock == nil {
		return time.Now()
	}
	return d.Clock.Now()
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func detail(name string, v int64) Detail { return Detail{Name: name, Value: itoa(v)} }

func outcome(s Status, id, state string, details ...Detail) Outcome {
	if details == nil {
		details = []Detail{}
	}
	return Outcome{Status: s, MessageKey: "health." + id + "." + state, Details: details}
}

// Checks returns the twelve checks of D10 in Order.
func (d Deps) Checks() []Check {
	return []Check{
		{ID: CheckDatabase, Run: d.database},
		{ID: CheckJobQueue, Run: d.jobQueue},
		{ID: CheckScheduler, Run: d.scheduler},
		{ID: CheckDiskSpace, Run: d.diskSpace},
		{ID: CheckPanelVersion, Run: d.panelVersion},
		{ID: CheckDaemons, Run: d.daemons},
		{ID: CheckDebugMode, Run: d.debugMode},
		{ID: CheckMail, Run: d.mail},
		{ID: CheckRecoveryKey, Run: d.recoveryKey},
		{ID: CheckBackupGateway, Run: d.backupGateway},
		{ID: CheckSuspiciousBackups, Run: d.suspiciousBackups},
		{ID: CheckAdminsWithoutMfa, Run: d.adminsWithoutMfa},
	}
}

// database: SELECT 1 and its latency; a database that does not answer is
// the check's result (failed), not an error of the check.
func (d Deps) database(ctx context.Context) (Outcome, error) {
	took, answered := selectOne(ctx, d.Pool)
	ms := detail("latency_ms", took.Milliseconds())
	if !answered {
		return outcome(Failed, CheckDatabase, "unreachable", ms), nil
	}
	if took >= SlowDatabase {
		return outcome(Warning, CheckDatabase, "slow", ms), nil
	}
	return outcome(OK, CheckDatabase, "ok", ms), nil
}

// selectOne runs SELECT 1 and reports its wall-clock latency and whether
// the database answered.
func selectOne(ctx context.Context, pool *pgxpool.Pool) (time.Duration, bool) {
	start := time.Now()
	var one int
	err := pool.QueryRow(ctx, `SELECT 1`).Scan(&one)
	return time.Since(start), err == nil && one == 1
}

// jobQueue: River jobs running past their kind's budget plus 15 minutes
// (D10 "stuck > 15 min"; a long backup job within its 48 h timeout is not
// stuck), and the retry backlog.
func (d Deps) jobQueue(ctx context.Context) (Outcome, error) {
	kinds := make([]string, 0, len(d.JobBudgets))
	secs := make([]int64, 0, len(d.JobBudgets))
	for k, b := range d.JobBudgets {
		kinds, secs = append(kinds, k), append(secs, int64(b/time.Second))
	}
	var stuck, retryable int64
	if err := d.Pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE j.state = 'running' AND j.attempted_at < $1::timestamptz - make_interval(secs => coalesce(b.secs, 0))),
		count(*) FILTER (WHERE j.state = 'retryable')
		FROM river_job j LEFT JOIN unnest($2::text[], $3::bigint[]) AS b(kind, secs) ON b.kind = j.kind
		WHERE j.state IN ('running', 'retryable')`, d.now().Add(-StuckJobAfter), kinds, secs).Scan(&stuck, &retryable); err != nil {
		return Outcome{}, err
	}
	det := []Detail{detail("stuck", stuck), detail("retryable", retryable)}
	switch {
	case stuck > 0:
		return outcome(Failed, CheckJobQueue, "stuck", det...), nil
	case retryable >= RetryBacklog:
		return outcome(Warning, CheckJobQueue, "backlog", det...), nil
	}
	return outcome(OK, CheckJobQueue, "ok", det...), nil
}

// scheduler: the periodic dispatcher of SPEC-0007 completed less than two
// minutes ago.
func (d Deps) scheduler(ctx context.Context) (Outcome, error) {
	var last *time.Time
	if err := d.Pool.QueryRow(ctx, `SELECT max(finalized_at) FROM river_job WHERE kind = $1 AND state = 'completed'`, SchedulerJobKind).Scan(&last); err != nil {
		return Outcome{}, err
	}
	now := d.now()
	starting := !d.StartedAt.IsZero() && now.Sub(d.StartedAt) <= SchedulerStale && (last == nil || last.Before(d.StartedAt))
	if starting {
		// Just started (rv0093 F5): the dispatcher's first run since the
		// start may still be pending; the next refresh decides.
		return outcome(OK, CheckScheduler, "ok", Detail{Name: "state", Value: "starting"}), nil
	}
	if last == nil {
		return outcome(Failed, CheckScheduler, "stale", Detail{Name: "last_run", Value: "never"}), nil
	}
	age := max(now.Sub(*last), 0)
	det := detail("last_run_age_s", int64(age/time.Second))
	if age > SchedulerStale {
		return outcome(Failed, CheckScheduler, "stale", det), nil
	}
	return outcome(OK, CheckScheduler, "ok", det), nil
}

// diskSpace: the data and log directories have at least 1 GiB and 5 %
// free.
func (d Deps) diskSpace(_ context.Context) (Outcome, error) {
	if d.Statfs == nil {
		return Outcome{}, errors.New("health: no file system statistics")
	}
	var det []Detail
	low := false
	for _, dir := range d.Dirs {
		if dir.Path == "" {
			return Outcome{}, errors.New("health: " + dir.Name + " directory unavailable")
		}
		free, total, err := d.Statfs(dir.Path)
		if err != nil {
			return Outcome{}, err
		}
		percent := int64(0)
		if total > 0 {
			percent = int64(free * 100 / total) //nolint:gosec // ≤ 100
		}
		det = append(det, Detail{Name: dir.Name + ".free_bytes", Value: strconv.FormatUint(free, 10)}, detail(dir.Name+".free_percent", percent))
		if free < MinFreeBytes || percent < MinFreePercent {
			low = true
		}
	}
	if low {
		return outcome(Warning, CheckDiskSpace, "low", det...), nil
	}
	return outcome(OK, CheckDiskSpace, "ok", det...), nil
}

func (d Deps) panelVersion(context.Context) (Outcome, error) {
	return outcome(OK, CheckPanelVersion, "ok", Detail{Name: "version", Value: d.PanelVersion}, Detail{Name: "contract", Value: d.ContractVersion}), nil
}

// daemons: enrolled nodes offline for more than five minutes (failed) and
// nodes whose daemon or contract version is not the panel's (warning).
func (d Deps) daemons(ctx context.Context) (Outcome, error) {
	var total, offline, outdated int64
	if err := d.Pool.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER (WHERE last_seen_at IS NULL OR last_seen_at < $1),
		count(*) FILTER (WHERE daemon_version IS DISTINCT FROM $2 OR contract_version IS DISTINCT FROM $3)
		FROM infra.nodes WHERE enrollment_epoch > 0`, d.now().Add(-OfflineAfter), d.PanelVersion, d.ContractVersion).Scan(&total, &offline, &outdated); err != nil {
		return Outcome{}, err
	}
	det := []Detail{detail("nodes", total), detail("offline", offline), detail("outdated", outdated)}
	switch {
	case offline > 0:
		return outcome(Failed, CheckDaemons, "offline", det...), nil
	case outdated > 0:
		return outcome(Warning, CheckDaemons, "outdated", det...), nil
	}
	return outcome(OK, CheckDaemons, "ok", det...), nil
}

func (d Deps) debugMode(ctx context.Context) (Outcome, error) {
	on, err := d.Debug(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if on {
		return outcome(Warning, CheckDebugMode, "on"), nil
	}
	return outcome(OK, CheckDebugMode, "ok"), nil
}

func (d Deps) mail(ctx context.Context) (Outcome, error) {
	ok, err := d.MailConfigured(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if !ok {
		return outcome(Warning, CheckMail, "not_configured"), nil
	}
	return outcome(OK, CheckMail, "ok"), nil
}

// recoveryKey: the SPEC-0006 recovery key is configured.
func (d Deps) recoveryKey(ctx context.Context) (Outcome, error) {
	var configured bool
	var missing int64
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM backups.recovery_config WHERE singleton),
		(SELECT count(*) FROM backups.repositories WHERE recovery_missing)`).Scan(&configured, &missing); err != nil {
		return Outcome{}, err
	}
	det := detail("repositories_without_recovery", missing)
	if !configured {
		return outcome(Warning, CheckRecoveryKey, "missing", det), nil
	}
	return outcome(OK, CheckRecoveryKey, "ok", det), nil
}

// backupGateway: every gateway target whose latest backup of the last 24
// hours finished counts as unreachable when it failed with
// backup_target_unavailable (the SPEC-0006 gateway probe runs restic for
// minutes and does not fit the 5 s check; the panel's own backup attempts
// are the evidence).
func (d Deps) backupGateway(ctx context.Context) (Outcome, error) {
	var targets, unreachable int64
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE last.error_code = 'backup_target_unavailable')
		FROM backups.targets t
		LEFT JOIN LATERAL (
			SELECT b.error_code FROM backups.backups b JOIN backups.repositories r ON r.id = b.repository_id
			WHERE r.target_id = t.id AND b.finished_at >= $1 AND b.state IN ('succeeded', 'failed')
			ORDER BY b.finished_at DESC LIMIT 1
		) last ON true
		WHERE t.kind <> 'node_local'`, d.now().Add(-GatewayWindow)).Scan(&targets, &unreachable); err != nil {
		return Outcome{}, err
	}
	// SPEC-0006 D120 (TASK-0415): write locations of the encrypted panel
	// profile (gateway targets and node_local nodes) whose last attempt
	// failed; the writer resets locations that are no longer written.
	var profileFailing int64
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.profile_locations WHERE failures > 0`).Scan(&profileFailing); err != nil {
		return Outcome{}, err
	}
	// D123: nodes whose daemon is too old for the profile commands; their
	// node_local profile is skipped, not failed.
	var profileOutdated int64
	if err := d.Pool.QueryRow(ctx, `SELECT count(DISTINCT node_id) FROM backups.profile_locations WHERE daemon_outdated`).Scan(&profileOutdated); err != nil {
		return Outcome{}, err
	}
	det := []Detail{detail("targets", targets), detail("unreachable", unreachable), detail("profile_failing", profileFailing), detail("profile_daemon_outdated", profileOutdated)}
	if unreachable > 0 {
		return outcome(Failed, CheckBackupGateway, "unreachable", det...), nil
	}
	if profileFailing > 0 {
		return outcome(Warning, CheckBackupGateway, "profile_failing", det...), nil
	}
	if profileOutdated > 0 {
		return outcome(Warning, CheckBackupGateway, "profile_daemon_outdated", det...), nil
	}
	return outcome(OK, CheckBackupGateway, "ok", det...), nil
}

// suspiciousBackups: snapshots and paths of SPEC-0006 that no admin has
// reviewed, and repositories whose prune the integrity guard refused (T-K01:
// a node may have planted index or pack objects; failed until verified).
func (d Deps) suspiciousBackups(ctx context.Context) (Outcome, error) {
	var n, refused int64
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM backups.suspicious_snapshots WHERE reviewed_at IS NULL)
		+ (SELECT count(*) FROM backups.suspicious_paths WHERE reviewed_at IS NULL),
		(SELECT count(*) FROM backups.repositories WHERE integrity_refused_at IS NOT NULL)`).Scan(&n, &refused); err != nil {
		return Outcome{}, err
	}
	det := []Detail{detail("unreviewed", n), detail("integrity_refused", refused)}
	if refused > 0 {
		return outcome(Failed, CheckSuspiciousBackups, "integrity", det...), nil
	}
	if n > 0 {
		return outcome(Warning, CheckSuspiciousBackups, "found", det...), nil
	}
	return outcome(OK, CheckSuspiciousBackups, "ok", det...), nil
}

// adminsWithoutMfa: ADR-0029, D50 (auth.Admin.AdminsWithoutFactor).
func (d Deps) adminsWithoutMfa(ctx context.Context) (Outcome, error) {
	n, err := d.AdminsWithoutFactor(ctx)
	if err != nil {
		return Outcome{}, err
	}
	det := detail("admins", int64(n))
	if n > 0 {
		return outcome(Warning, CheckAdminsWithoutMfa, "found", det), nil
	}
	return outcome(OK, CheckAdminsWithoutMfa, "ok", det), nil
}
