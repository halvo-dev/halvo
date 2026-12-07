package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Kind is a NotificationKind (SPEC-0013 D13, D30(3)).
type Kind string

// The notification kinds of contracts/openapi NotificationKind.
const (
	BackupFailed         Kind = "backup_failed"
	RestoreFinished      Kind = "restore_finished"
	TransferFinished     Kind = "transfer_finished"
	TransferFailed       Kind = "transfer_failed"
	ServerInstallFailed  Kind = "server_install_failed"
	UpdateAvailable      Kind = "update_available"
	NodeOutdated         Kind = "node_outdated"
	NodeOffline          Kind = "node_offline"
	RecoveryWordsMissing Kind = "recovery_words_missing"
	// NodeRuntimeVulnerable is SPEC-0012 D54 (S-14, ADR-0030).
	NodeRuntimeVulnerable Kind = "node_runtime_vulnerable"
)

// Kinds lists every kind in contract order.
var Kinds = []Kind{BackupFailed, RestoreFinished, TransferFinished, TransferFailed, ServerInstallFailed,
	UpdateAvailable, NodeOutdated, NodeOffline, RecoveryWordsMissing, NodeRuntimeVulnerable}

// readPermission is the permission a reader needs, now, to see a
// notification of the kind (D13, the contract's re-filtering): the
// recipients' permission at production for the server kinds, the admin
// permission of the system kinds.
var readPermission = map[Kind]permissions.Permission{
	BackupFailed:          permissions.ServerBackupsRead,
	RestoreFinished:       permissions.ServerBackupsRead,
	TransferFinished:      permissions.ServerDetailsRead,
	TransferFailed:        permissions.ServerDetailsRead,
	ServerInstallFailed:   permissions.ServerDetailsRead,
	UpdateAvailable:       permissions.AdminUpdatesRead,
	NodeOutdated:          permissions.AdminNodesRead,
	NodeOffline:           permissions.AdminNodesRead,
	RecoveryWordsMissing:  permissions.AdminBackupsManage,
	NodeRuntimeVulnerable: permissions.AdminNodesRead,
}

// Notification is one stored notification.
type Notification struct {
	ID        string
	UserID    string
	Kind      Kind
	Params    map[string]string
	Link      *string
	ServerID  *string
	NodeID    *string
	OwnerID   *string // the server's owner (re-filtering)
	CreatedAt time.Time
	ReadAt    *time.Time
}

// Input is a notification to produce for a set of recipients.
type Input struct {
	Kind     Kind
	Params   map[string]string
	Link     string // "" for none; must be a SpaLink
	ServerID string
	NodeID   string
	// DedupeKey makes a direct system-state notification idempotent per
	// recipient (one per update version, node outage, ...); "" for none.
	DedupeKey string
}

// Service stores, lists and prunes notifications and serves banners.
// Collaborators only: every state lives in PostgreSQL (ADR-0026).
type Service struct {
	Pool   *pgxpool.Pool
	Clock  clock.Clock
	Logger *slog.Logger
	Authz  *authz.Authorizer
	// Subusers lists a server's memberships (recipient resolution).
	Subusers *authz.Subusers
	// System is the source of the system banners and the system-state
	// notifications (wired by the composition root); nil yields none.
	System System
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

// ErrInvalid refuses an Input that is not a notification (unknown kind, a
// param the kind does not list in KindParams, or a link that is no
// SpaLink); producers are code, so it is a bug.
var ErrInvalid = errors.New("notifications: invalid notification")

// InsertTx stores in for every recipient in tx (D13, D30(3)): the params
// bounded (never refused), the link checked, a duplicate dedupe key
// skipped, and each recipient's list trimmed to its newest 500.
func (s *Service) InsertTx(ctx context.Context, tx pgx.Tx, in Input, recipients []string) error {
	if _, ok := readPermission[in.Kind]; !ok || !knownParams(KindParams[in.Kind], in.Params) || (in.Link != "" && !ValidLink(in.Link)) {
		return ErrInvalid
	}
	params, err := json.Marshal(BoundParams(in.Params))
	if err != nil {
		return fmt.Errorf("notifications: params: %w", err)
	}
	opt := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	users := slices.Clone(recipients)
	slices.Sort(users)
	users = slices.Compact(users)
	now := s.now()
	for _, u := range users {
		if !ids.Valid(ids.User, u) {
			continue
		}
		tag, err := tx.Exec(ctx, `INSERT INTO notifications.notifications (id, user_id, kind, params, link, server_id, node_id, dedupe_key, created_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (user_id, dedupe_key) WHERE dedupe_key IS NOT NULL DO NOTHING`,
			ids.New(ids.Notification), u, string(in.Kind), params, opt(in.Link), opt(in.ServerID), opt(in.NodeID), opt(in.DedupeKey), now)
		if err != nil {
			return fmt.Errorf("notifications: insert: %w", err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM notifications.notifications WHERE id IN (
 SELECT id FROM notifications.notifications WHERE user_id = $1 ORDER BY id DESC OFFSET $2)`, u, MaxPerUser); err != nil {
			return fmt.Errorf("notifications: trim: %w", err)
		}
	}
	return nil
}

// Insert is InsertTx in its own transaction.
func (s *Service) Insert(ctx context.Context, in Input, recipients []string) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.InsertTx(ctx, tx, in, recipients) })
}

// Prune deletes notifications older than the 90-day retention (D13,
// P-BASE-09) and reports how many.
func (s *Service) Prune(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM notifications.notifications WHERE created_at < $1`, now.AddDate(0, 0, -RetentionDays))
	if err != nil {
		return 0, fmt.Errorf("notifications: prune: %w", err)
	}
	return tag.RowsAffected(), nil
}

// visibility decides, for one reader, which notifications it may still
// see (D13: re-filtered by current access on every read, S-03). It caches
// the decisions of one read.
type visibility struct {
	s      *Service
	subj   authz.Subject
	admin  *authz.AdminGrants
	server map[string]bool
}

func (v *visibility) adminGrants(ctx context.Context) authz.AdminGrants {
	if v.admin == nil {
		g, err := v.s.Authz.AdminGrants(ctx, v.subj)
		if err != nil {
			v.s.logger().WarnContext(ctx, "Admin grants unavailable for the notification filter", "error", err.Error())
		}
		v.admin = &g
	}
	return *v.admin
}

func (v *visibility) visible(ctx context.Context, n Notification) bool {
	p, ok := readPermission[n.Kind]
	if !ok || v.s.Authz == nil {
		return false
	}
	if d, ok := permissions.Describe(p); ok && d.Scope == permissions.AdminScope {
		node := ""
		if n.NodeID != nil {
			node = *n.NodeID
		}
		return authz.CheckAdmin(v.adminGrants(ctx), p, node) == nil
	}
	if n.ServerID == nil || n.OwnerID == nil {
		return false
	}
	key := *n.ServerID + "|" + string(p)
	if seen, ok := v.server[key]; ok {
		return seen
	}
	ok = v.s.Authz.Has(ctx, v.subj, p, authz.Server(*n.ServerID, *n.OwnerID))
	v.server[key] = ok
	return ok
}

// Page is one page of a reader's notifications.
type Page struct {
	Items       []Notification
	NextCursor  string // the last item's ID when more follow
	UnreadCount int
}

// List returns the caller's own notifications, newest first, older than
// the cursor ID, filtered by the caller's current access; unread
// narrows to unread ones; UnreadCount counts the visible unread ones. A
// user has at most 500, so the filter reads them all.
func (s *Service) List(ctx context.Context, subj authz.Subject, after string, limit int, unread bool) (Page, error) {
	all, err := s.read(ctx, subj.UserID)
	if err != nil {
		return Page{}, err
	}
	v := &visibility{s: s, subj: subj, server: map[string]bool{}}
	var out Page
	for _, n := range all {
		if !v.visible(ctx, n) {
			continue
		}
		if n.ReadAt == nil {
			out.UnreadCount++
		}
		// IDs are UUIDv7 and strictly increasing: newest first is ID
		// order, and the cursor is the last ID of the previous page.
		if after != "" && n.ID >= after {
			continue
		}
		if unread && n.ReadAt != nil {
			continue
		}
		if len(out.Items) == limit {
			out.NextCursor = out.Items[len(out.Items)-1].ID
			continue
		}
		out.Items = append(out.Items, n)
	}
	if out.UnreadCount > MaxPerUser {
		out.UnreadCount = MaxPerUser
	}
	return out, nil
}

func (s *Service) read(ctx context.Context, userID string) ([]Notification, error) {
	rows, err := s.Pool.Query(ctx, `SELECT n.id, n.user_id, n.kind, n.params, n.link, n.server_id, n.node_id, v.owner_id, n.created_at, n.read_at
 FROM notifications.notifications n LEFT JOIN servers.servers v ON v.id = n.server_id
 WHERE n.user_id = $1 ORDER BY n.id DESC LIMIT $2`, userID, MaxPerUser)
	if err != nil {
		return nil, fmt.Errorf("notifications: list: %w", err)
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		var kind string
		var params []byte
		if err := rows.Scan(&n.ID, &n.UserID, &kind, &params, &n.Link, &n.ServerID, &n.NodeID, &n.OwnerID, &n.CreatedAt, &n.ReadAt); err != nil {
			return nil, fmt.Errorf("notifications: list: %w", err)
		}
		n.Kind = Kind(kind)
		if err := json.Unmarshal(params, &n.Params); err != nil || n.Params == nil {
			n.Params = map[string]string{}
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// MarkRead sets read_at on the caller's listed unread notifications; an
// unknown, foreign or read ID is ignored (no existence oracle).
func (s *Service) MarkRead(ctx context.Context, userID string, idList []string) error {
	if _, err := s.Pool.Exec(ctx, `UPDATE notifications.notifications SET read_at = $3
 WHERE user_id = $1 AND id = ANY($2::text[]) AND read_at IS NULL`, userID, idList, s.now()); err != nil {
		return fmt.Errorf("notifications: read: %w", err)
	}
	return nil
}

// MarkAllRead sets read_at on every unread notification of the caller.
func (s *Service) MarkAllRead(ctx context.Context, userID string) error {
	if _, err := s.Pool.Exec(ctx, `UPDATE notifications.notifications SET read_at = $2 WHERE user_id = $1 AND read_at IS NULL`, userID, s.now()); err != nil {
		return fmt.Errorf("notifications: read all: %w", err)
	}
	return nil
}
