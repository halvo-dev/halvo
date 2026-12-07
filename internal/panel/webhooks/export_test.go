package webhooks

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RetryAfter exposes the D23 Retry-After rule to the tests.
func RetryAfter(v string, now time.Time) (time.Duration, bool) { return retryAfter(v, now) }

// DeleteLocked exposes the multi-webhook delete of the D52 order tests.
func DeleteLocked(ctx context.Context, tx pgx.Tx, ids []string) error {
	return deleteLocked(ctx, tx, ids)
}

// Candidate exposes the fairness keys of a due delivery.
type Candidate = candidate

// NewCandidate builds a candidate for the pick tests.
func NewCandidate(id, webhook, owner string) Candidate {
	return candidate{id: id, webhook: webhook, owner: owner}
}

// Pick runs the dispatcher's admission with an empty in-flight set.
func Pick(cands []Candidate, free int) []Candidate { return newInFlight().pick(cands, free) }

// Candidates exposes the fair due query.
func (d *Deliverer) Candidates(ctx context.Context, limit int) ([]string, error) {
	cs, err := d.candidates(ctx, limit)
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.webhook)
	}
	return out, err
}

// ID returns a candidate's delivery ID.
func (c candidate) ID() string { return c.id }
