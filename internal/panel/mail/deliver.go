package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	netmail "net/mail"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Delivery bounds (D12, D41, D63).
const (
	// RecipientLimit and KeyLimit are the hourly limits per recipient and
	// per causing server (else actor); excess rows wait (no global key).
	RecipientLimit = 20
	KeyLimit       = 200
	// Lease covers one attempt: Send ends within connect + message timeout.
	Lease = ConnectTimeout + MessageTimeout + 30*time.Second
	// Retention keeps sent, failed and canceled rows 30 days.
	Retention = 30 * 24 * time.Hour
	// RoundBudget bounds the mails one lane sends per delivery job.
	RoundBudget = 100
	// AuthPoll is how often the reserved lane looks for new auth mails
	// while the other lanes of the round are still sending (D41).
	AuthPoll = 2 * time.Second
	// lockTimeout bounds every wait for an outbox row lock.
	lockTimeout = "2s"
)

// Lanes of the outbox (the generated mail.outbox.lane column, 00068).
const (
	LaneAuth   = "auth"
	LaneNotify = "notify"
)

// Backoff is the retry schedule after a retryable message failure (D12):
// attempt n (1-based) waits Backoff[n-1]; after the last one the row fails.
var Backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}

// MaxAttempts is the first send plus one retry per Backoff step.
var MaxAttempts = len(Backoff) + 1

// Delivery sends outbox rows (D12, D35, D41, D63). Every send runs outside
// any transaction: a short claim transaction leases one row, delivery
// follows, and a new transaction settles the row only if the lease
// still matches (TASK-0069 re-check R1).
type Delivery struct {
	Pool      *pgxpool.Pool
	Clock     clock.Clock
	Logger    *slog.Logger
	Settings  Settings
	Outbox    *Outbox
	Renderer  Renderer
	Transport *Transport
	// AuthPoll overrides the reserved lane's poll interval (tests).
	AuthPoll time.Duration

	providerDo  func(*http.Request) (*http.Response, error)
	sendmailRun func(*exec.Cmd) error
}

func (d *Delivery) now() time.Time {
	if d.Clock == nil {
		return time.Now()
	}
	return d.Clock.Now()
}

func (d *Delivery) logger() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

// Claimed is one leased row with its decrypted auth token (zero for
// notification templates).
type Claimed struct {
	ID        int64
	Template  string
	Recipient string
	Locale    string
	Data      []byte
	Attempts  int32
	LeaseID   pgtype.UUID
	Token     secret.Secret
}

func newLease() pgtype.UUID {
	var u pgtype.UUID
	_, _ = rand.Read(u.Bytes[:])
	u.Bytes[6] = u.Bytes[6]&0x0f | 0x40
	u.Bytes[8] = u.Bytes[8]&0x3f | 0x80
	u.Valid = true
	return u
}

// Claim leases the next row (D41, D63): auth mails first in every lane,
// then, unless authOnly (the reserved lane), notifications. Each lane is
// read through its claim index in next_attempt_at order; within the head
// of the lane the least recently claimed fairness key goes first. A
// notification over its recipient or key limit defers the held rows of
// that recipient or key to the end of the window and the claim looks
// again. It returns nil when nothing is due.
func (d *Delivery) Claim(ctx context.Context, authOnly bool) (*Claimed, error) {
	lanes := []string{LaneAuth}
	if !authOnly {
		lanes = append(lanes, LaneNotify)
	}
	for _, lane := range lanes {
		// Each retry dropped an expired auth mail or deferred a held key
		// or recipient; both shrink the head, so the bound only guards
		// against a pathological queue.
		for range 64 {
			c, retry, err := d.claimOnce(ctx, lane)
			if err != nil || c != nil {
				return c, err
			}
			if !retry {
				break
			}
		}
	}
	return nil, nil
}

// claimOnce reports retry when it dropped an expired auth mail or deferred
// held rows and the lane should look again.
func (d *Delivery) claimOnce(ctx context.Context, lane string) (*Claimed, bool, error) {
	now := d.now()
	window := now.Add(-time.Hour)
	var out *Claimed
	retry := false
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeout+"'"); err != nil {
			return err
		}
		q := store.New(tx)
		if _, err := q.ReleaseExpired(ctx, store.ReleaseExpiredParams{Now: &now, MaxAttempts: int32(MaxAttempts)}); err != nil { //nolint:gosec // small constant
			return fmt.Errorf("mail: release expired leases: %w", err)
		}
		row, err := q.ClaimCandidate(ctx, store.ClaimCandidateParams{Lane: &lane, Now: now})
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mail: claim: %w", err)
		}
		c := &Claimed{ID: row.ID, Template: row.Template, Recipient: row.RecipientAddress, Locale: row.Locale, Data: row.Data}
		// Lock order: the outbox row (above), the fair key row, the
		// recipient; every lane takes them in this order.
		if err := q.TouchFairKey(ctx, store.TouchFairKeyParams{FairKey: row.FairKey, Now: now}); err != nil {
			return fmt.Errorf("mail: fair key: %w", err)
		}
		if lane == LaneNotify {
			// The head was read before concurrent lanes committed; recount
			// under the locks so the hourly limits are exact.
			if err := q.LockRecipient(ctx, row.RecipientAddress); err != nil {
				return fmt.Errorf("mail: lock recipient: %w", err)
			}
			over, err := q.OverLimit(ctx, store.OverLimitParams{WindowStart: &window, Recipient: row.RecipientAddress,
				RecipientLimit: RecipientLimit, FairKey: row.FairKey, KeyLimit: KeyLimit})
			if err != nil {
				return fmt.Errorf("mail: limits: %w", err)
			}
			if over.RecipientOver || over.KeyOver {
				// The held rows leave the head until the window has moved
				// past every counted attempt (D41: excess rows wait).
				until := now.Add(time.Hour)
				if over.RecipientOver {
					if _, err := q.DeferRecipient(ctx, store.DeferRecipientParams{Until: until, Recipient: row.RecipientAddress}); err != nil {
						return fmt.Errorf("mail: defer recipient: %w", err)
					}
				}
				if over.KeyOver {
					if _, err := q.DeferKey(ctx, store.DeferKeyParams{Until: until, FairKey: row.FairKey}); err != nil {
						return fmt.Errorf("mail: defer key: %w", err)
					}
				}
				retry = true
				return nil
			}
		} else {
			// D41: an auth mail whose payload expired is dropped.
			p, err := q.GetAuthPayload(ctx, row.ID)
			if err != nil && !db.IsNoRows(err) {
				return fmt.Errorf("mail: auth payload: %w", err)
			}
			var tok secret.Secret
			if err == nil && p.ExpiresAt.After(now) {
				tok, err = d.Outbox.OpenPayload(row.ID, p.Ciphertext)
			}
			if db.IsNoRows(err) || err != nil || tok.IsZero() {
				// Expired, missing or undecryptable: never sendable; the
				// payload goes too (D35).
				if err := q.DropClaimed(ctx, row.ID); err != nil {
					return fmt.Errorf("mail: drop auth mail: %w", err)
				}
				if _, err := q.DeletePayloads(ctx, []int64{row.ID}); err != nil {
					return fmt.Errorf("mail: drop auth payload: %w", err)
				}
				retry = true
				return nil
			}
			c.Token = tok
		}
		c.LeaseID = newLease()
		expires := now.Add(Lease)
		if err := q.StartAttempt(ctx, store.StartAttemptParams{LeaseID: c.LeaseID, LeaseExpiresAt: &expires, Now: &now, ID: row.ID}); err != nil {
			return fmt.Errorf("mail: start attempt: %w", err)
		}
		c.Attempts = row.Attempts + 1
		out = c
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, retry, nil
}

// Outcome is the settled state of one attempt.
type Outcome string

// The outcomes of Settle.
const (
	OutcomeSent     Outcome = "sent"
	OutcomeRetry    Outcome = "retry"
	OutcomeFailed   Outcome = "failed"
	OutcomeRequeued Outcome = "requeued"
	OutcomeStale    Outcome = "stale"
)

// Settle records the result of one attempt in a new transaction, only while
// the row's lease is still the attempt's (a re-claimed row is left to its
// new lease). A session-level failure requeues the row without counting
// the attempt (D63); terminal rows lose their auth payload (D35).
func (d *Delivery) Settle(ctx context.Context, c *Claimed, sendErr error) (Outcome, error) {
	now := d.now()
	outcome := OutcomeSent
	if sendErr != nil {
		outcome = OutcomeFailed
		se, ok := errors.AsType[*SendError](sendErr)
		switch {
		case ok && se.Session:
			outcome = OutcomeRequeued
		case ok && se.Retry && int(c.Attempts) < MaxAttempts:
			outcome = OutcomeRetry
		}
	}
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeout+"'"); err != nil {
			return err
		}
		q := store.New(tx)
		errType := ErrorTypeSendFailed
		var n int64
		var err error
		switch outcome {
		case OutcomeSent:
			n, err = q.SettleSent(ctx, store.SettleSentParams{Now: &now, ID: c.ID, LeaseID: c.LeaseID})
		case OutcomeRequeued:
			n, err = q.SettleRequeue(ctx, store.SettleRequeueParams{ID: c.ID, LeaseID: c.LeaseID})
		case OutcomeRetry:
			n, err = q.SettleRetry(ctx, store.SettleRetryParams{NextAttemptAt: now.Add(Backoff[c.Attempts-1]), ErrorType: &errType, ID: c.ID, LeaseID: c.LeaseID})
		default:
			n, err = q.SettleFailed(ctx, store.SettleFailedParams{ErrorType: &errType, ID: c.ID, LeaseID: c.LeaseID})
		}
		if err != nil {
			return fmt.Errorf("mail: settle: %w", err)
		}
		if n == 0 {
			outcome = OutcomeStale
			return nil
		}
		if outcome == OutcomeSent || outcome == OutcomeFailed {
			if _, err := q.DeletePayloads(ctx, []int64{c.ID}); err != nil {
				return fmt.Errorf("mail: delete payload: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// Config loads the selected transport's configuration.
func (d *Delivery) Config(ctx context.Context) (Config, error) {
	return LoadConfig(ctx, d.Settings, d.Pool)
}

// Configured reports whether the selected transport has its required settings.
// Auth uses it for mail_not_configured.
func (d *Delivery) Configured(ctx context.Context) (bool, error) {
	c, err := d.Config(ctx)
	if err != nil {
		return false, err
	}
	return c.Configured(), nil
}

// sendClaimed renders and sends one message outside any transaction.
func (d *Delivery) sendClaimed(ctx context.Context, cfg Config, c *Claimed) error {
	td, err := d.Renderer.Data(c.Template, c.Locale, c.Data, c.Token)
	if err != nil {
		return &SendError{Stage: StageData, Detail: "The mail could not be rendered."}
	}
	rendered, err := d.Renderer.Render(c.Template, c.Locale, td)
	if err != nil {
		return &SendError{Stage: StageData, Detail: "The mail could not be rendered."}
	}
	from := netmail.Address{Name: cfg.FromName, Address: cfg.FromAddress}
	return d.sendRendered(ctx, cfg, c, from, rendered)
}

// fingerprint identifies the effective configuration without any secret
// (D63: a settings change resumes paused delivery): the non-secret values
// and the last change of a stored mail.* setting (which covers credentials).
func (d *Delivery) fingerprint(ctx context.Context, c Config) ([]byte, error) {
	changed, err := store.New(d.Pool).MailSettingsChangedAt(ctx)
	if err != nil {
		return nil, fmt.Errorf("mail: settings change: %w", err)
	}
	h := sha256.New()
	values := []string{c.Host, strconv.Itoa(int(c.Port)), c.Encryption, c.Username, c.FromAddress, c.FromName,
		strconv.FormatBool(c.AllowPrivate), strconv.FormatBool(!c.Password.IsZero()), strconv.FormatInt(changed.UnixMicro(), 10)}
	// Preserve existing SMTP fingerprints across upgrades.
	if c.transport != "" && c.transport != transportSMTP {
		values = append(values, c.transport, c.mailgunDomain, c.mailgunRegion, strconv.FormatBool(!c.providerKey.IsZero()))
	}
	for _, v := range values {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return h.Sum(nil), nil
}

// Status is the instance's delivery status for the admin settings view
// (D63): ErrorType is mail_send_failed while sessions fail, with the stage,
// the SMTP code and the scrubbed detail of the last failure.
type Status struct {
	Failures    int
	PausedUntil *time.Time
	ErrorType   string
	Stage       string
	Code        int
	Detail      string
	FailedAt    *time.Time
}

// Status reads the delivery status.
func (d *Delivery) Status(ctx context.Context) (Status, error) {
	r, err := store.New(d.Pool).GetDeliveryStatus(ctx)
	if err != nil {
		return Status{}, fmt.Errorf("mail: status: %w", err)
	}
	st := Status{Failures: int(r.Failures), PausedUntil: r.PausedUntil, FailedAt: r.FailedAt}
	if r.ErrorType != nil {
		st.ErrorType = *r.ErrorType
	}
	if r.ErrorStage != nil {
		st.Stage = *r.ErrorStage
	}
	if r.ErrorCode != nil {
		st.Code = int(*r.ErrorCode)
	}
	if r.Detail != nil {
		st.Detail = *r.Detail
	}
	return st, nil
}

// pause records a session-level failure (D63): delivery pauses with a
// backoff of 1 min doubling up to 1 h, and the failure is logged.
func (d *Delivery) pause(ctx context.Context, se *SendError, fp []byte) error {
	now := d.now()
	errType, stage, detail := ErrorTypeSendFailed, se.Stage, truncate(se.Detail, MaxDetailBytes)
	var code *int32
	if se.Code > 0 {
		c := int32(se.Code) //nolint:gosec // an SMTP reply code (200–599)
		code = &c
	}
	r, err := store.New(d.Pool).RecordSessionFailure(ctx, store.RecordSessionFailureParams{
		Now: &now, ErrorType: &errType, ErrorStage: &stage, ErrorCode: code, Detail: &detail, Fingerprint: fp,
	})
	if err != nil {
		return fmt.Errorf("mail: record failure: %w", err)
	}
	// The detail is the scrubbed SMTP reply or a fixed class (S-13).
	d.logger().WarnContext(ctx, "Mail delivery paused after a transport failure", "error_type", errType, "stage", stage,
		"code", se.Code, "detail", detail, "failures", r.Failures, "paused_until", r.PausedUntil)
	return nil
}

// resume clears the status after a successful session.
func (d *Delivery) resume(ctx context.Context) error {
	n, err := store.New(d.Pool).ClearDeliveryStatus(ctx)
	if err != nil {
		return fmt.Errorf("mail: clear status: %w", err)
	}
	if n > 0 {
		d.logger().InfoContext(ctx, "Mail delivery resumed")
	}
	return nil
}

// round is the shared state of one delivery round's lanes.
type round struct {
	d       *Delivery
	cfg     Config
	fp      []byte
	stopped atomic.Bool
	paused  sync.Once
	healthy sync.Once
	errs    []error
	mu      sync.Mutex
	sent    int
}

func (r *round) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, err)
}

// Deliver runs one delivery round (D41, D63): Connections lanes in
// parallel, the first reserved for auth mails, each claiming, sending and
// settling one row at a time until nothing is due or its budget is spent.
// While a session-level failure has paused delivery (and the settings are
// unchanged) the round does nothing; a session-level failure in the round
// requeues its row, pauses delivery and stops every lane. It returns the
// number of rows settled as sent.
func (d *Delivery) Deliver(ctx context.Context) (int, error) {
	if err := d.flushDrops(ctx); err != nil {
		return 0, err
	}
	cfg, err := d.Config(ctx)
	if err != nil {
		return 0, err
	}
	if !cfg.Configured() {
		return 0, nil
	}
	fp, err := d.fingerprint(ctx, cfg)
	if err != nil {
		return 0, err
	}
	st, err := store.New(d.Pool).GetDeliveryStatus(ctx)
	if err != nil {
		return 0, fmt.Errorf("mail: status: %w", err)
	}
	if st.PausedUntil != nil && d.now().Before(*st.PausedUntil) && bytes.Equal(st.Fingerprint, fp) {
		return 0, nil
	}
	r := &round{d: d, cfg: cfg, fp: fp}
	generalDone := make(chan struct{})
	var general, all sync.WaitGroup
	for range Connections - 1 {
		general.Go(func() { r.lane(ctx, false, nil) })
	}
	all.Go(func() { r.lane(ctx, true, generalDone) })
	general.Wait()
	close(generalDone)
	all.Wait()
	return r.sent, errors.Join(r.errs...)
}

func canceled(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func (d *Delivery) authPoll() time.Duration {
	if d.AuthPoll > 0 {
		return d.AuthPoll
	}
	return AuthPoll
}

// lane sends until its budget is spent, nothing is due or the round
// stops. The reserved lane (generalDone set) keeps polling for auth mails
// while the general lanes still send, so a reset queued mid-round never
// waits for a slow notification send (D41).
func (r *round) lane(ctx context.Context, authOnly bool, generalDone <-chan struct{}) {
	d := r.d
	for n := 0; n < RoundBudget && !canceled(ctx) && !r.stopped.Load(); {
		c, err := d.Claim(ctx, authOnly)
		if err != nil {
			r.fail(err)
			return
		}
		if c == nil {
			if generalDone == nil {
				return
			}
			poll := time.NewTimer(d.authPoll())
			select {
			case <-generalDone:
				poll.Stop()
				return
			case <-ctx.Done():
				poll.Stop()
				return
			case <-poll.C:
				continue
			}
		}
		n++
		sendErr := d.sendClaimed(ctx, r.cfg, c)
		// Settling must not be lost to the job's cancellation.
		settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		outcome, err := d.Settle(settleCtx, c, sendErr)
		if err == nil {
			err = r.after(settleCtx, c, sendErr, outcome)
		}
		cancel()
		if err != nil {
			r.fail(err)
			return
		}
	}
}

// after updates the round and the instance status for one settled attempt.
func (r *round) after(ctx context.Context, c *Claimed, sendErr error, outcome Outcome) error {
	d := r.d
	if se, ok := errors.AsType[*SendError](sendErr); ok && se.Session {
		r.stopped.Store(true)
		var err error
		r.paused.Do(func() { err = d.pause(ctx, se, r.fp) })
		return err
	}
	// The session worked (the message was accepted or refused by its
	// recipient or content): delivery is healthy again.
	var err error
	r.healthy.Do(func() { err = d.resume(ctx) })
	if err != nil {
		return err
	}
	if outcome == OutcomeSent {
		r.mu.Lock()
		r.sent++
		r.mu.Unlock()
		return nil
	}
	// Only the row ID, template and failure class are logged: never the
	// recipient's data, a token or credentials (S-13).
	d.logger().WarnContext(ctx, "Mail delivery attempt failed", "outbox_id", c.ID, "template", c.Template, "attempt", c.Attempts, "outcome", string(outcome))
	return nil
}

// Sweep deletes expired auth payloads and drops their unsent mails (D35),
// fails rows whose last lease expired after the final attempt.
func (d *Delivery) Sweep(ctx context.Context) error {
	d.logRefused(ctx)
	if err := d.flushDrops(ctx); err != nil {
		return err
	}
	now := d.now()
	return db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeout+"'"); err != nil {
			return err
		}
		q := store.New(tx)
		if _, err := q.ExpirePayloads(ctx, now); err != nil {
			return fmt.Errorf("mail: expire payloads: %w", err)
		}
		errType := ErrorTypeSendFailed
		failed, err := q.FailExhausted(ctx, store.FailExhaustedParams{ErrorType: &errType, Now: &now, MaxAttempts: int32(MaxAttempts)}) //nolint:gosec // small constant
		if err != nil {
			return fmt.Errorf("mail: fail exhausted: %w", err)
		}
		if len(failed) > 0 {
			if _, err := q.DeletePayloads(ctx, failed); err != nil {
				return fmt.Errorf("mail: delete exhausted payloads: %w", err)
			}
		}
		return nil
	})
}

// refusedSample bounds the server IDs in one line of logRefused.
const refusedSample = 5

// logRefused logs the notifications that were refused since the last sweep in
// one line: only reasons, templates and server IDs, never the recipient, a
// setting or a value (S-13).
func (d *Delivery) logRefused(ctx context.Context) {
	if d.Outbox == nil {
		return
	}
	refused := d.Outbox.takeRefused()
	if len(refused) == 0 {
		return
	}
	count := 0
	reasons, templates, servers := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for r, n := range refused {
		count += n
		reasons[r.reason] = true
		templates[r.template] = true
		if r.serverID != "" {
			servers[r.serverID] = true
		}
	}
	sample := slices.Sorted(maps.Keys(servers))
	d.logger().WarnContext(ctx, "Notification mails refused as invalid and dropped (summary)", "count", count,
		"reasons", slices.Sorted(maps.Keys(reasons)), "templates", slices.Sorted(maps.Keys(templates)), "sample_server_ids", sample[:min(len(sample), refusedSample)])
}

func (d *Delivery) flushDrops(ctx context.Context) error {
	if d.Outbox == nil {
		return nil
	}
	return d.Outbox.FlushDrops(ctx, d.Pool)
}

// Prune deletes settled rows older than the retention and idle fairness
// keys.
func (d *Delivery) Prune(ctx context.Context, now time.Time) (int64, error) {
	q := store.New(d.Pool)
	n, err := q.PruneSettled(ctx, now.Add(-Retention))
	if err != nil {
		return 0, fmt.Errorf("mail: prune: %w", err)
	}
	if _, err := q.PruneFairKeys(ctx, now.Add(-Retention)); err != nil {
		return n, fmt.Errorf("mail: prune fair keys: %w", err)
	}
	return n, nil
}

// TestResult is the MailTestResult of D19.
type TestResult struct {
	OK        bool
	ErrorType string
	Detail    string
}

// TestTimeout bounds the synchronous test send (D19).
const TestTimeout = 15 * time.Second

// ErrNotConfigured is returned by SendTest if required settings are missing.
var ErrNotConfigured = errors.New("mail: not configured")

// SendTest sends the test template to to synchronously within TestTimeout
// (D19) in locale ("" is "en"; the handler passes the caller's language,
// SPEC-0013 D16): no outbox row, no transaction. Failure details are safe
// to return to the caller. An accepted test resumes paused delivery (D63).
func (d *Delivery) SendTest(ctx context.Context, to, locale string) (TestResult, error) {
	cfg, err := d.Config(ctx)
	if err != nil {
		return TestResult{}, err
	}
	if !cfg.Configured() {
		return TestResult{}, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, TestTimeout)
	defer cancel()
	if !slices.Contains(Locales, locale) {
		locale = "en"
	}
	if err := d.sendClaimed(ctx, cfg, &Claimed{Template: "test", Locale: locale, Recipient: to}); err != nil {
		res := TestResult{OK: false, ErrorType: ErrorTypeSendFailed, Detail: "The test mail could not be sent."}
		if se, ok := errors.AsType[*SendError](err); ok {
			res.Detail = truncate(se.Detail, MaxDetailBytes)
		}
		return res, nil
	}
	if err := d.resume(context.WithoutCancel(ctx)); err != nil {
		return TestResult{}, err
	}
	detail := "The test mail was accepted by the configured transport."
	switch cfg.transport {
	case transportSMTP:
		detail = "The test mail was accepted by the SMTP server."
	case transportLog:
		detail = "The test mail delivery metadata was logged."
	}
	return TestResult{OK: true, Detail: detail}, nil
}

// DeliverArgs is the periodic delivery job (D12).
type DeliverArgs struct{}

// Kind implements river.JobArgs.
func (DeliverArgs) Kind() string { return "mail.deliver" }

// SweepArgs is the periodic payload expiry and retention job (D12, D35).
type SweepArgs struct{}

// Kind implements river.JobArgs.
func (SweepArgs) Kind() string { return "mail.sweep" }

type deliverWorker struct {
	river.WorkerDefaults[DeliverArgs]
	d *Delivery
}

// Timeout bounds one round: every lane's budget at the full deadlines
// would exceed it, so a slow server ends the round and the next one
// continues (leases of interrupted sends expire and are re-claimed).
func (w *deliverWorker) Timeout(*river.Job[DeliverArgs]) time.Duration { return 10 * time.Minute }

func (w *deliverWorker) Work(ctx context.Context, _ *river.Job[DeliverArgs]) error {
	_, err := w.d.Deliver(ctx)
	return err
}

type sweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	d *Delivery
}

func (w *sweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	return w.d.Sweep(ctx)
}

// DeliverInterval is the delivery job's period: a due mail waits at most
// this long for a free lane (D41: a reset mail within 1 min).
const DeliverInterval = 15 * time.Second

// NewDeliverWorker returns the delivery job's worker.
func NewDeliverWorker(d *Delivery) river.Worker[DeliverArgs] { return &deliverWorker{d: d} }

// NewSweepWorker returns the sweep job's worker.
func NewSweepWorker(d *Delivery) river.Worker[SweepArgs] { return &sweepWorker{d: d} }

// Register adds the mail workers.
func Register(w *river.Workers, d *Delivery) {
	river.AddWorker(w, NewDeliverWorker(d))
	river.AddWorker(w, NewSweepWorker(d))
}

// Periodic returns the delivery and sweep jobs. Delivery rounds never
// overlap: a round still running makes the next insert a duplicate.
func Periodic() []*river.PeriodicJob {
	unique := &river.InsertOpts{UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}}}
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(DeliverInterval), func() (river.JobArgs, *river.InsertOpts) { return DeliverArgs{}, unique }, &river.PeriodicJobOpts{RunOnStart: true}),
		river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute), func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
