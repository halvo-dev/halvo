package webhooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TemplateInvalid is the error class of a delivery whose payload could not
// be rendered (D24).
const TemplateInvalid = "urn:halvo:problem:webhook_template_invalid"

// Outbox is the Recorder's webhook OutboxWriter (D23, D52, D57): it matches
// the active webhooks subscribed to a recorded event, takes FOR KEY SHARE on
// them in ID order and inserts one pending delivery per webhook in that
// order, its payload rendered now from the event (the delivery is what the
// event was, even if the webhook changes later). It only inserts and never
// makes a network call.
type Outbox struct {
	Clock    clock.Clock
	Settings Settings
}

var _ activity.OutboxWriter = (*Outbox)(nil)

type match struct {
	id, scope, typ, display string
	template                *string
}

// WriteOutbox implements activity.OutboxWriter.
func (o *Outbox) WriteOutbox(ctx context.Context, tx pgx.Tx, rec activity.Recorded) error {
	d := rec.Definition
	if !d.Webhook || d.TestOnly {
		return nil
	}
	ev := rec.Event
	var server *string
	if ev.ServerID != "" && d.Scope == "server" {
		server = &ev.ServerID
	}
	rows, err := tx.Query(ctx, `SELECT id, scope, type, endpoint_display, payload_template #>> '{}' FROM webhooks.webhooks
		WHERE active AND $1 = ANY(events) AND (scope = 'global' OR scope = 'server' AND server_id = $2)
		ORDER BY id FOR KEY SHARE`, string(ev.Name), server)
	if err != nil {
		return fmt.Errorf("webhooks: match: %w", err)
	}
	var matches []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.id, &m.scope, &m.typ, &m.display, &m.template); err != nil {
			rows.Close()
			return fmt.Errorf("webhooks: match: %w", err)
		}
		matches = append(matches, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("webhooks: match: %w", err)
	}
	if len(matches) == 0 {
		return nil
	}
	// D21, D4: server webhooks never receive events hidden from the owner
	// (events of acting admins unless activity.show_admin_on_servers).
	hideFromServer := false
	if ev.Actor.IsAdmin && o.Settings != nil {
		show, err := o.Settings.Bool(ctx, tx, gensettings.ActivityShowAdminOnServers)
		if err != nil {
			return err
		}
		hideFromServer = !show
	}
	var info *ServerInfo
	if ev.ServerID != "" {
		if info, err = serverInfo(ctx, tx, ev); err != nil {
			return err
		}
	}
	now := time.Now()
	if o.Clock != nil {
		now = o.Clock.Now()
	}
	for _, m := range matches {
		if m.scope == ScopeServer && (hideFromServer || info == nil) {
			continue
		}
		target := Target{Scope: m.scope, Type: m.typ}
		state, errorType, body := "pending", (*string)(nil), []byte{}
		if m.template != nil {
			t, err := ParseTemplate(*m.template)
			if err == nil {
				target.Template = t
			} else {
				state, errorType = "failed", ptr(TemplateInvalid)
			}
		}
		if state == "pending" {
			body, err = Render(target, ev, info, time.Now)
			switch {
			case errors.Is(err, ErrTemplate):
				state, errorType, body = "failed", ptr(TemplateInvalid), []byte{}
			case err != nil:
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO webhooks.deliveries (id, webhook_id, event_id, event, occurred_at, payload, state,
			next_attempt_at, created_at, endpoint_display, error_type) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $10)`,
			ids.New(ids.WebhookDelivery), m.id, rec.ID, string(ev.Name), ev.OccurredAt, body, state, now, m.display, errorType); err != nil {
			return fmt.Errorf("webhooks: insert delivery: %w", err)
		}
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// serverInfo reads the event's server name, owner and the membership IDs of
// the users the event names (D4 projection), without locking.
func serverInfo(ctx context.Context, q db.DBTX, ev genactivity.Event) (*ServerInfo, error) {
	info := &ServerInfo{ID: ev.ServerID, Members: map[string]string{}}
	err := q.QueryRow(ctx, `SELECT name, owner_id FROM servers.servers WHERE id = $1`, ev.ServerID).Scan(&info.Name, &info.OwnerID)
	if db.IsNoRows(err) {
		return info, nil
	}
	if err != nil {
		return nil, fmt.Errorf("webhooks: server: %w", err)
	}
	var users []string
	if ev.Actor.Kind == genactivity.UserActor && ev.Actor.ID != "" {
		users = append(users, ev.Actor.ID)
	}
	for _, s := range ev.Subjects {
		if s.Type == "user" {
			users = append(users, s.ID)
		}
	}
	if len(users) == 0 {
		return info, nil
	}
	rows, err := q.Query(ctx, `SELECT user_id, id FROM authz.subusers WHERE server_id = $1 AND user_id = ANY($2)`, ev.ServerID, users)
	if err != nil {
		return nil, fmt.Errorf("webhooks: memberships: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var user, member string
		if err := rows.Scan(&user, &member); err != nil {
			return nil, fmt.Errorf("webhooks: memberships: %w", err)
		}
		info.Members[user] = member
	}
	return info, rows.Err()
}
