package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Delivery rules (D22, D23, D43, D46 (4)).
const (
	RequestTimeout      = 10 * time.Second
	MaxResponseRead     = 4 << 10
	Lease               = 60 * time.Second
	MaxRateLimited      = 5 // attempts in total when the endpoint answers 429
	RetryLifetime       = 24 * time.Hour
	InitialBackoff      = time.Minute
	MaxTransientBackoff = time.Hour
	DefaultRetryAfter   = time.Minute
	MaxRetryAfter       = time.Hour
	SuspensionHold      = time.Minute
	SuspensionLifetime  = 24 * time.Hour
)

// Error classes stored with a delivery and returned by the test send
// (D42: a fixed class, never a response body).
const (
	ErrorEndpointRefused = "urn:halvo:problem:webhook_endpoint_refused"
	ErrorSuspended       = "urn:halvo:problem:server_suspended"
)

// Hook points of the lease and lock-order tests (D43, D52).
const (
	// PointClaimed: the claim committed, before the HTTP request.
	PointClaimed = "webhooks.claimed"
	// PointCompleting: inside the complete transaction, after the webhook
	// and delivery rows are locked, before the update.
	PointCompleting = "webhooks.completing"
)

// Resolver resolves endpoint hosts for the private-network exceptions of
// global webhooks (D33); safehttp resolves again at dial time.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Deliverer sends deliveries: claim (lease), HTTP outside any transaction,
// complete (D43, D52).
type Deliverer struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Master   secret.Secret
	Settings Settings
	// TxGrants reads the creator's grants for the D46 (4) rights-loss
	// check; nil uses authz.NewGrants.
	TxGrants func(db.DBTX) authz.GrantSource
	Resolver Resolver
	Logger   *slog.Logger
	Hooks    hook.Hooks
	// Discarded counts complete results dropped because the lease or the
	// webhook changed meanwhile (D52).
	Discarded atomic.Int64
}

func (d *Deliverer) now() time.Time {
	if d.Clock == nil {
		return time.Now()
	}
	return d.Clock.Now()
}

func (d *Deliverer) logger() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

// attempt is one claimed send.
type attempt struct {
	deliveryID, webhookID, event, lease string
	scope                               string
	attempts                            int
	created                             time.Time
	expired                             bool
	lastStatus                          int
	body                                []byte
	endpoint                            secret.Secret // may carry a token (D42); revealed only for the request
	headers                             []Header
	secret                              secret.Secret
	version                             int64
	allowPrivate                        bool
	deny                                []netip.AddrPort
}

// outcome is the result of one HTTP attempt.
type outcome struct {
	status     int // 0 without a response
	class      string
	errorType  string
	retryAfter time.Duration
	duration   time.Duration
}

const (
	classSent  = "sent"
	classRetry = "retry"
	classFinal = "failed"
)

// protection reads the stored SPEC-0007 D71 protection view as Deny tuples
// (never rediscovered, D33); an empty view fails closed.
func protection(ctx context.Context, q db.DBTX) ([]netip.AddrPort, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT tuples FROM infra.panel_protection WHERE singleton`).Scan(&raw); err != nil {
		if db.IsNoRows(err) {
			return nil, fmt.Errorf("%w: missing", errView)
		}
		return nil, fmt.Errorf("webhooks: protection view: %w", err)
	}
	var tuples []struct {
		Address string `json:"address"`
		Port    uint16 `json:"port"`
	}
	if err := json.Unmarshal(raw, &tuples); err != nil {
		return nil, fmt.Errorf("%w: %w", errView, err)
	}
	out := make([]netip.AddrPort, 0, len(tuples))
	for _, t := range tuples {
		a := netip.IPv4Unspecified()
		if t.Address != "" {
			parsed, err := netip.ParseAddr(t.Address)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid address", errView)
			}
			a = parsed.Unmap()
		}
		if t.Port == 0 {
			return nil, fmt.Errorf("%w: invalid port", errView)
		}
		out = append(out, netip.AddrPortFrom(a, t.Port))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: empty", errView) // fail closed (D33)
	}
	return out, nil
}

func currentSecret(ctx context.Context, q db.DBTX, master secret.Secret, webhookID string) (secret.Secret, int64, error) {
	var version int64
	var sealed []byte
	if err := q.QueryRow(ctx, `SELECT version, secret FROM webhooks.webhook_secrets WHERE webhook_id = $1 ORDER BY version DESC LIMIT 1`, webhookID).
		Scan(&version, &sealed); err != nil {
		if db.IsNoRows(err) {
			return secret.Secret{}, 0, fmt.Errorf("%w: no secret", errUnreadable)
		}
		return secret.Secret{}, 0, fmt.Errorf("webhooks: secret: %w", err)
	}
	s, err := keys.Open(master, secretIdentity(webhookID, version), sealed)
	if err != nil {
		return secret.Secret{}, 0, fmt.Errorf("%w: secret", errUnreadable)
	}
	return s, version, nil
}

// errUnreadable marks webhook-local material that cannot be opened (an
// envelope under another master key, a missing secret): the delivery fails
// with a fixed class instead of being retried forever (no poison rows).
var errUnreadable = errors.New("webhooks: webhook material unreadable")

// errView marks an unusable stored protection view; the delivery waits
// (Backoff) without spending an attempt and is never sent without it.
var errView = errors.New("webhooks: protection view unusable")

// ErrorInternal is the error class of a delivery whose webhook material
// cannot be read.
const ErrorInternal = "urn:halvo:problem:internal"

// Backoff is the wait of a delivery whose claim failed for a reason outside
// the endpoint (protection view, storage).
const Backoff = time.Minute

// claim leases one due delivery (D43, D52): the webhook row FOR SHARE, then
// the delivery FOR UPDATE SKIP LOCKED, then the re-checks (still due, still
// its webhook's, the webhook active, the server neither suspended nor
// deleting, the creator still allowed). It returns nil when there is
// nothing to send.
func (d *Deliverer) claim(ctx context.Context, deliveryID string) (*attempt, error) {
	var a *attempt
	var deactivate string
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		a, deactivate = nil, ""
		now := d.now()
		var webhookID *string
		if err := tx.QueryRow(ctx, `SELECT webhook_id FROM webhooks.deliveries WHERE id = $1`, deliveryID).Scan(&webhookID); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return fmt.Errorf("webhooks: claim: %w", err)
		}
		if webhookID == nil {
			// Its webhook was deleted (and the delete canceled it).
			_, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'canceled', lease_id = NULL, lease_expires_at = NULL
				WHERE id = (SELECT id FROM webhooks.deliveries WHERE id = $1 AND webhook_id IS NULL AND state IN ('pending', 'sending') FOR UPDATE SKIP LOCKED)`, deliveryID)
			return err
		}
		var scope, endpointDisplay string
		var serverID, createdBy *string
		var active bool
		var endpoint, headers []byte
		err := tx.QueryRow(ctx, `SELECT scope, server_id, active, endpoint, endpoint_display, headers, created_by FROM webhooks.webhooks WHERE id = $1 FOR SHARE`, *webhookID).
			Scan(&scope, &serverID, &active, &endpoint, &endpointDisplay, &headers, &createdBy)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("webhooks: claim webhook: %w", err)
		}
		var owner *string
		var state string
		var attempts int
		var next time.Time
		var leaseExpires *time.Time
		var body []byte
		var created time.Time
		var lastStatus *int
		err = tx.QueryRow(ctx, `SELECT webhook_id, state, attempts, next_attempt_at, lease_expires_at, payload, created_at, status_code
			FROM webhooks.deliveries WHERE id = $1 FOR UPDATE SKIP LOCKED`, deliveryID).Scan(&owner, &state, &attempts, &next, &leaseExpires, &body, &created, &lastStatus)
		if db.IsNoRows(err) {
			return nil // another worker holds it
		}
		if err != nil {
			return fmt.Errorf("webhooks: claim delivery: %w", err)
		}
		due := state == "pending" && !next.After(now) || state == "sending" && leaseExpires != nil && leaseExpires.Before(now)
		if owner == nil || *owner != *webhookID || !due {
			return nil
		}
		finish := func(state, errorType string) error {
			_, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = $2, error_type = $3, lease_id = NULL, lease_expires_at = NULL WHERE id = $1`,
				deliveryID, state, nullable(errorType))
			return err
		}
		if !active {
			return finish("canceled", "")
		}
		if scope == ScopeServer && serverID != nil {
			var srvOwner string
			var suspended, deleting bool
			err := tx.QueryRow(ctx, `SELECT owner_id, suspended_at IS NOT NULL, deletion_state IS NOT NULL FROM servers.servers WHERE id = $1`, *serverID).
				Scan(&srvOwner, &suspended, &deleting)
			if err != nil && !db.IsNoRows(err) {
				return fmt.Errorf("webhooks: claim server: %w", err)
			}
			if db.IsNoRows(err) || deleting {
				return finish("canceled", "")
			}
			if suspended {
				// D46 (4): held while suspended, expired after 24 h.
				if !created.Add(SuspensionLifetime).After(now) {
					return finish("canceled", ErrorSuspended)
				}
				_, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'pending', next_attempt_at = $2, lease_id = NULL, lease_expires_at = NULL WHERE id = $1`,
					deliveryID, now.Add(SuspensionHold))
				return err
			}
			allowed, err := creatorAllowed(ctx, tx, d.grants(tx), createdBy, *serverID, srvOwner)
			if err != nil {
				return err
			}
			if !allowed {
				deactivate = *webhookID
				return nil
			}
		}
		// D67 replaces the blanket five-attempt cap. Expired transient
		// retries still complete through the lease/failure-counter path,
		// but spend neither an HTTP request nor an attempt.
		expired := attempts > 0 && !created.Add(RetryLifetime).After(now)
		if lastStatus != nil && *lastStatus == http.StatusTooManyRequests {
			expired = attempts >= MaxRateLimited
		}
		wait := func() error {
			_, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'pending', next_attempt_at = $2, lease_id = NULL, lease_expires_at = NULL WHERE id = $1`,
				deliveryID, now.Add(Backoff))
			return err
		}
		deny, err := protection(ctx, tx)
		if errors.Is(err, errView) {
			d.logger().WarnContext(ctx, "Webhook delivery waits for the panel protection view", "delivery_id", deliveryID)
			return wait()
		}
		if err != nil {
			return err
		}
		sec, version, err := currentSecret(ctx, tx, d.Master, *webhookID)
		if errors.Is(err, errUnreadable) {
			return finish("failed", ErrorInternal)
		}
		if err != nil {
			return err
		}
		rawEndpoint, err := keys.Open(d.Master, endpointIdentity(*webhookID), endpoint)
		if err != nil {
			return finish("failed", ErrorInternal)
		}
		list, err := openHeaders(d.Master, *webhookID, headers)
		if err != nil {
			return finish("failed", ErrorInternal)
		}
		allowPrivate := false
		if scope == ScopeGlobal && d.Settings != nil {
			if allowPrivate, err = d.Settings.Bool(ctx, tx, gensettings.WebhooksAllowPrivateNetwork); err != nil {
				return err
			}
		}
		var lease string
		increment := 1
		if expired {
			increment = 0
		}
		if err := tx.QueryRow(ctx, `UPDATE webhooks.deliveries SET state = 'sending', lease_id = gen_random_uuid(), lease_expires_at = $2,
			attempts = attempts + $5, last_attempt_at = CASE WHEN $5 = 0 THEN last_attempt_at ELSE $3 END,
			secret_version = CASE WHEN $5 = 0 THEN secret_version ELSE $4 END WHERE id = $1 RETURNING lease_id::text, attempts`,
			deliveryID, now.Add(Lease), now, version, increment).Scan(&lease, &attempts); err != nil {
			return fmt.Errorf("webhooks: lease: %w", err)
		}
		var event string
		if err := tx.QueryRow(ctx, `SELECT event FROM webhooks.deliveries WHERE id = $1`, deliveryID).Scan(&event); err != nil {
			return fmt.Errorf("webhooks: claim event: %w", err)
		}
		a = &attempt{
			deliveryID: deliveryID, webhookID: *webhookID, event: event, lease: lease, scope: scope, attempts: attempts, body: body,
			endpoint: rawEndpoint, headers: list, secret: sec, version: version, allowPrivate: allowPrivate, deny: deny,
			created: created, expired: expired,
		}
		if lastStatus != nil {
			a.lastStatus = *lastStatus
		}
		return nil
	})
	if err != nil {
		// F3: a storage failure must not leave a row due on every run.
		_, _ = d.Pool.Exec(context.WithoutCancel(ctx), `UPDATE webhooks.deliveries SET next_attempt_at = $2 WHERE id = $1 AND state = 'pending'`,
			deliveryID, d.now().Add(Backoff))
		return nil, err
	}
	if deactivate != "" {
		return nil, d.deactivate(ctx, deactivate, ReasonPermissionLost)
	}
	return a, nil
}

// creatorAllowed reports whether the creator of a server webhook still
// holds server.webhooks.manage (D46 (4)); the owner always does. grants
// reads the creator's current grants through q (never a request cache).
func creatorAllowed(ctx context.Context, q db.DBTX, grants authz.GrantSource, createdBy *string, serverID, owner string) (bool, error) {
	if createdBy == nil {
		return false, nil
	}
	if *createdBy == owner {
		return true, nil
	}
	var root bool
	err := q.QueryRow(ctx, `SELECT root_admin FROM auth.users WHERE id = $1`, *createdBy).Scan(&root)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("webhooks: creator: %w", err)
	}
	err = authz.New(grants).Check(uncached{ctx}, authz.Subject{UserID: *createdBy, RootAdmin: root}, permissions.ServerWebhooksManage, authz.Server(serverID, owner))
	if errors.Is(err, authz.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

func (d *Deliverer) grants(q db.DBTX) authz.GrantSource {
	if d.TxGrants != nil {
		return d.TxGrants(q)
	}
	return authz.NewGrants(q)
}

// deactivate turns a webhook off with reason and cancels its pending
// deliveries (webhook row first, then deliveries in ID order, D52).
func (d *Deliverer) deactivate(ctx context.Context, webhookID, reason string) error {
	return db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		return deactivateLocked(ctx, tx, []string{webhookID}, reason, d.now())
	})
}

func deactivateLocked(ctx context.Context, tx pgx.Tx, webhookIDs []string, reason string, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT id FROM webhooks.webhooks WHERE id = ANY($1) AND active ORDER BY id FOR NO KEY UPDATE`, webhookIDs)
	if err != nil {
		return fmt.Errorf("webhooks: deactivate: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("webhooks: deactivate: %w", err)
	}
	if len(locked) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE webhooks.webhooks SET active = false, deactivated_reason = $2, updated_at = $3 WHERE id = ANY($1)`, locked, reason, now); err != nil {
		return fmt.Errorf("webhooks: deactivate: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'canceled', lease_id = NULL, lease_expires_at = NULL
		WHERE id IN (SELECT id FROM webhooks.deliveries WHERE webhook_id = ANY($1) AND state IN ('pending', 'sending') ORDER BY id FOR UPDATE)`, locked); err != nil {
		return fmt.Errorf("webhooks: cancel deliveries: %w", err)
	}
	return nil
}

// OwnerChanged deactivates every server webhook of serverID (D46 (4),
// reason owner_changed). It runs in the owner change's transaction after
// the server row lock (D52: domain rows, then webhooks in ID order, then
// deliveries in ID order).
func OwnerChanged(ctx context.Context, tx pgx.Tx, serverID string, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT id FROM webhooks.webhooks WHERE server_id = $1 ORDER BY id`, serverID)
	if err != nil {
		return fmt.Errorf("webhooks: owner change: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("webhooks: owner change: %w", err)
	}
	if len(list) == 0 {
		return nil
	}
	return deactivateLocked(ctx, tx, list, ReasonOwnerChanged, now)
}

// Sign returns the X-Halvo-Signature value (D25, D46 (6), D59):
// v1=<hex HMAC-SHA256(raw secret, timestamp + "." + body)>; kid=<version>.
func Sign(key secret.Secret, version int64, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, key.RevealBytes())
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil)) + "; kid=" + strconv.FormatInt(version, 10)
}

func (d *Deliverer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	var r Resolver = net.DefaultResolver
	if d.Resolver != nil {
		r = d.Resolver
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	as, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(as) == 0 || len(as) > 64 {
		return nil, fmt.Errorf("webhooks: resolve endpoint")
	}
	return as, nil
}

// policy is the D33 dial policy of one attempt: the public baseline with
// the protection view as Deny; for a global webhook with
// webhooks.allow_private_network the private/loopback answers of the
// endpoint host become exact exceptions on its port only.
func (d *Deliverer) policy(ctx context.Context, a *attempt, ep Endpoint) (safehttp.DialPolicy, error) {
	p := safehttp.DialPolicy{Deny: a.deny}
	if len(p.Deny) == 0 {
		return p, errNoProtection
	}
	if !a.allowPrivate || a.scope != ScopeGlobal {
		return p, nil
	}
	as, err := d.resolve(ctx, ep.Host)
	if err != nil {
		return p, err
	}
	for _, addr := range as {
		addr = addr.Unmap()
		switch {
		case addr.IsLoopback():
			p.AllowLoopback = append(p.AllowLoopback, addr)
		case addr.IsPrivate():
			p.AllowPrivate = append(p.AllowPrivate, addr)
		}
	}
	if len(p.AllowLoopback)+len(p.AllowPrivate) > 0 {
		p.Ports = []uint16{ep.Port}
	}
	return p, nil
}

var errNoProtection = errors.New("webhooks: protection view unavailable")

// send performs one attempt outside any transaction: a fresh policy client
// (never shared, never mutated), the 10 s deadline as a request context,
// at most 4 KiB of the response read and discarded, no redirects.
func (d *Deliverer) send(ctx context.Context, a *attempt) outcome {
	start := time.Now()
	out := d.do(ctx, a)
	out.duration = time.Since(start)
	return out
}

func (d *Deliverer) do(ctx context.Context, a *attempt) outcome {
	refusedOutcome := outcome{class: classFinal, errorType: ErrorEndpointRefused}
	if a.expired || a.attempts > 1 && a.lastStatus != http.StatusTooManyRequests && !a.created.IsZero() && !a.created.Add(RetryLifetime).After(d.now()) {
		out := outcome{class: classFinal, status: a.lastStatus}
		if a.lastStatus == 0 {
			out.errorType = ErrorEndpointRefused
		}
		return out
	}
	ep, err := ParseEndpoint(a.endpoint.Reveal(), a.allowPrivate && a.scope == ScopeGlobal, a.allowPrivate && a.scope == ScopeGlobal)
	if err != nil {
		return refusedOutcome
	}
	connection := func() outcome {
		return d.transient(a, 0, ErrorEndpointRefused)
	}
	p, err := d.policy(ctx, a, ep)
	if err != nil {
		return connection()
	}
	client := safehttp.NewClientWithPolicy(p)
	if c, ok := client.Transport.(interface{ CloseIdleConnections() }); ok {
		defer c.CloseIdleConnections()
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL.String(), bytes.NewReader(a.body))
	if err != nil {
		return refusedOutcome
	}
	req.Header.Set("User-Agent", "Halvo-Webhooks/1")
	for _, h := range a.headers {
		req.Header.Set(h.Name, h.Value.Reveal())
	}
	ts := strconv.FormatInt(d.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Halvo-Event", a.event)
	req.Header.Set("X-Halvo-Delivery", a.deliveryID)
	req.Header.Set("X-Halvo-Timestamp", ts)
	req.Header.Set("X-Halvo-Signature", Sign(a.secret, a.version, ts, a.body))
	resp, err := client.Do(req)
	// err (a *url.Error) contains the full endpoint URL with any token:
	// it is classified below and must never be logged or stored (S-13, D42).
	if resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseRead))
		_ = resp.Body.Close()
	}
	switch {
	case err != nil && errors.Is(err, safehttp.ErrRedirect) && resp != nil:
		return outcome{status: resp.StatusCode, class: classFinal}
	case err != nil && (errors.Is(err, safehttp.ErrBlockedAddress) || errors.Is(err, safehttp.ErrInvalidDialPolicy) ||
		errors.Is(err, safehttp.ErrWrongAuthority) || errors.Is(err, safehttp.ErrRedirect)):
		return refusedOutcome
	case err != nil:
		return connection()
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return outcome{status: resp.StatusCode, class: classSent}
	case resp.StatusCode >= 500 && resp.StatusCode <= 599:
		return d.transient(a, resp.StatusCode, "")
	case resp.StatusCode == http.StatusTooManyRequests:
		wait, ok := retryAfter(resp.Header.Get("Retry-After"), d.now())
		if ok && a.attempts < MaxRateLimited {
			return outcome{status: resp.StatusCode, class: classRetry, retryAfter: wait}
		}
		return outcome{status: resp.StatusCode, class: classFinal}
	default:
		return outcome{status: resp.StatusCode, class: classFinal}
	}
}

// transient applies D67's exponential equal-jitter schedule. Deriving jitter
// from the delivery ID and attempt makes it stable across process restarts,
// independent across deliveries and deterministic in tests.
func (d *Deliverer) transient(a *attempt, status int, errorType string) outcome {
	out := outcome{class: classFinal, status: status, errorType: errorType}
	if a.created.IsZero() { // synchronous test sends never retry (D26)
		return out
	}
	wait := transientBackoff(a.deliveryID, a.attempts)
	if !d.now().Add(wait).Before(a.created.Add(RetryLifetime)) {
		return out
	}
	out.class, out.retryAfter = classRetry, wait
	return out
}

func transientBackoff(deliveryID string, attempts int) time.Duration {
	retry := backoff.New(InitialBackoff, MaxTransientBackoff)
	delay := retry.Next()
	for i := 1; i < attempts && delay < MaxTransientBackoff; i++ {
		delay = retry.Next()
	}
	hash := sha256.Sum256([]byte(deliveryID + ":" + strconv.Itoa(attempts)))
	half := delay / 2
	// Forty-eight random bits fit in a signed duration before reduction.
	jitter := time.Duration(binary.BigEndian.Uint32(hash[:4]))<<16 | time.Duration(binary.BigEndian.Uint16(hash[4:6]))
	return half + jitter%(half+1)
}

// retryAfter parses Retry-After (seconds or an HTTP date); a missing value
// waits DefaultRetryAfter, a wait beyond MaxRetryAfter is not honored (D23).
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return DefaultRetryAfter, true
	}
	var wait time.Duration
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 || n > int64(MaxRetryAfter/time.Second) {
			return 0, false
		}
		wait = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		wait = t.Sub(now)
	} else {
		return DefaultRetryAfter, true
	}
	if wait > MaxRetryAfter {
		return 0, false
	}
	if wait < time.Second {
		wait = time.Second
	}
	return wait, true
}

// complete stores the outcome if the lease still holds (D43, D52): the
// webhook FOR NO KEY UPDATE (failure counter), then the delivery FOR
// UPDATE, then lease and state re-checked; a mismatch discards the result.
func (d *Deliverer) complete(ctx context.Context, a *attempt, out outcome) error {
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		var failures int
		err := tx.QueryRow(ctx, `SELECT consecutive_failures FROM webhooks.webhooks WHERE id = $1 FOR NO KEY UPDATE`, a.webhookID).Scan(&failures)
		if db.IsNoRows(err) {
			return errDiscard
		}
		if err != nil {
			return fmt.Errorf("webhooks: complete webhook: %w", err)
		}
		var state string
		var lease *string
		err = tx.QueryRow(ctx, `SELECT state, lease_id::text FROM webhooks.deliveries WHERE id = $1 FOR UPDATE`, a.deliveryID).Scan(&state, &lease)
		if db.IsNoRows(err) {
			return errDiscard
		}
		if err != nil {
			return fmt.Errorf("webhooks: complete delivery: %w", err)
		}
		d.Hooks.Run(ctx, PointCompleting)
		if state != "sending" || lease == nil || *lease != a.lease {
			return errDiscard
		}
		now := d.now()
		if out.class == classRetry && out.status != http.StatusTooManyRequests && !now.Add(out.retryAfter).Before(a.created.Add(RetryLifetime)) {
			out.class = classFinal
		}
		var status *int
		if out.status != 0 {
			status = &out.status
		}
		switch out.class {
		case classSent:
			if _, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'sent', status_code = $2, error_type = NULL, lease_id = NULL, lease_expires_at = NULL WHERE id = $1`,
				a.deliveryID, status); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE webhooks.webhooks SET consecutive_failures = 0 WHERE id = $1 AND consecutive_failures <> 0`, a.webhookID)
			return err
		case classRetry:
			_, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'pending', status_code = $2, error_type = $3, next_attempt_at = $4,
				lease_id = NULL, lease_expires_at = NULL WHERE id = $1`, a.deliveryID, status, nullable(out.errorType), now.Add(out.retryAfter))
			return err
		default:
			if _, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'failed', status_code = $2, error_type = $3, lease_id = NULL, lease_expires_at = NULL WHERE id = $1`,
				a.deliveryID, status, nullable(out.errorType)); err != nil {
				return err
			}
			// D23: 50 failed deliveries in a row deactivate the webhook; its
			// remaining pending deliveries are canceled by their claims.
			_, err := tx.Exec(ctx, `UPDATE webhooks.webhooks SET consecutive_failures = consecutive_failures + 1,
				active = CASE WHEN consecutive_failures + 1 >= $2 THEN false ELSE active END,
				deactivated_reason = CASE WHEN consecutive_failures + 1 >= $2 AND active THEN $3 ELSE deactivated_reason END,
				updated_at = CASE WHEN consecutive_failures + 1 >= $2 AND active THEN $4 ELSE updated_at END
				WHERE id = $1`, a.webhookID, DeactivateAfter, ReasonFailures, now)
			return err
		}
	})
	if errors.Is(err, errDiscard) {
		d.Discarded.Add(1)
		d.logger().DebugContext(ctx, "Webhook delivery result discarded", "delivery_id", a.deliveryID)
		return nil
	}
	return err
}

// Deliver claims, sends and completes one delivery; it reports whether an
// attempt was made.
func (d *Deliverer) Deliver(ctx context.Context, deliveryID string) (bool, error) {
	a, err := d.claim(ctx, deliveryID)
	if err != nil || a == nil {
		return false, err
	}
	d.Hooks.Run(ctx, PointClaimed)
	out := d.send(ctx, a)
	return true, d.complete(context.WithoutCancel(ctx), a, out)
}

// TestResult is WebhookTestResult.
type TestResult struct {
	StatusCode    *int64  `json:"status_code"`
	DurationMS    int64   `json:"duration_ms"`
	ErrorType     *string `json:"error_type"`
	SecretVersion int64   `json:"secret_version"`
}

// TestSend sends the halvo:webhook.test sample once (D26, D49): the same
// payload kinds, headers, signature (current secret version under the
// webhook row lock) and dial policy as a delivery, a fresh whd_ ID, no
// retries and no stored delivery.
func (d *Deliverer) TestSend(ctx context.Context, sc Scope, webhookID, userID string) (TestResult, error) {
	var a *attempt
	templateFailed := false
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		w, err := load(ctx, tx, sc, webhookID, "FOR SHARE")
		if err != nil {
			return err
		}
		sec, version, err := currentSecret(ctx, tx, d.Master, w.ID)
		if err != nil {
			return err
		}
		allowPrivate := false
		if w.Scope == ScopeGlobal && d.Settings != nil {
			if allowPrivate, err = d.Settings.Bool(ctx, tx, gensettings.WebhooksAllowPrivateNetwork); err != nil {
				return err
			}
		}
		deny, err := protection(ctx, tx)
		if err != nil && !errors.Is(err, errView) {
			return err
		} // without a view the send below is refused (fail closed)
		rawEndpoint, err := keys.Open(d.Master, endpointIdentity(w.ID), w.Endpoint)
		if err != nil {
			return fmt.Errorf("webhooks: open endpoint: %w", err)
		}
		list, err := openHeaders(d.Master, w.ID, w.Headers)
		if err != nil {
			return err
		}
		ev := genactivity.Event{
			Name: genactivity.HalvoWebhookTest, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: userID},
			Subjects:   []genactivity.Subject{{Type: "webhook", ID: w.ID}},
			Properties: map[string]any{"webhook_id": w.ID}, OccurredAt: d.now(),
		}
		if !ids.Valid(ids.User, userID) {
			ev.Actor = genactivity.Actor{Kind: genactivity.SystemActor}
		}
		var info *ServerInfo
		if w.ServerID != nil {
			ev.ServerID = *w.ServerID
			if info, err = serverInfo(ctx, tx, ev); err != nil {
				return err
			}
		}
		a = &attempt{version: version}
		target := Target{Scope: w.Scope, Type: w.Type}
		if w.PayloadTemplate != nil {
			t, err := ParseTemplate(*w.PayloadTemplate)
			templateFailed = err != nil
			target.Template = t
		}
		var body []byte
		if !templateFailed {
			var err error
			body, err = Render(target, ev, info, time.Now)
			switch {
			case errors.Is(err, ErrTemplate):
				templateFailed = true
			case err != nil:
				return err
			}
		}
		if templateFailed {
			return nil
		}
		a = &attempt{
			deliveryID: ids.New(ids.WebhookDelivery), webhookID: w.ID, event: string(genactivity.HalvoWebhookTest), scope: w.Scope,
			attempts: MaxRateLimited, body: body, endpoint: rawEndpoint, headers: list, secret: sec, version: version,
			allowPrivate: allowPrivate, deny: deny,
		}
		return nil
	})
	if err != nil {
		return TestResult{}, err
	}
	res := TestResult{SecretVersion: a.version}
	if templateFailed {
		res.ErrorType = ptr(TemplateInvalid)
		return res, nil
	}
	out := d.send(ctx, a)
	res.DurationMS = min(max(out.duration.Milliseconds(), 0), RequestTimeout.Milliseconds())
	if out.status != 0 {
		res.StatusCode = ptr(int64(out.status))
	}
	if out.errorType != "" {
		res.ErrorType = ptr(out.errorType)
	}
	return res, nil
}
