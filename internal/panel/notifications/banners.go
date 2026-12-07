package notifications

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Banners (SPEC-0013 D14, D25(16), D30(4), D31(2)).

// Banner severities, audiences, sources and system kinds.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"

	AudienceAll    = "all"
	AudienceAdmins = "admins"

	SourceAdmin  = "admin"
	SourceSystem = "system"

	SystemMaintenance        = "maintenance"
	SystemUpdateInProgress   = "update_in_progress"
	SystemReleaseKeysMissing = "release_keys_missing"
	SystemUpdateIndexExpired = "update_index_expired"
	SystemNodeGuardFailed    = "node_guard_failed"
	SystemMailDeliveryPaused = "mail_delivery_paused"
	// SystemNodeRuntimeVulnerable is SPEC-0012 D54 (S-14, ADR-0030): one
	// critical banner while any visible node matches a runtime advisory.
	SystemNodeRuntimeVulnerable = "node_runtime_vulnerable"
)

// systemSeverity is the fixed severity per SystemBannerKind.
var systemSeverity = map[string]string{
	SystemNodeGuardFailed: SeverityCritical,
	// ADR-0030: the warning stays visible until the host is fixed.
	SystemNodeRuntimeVulnerable: SeverityCritical,
	SystemReleaseKeysMissing:    SeverityCritical,
	SystemMaintenance:           SeverityWarning,
	SystemUpdateIndexExpired:    SeverityWarning,
	SystemMailDeliveryPaused:    SeverityWarning,
	SystemUpdateInProgress:      SeverityInfo,
}

// Texts is BannerTexts.
type Texts struct {
	EN string
	DE string
}

// AdminBanner is one configured admin banner.
type AdminBanner struct {
	ID        string
	Text      Texts
	Severity  string
	Audience  string
	StartsAt  *time.Time
	EndsAt    *time.Time
	UpdatedAt time.Time
}

// AdminBannerInput is AdminBannerInput: ID "" creates a new banner.
type AdminBannerInput struct {
	ID       string
	Text     Texts
	Severity string
	Audience string
	StartsAt *time.Time
	EndsAt   *time.Time
}

// Banner is one active banner of a caller (Banner).
type Banner struct {
	ID          string
	Source      string
	Kind        *string
	Severity    string
	Text        *Texts
	Params      map[string]string
	Link        *string
	Dismissible bool
	StartsAt    *time.Time
	EndsAt      *time.Time
	// order keys: newest first within severity and source.
	at time.Time
	// occurrence binds a dismissal of a subject-less system banner to one
	// occurrence of its condition (review F3); "" for every other banner.
	occurrence string
}

// dismissalKey is what a dismissal of b stores: its ID, and for a
// subject-less system banner with a known occurrence also that occurrence
// ("system-update_index_expired@<expires_at µs>"), so a new occurrence of
// the condition shows the banner again (SPEC-0013 D14, coordinator decision
// on review F3).
func dismissalKey(b Banner) string {
	if b.occurrence == "" {
		return b.ID
	}
	return b.ID + "@" + b.occurrence
}

func validText(t string) bool {
	if t == "" || !utf8.ValidString(t) || utf8.RuneCountInString(t) > MaxBannerRunes {
		return false
	}
	for _, r := range t {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validSeverity(s string) bool {
	return s == SeverityInfo || s == SeverityWarning || s == SeverityCritical
}

func validAudience(a string) bool { return a == AudienceAll || a == AudienceAdmins }

// AdminBanners lists every configured admin banner in list order,
// including future and expired ones (getAdminBanners).
func (s *Service) AdminBanners(ctx context.Context, q db.DBTX) ([]AdminBanner, error) {
	if q == nil {
		q = s.Pool
	}
	rows, err := q.Query(ctx, `SELECT id, text_en, text_de, severity, audience, starts_at, ends_at, updated_at
 FROM notifications.banners ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("notifications: banners: %w", err)
	}
	defer rows.Close()
	out := []AdminBanner{}
	for rows.Next() {
		var b AdminBanner
		if err := rows.Scan(&b.ID, &b.Text.EN, &b.Text.DE, &b.Severity, &b.Audience, &b.StartsAt, &b.EndsAt, &b.UpdatedAt); err != nil {
			return nil, fmt.Errorf("notifications: banners: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func eqTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// ReplaceAdminBanners replaces the admin banner list (updateAdminBanners,
// D14, D31(2)): at most 10 entries with unique IDs; an entry with an ID
// keeps that banner and its dismissals (an unknown ID is 422 at its id),
// one without gets a new bnr_ ID; ends_at must be after starts_at. A
// removed banner loses its dismissals. A change records
// admin:settings.update with changed [banners] (D30(1)) in the same
// transaction; base carries the actor, IP and user agent.
func (s *Service) ReplaceAdminBanners(ctx context.Context, rec genactivity.Recorder, base genactivity.Event, in []AdminBannerInput) ([]AdminBanner, error) {
	var fields []problem.FieldError
	bad := func(i int, f string) {
		fields = append(fields, problem.Field("/banners/"+strconv.Itoa(i)+f, apierrors.ValidationFailed))
	}
	if len(in) > MaxAdminBanners {
		return nil, problem.Validation(problem.Field("/banners", apierrors.ValidationFailed))
	}
	seen := map[string]bool{}
	for i, b := range in {
		if b.ID != "" {
			if !ids.Valid(ids.Banner, b.ID) || seen[b.ID] {
				bad(i, "/id")
			}
			seen[b.ID] = true
		}
		if !validText(b.Text.EN) {
			bad(i, "/text/en")
		}
		if !validText(b.Text.DE) {
			bad(i, "/text/de")
		}
		if !validSeverity(b.Severity) {
			bad(i, "/severity")
		}
		if !validAudience(b.Audience) {
			bad(i, "/audience")
		}
		if b.StartsAt != nil && b.EndsAt != nil && !b.EndsAt.After(*b.StartsAt) {
			bad(i, "/ends_at")
		}
	}
	if len(fields) > 0 {
		return nil, problem.Validation(fields...)
	}
	var out []AdminBanner
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// One writer at a time: the list is replaced as a whole.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('notifications.banners', 0))`); err != nil {
			return err
		}
		cur, err := s.AdminBanners(ctx, tx)
		if err != nil {
			return err
		}
		byID := map[string]AdminBanner{}
		for _, b := range cur {
			byID[b.ID] = b
		}
		for i, b := range in {
			if _, ok := byID[b.ID]; b.ID != "" && !ok {
				bad(i, "/id")
			}
		}
		if len(fields) > 0 {
			return problem.Validation(fields...)
		}
		now := s.now()
		changed := len(cur) != len(in)
		keep := map[string]bool{}
		next := make([]AdminBanner, 0, len(in))
		for i, b := range in {
			nb := AdminBanner{ID: b.ID, Text: b.Text, Severity: b.Severity, Audience: b.Audience, StartsAt: b.StartsAt, EndsAt: b.EndsAt, UpdatedAt: now}
			if old, ok := byID[b.ID]; ok {
				keep[b.ID] = true
				same := old.Text == b.Text && old.Severity == b.Severity && old.Audience == b.Audience && eqTime(old.StartsAt, b.StartsAt) && eqTime(old.EndsAt, b.EndsAt)
				if same {
					nb.UpdatedAt = old.UpdatedAt
				}
				changed = changed || !same || i >= len(cur) || cur[i].ID != b.ID
			} else {
				nb.ID = ids.New(ids.Banner)
				changed = true
			}
			next = append(next, nb)
		}
		out = next
		if !changed {
			return nil
		}
		var removed []string
		for _, b := range cur {
			if !keep[b.ID] {
				removed = append(removed, b.ID)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM notifications.dismissals WHERE banner_id = ANY($1::text[])`, removed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM notifications.banners`); err != nil {
			return err
		}
		// Positions are the list indexes 0..n-1, so a write never repeats
		// one (UNIQUE (position), 00099); the rows were deleted above.
		for i, b := range next {
			if _, err := tx.Exec(ctx, `INSERT INTO notifications.banners (id, position, text_en, text_de, severity, audience, starts_at, ends_at, updated_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, b.ID, i, b.Text.EN, b.Text.DE, b.Severity, b.Audience, b.StartsAt, b.EndsAt, b.UpdatedAt); err != nil {
				return err
			}
		}
		props, err := genactivity.AdminSettingsUpdateProperties{Changed: []string{"banners"}}.Build()
		if err != nil {
			return err
		}
		ev := base
		ev.Name, ev.Properties, ev.Subjects = genactivity.AdminSettingsUpdate, props, nil
		return rec.Record(ctx, tx, ev)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// adminAudience reports whether g counts as an admin for audience admins
// (any admin grant, or root).
func adminAudience(g authz.AdminGrants) bool { return g.Root() || len(g.Permissions()) > 0 }

var severityRank = map[string]int{SeverityCritical: 0, SeverityWarning: 1, SeverityInfo: 2}

// Banners returns the caller's active banners (listBanners): the admin
// banners whose window contains now and whose audience includes the
// caller, and the current system banners the caller may see; dismissed
// ones are left out unless critical. Ordered by severity, system before
// admin, newest first; at most 10 admin, 5 singleton system and 16
// node_guard_failed banners (beyond 16 one aggregated banner without a
// subject replaces them).
func (s *Service) Banners(ctx context.Context, subj authz.Subject) ([]Banner, error) {
	all, err := s.activeBanners(ctx, subj)
	if err != nil {
		return nil, err
	}
	dismissed, err := s.dismissed(ctx, subj.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]Banner, 0, len(all))
	for _, b := range all {
		if b.Dismissible && dismissed[dismissalKey(b)] {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

func (s *Service) dismissed(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT banner_id FROM notifications.dismissals WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("notifications: dismissals: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// activeBanners are the caller's active banners before dismissals.
func (s *Service) activeBanners(ctx context.Context, subj authz.Subject) ([]Banner, error) {
	var g authz.AdminGrants
	if s.Authz != nil {
		var err error
		if g, err = s.Authz.AdminGrants(ctx, subj); err != nil {
			return nil, err
		}
	}
	now := s.now()
	var out []Banner
	admins, err := s.AdminBanners(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, b := range admins {
		if (b.StartsAt != nil && b.StartsAt.After(now)) || (b.EndsAt != nil && !b.EndsAt.After(now)) {
			continue
		}
		if b.Audience == AudienceAdmins && !adminAudience(g) {
			continue
		}
		text := b.Text
		at := b.UpdatedAt
		if b.StartsAt != nil {
			at = *b.StartsAt
		}
		out = append(out, Banner{ID: b.ID, Source: SourceAdmin, Severity: b.Severity, Text: &text, Params: map[string]string{},
			Dismissible: b.Severity != SeverityCritical, StartsAt: b.StartsAt, EndsAt: b.EndsAt, at: at})
	}
	sys, err := s.systemBanners(ctx, g, now)
	if err != nil {
		return nil, err
	}
	out = append(out, sys...)
	slices.SortStableFunc(out, func(a, b Banner) int {
		if c := cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]); c != 0 {
			return c
		}
		if a.Source != b.Source {
			if a.Source == SourceSystem {
				return -1
			}
			return 1
		}
		if c := b.at.Compare(a.at); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(out) > MaxListedBanners {
		out = out[:MaxListedBanners]
	}
	return out, nil
}

// systemBanner builds a system banner; a param the kind does not list in
// SystemBannerParams is dropped (the catalog text has no placeholder for
// it; TestSystemBannerParams keeps the producers in the table).
func systemBanner(kind, subject string, params map[string]string, link string, at time.Time) Banner {
	params = maps.Clone(params)
	maps.DeleteFunc(params, func(k, _ string) bool { return !slices.Contains(SystemBannerParams[kind], k) })
	id := "system-" + kind
	if subject != "" {
		id += "-" + subject
	}
	k := kind
	sev := systemSeverity[kind]
	b := Banner{ID: id, Source: SourceSystem, Kind: &k, Severity: sev, Params: BoundParams(params), Dismissible: sev != SeverityCritical, at: at}
	if link != "" {
		b.Link = &link
	}
	return b
}

// systemBanners derives the system banners for the caller's admin grants
// (D14, D30(4)).
func (s *Service) systemBanners(ctx context.Context, g authz.AdminGrants, now time.Time) ([]Banner, error) {
	sys := s.System
	var out []Banner
	var errs []error
	var up UpdateState
	if sys.Updates != nil {
		var err error
		if up, err = sys.Updates(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	// SPEC-0012 D13, D49(1): everyone who reaches this route.
	if up.Maintenance {
		out = append(out, systemBanner(SystemMaintenance, up.OpenRun, nil, "", now))
	}
	if up.OpenRun != "" {
		out = append(out, systemBanner(SystemUpdateInProgress, up.OpenRun, nil, "", now))
	}
	// SPEC-0012 D48, SPEC-0008 D63: admins with admin.settings.read or
	// admin.updates.read.
	if authz.CheckAdmin(g, permissions.AdminSettingsRead, "") == nil || authz.CheckAdmin(g, permissions.AdminUpdatesRead, "") == nil {
		if up.ReleaseKeysMissing {
			out = append(out, systemBanner(SystemReleaseKeysMissing, "", nil, "/admin/updates", now))
		}
		if up.IndexExpired {
			b := systemBanner(SystemUpdateIndexExpired, "", nil, "/admin/updates", now)
			if !up.IndexExpiredSince.IsZero() {
				b.occurrence = strconv.FormatInt(up.IndexExpiredSince.UnixMicro(), 10)
			}
			out = append(out, b)
		}
		if sys.MailPaused != nil {
			if paused, err := sys.MailPaused(ctx); err != nil {
				errs = append(errs, err)
			} else if paused {
				out = append(out, systemBanner(SystemMailDeliveryPaused, "", nil, "/admin/settings/mail", now))
			} else if err := s.clearDismissals(ctx, mailPausedKeys); err != nil {
				// The pause ended: its dismissals belonged to that occurrence.
				errs = append(errs, err)
			}
		}
	}
	guards, err := s.guardFailedNodes(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	var visible []Banner
	for _, n := range guards {
		if authz.CheckAdmin(g, permissions.AdminNodesRead, n.ID) == nil {
			visible = append(visible, systemBanner(SystemNodeGuardFailed, n.ID, map[string]string{"node_name": n.Name}, "/admin/nodes/"+n.ID, n.since))
		}
	}
	if len(visible) > MaxGuardBanners {
		visible = []Banner{systemBanner(SystemNodeGuardFailed, "", map[string]string{"node_count": strconv.Itoa(len(visible))}, "/admin/nodes", now)}
	}
	out = append(out, visible...)
	// SPEC-0012 D54: one banner for the vulnerable nodes the caller may see.
	vulnerable, err := s.vulnerableNodes(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	var seen []guardNode
	for _, n := range vulnerable {
		if authz.CheckAdmin(g, permissions.AdminNodesRead, n.ID) == nil {
			seen = append(seen, n)
		}
	}
	switch {
	case len(seen) == 1:
		out = append(out, systemBanner(SystemNodeRuntimeVulnerable, seen[0].ID, map[string]string{"node_name": seen[0].Name}, "/admin/nodes/"+seen[0].ID, now))
	case len(seen) > 1:
		out = append(out, systemBanner(SystemNodeRuntimeVulnerable, "", map[string]string{"node_count": strconv.Itoa(len(seen))}, "/admin/nodes", now))
	}
	if len(errs) > 0 {
		// A failing source never hides the others; it is logged.
		s.logger().WarnContext(ctx, "A system banner source failed", "error", errors.Join(errs...).Error())
	}
	return out, nil
}

type guardNode struct {
	ID, Name string
	since    time.Time
}

// guardFailedNodes are the nodes with a macvlan server that the network
// guard quarantined (D6, D8, D23: the last exit network_guard_failed or a
// start that failed with it) and that is not running again.
func (s *Service) guardFailedNodes(ctx context.Context) ([]guardNode, error) {
	rows, err := s.Pool.Query(ctx, `SELECT n.id, n.name, max(COALESCE(v.last_exit_at, c.completed_at, n.created_at))
 FROM servers.servers v JOIN infra.nodes n ON n.id = v.node_id
 LEFT JOIN servers.commands c ON c.id = v.last_command_id
 WHERE v.network_mode = 'macvlan' AND v.runtime_state NOT IN ('running', 'starting')
   AND (v.last_exit_reason = 'network_guard_failed' OR (c.status = 'failed' AND c.error_code = 'network_guard_failed'))
 GROUP BY n.id, n.name ORDER BY n.id`)
	if err != nil {
		return nil, fmt.Errorf("notifications: guard failures: %w", err)
	}
	defer rows.Close()
	var out []guardNode
	for rows.Next() {
		var g guardNode
		if err := rows.Scan(&g.ID, &g.Name, &g.since); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// vulnerableNodes are the enrolled nodes whose last report matched a
// runtime advisory (SPEC-0012 D54).
func (s *Service) vulnerableNodes(ctx context.Context) ([]guardNode, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, name FROM infra.nodes
 WHERE enrollment_epoch > 0 AND runtime_advisories IS NOT NULL AND jsonb_array_length(runtime_advisories) > 0 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("notifications: vulnerable nodes: %w", err)
	}
	defer rows.Close()
	var out []guardNode
	for rows.Next() {
		var n guardNode
		if err := rows.Scan(&n.ID, &n.Name); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Errors of dismissBanner.
var (
	ErrBannerNotFound = problem.New(apierrors.NotFound, "The banner is not active for you.")
	ErrBannerCritical = problem.New(apierrors.Conflict, "A critical banner cannot be dismissed.")
)

// Dismiss stores the caller's dismissal of an active banner (D14, D31(2)):
// 404 when it is not active for the caller, 409 for a critical banner;
// dismissing again is a no-op.
func (s *Service) Dismiss(ctx context.Context, subj authz.Subject, bannerID string) error {
	active, err := s.activeBanners(ctx, subj)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(active, func(b Banner) bool { return b.ID == bannerID })
	if i < 0 {
		return ErrBannerNotFound
	}
	if !active[i].Dismissible {
		return ErrBannerCritical
	}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO notifications.dismissals (user_id, banner_id, dismissed_at) VALUES ($1, $2, $3)
 ON CONFLICT (user_id, banner_id) DO NOTHING`, subj.UserID, dismissalKey(active[i]), s.now()); err != nil {
		return fmt.Errorf("notifications: dismiss: %w", err)
	}
	return nil
}

// mailPausedKeys are the dismissal keys of mail_delivery_paused: the
// SPEC-0008 D63 status has no streak start, so its dismissals are bound to
// one occurrence by clearing them whenever the pause is observed to have
// ended (on a banner read and in every evaluation).
var mailPausedKeys = []string{"system-" + SystemMailDeliveryPaused}

// clearDismissals deletes every user's dismissals with these exact keys.
func (s *Service) clearDismissals(ctx context.Context, keys []string) error {
	if _, err := s.Pool.Exec(ctx, `DELETE FROM notifications.dismissals WHERE banner_id = ANY($1::text[])`, keys); err != nil {
		return fmt.Errorf("notifications: clear dismissals: %w", err)
	}
	return nil
}

// clearStaleDismissals ends the dismissals of subject-less system banners
// whose occurrence is over (review F3): mail_delivery_paused while delivery
// works, update_index_expired of any other occurrence than the current
// expiry (all of them while the index is not expired). A failing source
// leaves the dismissals as they are.
func (s *Service) clearStaleDismissals(ctx context.Context) error {
	var errs []error
	if s.System.MailPaused != nil {
		if paused, err := s.System.MailPaused(ctx); err != nil {
			errs = append(errs, err)
		} else if !paused {
			errs = append(errs, s.clearDismissals(ctx, mailPausedKeys))
		}
	}
	if s.System.Updates != nil {
		if up, err := s.System.Updates(ctx); err != nil {
			errs = append(errs, err)
		} else {
			keep := ""
			if up.IndexExpired && !up.IndexExpiredSince.IsZero() {
				keep = dismissalKey(Banner{ID: "system-" + SystemUpdateIndexExpired, occurrence: strconv.FormatInt(up.IndexExpiredSince.UnixMicro(), 10)})
			}
			if _, err := s.Pool.Exec(ctx, `DELETE FROM notifications.dismissals WHERE banner_id LIKE 'system-update\_index\_expired%' AND banner_id <> $1`, keep); err != nil {
				errs = append(errs, fmt.Errorf("notifications: clear dismissals: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}
