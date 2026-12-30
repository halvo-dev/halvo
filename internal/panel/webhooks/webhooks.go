// Package webhooks owns global and server webhooks (SPEC-0008 D21-D27,
// D42, D43, D46, D48-D50, D52, D57, D59): CRUD for both scopes, the
// Recorder's webhook OutboxWriter (matching and payload rendering at event
// time), delivery through safehttp's PolicyDialer with signatures, leases,
// D23 retries and deactivation, the test send, the delivery log and its
// retention.
package webhooks

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Scopes (D21).
const (
	ScopeGlobal = "global"
	ScopeServer = "server"
)

// Limits (D21, D23, § Limits).
const (
	MaxServerWebhooks = 10
	MaxGlobalWebhooks = 100
	MaxEvents         = 128
	MaxNameChars      = 191
	MaxDescription    = 1024
	SecretBytes       = 32
	// DeactivateAfter consecutive failed deliveries deactivate a webhook.
	DeactivateAfter = 50
	MaxPageSize     = 100
	defaultPageSize = 50
)

// Deactivation reasons (Webhook.deactivated_reason).
const (
	ReasonFailures       = "consecutive_failures"
	ReasonOwnerChanged   = "owner_changed"
	ReasonPermissionLost = "permission_lost"
)

// Settings reads instance settings (webhooks.allow_private_network,
// activity.show_admin_on_servers) in the caller's transaction.
type Settings interface {
	Bool(ctx context.Context, q db.DBTX, k gensettings.Key) (bool, error)
}

// Webhook is the read model (Webhook schema): no header value, no
// endpoint and no secret (D42, D48).
type Webhook struct {
	ID                string       `json:"id"`
	Scope             string       `json:"scope"`
	ServerID          *string      `json:"server_id"`
	Name              string       `json:"name"`
	Description       string       `json:"description"`
	Type              string       `json:"type"`
	EndpointDisplay   string       `json:"endpoint_display"`
	Events            []string     `json:"events"`
	PayloadTemplate   *string      `json:"payload_template"`
	Headers           []HeaderInfo `json:"headers"`
	SecretVersion     int64        `json:"secret_version"`
	Active            bool         `json:"active"`
	DeactivatedReason *string      `json:"deactivated_reason"`
	CreatedAt         time.Time    `json:"created_at"`
	// UpdatedAt is only for the compatible API (TASK-0528).
	UpdatedAt time.Time `json:"-"`
}

// HeaderInfo is WebhookHeader: the name and whether a value is stored.
type HeaderInfo struct {
	Name     string `json:"name"`
	HasValue bool   `json:"has_value"`
}

// Created is WebhookCreated: the webhook and its secret, shown once at
// creation and rotation as unpadded base64url of the 32 bytes (D25, D59).
type Created struct {
	Webhook
	Secret string `json:"secret"`
}

// List is WebhookList.
type List struct {
	Data       []Webhook `json:"data"`
	NextCursor *string   `json:"next_cursor"`
}

// Delivery is WebhookDelivery: the body as sent, never request headers or
// the endpoint (D27, D42).
type Delivery struct {
	ID            string     `json:"id"`
	Event         string     `json:"event"`
	State         string     `json:"state"`
	StatusCode    *int64     `json:"status_code"`
	Attempts      int64      `json:"attempts"`
	SecretVersion *int64     `json:"secret_version"`
	CreatedAt     time.Time  `json:"created_at"`
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	Payload       string     `json:"payload"`
}

// DeliveryList is WebhookDeliveryList.
type DeliveryList struct {
	Data       []Delivery `json:"data"`
	NextCursor *string    `json:"next_cursor"`
}

// row is one webhooks.webhooks row as the service and the deliverer read it.
type row struct {
	ID                string
	Scope             string
	ServerID          *string
	Name              string
	Description       string
	Type              string
	Endpoint          []byte
	EndpointDisplay   string
	Events            []string
	PayloadTemplate   *string
	Headers           []byte
	Active            bool
	DeactivatedReason *string
	CreatedBy         *string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	SecretVersion     int64
}

const rowColumns = `w.id, w.scope, w.server_id, w.name, w.description, w.type, w.endpoint, w.endpoint_display, w.events,
	w.payload_template #>> '{}', w.headers, w.active, w.deactivated_reason, w.created_by, w.created_at, w.updated_at,
	coalesce((SELECT max(s.version) FROM webhooks.webhook_secrets s WHERE s.webhook_id = w.id), 0)::bigint`

func scanRow(r pgx.Row) (row, error) {
	var w row
	err := r.Scan(&w.ID, &w.Scope, &w.ServerID, &w.Name, &w.Description, &w.Type, &w.Endpoint, &w.EndpointDisplay, &w.Events,
		&w.PayloadTemplate, &w.Headers, &w.Active, &w.DeactivatedReason, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt, &w.SecretVersion)
	return w, err
}

func (w row) view() (Webhook, error) {
	stored, err := parseStoredHeaders(w.Headers)
	if err != nil {
		return Webhook{}, err
	}
	headers := make([]HeaderInfo, 0, len(stored))
	for _, h := range stored {
		headers = append(headers, HeaderInfo{Name: h.Name, HasValue: h.HasValue})
	}
	events := w.Events
	if events == nil {
		events = []string{}
	}
	return Webhook{
		ID: w.ID, Scope: w.Scope, ServerID: w.ServerID, Name: w.Name, Description: w.Description, Type: w.Type,
		EndpointDisplay: w.EndpointDisplay, Events: events, PayloadTemplate: w.PayloadTemplate, Headers: headers,
		SecretVersion: w.SecretVersion, Active: w.Active, DeactivatedReason: w.DeactivatedReason, CreatedAt: w.CreatedAt.UTC(), UpdatedAt: w.UpdatedAt.UTC(),
	}, nil
}

func endpointIdentity(webhookID string) string { return "webhooks/endpoint/" + webhookID }
func secretIdentity(webhookID string, version int64) string {
	return fmt.Sprintf("webhooks/secret/%s/%d", webhookID, version)
}

// newSecret returns 32 random bytes (D25).
func newSecret() (secret.Secret, error) {
	b := make([]byte, SecretBytes)
	if _, err := rand.Read(b); err != nil {
		return secret.Secret{}, err
	}
	return secret.FromBytes(b), nil
}

// DisplaySecret is the D59 display form: unpadded base64url (43 chars).
func DisplaySecret(s secret.Secret) string {
	return base64.RawURLEncoding.EncodeToString(s.RevealBytes())
}

func notFound() error { return problem.New(apierrors.NotFound, "") }

// The list cursors are the shared keyset codec (GA-13).
func encodeCursor(at time.Time, id string) *string { return page.Keyset{At: at, ID: id}.Encode() }

func decodeCursor(c string) (time.Time, string, bool) {
	k, ok := page.DecodeKeyset(c)
	return k.At, k.ID, ok
}

// Page is a validated cursor/limit pair.
type Page struct {
	Cursor *string
	Limit  *int64
}

func (p Page) parse() (limit int, at *time.Time, id *string, err error) {
	limit = defaultPageSize
	if p.Limit != nil {
		if *p.Limit < 1 || *p.Limit > MaxPageSize {
			return 0, nil, nil, problem.Validation(problem.Field("/limit", apierrors.ValidationFailed))
		}
		limit = int(*p.Limit)
	}
	if p.Cursor != nil {
		t, i, ok := decodeCursor(*p.Cursor)
		if !ok {
			return 0, nil, nil, problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed))
		}
		at, id = &t, &i
	}
	return limit, at, id, nil
}

// subscribable reports whether name may be subscribed by a webhook of scope
// (D21, D49): a catalog event with webhook: true, never test_only, and for
// server webhooks only server:* events.
func subscribable(name, scope string) bool {
	d, ok := genactivity.Describe(genactivity.Name(name))
	if !ok || !d.Webhook || d.TestOnly {
		return false
	}
	return scope == ScopeGlobal || d.Scope == "server" && strings.HasPrefix(name, "server:")
}

// events lists the names a webhook of scope may subscribe to, in catalog
// order.
func events(scope string) []string {
	out := []string{}
	for _, name := range genactivity.All() {
		if subscribable(string(name), scope) {
			out = append(out, string(name))
		}
	}
	return out
}

// Pool-level helpers.

func inTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return db.InTx(ctx, pool, fn)
}

var errDiscard = errors.New("webhooks: result discarded")
