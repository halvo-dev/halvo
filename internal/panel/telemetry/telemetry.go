// Package telemetry is the opt-in telemetry of the panel (SPEC-0010 D59).
//
// It is off until a root admin turns it on with the SHA-256 of the payload they
// saw, and it posts to the address the operator entered, nowhere else. It is on
// while the setting integrations.telemetry.enabled is true, platform.telemetry
// holds an instance ID and a file outside the database holds the same one
// (consent.go). The first two change in one transaction, so a value of the
// setting alone, from the environment or a newer version, never sends anything,
// and because of the file a restored database does not either.
package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
)

const (
	minutesPerDay = 24 * 60
	recordTimeout = 5 * time.Second
)

// Panel describes this panel in the payload.
type Panel struct {
	Version  string
	OSFamily string
	Arch     string
}

// Service previews, switches and sends telemetry.
type Service struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Settings *settings.Service
	Recorder genactivity.Recorder
	Client   *logupload.Client
	Panel    Panel
	// StateDir is the directory of the consent file: it belongs to the panel,
	// survives an update and is not part of a database dump. Without one,
	// telemetry cannot be turned on.
	StateDir string
}

// Preview is the next payload with its canonical JSON and the last sending.
type Preview struct {
	openapi.TelemetryPreview
	JSON []byte
}

// Preview returns the next payload, whether telemetry is on or off.
func (s *Service) Preview(ctx context.Context) (Preview, error) {
	p, raw, err := s.next(ctx, s.Pool)
	if err != nil {
		return Preview{}, err
	}
	out := Preview{TelemetryPreview: openapi.TelemetryPreview{Payload: p, Sha256: hashOf(raw)}, JSON: raw}
	err = s.Pool.QueryRow(ctx, `SELECT last_sent_at, last_status FROM platform.telemetry`).Scan(&out.LastSentAt, &out.LastStatus)
	if err != nil && !db.IsNoRows(err) {
		return Preview{}, fmt.Errorf("telemetry: last sending: %w", err)
	}
	if out.LastSentAt != nil {
		out.LastSentAt = new(out.LastSentAt.UTC())
	}
	return out, nil
}

func (s *Service) next(ctx context.Context, q db.DBTX) (openapi.TelemetryPayloadV1, []byte, error) {
	p, err := s.payload(ctx, q)
	if err != nil {
		return p, nil, err
	}
	raw, err := canonical(p)
	return p, raw, err
}

// Enable turns telemetry on for the admin sub, who saw the preview with the
// SHA-256 seen. Every call draws a new instance ID and a new minute of the day,
// so that what was sent before cannot be linked.
func (s *Service) Enable(ctx context.Context, sub authz.Subject, seen string) error {
	minute, err := rand.Int(rand.Reader, big.NewInt(minutesPerDay))
	if err != nil {
		return fmt.Errorf("telemetry: minute: %w", err)
	}
	return s.change(ctx, sub, true, nil, func(tx pgx.Tx) (bool, error) {
		url, err := s.Settings.String(ctx, tx, gensettings.IntegrationsTelemetryUrl)
		if err != nil {
			return false, err
		}
		if url == "" {
			return false, problem.New(apierrors.IntegrationNotConfigured, "Telemetry has no address to send to.")
		}
		_, raw, err := s.next(ctx, tx)
		if err != nil {
			return false, err
		}
		if hashOf(raw) != seen {
			return false, problem.New(apierrors.PreviewStale, "The payload has changed since the preview.")
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO platform.telemetry (instance_id, send_minute, enabled_at) VALUES (gen_random_uuid(), $1, $2)
ON CONFLICT (singleton) DO UPDATE SET instance_id = EXCLUDED.instance_id, send_minute = EXCLUDED.send_minute, enabled_at = EXCLUDED.enabled_at
RETURNING instance_id::text`, minute.Int64(), s.now()).Scan(&id)
		if err != nil {
			return false, fmt.Errorf("telemetry: turn on: %w", err)
		}
		// Last before the commit. If that fails, the file fits nothing.
		if err := s.writeConsent(id); err != nil {
			s.unwritable(ctx, slog.LevelError, err)
			return false, err
		}
		return true, nil
	})
}

// Disable turns telemetry off and forgets the instance ID. Repeating it is
// safe and records nothing. An error to remove the consent file is returned
// after telemetry is off, because an older dump could still fit the file.
func (s *Service) Disable(ctx context.Context, sub authz.Subject) error {
	var file error
	err := s.change(ctx, sub, false, nil, func(tx pgx.Tx) (bool, error) {
		if file = s.removeConsent(); file != nil {
			s.unwritable(ctx, slog.LevelError, file)
		}
		var on bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM platform.telemetry WHERE instance_id IS NOT NULL)`).Scan(&on); err != nil || !on {
			return false, err
		}
		return true, s.clear(ctx, tx)
	})
	return errors.Join(err, file)
}

func (s *Service) clear(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `UPDATE platform.telemetry SET instance_id = NULL, send_minute = NULL, enabled_at = NULL`); err != nil {
		return fmt.Errorf("telemetry: turn off: %w", err)
	}
	return nil
}

// change switches the setting and, with state, the row in one transaction and
// records the switch when state reports one. An error of check, which may be
// nil and sees the state as it was, leaves everything.
func (s *Service) change(ctx context.Context, sub authz.Subject, on bool, check func(pgx.Tx) error, state func(pgx.Tx) (bool, error)) error {
	name, properties := genactivity.AdminIntegrationDisable, any(genactivity.AdminIntegrationDisableProperties{Integration: "telemetry"})
	if on {
		name, properties = genactivity.AdminIntegrationEnable, genactivity.AdminIntegrationEnableProperties{Integration: "telemetry"}
	}
	props, err := activity.Properties(properties)
	if err != nil {
		return err
	}
	var keys []string
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lock(ctx, tx); err != nil {
			return err
		}
		if check != nil {
			if err := check(tx); err != nil {
				return err
			}
		}
		base := activity.Origin(ctx, sub)
		var err error
		if keys, err = s.Settings.SwitchTelemetryTx(ctx, tx, base, sub.UserID, on); err != nil {
			return err
		}
		switched, err := state(tx)
		if err != nil || !switched {
			return err
		}
		return s.Recorder.Record(ctx, tx, activity.With(base, name, props))
	})
	if err != nil {
		return err
	}
	s.Settings.Committed(keys)
	return nil
}

func (s *Service) now() time.Time { return s.Clock.Now().UTC().Truncate(time.Microsecond) }

// lastOccurrence is the latest time not after now at that minute of a day.
func lastOccurrence(now time.Time, minute int) time.Time {
	y, m, d := now.UTC().Date()
	at := time.Date(y, m, d, 0, minute, 0, 0, time.UTC)
	if at.After(now) {
		at = at.AddDate(0, 0, -1)
	}
	return at
}

// sending is a payload claimed for sending.
type sending struct {
	id   string
	at   time.Time
	url  string
	body []byte
}

// Send sends the payload of the day once its minute has come, also later when
// the panel was down then. A failure waits for the next day.
func (s *Service) Send(ctx context.Context) error {
	if err := s.settle(ctx, slog.LevelDebug); err != nil {
		return err
	}
	next, err := s.claim(ctx)
	if err != nil || next == nil {
		return err
	}
	private, err := s.Settings.Bool(ctx, nil, gensettings.IntegrationsTelemetryAllowPrivateNetwork)
	if err != nil {
		return err
	}
	// No transaction is open here (AGENTS.md §6).
	answer, err := s.Client.Post(ctx, logupload.Request{URL: next.url, AllowPrivate: private, ContentType: "application/json", Body: next.body,
		Still: func(ctx context.Context) error { return s.still(ctx, next.id) }})
	if errors.Is(err, errOff) {
		s.Logger.InfoContext(ctx, "Telemetry was turned off before it was sent")
		return nil
	}
	status := openapi.TelemetrySendSucceeded
	if err != nil || answer.Status < http.StatusOK || answer.Status >= http.StatusMultipleChoices {
		status = openapi.TelemetrySendFailed
		s.Logger.WarnContext(ctx, "Telemetry was not accepted; the next try is tomorrow", "status", answer.Status, "reason", logupload.Reason(err))
	}
	return s.finish(ctx, *next, status)
}

var errOff = errors.New("telemetry: off")

// still returns errOff when telemetry is no longer on with the instance ID id.
func (s *Service) still(ctx context.Context, id string) error {
	on, err := s.Settings.Bool(ctx, nil, gensettings.IntegrationsTelemetryEnabled)
	if err != nil {
		return err
	}
	var current bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM platform.telemetry WHERE instance_id = $1)`, id).Scan(&current); err != nil {
		return fmt.Errorf("telemetry: state: %w", err)
	}
	ok, err := s.consented(id)
	if err == nil && (!on || !current || !ok) {
		err = errOff
	}
	return err
}

// claim takes the payload of the day, if it is due, and stores the sending as
// failed until the target has answered: after a crash it shows no success and
// is not repeated.
func (s *Service) claim(ctx context.Context) (*sending, error) {
	var out *sending
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lock(ctx, tx); err != nil {
			return err
		}
		var id string
		var minute int
		var since time.Time
		err := tx.QueryRow(ctx, `SELECT instance_id::text, send_minute, greatest(enabled_at, last_sent_at) FROM platform.telemetry
WHERE instance_id IS NOT NULL`).Scan(&id, &minute, &since)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("telemetry: state: %w", err)
		}
		now := s.now()
		if !lastOccurrence(now, minute).After(since) {
			return nil
		}
		on, err := s.Settings.Bool(ctx, tx, gensettings.IntegrationsTelemetryEnabled)
		if err != nil {
			return err
		}
		url, err := s.Settings.String(ctx, tx, gensettings.IntegrationsTelemetryUrl)
		if err != nil || !on || url == "" {
			return err
		}
		if ok, err := s.consented(id); err != nil || !ok {
			return err
		}
		p, err := s.payload(ctx, tx)
		if err != nil {
			return err
		}
		p.InstanceId, p.SentAt = id, now.Truncate(time.Hour).Format(time.RFC3339)
		body, err := canonical(p)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE platform.telemetry SET last_sent_at = $1, last_status = 'failed'`, now); err != nil {
			return fmt.Errorf("telemetry: claim: %w", err)
		}
		out = &sending{id: id, at: now, url: url, body: body}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// finish stores the result and records the sending, also while the panel stops.
func (s *Service) finish(ctx context.Context, sent sending, status openapi.TelemetrySendStatus) error {
	props, err := activity.Properties(genactivity.AdminTelemetrySendProperties{Bytes: int64(len(sent.body)), Status: string(status)})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE platform.telemetry SET last_status = $1 WHERE last_sent_at = $2`, string(status), sent.at); err != nil {
			return fmt.Errorf("telemetry: result: %w", err)
		}
		return s.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, authz.Subject{}), genactivity.AdminTelemetrySend, props))
	})
}
