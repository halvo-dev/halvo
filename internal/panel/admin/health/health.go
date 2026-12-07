// Package health runs the panel's health checks (SPEC-0010 D10, D11, D24,
// D35, D49, D50, D52, D55; P-BASE-05, T-A05).
//
// A registry of checks, each with a status ok|warning|failed, a message
// key of the SPA's catalog and details that are only counts, durations,
// sizes, versions, IDs or enum words (HealthCheckDetail, S-13: never error
// text, configuration values, URLs or credentials). A refresh runs every
// check concurrently, each under a 5 s deadline and all within 30 s,
// stores the results in platform.health_results in one transaction and
// returns them; a check that errs or times out is failed with the message
// key health.<id>.error and the detail error=timeout|internal (the error
// itself goes to the redacted log only). Refreshes are coalesced for the
// instance: one that arrives while another runs waits for that run's
// result. The River job refreshes every 5 minutes.
//
// GET /health compares the X-Halvo-Health-Token header in constant time
// with the stored SHA-256 (platform.health_token); without a stored token,
// without the header or with a wrong value it answers 404 (no oracle, fail
// closed). The token is 32 random bytes, shown once.
package health

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Status is a check's outcome.
type Status string

// The statuses of HealthCheckStatus.
const (
	OK      Status = "ok"
	Warning Status = "warning"
	Failed  Status = "failed"
)

func (s Status) rank() int {
	switch s {
	case Failed:
		return 2
	case Warning:
		return 1
	}
	return 0
}

// Bounds of D10, D11, D24.
const (
	CheckTimeout   = 5 * time.Second
	RefreshTimeout = 30 * time.Second
	StaleAfter     = 15 * time.Minute
	RefreshEvery   = 5 * time.Minute
	MaxDetails     = 16
)

// The check IDs of HealthCheckID, in the SPA's order.
const (
	CheckDatabase          = "database"
	CheckJobQueue          = "job_queue"
	CheckScheduler         = "scheduler"
	CheckDiskSpace         = "disk_space"
	CheckPanelVersion      = "panel_version"
	CheckDaemons           = "daemons"
	CheckDebugMode         = "debug_mode"
	CheckMail              = "mail"
	CheckRecoveryKey       = "recovery_key"
	CheckBackupGateway     = "backup_gateway"
	CheckSuspiciousBackups = "suspicious_backups"
	CheckAdminsWithoutMfa  = "admins_without_mfa"
)

// Order is every check ID of D10.
var Order = []string{CheckDatabase, CheckJobQueue, CheckScheduler, CheckDiskSpace, CheckPanelVersion, CheckDaemons,
	CheckDebugMode, CheckMail, CheckRecoveryKey, CheckBackupGateway, CheckSuspiciousBackups, CheckAdminsWithoutMfa}

// Detail is one fact of a check.
type Detail struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Result is one check's outcome.
type Result struct {
	ID         string
	Status     Status
	MessageKey string
	Details    []Detail
	CheckedAt  time.Time
}

// Outcome is what a check function returns (the runner sets ID and time).
type Outcome struct {
	Status     Status
	MessageKey string
	Details    []Detail
}

// Check is one registered check.
type Check struct {
	ID  string
	Run func(ctx context.Context) (Outcome, error)
}

// Report is the stored state of every check.
type Report struct {
	Status       Status
	Stale        bool
	RefreshedAt  *time.Time
	FailedCount  int
	WarningCount int
	Checks       []Result
}

// Failed returns the IDs of the failed checks in Order.
func (r Report) Failed() []string {
	out := []string{}
	for _, c := range r.Checks {
		if c.Status == Failed {
			out = append(out, c.ID)
		}
	}
	return out
}

// Service runs and stores the checks.
type Service struct {
	Pool   *pgxpool.Pool
	Clock  clock.Clock
	Logger *slog.Logger
	Checks []Check
	// AfterRefresh runs after every stored refresh (the app syncs the log
	// level from app.debug there); nil does nothing.
	AfterRefresh func(ctx context.Context)

	mu       sync.Mutex
	inflight *run
}

type run struct {
	done    chan struct{}
	report  Report
	err     error
	waiters int // callers that joined the run (tests)
}

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock.Now()
}

func (s *Service) logger() *slog.Logger {
	if s.Logger == nil {
		return slog.Default()
	}
	return s.Logger
}

// Refresh runs every check now, stores the results and returns them.
// While a refresh runs, callers wait for it and get its result; the run
// itself is detached from the first caller's cancellation.
func (s *Service) Refresh(ctx context.Context) (Report, error) {
	s.mu.Lock()
	r := s.inflight
	if r == nil {
		r = &run{done: make(chan struct{})}
		s.inflight = r
		go s.execute(context.WithoutCancel(ctx), r)
	} else {
		r.waiters++
	}
	s.mu.Unlock()
	select {
	case <-r.done:
		return r.report, r.err
	case <-ctx.Done():
		return Report{}, ctx.Err()
	}
}

func (s *Service) execute(ctx context.Context, r *run) {
	defer func() {
		s.mu.Lock()
		s.inflight = nil
		s.mu.Unlock()
		close(r.done)
	}()
	ctx, cancel := context.WithTimeout(ctx, RefreshTimeout)
	defer cancel()
	results := s.runChecks(ctx)
	if err := s.store(ctx, results); err != nil {
		r.err = err
		return
	}
	r.report, r.err = s.Report(ctx)
	if r.err == nil && s.AfterRefresh != nil {
		s.AfterRefresh(ctx)
	}
}

// runChecks runs every check concurrently under CheckTimeout.
func (s *Service) runChecks(ctx context.Context) []Result {
	results := make([]Result, len(s.Checks))
	var wg sync.WaitGroup
	for i, c := range s.Checks {
		wg.Go(func() { results[i] = s.runOne(ctx, c) })
	}
	wg.Wait()
	return results
}

func (s *Service) runOne(ctx context.Context, c Check) (res Result) {
	res = Result{ID: c.ID}
	cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	type answer struct {
		out Outcome
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- answer{err: fmt.Errorf("health: check panicked: %v", p)}
			}
		}()
		out, err := c.Run(cctx)
		ch <- answer{out, err}
	}()
	var a answer
	select {
	case a = <-ch:
	case <-cctx.Done():
		a.err = cctx.Err()
	}
	res.CheckedAt = s.now().UTC().Truncate(time.Microsecond)
	if a.err == nil && validKey(a.out.MessageKey) && validStatus(a.out.Status) {
		res.Status, res.MessageKey, res.Details = a.out.Status, a.out.MessageKey, boundDetails(a.out.Details)
		return res
	}
	kind := "internal"
	if errors.Is(a.err, context.DeadlineExceeded) || cctx.Err() != nil {
		kind = "timeout"
	}
	if a.err != nil {
		s.logger().WarnContext(ctx, "Health check failed", "check", c.ID, "kind", kind, "error", a.err.Error())
	}
	res.Status, res.MessageKey, res.Details = Failed, "health."+c.ID+".error", []Detail{{Name: "error", Value: kind}}
	return res
}

func validStatus(s Status) bool { return s == OK || s == Warning || s == Failed }

func validKey(k string) bool {
	if k == "" || len(k) > 96 || k[0] < 'a' || k[0] > 'z' {
		return false
	}
	for _, c := range k {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// boundDetails keeps at most MaxDetails details with valid names and
// bounded values (HealthCheckDetail).
func boundDetails(in []Detail) []Detail {
	out := make([]Detail, 0, min(len(in), MaxDetails))
	for _, d := range in {
		if len(out) == MaxDetails {
			break
		}
		if !validKey(d.Name) || len(d.Name) > 64 || len(d.Value) > 256 {
			continue
		}
		out = append(out, d)
	}
	return out
}

// store replaces the stored results in one transaction.
func (s *Service) store(ctx context.Context, results []Result) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// One writer at a time across processes (rv0093 F4): without it
		// a concurrent DELETE skips the other's new rows and its INSERT
		// hits the primary key.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('halvo.health.results', 0))`); err != nil {
			return fmt.Errorf("health: store: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM platform.health_results`); err != nil {
			return fmt.Errorf("health: store: %w", err)
		}
		for _, r := range results {
			details, err := json.Marshal(r.Details)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO platform.health_results (check_id, status, message_key, details, checked_at)
				VALUES ($1, $2, $3, $4, $5)`, r.ID, string(r.Status), r.MessageKey, details, r.CheckedAt); err != nil {
				return fmt.Errorf("health: store: %w", err)
			}
		}
		return nil
	})
}

// Report reads the stored results (D10): the badge counts failed checks;
// stale when there are none or the newest is older than StaleAfter (D11).
func (s *Service) Report(ctx context.Context) (Report, error) {
	rows, err := s.Pool.Query(ctx, `SELECT check_id, status, message_key, details, checked_at FROM platform.health_results`)
	if err != nil {
		return Report{}, fmt.Errorf("health: read: %w", err)
	}
	defer rows.Close()
	out := Report{Status: OK, Checks: []Result{}}
	for rows.Next() {
		var r Result
		var status string
		var details []byte
		if err := rows.Scan(&r.ID, &status, &r.MessageKey, &details, &r.CheckedAt); err != nil {
			return Report{}, fmt.Errorf("health: read: %w", err)
		}
		r.Status = Status(status)
		if err := json.Unmarshal(details, &r.Details); err != nil || r.Details == nil {
			r.Details = []Detail{}
		}
		if out.RefreshedAt == nil || r.CheckedAt.After(*out.RefreshedAt) {
			t := r.CheckedAt
			out.RefreshedAt = &t
		}
		switch r.Status {
		case Failed:
			out.FailedCount++
		case Warning:
			out.WarningCount++
		}
		if r.Status.rank() > out.Status.rank() {
			out.Status = r.Status
		}
		out.Checks = append(out.Checks, r)
	}
	if err := rows.Err(); err != nil {
		return Report{}, fmt.Errorf("health: read: %w", err)
	}
	slices.SortFunc(out.Checks, func(a, b Result) int { return orderOf(a.ID) - orderOf(b.ID) })
	out.Stale = out.RefreshedAt == nil || s.now().Sub(*out.RefreshedAt) > StaleAfter
	return out, nil
}

func orderOf(id string) int {
	if i := slices.Index(Order, id); i >= 0 {
		return i
	}
	return len(Order)
}

// ProbeStatus is the answer of GET /health.
type ProbeStatus string

// The statuses of HealthProbe.
const (
	ProbeOK      ProbeStatus = "ok"
	ProbeFailing ProbeStatus = "failing"
	ProbeStale   ProbeStatus = "stale"
)

// ErrNoToken answers 404: no stored token, no header or a wrong token.
var ErrNoToken = errors.New("health: not found")

// Probe answers GET /health (D11, D35, D52): ErrNoToken unless token
// matches the stored SHA-256 (constant-time); otherwise ok, or failing
// with the failed check IDs, or stale when the last refresh is older than
// StaleAfter.
func (s *Service) Probe(ctx context.Context, token *string) (ProbeStatus, []string, error) {
	var stored []byte
	err := s.Pool.QueryRow(ctx, `SELECT token_sha256 FROM platform.health_token WHERE singleton`).Scan(&stored)
	if db.IsNoRows(err) {
		stored = nil
	} else if err != nil {
		return "", nil, fmt.Errorf("health: token: %w", err)
	}
	// Hash and compare even without a header or stored token, so the
	// three refusals cost the same.
	given := ""
	if token != nil {
		given = *token
	}
	sum := sha256.Sum256([]byte(given))
	want := make([]byte, sha256.Size)
	copy(want, stored)
	match := subtle.ConstantTimeCompare(sum[:], want) == 1
	if !match || token == nil || len(stored) != sha256.Size {
		return "", nil, ErrNoToken
	}
	rep, err := s.Report(ctx)
	if err != nil {
		return "", nil, err
	}
	failed := rep.Failed()
	switch {
	case len(failed) > 0:
		return ProbeFailing, failed, nil
	case rep.Stale:
		return ProbeStale, failed, nil
	}
	return ProbeOK, nil, nil
}

// TokenBytes is the size of the random health token (D35).
const TokenBytes = 32

// RotateTokenTx generates a new token, stores only its SHA-256 in tx
// (replacing the previous one, which stops working at commit) and returns
// it for the one response that shows it.
func RotateTokenTx(ctx context.Context, tx pgx.Tx, now time.Time) (secret.Secret, error) {
	raw := make([]byte, TokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return secret.Secret{}, fmt.Errorf("health: token: %w", err)
	}
	tok := secret.New(base64.RawURLEncoding.EncodeToString(raw))
	sum := sha256.Sum256(tok.RevealBytes())
	if _, err := tx.Exec(ctx, `INSERT INTO platform.health_token (singleton, token_sha256, created_at) VALUES (true, $1, $2)
		ON CONFLICT (singleton) DO UPDATE SET token_sha256 = EXCLUDED.token_sha256, created_at = EXCLUDED.created_at`, sum[:], now); err != nil {
		return secret.Secret{}, fmt.Errorf("health: token: %w", err)
	}
	return tok, nil
}
