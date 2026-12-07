package webhooks

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Redeliver queues a fresh delivery of the saved payload, without changing the
// original or making a network call. The call, delivery and audit event commit
// together; retries with the same caller/key return the saved initial response.
func (s *Service) Redeliver(ctx context.Context, sub authz.Subject, sc Scope, webhookID, sourceID string, key *string, m Meta) (Delivery, error) {
	if err := s.CheckManage(ctx, sub, sc); err != nil {
		return Delivery{}, err
	}
	if !ids.Valid(ids.WebhookDelivery, sourceID) {
		return Delivery{}, notFound()
	}
	if key != nil && !validCallKey(*key) {
		return Delivery{}, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed))
	}
	caller := sub.UserID
	if sub.Key != nil {
		caller = sub.Key.ID()
	}
	var out Delivery
	err := inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, err := s.access(ctx, tx, sub, sc, managePermission(sc), true)
		if err != nil {
			return err
		}
		// Parent first; KEY SHARE remains compatible with audit fan-out's
		// locks on other webhooks (D52), and prevents concurrent deletion.
		w, err := load(ctx, tx, sc, webhookID, "FOR KEY SHARE")
		if err != nil {
			return err
		}
		if key != nil {
			// Serialize calls even when a caller reuses a key across webhooks.
			// The lock is transaction-local, and domain state lives in the DB.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, caller+":"+*key); err != nil {
				return fmt.Errorf("webhooks: lock redelivery call: %w", err)
			}
			var savedWebhook, savedSource string
			var response []byte
			err := tx.QueryRow(ctx, `SELECT webhook_id, source_id, response FROM webhooks.redelivery_calls WHERE caller_id = $1 AND key = $2`, caller, *key).
				Scan(&savedWebhook, &savedSource, &response)
			if err == nil {
				if savedWebhook != webhookID || savedSource != sourceID {
					return problem.New(apierrors.IdempotencyKeyReused, "")
				}
				return json.Unmarshal(response, &out)
			}
			if !db.IsNoRows(err) {
				return fmt.Errorf("webhooks: read redelivery call: %w", err)
			}
		}
		if !w.Active {
			return problem.New(apierrors.Conflict, "Activate the webhook before redelivering.")
		}
		var payload []byte
		// One MVCC snapshot copies the original event and body even if
		// retention prunes the source concurrently. Never re-render a payload.
		out = Delivery{ID: ids.New(ids.WebhookDelivery), State: "pending", CreatedAt: s.now().UTC()}
		err = tx.QueryRow(ctx, `INSERT INTO webhooks.deliveries
			(id, webhook_id, event_id, event, occurred_at, payload, state, next_attempt_at, created_at, endpoint_display)
			SELECT $3, webhook_id, event_id, event, occurred_at, payload, 'pending', $4, $4, $5
			FROM webhooks.deliveries WHERE id = $1 AND webhook_id = $2
			RETURNING event, payload`, sourceID, webhookID, out.ID, out.CreatedAt, w.EndpointDisplay).Scan(&out.Event, &payload)
		if db.IsNoRows(err) {
			return notFound()
		}
		if err != nil {
			return fmt.Errorf("webhooks: copy redelivery: %w", err)
		}
		out.Payload = string(payload)
		if key != nil {
			response, err := json.Marshal(out)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO webhooks.redelivery_calls (caller_id, user_id, key, webhook_id, source_id, delivery_id, response, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, caller, sub.UserID, *key, webhookID, sourceID, out.ID, response, out.CreatedAt); err != nil {
				return fmt.Errorf("webhooks: save redelivery call: %w", err)
			}
		}
		return s.record(ctx, tx, sub, st, m, eventName(sc, "redeliver"), webhookID, map[string]any{"delivery_id": sourceID, "redelivery_id": out.ID})
	})
	return out, err
}

func validCallKey(key string) bool {
	if len(key) == 0 || len(key) > 128 {
		return false
	}
	for _, c := range key {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}
