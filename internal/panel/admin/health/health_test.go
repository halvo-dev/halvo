package health_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

type world struct {
	t    *testing.T
	p    *paneltest.Panel
	deps health.Deps
	free atomic.Uint64
	fail atomic.Bool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t}
	w.free.Store(100 << 30)
	statfs := func(string) (uint64, uint64, error) {
		if w.fail.Load() {
			return 0, 0, errors.New("statfs: input/output error at /var/lib/halvo")
		}
		return w.free.Load(), 1000 << 30, nil
	}
	w.p = paneltest.New(t, paneltest.Options{Statfs: statfs})
	a := w.p.App
	w.deps = health.Deps{
		Pool: w.p.Pool, Clock: w.p.Clock, Statfs: statfs, PanelVersion: "v9.9.9", ContractVersion: "v1.8",
		Dirs:  []health.Dir{{Name: "data", Path: t.TempDir()}, {Name: "log", Path: w.p.LogFiles.Dir()}},
		Debug: func(ctx context.Context) (bool, error) { return a.Settings.Bool(ctx, nil, gensettings.AppDebug) },
		MailConfigured: func(ctx context.Context) (bool, error) {
			host, err := a.Settings.String(ctx, nil, gensettings.MailHost)
			return host != "", err
		},
		AdminsWithoutFactor: func(ctx context.Context) (int, error) {
			l, err := a.Auth.Admin().AdminsWithoutFactor(ctx)
			return len(l), err
		},
	}
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

func (w *world) check(id string) health.Outcome {
	w.t.Helper()
	for _, c := range w.deps.Checks() {
		if c.ID == id {
			out, err := c.Run(context.Background())
			if err != nil {
				w.t.Fatalf("%s: %v", id, err)
			}
			return out
		}
	}
	w.t.Fatalf("no check %s", id)
	return health.Outcome{}
}

func (w *world) want(id string, status health.Status, key string) health.Outcome {
	w.t.Helper()
	out := w.check(id)
	if out.Status != status || out.MessageKey != key {
		w.t.Fatalf("%s: %s %s %v, want %s %s", id, out.Status, out.MessageKey, out.Details, status, key)
	}
	return out
}

func (w *world) setting(key gensettings.Key, v any) {
	w.t.Helper()
	ev := activityBase()
	if _, err := w.p.App.Settings.Update(context.Background(), ev, map[string]settings.Change{string(key): {Value: v}}); err != nil {
		w.t.Fatal(err)
	}
}

// SPEC-0010 AC-04: every check of D10 with failure injection (D43's
// node_sftp_read_only_unsupported is removed by D46). Message keys are the
// SPA's catalog (web/app/src/features/admin-health/health-model.ts).
// AC: SPEC-0010 AC-04
func TestEveryCheckWithFailureInjection(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if len(w.deps.Checks()) != len(health.Order) {
		t.Fatal("the registry is not the twelve checks of D10")
	}
	for i, c := range w.deps.Checks() {
		if c.ID != health.Order[i] {
			t.Fatalf("check %d is %s", i, c.ID)
		}
	}

	t.Run("database", func(t *testing.T) {
		w.want(health.CheckDatabase, health.OK, "health.database.ok")
		closed, err := pgxpool.New(ctx, w.p.DBURL.Reveal())
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		down := w.deps
		down.Pool = closed
		out, err := down.Checks()[0].Run(ctx)
		if err != nil || out.Status != health.Failed || out.MessageKey != "health.database.unreachable" {
			t.Fatalf("%+v %v", out, err)
		}
	})
	t.Run("job_queue", func(t *testing.T) {
		w.want(health.CheckJobQueue, health.OK, "health.job_queue.ok")
		now := w.p.Clock.Now()
		for range health.RetryBacklog {
			w.exec(`INSERT INTO river_job (args, kind, max_attempts, priority, queue, state, scheduled_at, attempt, attempted_at, created_at)
				VALUES ('{}', 'test.retry', 5, 1, 'default', 'retryable', $1, 1, $1, $1)`, now)
		}
		w.want(health.CheckJobQueue, health.Warning, "health.job_queue.backlog")
		w.exec(`INSERT INTO river_job (args, kind, max_attempts, priority, queue, state, scheduled_at, attempt, attempted_at, created_at)
			VALUES ('{}', 'test.stuck', 5, 1, 'default', 'running', $1, 1, $1, $1)`, now.Add(-16*time.Minute))
		w.want(health.CheckJobQueue, health.Failed, "health.job_queue.stuck")
		w.exec(`DELETE FROM river_job WHERE kind LIKE 'test.%'`)
		// rv0093 F1: a kind with a long timeout is stuck only past its own
		// budget plus 15 minutes.
		w.deps.JobBudgets = map[string]time.Duration{"backups.infrastructure": 48 * time.Hour}
		w.exec(`INSERT INTO river_job (args, kind, max_attempts, priority, queue, state, scheduled_at, attempt, attempted_at, created_at)
			VALUES ('{}', 'backups.infrastructure', 5, 1, 'default', 'running', $1, 1, $1, $1)`, now.Add(-20*time.Minute))
		w.want(health.CheckJobQueue, health.OK, "health.job_queue.ok")
		w.exec(`UPDATE river_job SET attempted_at = $1 WHERE kind = 'backups.infrastructure'`, now.Add(-48*time.Hour-16*time.Minute))
		w.want(health.CheckJobQueue, health.Failed, "health.job_queue.stuck")
		w.exec(`DELETE FROM river_job WHERE kind = 'backups.infrastructure'`)
		w.deps.JobBudgets = nil
	})
	t.Run("scheduler", func(t *testing.T) {
		w.want(health.CheckScheduler, health.Failed, "health.scheduler.stale") // never ran
		now := w.p.Clock.Now()
		w.exec(`INSERT INTO river_job (args, kind, max_attempts, priority, queue, state, scheduled_at, attempt, attempted_at, created_at, finalized_at)
			VALUES ('{}', $2, 1, 1, 'default', 'completed', $1, 1, $1, $1, $1)`, now.Add(-time.Minute), health.SchedulerJobKind)
		w.want(health.CheckScheduler, health.OK, "health.scheduler.ok")
		w.p.Clock.Advance(2 * time.Minute)
		w.want(health.CheckScheduler, health.Failed, "health.scheduler.stale")
		// rv0093 F5: right after a start the first dispatch may still be
		// pending; up to SchedulerStale after the start that is not stale.
		w.deps.StartedAt = w.p.Clock.Now().Add(-30 * time.Second)
		out := w.want(health.CheckScheduler, health.OK, "health.scheduler.ok")
		if out.Details[0] != (health.Detail{Name: "state", Value: "starting"}) {
			t.Fatal(out.Details)
		}
		w.deps.StartedAt = w.p.Clock.Now().Add(-health.SchedulerStale - time.Second)
		w.want(health.CheckScheduler, health.Failed, "health.scheduler.stale")
		w.exec(`DELETE FROM river_job WHERE kind = $1`, health.SchedulerJobKind)
		w.deps.StartedAt = w.p.Clock.Now()
		w.want(health.CheckScheduler, health.OK, "health.scheduler.ok") // a fresh install
		w.deps.StartedAt = time.Time{}
	})
	t.Run("disk_space", func(t *testing.T) {
		w.want(health.CheckDiskSpace, health.OK, "health.disk_space.ok")
		w.free.Store(900 << 20) // < 1 GiB
		w.want(health.CheckDiskSpace, health.Warning, "health.disk_space.low")
		w.free.Store(40 << 30) // 4 % of 1000 GiB
		w.want(health.CheckDiskSpace, health.Warning, "health.disk_space.low")
		w.free.Store(100 << 30)
		w.fail.Store(true)
		if _, err := w.deps.Checks()[3].Run(ctx); err == nil {
			t.Fatal("a statfs failure is not an error")
		}
		w.fail.Store(false)
		gone := w.deps
		gone.Dirs = []health.Dir{{Name: "log"}}
		if _, err := gone.Checks()[3].Run(ctx); err == nil {
			t.Fatal("an unavailable log directory is not an error")
		}
	})
	t.Run("panel_version", func(t *testing.T) {
		out := w.want(health.CheckPanelVersion, health.OK, "health.panel_version.ok")
		if out.Details[0] != (health.Detail{Name: "version", Value: "v9.9.9"}) {
			t.Fatal(out.Details)
		}
	})
	t.Run("daemons", func(t *testing.T) {
		w.want(health.CheckDaemons, health.OK, "health.daemons.ok")
		node, _ := w.p.CreateNode("h1")
		now := w.p.Clock.Now()
		w.exec(`UPDATE infra.nodes SET enrollment_epoch = 1, public_key = $2, enrolled_at = $3, last_seen_at = $3,
			daemon_version = 'v9.9.9', contract_version = 'v1.8' WHERE id = $1`, node, make([]byte, 32), now)
		w.want(health.CheckDaemons, health.OK, "health.daemons.ok")
		w.exec(`UPDATE infra.nodes SET daemon_version = 'v9.9.8' WHERE id = $1`, node)
		w.want(health.CheckDaemons, health.Warning, "health.daemons.outdated")
		w.exec(`UPDATE infra.nodes SET last_seen_at = $2 WHERE id = $1`, node, now.Add(-6*time.Minute))
		w.want(health.CheckDaemons, health.Failed, "health.daemons.offline")
		w.exec(`DELETE FROM infra.nodes WHERE id = $1`, node)
	})
	t.Run("debug_mode", func(t *testing.T) {
		w.want(health.CheckDebugMode, health.OK, "health.debug_mode.ok")
		w.setting(gensettings.AppDebug, true)
		w.want(health.CheckDebugMode, health.Warning, "health.debug_mode.on")
		w.setting(gensettings.AppDebug, false)
	})
	t.Run("mail", func(t *testing.T) {
		w.want(health.CheckMail, health.Warning, "health.mail.not_configured")
		w.setting(gensettings.MailHost, "smtp.example.test")
		w.want(health.CheckMail, health.OK, "health.mail.ok")
	})
	node, _ := w.p.CreateNode("h2")
	target := ids.New(ids.BackupTarget)
	repo := ids.New(ids.BackupRepository)
	t.Run("recovery_key", func(t *testing.T) {
		w.want(health.CheckRecoveryKey, health.Warning, "health.recovery_key.missing")
		w.exec(`INSERT INTO backups.recovery_config (public_key, fingerprint, created_at) VALUES ($1, repeat('a', 32), now())`, make([]byte, 32))
		w.want(health.CheckRecoveryKey, health.OK, "health.recovery_key.ok")
	})
	t.Run("backup_gateway", func(t *testing.T) {
		w.want(health.CheckBackupGateway, health.OK, "health.backup_gateway.ok")
		w.exec(`INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ($1, 'gw', 'gateway_disk', '/srv/b', 'https://gw.example:8443', now())`, target)
		w.exec(`INSERT INTO backups.repositories (id, origin_server_id, origin_server_name, target_id, node_id, path, server_key, credential_user, credential_password, state, bound_bytes, created_at)
			VALUES ($1, 'srv_x', 'x', $2, $3, 'p', '\x00', 'u', '\x00', 'ready', 1073741824, now())`, repo, target, node)
		at := w.p.Clock.Now()
		w.exec(`INSERT INTO backups.backups (id, repository_id, name, state, created_at, finished_at) VALUES ($1, $2, 'ok', 'succeeded', $3, $3)`, ids.New(ids.Backup), repo, at.Add(-time.Hour))
		w.want(health.CheckBackupGateway, health.OK, "health.backup_gateway.ok")
		w.exec(`INSERT INTO backups.backups (id, repository_id, name, state, error_code, created_at, finished_at) VALUES ($1, $2, 'bad', 'failed', 'backup_target_unavailable', $3, $3)`, ids.New(ids.Backup), repo, at)
		w.want(health.CheckBackupGateway, health.Failed, "health.backup_gateway.unreachable")
	})
	t.Run("suspicious_backups", func(t *testing.T) {
		w.want(health.CheckSuspiciousBackups, health.OK, "health.suspicious_backups.ok")
		w.exec(`INSERT INTO backups.suspicious_snapshots (repository_id, snapshot_id, time, first_seen_at) VALUES ($1, repeat('b', 64), now(), now())`, repo)
		w.want(health.CheckSuspiciousBackups, health.Warning, "health.suspicious_backups.found")
		w.exec(`UPDATE backups.suspicious_snapshots SET reviewed_at = now(), decision = 'reviewed'`)
		w.want(health.CheckSuspiciousBackups, health.OK, "health.suspicious_backups.ok")
		// T-K01: a refused prune fails the check until a verification passes.
		w.exec(`UPDATE backups.repositories SET integrity_refused_at = now(), integrity_refusal = 'read_data_failed' WHERE id = $1`, repo)
		w.want(health.CheckSuspiciousBackups, health.Failed, "health.suspicious_backups.integrity")
		w.exec(`UPDATE backups.repositories SET integrity_refused_at = NULL, integrity_refusal = NULL WHERE id = $1`, repo)
		w.want(health.CheckSuspiciousBackups, health.OK, "health.suspicious_backups.ok")
	})
	t.Run("admins_without_mfa", func(t *testing.T) {
		w.want(health.CheckAdminsWithoutMfa, health.OK, "health.admins_without_mfa.ok")
		w.p.CreateUser("rootless", true)
		out := w.want(health.CheckAdminsWithoutMfa, health.Warning, "health.admins_without_mfa.found")
		if out.Details[0] != (health.Detail{Name: "admins", Value: "1"}) {
			t.Fatal(out.Details)
		}
	})
}

// D10, D24: a check that errs or exceeds its 5 s deadline is failed with
// health.<id>.error and error=internal|timeout, never the error text
// (TASK-0090 F5); the refresh stores and reports every result.
func TestRefreshTimeoutsErrorsAndStale(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	leak := fmt.Sprintf("postgres://halvo:%s@db/halvo", "Pg-s3cret")
	svc := &health.Service{Pool: w.p.Pool, Clock: w.p.Clock, Logger: w.p.Logs.Logger(), Checks: []health.Check{
		{ID: health.CheckDatabase, Run: func(context.Context) (health.Outcome, error) {
			return health.Outcome{Status: health.OK, MessageKey: "health.database.ok", Details: []health.Detail{{Name: "latency_ms", Value: "1"}}}, nil
		}},
		{ID: health.CheckMail, Run: func(context.Context) (health.Outcome, error) {
			return health.Outcome{}, errors.New("dial " + leak)
		}},
		{ID: health.CheckJobQueue, Run: func(ctx context.Context) (health.Outcome, error) {
			<-ctx.Done() // never answers on its own
			return health.Outcome{}, ctx.Err()
		}},
		{ID: health.CheckDebugMode, Run: func(context.Context) (health.Outcome, error) { panic(leak) }},
	}}
	rep, err := svc.Report(ctx)
	if err != nil || !rep.Stale || rep.RefreshedAt != nil || len(rep.Checks) != 0 {
		t.Fatalf("before any refresh: %+v %v", rep, err)
	}
	rep, err = svc.Refresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != health.Failed || rep.FailedCount != 3 || rep.Stale || len(rep.Checks) != 4 || rep.Checks[0].ID != health.CheckDatabase || rep.Checks[1].ID != health.CheckJobQueue {
		t.Fatalf("%+v", rep)
	}
	byID := map[string]health.Result{}
	for _, c := range rep.Checks {
		byID[c.ID] = c
	}
	if c := byID[health.CheckJobQueue]; c.MessageKey != "health.job_queue.error" || c.Details[0] != (health.Detail{Name: "error", Value: "timeout"}) {
		t.Fatalf("timeout: %+v", c)
	}
	if c := byID[health.CheckMail]; c.MessageKey != "health.mail.error" || c.Details[0] != (health.Detail{Name: "error", Value: "internal"}) {
		t.Fatalf("error: %+v", c)
	}
	raw, _ := json.Marshal(rep)
	var stored string
	if err := w.p.Pool.QueryRow(ctx, `SELECT string_agg(details::text || message_key, ',') FROM platform.health_results`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Pg-s3cret") || strings.Contains(stored, "Pg-s3cret") || strings.Contains(stored, "postgres://") {
		t.Fatal("error text reached the health report")
	}
	w.p.Clock.Advance(health.StaleAfter + time.Second)
	if rep, _ := svc.Report(ctx); !rep.Stale {
		t.Fatal("not stale after 15 minutes")
	}
}

// TASK-0090 F4: refreshes coalesce for the instance; callers that arrive
// while a run is going get that run's result and the checks run once
// (rv0093 F9: the run is released only after every caller joined it).
func TestRefreshCoalesces(t *testing.T) {
	w := newWorld(t)
	var runs atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	svc := &health.Service{Pool: w.p.Pool, Clock: w.p.Clock, Checks: []health.Check{{ID: health.CheckDatabase, Run: func(context.Context) (health.Outcome, error) {
		if runs.Add(1) == 1 {
			close(started)
		}
		<-release
		return health.Outcome{Status: health.OK, MessageKey: "health.database.ok"}, nil
	}}}}
	var wg sync.WaitGroup
	reports := make([]health.Report, 5)
	refresh := func(i int) {
		r, err := svc.Refresh(context.Background())
		if err != nil {
			t.Error(err)
		}
		reports[i] = r
	}
	wg.Go(func() { refresh(0) })
	<-started
	for i := 1; i < len(reports); i++ {
		wg.Go(func() { refresh(i) })
	}
	for health.InflightWaiters(svc) < len(reports)-1 {
		runtime.Gosched() // until the four later callers joined; no timing assertion
	}
	close(release)
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("%d runs", runs.Load())
	}
	for _, r := range reports[1:] {
		if r.RefreshedAt == nil || !r.RefreshedAt.Equal(*reports[0].RefreshedAt) {
			t.Fatal("callers got different runs")
		}
	}
}

// rv0093 F4: refreshes of two processes (two services on one database)
// never collide on the results' primary key.
func TestConcurrentStoresAcrossProcesses(t *testing.T) {
	w := newWorld(t)
	mk := func() *health.Service {
		return &health.Service{Pool: w.p.Pool, Clock: w.p.Clock, Checks: w.deps.Checks()}
	}
	a, b := mk(), mk()
	var wg sync.WaitGroup
	for range 10 {
		for _, s := range []*health.Service{a, b} {
			wg.Go(func() {
				if _, err := s.Refresh(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	var n int
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM platform.health_results`).Scan(&n); err != nil || n != 12 {
		t.Fatalf("%d rows %v", n, err)
	}
}

// D11, D35, D52: the probe is 404 without a token row, without a header and
// with a wrong value; with the token ok, failing (IDs only) or stale.
func TestProbeAndToken(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := &health.Service{Pool: w.p.Pool, Clock: w.p.Clock, Checks: []health.Check{{ID: health.CheckMail, Run: func(context.Context) (health.Outcome, error) {
		return health.Outcome{Status: health.OK, MessageKey: "health.mail.ok"}, nil
	}}}}
	str := func(s string) *string { return &s }
	if _, _, err := svc.Probe(ctx, str("anything")); !errors.Is(err, health.ErrNoToken) {
		t.Fatalf("unset token: %v", err)
	}
	if _, _, err := svc.Probe(ctx, str("")); !errors.Is(err, health.ErrNoToken) {
		t.Fatalf("empty header and no row: %v", err)
	}
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, err := health.RotateTokenTx(ctx, tx, w.p.Clock.Now())
	if err != nil || tx.Commit(ctx) != nil {
		t.Fatal(err)
	}
	if len(first.Reveal()) != 43 {
		t.Fatal("token is not 32 bytes base64url")
	}
	var stored []byte
	if err := w.p.Pool.QueryRow(ctx, `SELECT token_sha256 FROM platform.health_token`).Scan(&stored); err != nil || len(stored) != 32 || strings.Contains(string(stored), first.Reveal()) {
		t.Fatal("token not stored as SHA-256 only")
	}
	for _, bad := range []*string{nil, str(""), str(first.Reveal()[:42]), str(first.Reveal() + "x"), str(strings.ToUpper(first.Reveal()))} {
		if _, _, err := svc.Probe(ctx, bad); !errors.Is(err, health.ErrNoToken) {
			t.Fatalf("wrong token %v: %v", bad, err)
		}
	}
	tok := first.Reveal()
	if st, _, err := svc.Probe(ctx, &tok); err != nil || st != health.ProbeStale {
		t.Fatalf("no refresh yet: %s %v", st, err)
	}
	if _, err := svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if st, failed, err := svc.Probe(ctx, &tok); err != nil || st != health.ProbeOK || failed != nil {
		t.Fatalf("%s %v %v", st, failed, err)
	}
	svc.Checks[0].Run = func(context.Context) (health.Outcome, error) {
		return health.Outcome{Status: health.Failed, MessageKey: "health.mail.x"}, nil
	}
	if _, err := svc.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if st, failed, err := svc.Probe(ctx, &tok); err != nil || st != health.ProbeFailing || len(failed) != 1 || failed[0] != health.CheckMail {
		t.Fatalf("%s %v %v", st, failed, err)
	}
	// Rotation: the previous token stops working at once.
	tx, _ = w.p.Pool.Begin(ctx)
	second, err := health.RotateTokenTx(ctx, tx, w.p.Clock.Now())
	if err != nil || tx.Commit(ctx) != nil || second.Reveal() == tok {
		t.Fatal(err)
	}
	if _, _, err := svc.Probe(ctx, &tok); !errors.Is(err, health.ErrNoToken) {
		t.Fatal("the old token still works")
	}
}

func activityBase() genactivity.Event { return activity.Origin(context.Background(), authz.Subject{}) }
