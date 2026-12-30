package webhooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TestRate bounds test sends per webhook (D26).
const TestRate = 5

// globalLockKey serializes global webhook creates for the D21 limit.
const globalLockKey = 7521414709871149071

// Service is the webhook CRUD of both scopes. Dependencies are bound once
// by the composition root.
type Service struct {
	Pool   *pgxpool.Pool
	Clock  clock.Clock
	Master secret.Secret
	Authz  *authz.Authorizer
	// TxGrants reads grants inside a transaction for the locked re-checks
	// (S-01); nil uses Authz.
	TxGrants  func(db.DBTX) authz.GrantSource
	Recorder  genactivity.Recorder
	Settings  Settings
	Deliverer *Deliverer
	Logger    *slog.Logger
	// Hooks are the pause points of the lock-order tests.
	Hooks hook.Hooks
}

// PointDeleted: inside Delete, after the rows are deleted, before the
// delete event (and its fan-out) is recorded.
const PointDeleted = "webhooks.deleted"

// Scope selects global webhooks (Server empty, the admin routes) or the
// webhooks of one server (the client routes).
type Scope struct{ Server string }

func (sc Scope) name() string {
	if sc.Server == "" {
		return ScopeGlobal
	}
	return ScopeServer
}

// Meta is the request context of a recorded change.
type Meta struct {
	IP        netip.Addr
	UserAgent string
}

type uncached struct{ context.Context }

func (uncached) Value(any) any { return nil }

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Now()
	}
	return s.Clock.Now()
}

func (s *Service) az(q db.DBTX) *authz.Authorizer {
	if s.TxGrants != nil && q != nil {
		return authz.New(s.TxGrants(q))
	}
	return s.Authz
}

type serverState struct {
	ID        string
	Owner     string
	Name      string
	Suspended bool
	Deleting  bool
}

// access is the authorization of every operation: admin.webhooks.manage for
// global webhooks; for server webhooks the server must be visible
// (server.details.read, else 404, P-PERM-04), not deleting, not suspended
// (except for root admins) and the permission held (else 403). With lock
// the server row is locked first (D52: domain rows before webhooks) and the
// grants are read in the transaction.
func (s *Service) access(ctx context.Context, q db.DBTX, sub authz.Subject, sc Scope, p permissions.Permission, lock bool) (serverState, error) {
	if sc.Server == "" {
		// Global webhooks are node-independent (SPEC-0010 D4): only an
		// unrestricted grant of p covers them.
		err := s.Authz.Check(ctx, sub, p, authz.Admin())
		if errors.Is(err, authz.ErrDenied) {
			return serverState{}, problem.New(apierrors.Forbidden, "")
		}
		return serverState{}, err
	}
	if !ids.Valid(ids.Server, sc.Server) {
		return serverState{}, notFound()
	}
	suffix := ""
	if lock {
		suffix = " FOR NO KEY UPDATE"
	}
	var st serverState
	err := q.QueryRow(ctx, `SELECT id, owner_id, name, suspended_at IS NOT NULL, deletion_state IS NOT NULL FROM servers.servers WHERE id = $1`+suffix, sc.Server).
		Scan(&st.ID, &st.Owner, &st.Name, &st.Suspended, &st.Deleting)
	if db.IsNoRows(err) {
		return serverState{}, notFound()
	}
	if err != nil {
		return serverState{}, fmt.Errorf("webhooks: server: %w", err)
	}
	az := s.Authz
	if lock {
		az = s.az(q)
		ctx = uncached{ctx}
	}
	res := authz.ServerState(st.ID, st.Owner, st.Suspended, st.Deleting)
	if err := az.Check(ctx, sub, permissions.ServerDetailsRead, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return serverState{}, notFound()
		}
		return serverState{}, err
	}
	if st.Deleting {
		return serverState{}, notFound()
	}
	if st.Suspended && !sub.RootAdmin {
		return serverState{}, problem.New(apierrors.ServerSuspended, "")
	}
	if err := az.Check(ctx, sub, p, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return serverState{}, problem.New(apierrors.Forbidden, "")
		}
		return serverState{}, err
	}
	return st, nil
}

// CheckRead authorizes a read before the handler does anything else.
func (s *Service) CheckRead(ctx context.Context, sub authz.Subject, sc Scope) error {
	_, err := s.access(ctx, s.Pool, sub, sc, readPermission(sc), false)
	return err
}

// CheckManage authorizes a write before the handler reads the body; writes
// repeat it under the server row lock with fresh grants.
func (s *Service) CheckManage(ctx context.Context, sub authz.Subject, sc Scope) error {
	_, err := s.access(ctx, s.Pool, sub, sc, managePermission(sc), false)
	return err
}

// refreshRights is the read-side half of D46 (4) (cross-review F6): before
// server webhooks are shown, every active one whose creator lost
// server.webhooks.manage is deactivated (permission_lost) and its pending
// deliveries are canceled, so reads never show such a webhook as active.
// The claim of every delivery checks the same rule (authz itself is not
// this task's to hook).
func (s *Service) refreshRights(ctx context.Context, st serverState) error {
	if st.ID == "" {
		return nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT id, created_by FROM webhooks.webhooks WHERE server_id = $1 AND active AND created_by IS DISTINCT FROM $2 ORDER BY id`, st.ID, st.Owner)
	if err != nil {
		return fmt.Errorf("webhooks: rights: %w", err)
	}
	type creator struct {
		id string
		by *string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (creator, error) {
		var c creator
		err := r.Scan(&c.id, &c.by)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("webhooks: rights: %w", err)
	}
	var lost []string
	for _, c := range list {
		var grants authz.GrantSource = authz.NewGrants(s.Pool)
		if s.TxGrants != nil {
			grants = s.TxGrants(s.Pool)
		} else if s.Deliverer != nil && s.Deliverer.TxGrants != nil {
			grants = s.Deliverer.TxGrants(s.Pool)
		}
		ok, err := creatorAllowed(ctx, s.Pool, grants, c.by, st.ID, st.Owner)
		if err != nil {
			return err
		}
		if !ok {
			lost = append(lost, c.id)
		}
	}
	if len(lost) == 0 {
		return nil
	}
	return inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return deactivateLocked(ctx, tx, lost, ReasonPermissionLost, s.now())
	})
}

func readPermission(sc Scope) permissions.Permission {
	if sc.Server == "" {
		return permissions.AdminWebhooksRead // SPEC-0010 D2 (TASK-0092)
	}
	return permissions.ServerWebhooksRead
}

func managePermission(sc Scope) permissions.Permission {
	if sc.Server == "" {
		return permissions.AdminWebhooksManage
	}
	return permissions.ServerWebhooksManage
}

func scopeFilter(sc Scope) (string, []any) {
	if sc.Server == "" {
		return `w.scope = 'global'`, nil
	}
	return `w.scope = 'server' AND w.server_id = $2`, []any{sc.Server}
}

// load reads one webhook of the scope; lock is "", "FOR NO KEY UPDATE",
// "FOR UPDATE" or "FOR SHARE".
func load(ctx context.Context, q db.DBTX, sc Scope, id, lock string) (row, error) {
	if !ids.Valid(ids.Webhook, id) {
		return row{}, notFound()
	}
	filter, args := scopeFilter(sc)
	sql := `SELECT ` + rowColumns + ` FROM webhooks.webhooks w WHERE w.id = $1 AND ` + filter
	if lock != "" {
		sql += " " + lock + " OF w"
	}
	w, err := scanRow(q.QueryRow(ctx, sql, append([]any{id}, args...)...))
	if db.IsNoRows(err) {
		return row{}, notFound()
	}
	if err != nil {
		return row{}, fmt.Errorf("webhooks: load: %w", err)
	}
	return w, nil
}

// List returns the webhooks of a scope, oldest first.
func (s *Service) List(ctx context.Context, sub authz.Subject, sc Scope, pg Page) (List, error) {
	st, err := s.access(ctx, s.Pool, sub, sc, readPermission(sc), false)
	if err != nil {
		return List{}, err
	}
	if err := s.refreshRights(ctx, st); err != nil {
		return List{}, err
	}
	limit, at, id, err := pg.parse()
	if err != nil {
		return List{}, err
	}
	sql := `SELECT ` + rowColumns + ` FROM webhooks.webhooks w WHERE ($1::text IS NULL AND w.scope = 'global' OR w.scope = 'server' AND w.server_id = $1)
		AND ($2::timestamptz IS NULL OR (w.created_at, w.id) > ($2::timestamptz, $3::text)) ORDER BY w.created_at, w.id LIMIT $4`
	var server *string
	if sc.Server != "" {
		server = &sc.Server
	}
	rows, err := s.Pool.Query(ctx, sql, server, at, id, limit+1)
	if err != nil {
		return List{}, fmt.Errorf("webhooks: list: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) { return scanRow(r) })
	if err != nil {
		return List{}, fmt.Errorf("webhooks: list: %w", err)
	}
	out := List{Data: []Webhook{}}
	if len(list) > limit {
		list = list[:limit]
		last := list[limit-1]
		out.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	for _, w := range list {
		v, err := w.view()
		if err != nil {
			return List{}, err
		}
		out.Data = append(out.Data, v)
	}
	return out, nil
}

// Events returns the event names a webhook of the scope may subscribe to
// (TASK-0540), by the same rule that create and update apply.
func (s *Service) Events(ctx context.Context, sub authz.Subject, sc Scope) ([]string, error) {
	if err := s.CheckRead(ctx, sub, sc); err != nil {
		return nil, err
	}
	return events(sc.name()), nil
}

// Get returns one webhook.
func (s *Service) Get(ctx context.Context, sub authz.Subject, sc Scope, id string) (Webhook, error) {
	st, err := s.access(ctx, s.Pool, sub, sc, readPermission(sc), false)
	if err != nil {
		return Webhook{}, err
	}
	if err := s.refreshRights(ctx, st); err != nil {
		return Webhook{}, err
	}
	w, err := load(ctx, s.Pool, sc, id, "")
	if err != nil {
		return Webhook{}, err
	}
	return w.view()
}

// headerAction is one WebhookUpdate.headers member.
type headerAction struct {
	keep   bool
	delete bool
	value  secret.Secret
}

// input is a parsed WebhookCreate or WebhookUpdate body.
type input struct {
	name, description, typ, endpoint *string
	events                           []string
	eventsSet                        bool
	template                         *string
	templateSet                      bool
	headers                          []Header
	headerPatch                      map[string]headerAction
	headersSet                       bool
	active                           *bool
}

func validText(s string, maxChars int, minChars int) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && n >= minChars && n <= maxChars
}

// parseInput reads a body strictly (unknown members refused); scope decides
// which events may be subscribed.
func parseInput(obj jsonbody.Object, create bool, scope string) (input, error) {
	var f jsonbody.Fields
	var in input
	f.Only("", obj, "name", "description", "type", "endpoint", "events", "payload_template", "headers", "active")
	str := func(name string, required bool, ok func(string) bool) *string {
		v, present := f.String("", obj, name, required)
		if !present {
			return nil
		}
		if !ok(v) {
			f.Add("/"+name, apierrors.ValidationFailed)
			return nil
		}
		return &v
	}
	in.name = str("name", create, func(v string) bool { return validText(v, MaxNameChars, 1) })
	in.description = str("description", false, func(v string) bool { return validText(v, MaxDescription, 0) })
	in.typ = str("type", create, func(v string) bool { return v == TypeRegular || v == TypeDiscord })
	in.endpoint = str("endpoint", create, func(v string) bool { return len(v) <= MaxEndpointBytes && !strings.ContainsRune(v, 0) })
	if raw, ok := obj["events"]; ok || create {
		in.eventsSet = true
		list, isList := raw.([]any)
		if !ok || !isList || len(list) < 1 || len(list) > MaxEvents {
			f.Add("/events", apierrors.ValidationFailed)
		} else {
			for i, item := range list {
				name, isString := item.(string)
				if !isString || !subscribable(name, scope) || slices.Contains(in.events, name) {
					f.Add(jsonbody.Pointer("/events", strconv.Itoa(i)), apierrors.ValidationFailed)
					continue
				}
				in.events = append(in.events, name)
			}
		}
	}
	if raw, ok := obj["payload_template"]; ok {
		in.templateSet = true
		switch v := raw.(type) {
		case nil:
		case string:
			in.template = &v
		default:
			f.Add("/payload_template", apierrors.ValidationFailed)
		}
	}
	if raw, ok := obj["active"]; ok {
		b, isBool := raw.(bool)
		if !isBool {
			f.Add("/active", apierrors.ValidationFailed)
		} else {
			in.active = &b
		}
	}
	if raw, ok := obj["headers"]; ok {
		in.headersSet = true
		if create {
			in.headers = parseHeaderList(&f, raw)
		} else {
			in.headerPatch = parseHeaderPatch(&f, raw)
		}
	}
	return in, f.Err()
}

func parseHeaderList(f *jsonbody.Fields, raw any) []Header {
	list, ok := raw.([]any)
	if !ok || len(list) > MaxHeaders {
		f.Add("/headers", apierrors.ValidationFailed)
		return nil
	}
	out := make([]Header, 0, len(list))
	for i, item := range list {
		p := jsonbody.Pointer("/headers", strconv.Itoa(i))
		obj, ok := item.(jsonbody.Object)
		if !ok {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		f.Only(p, obj, "name", "value")
		name, okName := f.String(p, obj, "name", true)
		value, okValue := f.String(p, obj, "value", true)
		if !okName || !okValue {
			continue
		}
		if !ValidHeaderName(name) {
			f.Add(p+"/name", apierrors.ValidationFailed)
			continue
		}
		if !ValidHeaderValue(value) {
			f.Add(p+"/value", apierrors.ValidationFailed)
			continue
		}
		out = append(out, Header{Name: name, Value: secret.New(value)})
	}
	return out
}

func parseHeaderPatch(f *jsonbody.Fields, raw any) map[string]headerAction {
	obj, ok := raw.(jsonbody.Object)
	if !ok || len(obj) > MaxHeaderActions {
		f.Add("/headers", apierrors.ValidationFailed)
		return nil
	}
	out := map[string]headerAction{}
	seen := map[string]bool{}
	for name, v := range obj {
		p := jsonbody.Pointer("/headers", name)
		if !ValidHeaderName(name) || seen[strings.ToLower(name)] {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		seen[strings.ToLower(name)] = true
		if v == nil {
			out[name] = headerAction{delete: true}
			continue
		}
		action, ok := v.(jsonbody.Object)
		if !ok || len(action) != 1 {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		if keep, present := action["keep"]; present {
			if keep != true {
				f.Add(p+"/keep", apierrors.ValidationFailed)
				continue
			}
			out[name] = headerAction{keep: true}
			continue
		}
		value, isString := action["value"].(string)
		if !isString || !ValidHeaderValue(value) {
			f.Add(p+"/value", apierrors.ValidationFailed)
			continue
		}
		out[name] = headerAction{value: secret.New(value)}
	}
	return out
}

// sampleEvent is a valid instance of name for the save-time template check
// (D24: "validated at save time against a sample event").
func sampleEvent(name genactivity.Name, serverID string) genactivity.Event {
	d, _ := genactivity.Describe(name)
	props := map[string]any{}
	for k, p := range d.Properties {
		switch p.Type {
		case "string":
			v := "sample"
			if len(p.Values) > 0 {
				v = p.Values[0]
			}
			if len(v) > p.MaxLen {
				v = v[:p.MaxLen]
			}
			props[k] = v
		case "int":
			props[k] = int64(1)
		case "bool":
			props[k] = true
		case "id":
			props[k] = ids.New(ids.Prefix(p.Prefix))
		case "string_list":
			props[k] = []string{"sample"}
		}
	}
	return genactivity.Event{Name: name, Actor: genactivity.Actor{Kind: genactivity.SystemActor}, Properties: props, ServerID: serverID, OccurredAt: time.Unix(0, 0).UTC()}
}

// checkTemplate parses src and renders it for every subscribed event.
func checkTemplate(src string, events []string, scope string) (*Template, error) {
	t, err := ParseTemplate(src)
	if err != nil {
		return nil, problem.Wrap(apierrors.WebhookTemplateInvalid, err)
	}
	names := make([]genactivity.Name, 0, len(events))
	for _, e := range events {
		names = append(names, genactivity.Name(e))
	}
	if err := t.CheckPlaceholders(names); err != nil {
		return nil, problem.Wrap(apierrors.WebhookTemplateInvalid, err)
	}
	server := &ServerInfo{ID: ids.New(ids.Server), Name: "Server", Members: map[string]string{}}
	for _, name := range names {
		ev := sampleEvent(name, "")
		if scope == ScopeServer || strings.HasPrefix(string(name), "server:") {
			ev.ServerID = server.ID
		}
		if _, err := Render(Target{Scope: scope, Type: TypeRegular, Template: t}, ev, server, nil); err != nil {
			return nil, problem.Wrap(apierrors.WebhookTemplateInvalid, err)
		}
	}
	return t, nil
}

func (s *Service) allowPrivate(ctx context.Context, q db.DBTX, sc Scope) (bool, error) {
	if sc.Server != "" || s.Settings == nil {
		return false, nil
	}
	return s.Settings.Bool(ctx, q, gensettings.WebhooksAllowPrivateNetwork)
}

// actor returns the event actor: a root admin acting on a server they
// neither own nor are a subuser of is actor_is_admin (D4); the decision is
// the user's, also for an API-key request, whose actor is the key
// (SPEC-0009 D18).
func actor(ctx context.Context, q db.DBTX, sub authz.Subject, st serverState) (genactivity.Actor, error) {
	a := activity.ActorOf(sub, false)
	if st.ID == "" || !sub.RootAdmin || sub.UserID == st.Owner {
		return a, nil
	}
	var member bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM authz.subusers WHERE server_id = $1 AND user_id = $2)`, st.ID, sub.UserID).Scan(&member); err != nil {
		return a, fmt.Errorf("webhooks: membership: %w", err)
	}
	a.IsAdmin = !member
	return a, nil
}

func (s *Service) record(ctx context.Context, tx pgx.Tx, sub authz.Subject, st serverState, m Meta, name genactivity.Name, webhookID string, props map[string]any) error {
	if s.Recorder == nil {
		return nil
	}
	a, err := actor(ctx, tx, sub, st)
	if err != nil {
		return err
	}
	return s.Recorder.Record(ctx, tx, genactivity.Event{
		Name: name, Actor: a, Subjects: []genactivity.Subject{{Type: "webhook", ID: webhookID}},
		Properties: props, ServerID: st.ID, IP: m.IP, UserAgent: m.UserAgent,
	})
}

func eventName(sc Scope, op string) genactivity.Name {
	prefix := "admin:webhook."
	if sc.Server != "" {
		prefix = "server:webhook."
	}
	return genactivity.Name(prefix + op)
}

func (s *Service) sealSecret(ctx context.Context, tx pgx.Tx, webhookID string, version int64) (secret.Secret, error) {
	sec, err := newSecret()
	if err != nil {
		return secret.Secret{}, fmt.Errorf("webhooks: secret: %w", err)
	}
	sealed, err := keys.Seal(s.Master, secretIdentity(webhookID, version), sec)
	if err != nil {
		return secret.Secret{}, fmt.Errorf("webhooks: seal secret: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO webhooks.webhook_secrets (webhook_id, version, secret, created_at) VALUES ($1, $2, $3, $4)`,
		webhookID, version, sealed, s.now()); err != nil {
		return secret.Secret{}, fmt.Errorf("webhooks: insert secret: %w", err)
	}
	return sec, nil
}

// Create creates a webhook of the scope (D21, D22, D24, D25, D48) and
// returns it with its secret, shown only now.
func (s *Service) Create(ctx context.Context, sub authz.Subject, sc Scope, obj jsonbody.Object, m Meta) (Created, error) {
	if s.Master.IsZero() {
		return Created{}, errors.New("webhooks: no master key")
	}
	in, err := parseInput(obj, true, sc.name())
	if err != nil {
		return Created{}, err
	}
	var out Created
	err = inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, err := s.access(ctx, tx, sub, sc, managePermission(sc), true)
		if err != nil {
			return err
		}
		var count int
		if sc.Server == "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(globalLockKey)); err != nil {
				return fmt.Errorf("webhooks: lock: %w", err)
			}
			err = tx.QueryRow(ctx, `SELECT count(*) FROM webhooks.webhooks WHERE scope = 'global'`).Scan(&count)
		} else {
			err = tx.QueryRow(ctx, `SELECT count(*) FROM webhooks.webhooks WHERE server_id = $1`, sc.Server).Scan(&count)
		}
		if err != nil {
			return fmt.Errorf("webhooks: count: %w", err)
		}
		if limit := map[bool]int{true: MaxGlobalWebhooks, false: MaxServerWebhooks}[sc.Server == ""]; count >= limit {
			return problem.New(apierrors.WebhookLimitReached, "")
		}
		private, err := s.allowPrivate(ctx, tx, sc)
		if err != nil {
			return err
		}
		ep, err := ParseEndpoint(*in.endpoint, private, private)
		if err != nil {
			return err
		}
		var tmpl *string
		if in.template != nil {
			if _, err := checkTemplate(*in.template, in.events, sc.name()); err != nil {
				return err
			}
			tmpl = in.template
		}
		if err := checkHeaders(in.headers, sc.name(), "/headers"); err != nil {
			return err
		}
		id := ids.New(ids.Webhook)
		sealedEndpoint, err := keys.Seal(s.Master, endpointIdentity(id), secret.New(ep.URL.String()))
		if err != nil {
			return fmt.Errorf("webhooks: seal endpoint: %w", err)
		}
		headers, err := sealHeaders(s.Master, id, in.headers)
		if err != nil {
			return err
		}
		description := ""
		if in.description != nil {
			description = *in.description
		}
		active := in.active == nil || *in.active
		var server *string
		if sc.Server != "" {
			server = &sc.Server
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `INSERT INTO webhooks.webhooks (id, scope, server_id, name, description, type, endpoint, endpoint_display,
			events, payload_template, headers, active, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, to_jsonb($10::text), $11, $12, $13, $14, $14)`,
			id, sc.name(), server, *in.name, description, *in.typ, sealedEndpoint, ep.Display(), in.events, tmpl, headers, active,
			optionalUser(sub.UserID), now); err != nil {
			return fmt.Errorf("webhooks: insert: %w", err)
		}
		sec, err := s.sealSecret(ctx, tx, id, 1)
		if err != nil {
			return err
		}
		props := map[string]any{"name": *in.name, "endpoint_origin": ep.Origin()}
		if err := s.record(ctx, tx, sub, st, m, eventName(sc, "create"), id, props); err != nil {
			return err
		}
		w, err := load(ctx, tx, sc, id, "")
		if err != nil {
			return err
		}
		view, err := w.view()
		if err != nil {
			return err
		}
		out = Created{Webhook: view, Secret: DisplaySecret(sec)}
		return nil
	})
	return out, err
}

func optionalUser(id string) *string {
	if !ids.Valid(ids.User, id) {
		return nil
	}
	return &id
}

// Update applies a WebhookUpdate (D48): absent fields stay, headers are
// merged by keep/value/null; the merged webhook is validated as a whole. A
// new origin of the endpoint keeps no header value (refuseKeptHeaders).
// Reactivating a deactivated webhook clears its reason and failure count
// and makes the caller its responsible creator (D46 (4)).
func (s *Service) Update(ctx context.Context, sub authz.Subject, sc Scope, id string, obj jsonbody.Object, m Meta) (Webhook, error) {
	in, err := parseInput(obj, false, sc.name())
	if err != nil {
		return Webhook{}, err
	}
	var out Webhook
	err = inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, err := s.access(ctx, tx, sub, sc, managePermission(sc), true)
		if err != nil {
			return err
		}
		cur, err := load(ctx, tx, sc, id, "FOR NO KEY UPDATE")
		if err != nil {
			return err
		}
		var changed []string
		next := cur
		if in.name != nil && *in.name != cur.Name {
			next.Name, changed = *in.name, append(changed, "name")
		}
		if in.description != nil && *in.description != cur.Description {
			next.Description, changed = *in.description, append(changed, "description")
		}
		if in.typ != nil && *in.typ != cur.Type {
			next.Type, changed = *in.typ, append(changed, "type")
		}
		if in.eventsSet && !slices.Equal(in.events, cur.Events) {
			next.Events, changed = in.events, append(changed, "events")
		}
		endpoint := cur.Endpoint
		if in.endpoint != nil {
			private, err := s.allowPrivate(ctx, tx, sc)
			if err != nil {
				return err
			}
			ep, err := ParseEndpoint(*in.endpoint, private, private)
			if err != nil {
				return err
			}
			old, err := keys.Open(s.Master, endpointIdentity(cur.ID), cur.Endpoint)
			if err != nil {
				return fmt.Errorf("webhooks: open endpoint: %w", err)
			}
			if old.Reveal() != ep.URL.String() {
				if endpoint, err = keys.Seal(s.Master, endpointIdentity(cur.ID), secret.New(ep.URL.String())); err != nil {
					return fmt.Errorf("webhooks: seal endpoint: %w", err)
				}
				next.EndpointDisplay, changed = ep.Display(), append(changed, "endpoint")
			}
			if !sameOrigin(old.Reveal(), ep) {
				if err := refuseKeptHeaders(cur, in.headerPatch); err != nil {
					return err
				}
			}
		}
		if in.templateSet {
			if !eqPtr(in.template, cur.PayloadTemplate) {
				changed = append(changed, "payload_template")
			}
			next.PayloadTemplate = in.template
		}
		if next.PayloadTemplate != nil && (in.templateSet || in.eventsSet) {
			if _, err := checkTemplate(*next.PayloadTemplate, next.Events, sc.name()); err != nil {
				return err
			}
		}
		headers := cur.Headers
		if in.headersSet && len(in.headerPatch) > 0 {
			merged, did, err := mergeHeaders(s.Master, cur, in.headerPatch, sc.name())
			if err != nil {
				return err
			}
			if did {
				if headers, err = sealHeaders(s.Master, cur.ID, merged); err != nil {
					return err
				}
				changed = append(changed, "headers")
			}
		}
		reactivate := false
		if in.active != nil && *in.active != cur.Active {
			next.Active, changed = *in.active, append(changed, "active")
			reactivate = *in.active
		}
		if len(changed) == 0 {
			out, err = cur.view()
			return err
		}
		var reason *string
		if !next.Active {
			reason = cur.DeactivatedReason
		}
		createdBy := cur.CreatedBy
		if reactivate {
			createdBy = optionalUser(sub.UserID)
		}
		if _, err := tx.Exec(ctx, `UPDATE webhooks.webhooks SET name = $2, description = $3, type = $4, endpoint = $5, endpoint_display = $6,
			events = $7, payload_template = to_jsonb($8::text), headers = $9, active = $10, deactivated_reason = $11, created_by = $12,
			consecutive_failures = CASE WHEN $13 THEN 0 ELSE consecutive_failures END, updated_at = $14 WHERE id = $1`,
			cur.ID, next.Name, next.Description, next.Type, endpoint, next.EndpointDisplay, next.Events, next.PayloadTemplate,
			headers, next.Active, reason, createdBy, reactivate, s.now()); err != nil {
			return fmt.Errorf("webhooks: update: %w", err)
		}
		if !next.Active {
			if err := cancelPending(ctx, tx, cur.ID); err != nil {
				return err
			}
		}
		if err := s.record(ctx, tx, sub, st, m, eventName(sc, "update"), cur.ID, map[string]any{"changed": changed}); err != nil {
			return err
		}
		w, err := load(ctx, tx, sc, cur.ID, "")
		if err != nil {
			return err
		}
		out, err = w.view()
		return err
	})
	return out, err
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// sameOrigin reports whether the stored endpoint has the scheme, host and
// port of ep. One that no longer parses counts as another origin.
func sameOrigin(stored string, ep Endpoint) bool {
	old, err := ParseEndpoint(stored, true, true)
	return err == nil && old.Origin() == ep.Origin()
}

// refuseKeptHeaders is the rule for a new origin (TASK-0687, S-13): header
// values are write-only, so whoever edits the webhook must not have a stored
// one sent to a receiver of their choice. Every stored header, named with
// keep or not named at all, has to be sent again or deleted.
func refuseKeptHeaders(cur row, patch map[string]headerAction) error {
	stored, err := parseStoredHeaders(cur.Headers)
	if err != nil {
		return err
	}
	var kept []problem.FieldError
	for _, h := range stored {
		name, action := h.Name, headerAction{keep: true}
		for n, a := range patch {
			if strings.EqualFold(n, h.Name) {
				name, action = n, a
			}
		}
		if action.keep {
			kept = append(kept, problem.Field(jsonbody.Pointer("/headers", name), apierrors.ValidationFailed))
		}
	}
	if len(kept) > 0 {
		return problem.Validation(kept...)
	}
	return nil
}

// mergeHeaders applies a D48 patch to the stored set: keep needs an existing
// name (else webhook_header_unknown), value sets or replaces (matched
// case-insensitively), null deletes; unnamed headers stay. The merged set is
// validated (≤ 16, D25, D46 (8)).
func mergeHeaders(master secret.Secret, cur row, patch map[string]headerAction, scope string) ([]Header, bool, error) {
	list, err := openHeaders(master, cur.ID, cur.Headers)
	if err != nil {
		return nil, false, err
	}
	index := func(name string) int {
		return slices.IndexFunc(list, func(h Header) bool { return strings.EqualFold(h.Name, name) })
	}
	names := make([]string, 0, len(patch))
	for n := range patch {
		names = append(names, n)
	}
	slices.Sort(names)
	changed := false
	for _, name := range names {
		a := patch[name]
		i := index(name)
		switch {
		case a.keep:
			if i < 0 {
				return nil, false, problem.New(apierrors.WebhookHeaderUnknown, "The header "+name+" does not exist.")
			}
		case a.delete:
			if i >= 0 {
				list = slices.Delete(list, i, i+1)
				changed = true
			}
		default:
			if i >= 0 {
				list[i] = Header{Name: name, Value: a.value}
			} else {
				list = append(list, Header{Name: name, Value: a.value})
			}
			changed = true
		}
	}
	if err := checkHeaders(list, scope, "/headers"); err != nil {
		return nil, false, err
	}
	return list, changed, nil
}

// cancelPending cancels the webhook's pending and in-flight deliveries; the
// caller holds the webhook row lock (D43, D52: deliveries in ID order).
func cancelPending(ctx context.Context, tx pgx.Tx, webhookID string) error {
	if _, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'canceled', lease_id = NULL, lease_expires_at = NULL
		WHERE id IN (SELECT id FROM webhooks.deliveries WHERE webhook_id = $1 AND state IN ('pending', 'sending') ORDER BY id FOR UPDATE)`, webhookID); err != nil {
		return fmt.Errorf("webhooks: cancel deliveries: %w", err)
	}
	return nil
}

// deleteLocked deletes webhooks in one transaction in ascending ID order
// (D52): every webhook row first, then every delivery row of them in ID
// order (the implicit ON DELETE SET NULL update included), then the rows.
func deleteLocked(ctx context.Context, tx pgx.Tx, webhookIDs []string) error {
	list := slices.Clone(webhookIDs)
	slices.Sort(list)
	if _, err := tx.Exec(ctx, `SELECT id FROM webhooks.webhooks WHERE id = ANY($1) ORDER BY id FOR UPDATE`, list); err != nil {
		return fmt.Errorf("webhooks: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM webhooks.deliveries WHERE webhook_id = ANY($1) ORDER BY id FOR UPDATE`, list); err != nil {
		return fmt.Errorf("webhooks: lock deliveries: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE webhooks.deliveries SET state = 'canceled', lease_id = NULL, lease_expires_at = NULL
		WHERE webhook_id = ANY($1) AND state IN ('pending', 'sending')`, list); err != nil {
		return fmt.Errorf("webhooks: cancel deliveries: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webhooks.webhooks WHERE id = ANY($1)`, list); err != nil {
		return fmt.Errorf("webhooks: delete: %w", err)
	}
	return nil
}

// Delete removes a webhook; its deliveries stay in the log with their
// endpoint snapshot, pending ones are canceled (D43).
func (s *Service) Delete(ctx context.Context, sub authz.Subject, sc Scope, id string, m Meta) error {
	return inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, err := s.access(ctx, tx, sub, sc, managePermission(sc), true)
		if err != nil {
			return err
		}
		// D52 (cross-review F1): the admin:webhook.delete fan-out takes FOR
		// KEY SHARE on every other global webhook subscribed to it, so two
		// concurrent global deletes would wait on each other's FOR UPDATE.
		// Global deletes are serialized before the row lock (server deletes
		// already are, by the server row lock).
		if sc.Server == "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(globalLockKey)); err != nil {
				return fmt.Errorf("webhooks: lock: %w", err)
			}
		}
		cur, err := load(ctx, tx, sc, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		origin := ""
		if raw, err := keys.Open(s.Master, endpointIdentity(cur.ID), cur.Endpoint); err == nil {
			if ep, err := ParseEndpoint(raw.Reveal(), true, true); err == nil {
				origin = ep.Origin()
			}
		}
		if err := deleteLocked(ctx, tx, []string{cur.ID}); err != nil {
			return err
		}
		s.Hooks.Run(ctx, PointDeleted)
		return s.record(ctx, tx, sub, st, m, eventName(sc, "delete"), cur.ID, map[string]any{"name": cur.Name, "endpoint_origin": origin})
	})
}

// RotateSecret inserts version + 1 and deletes every older version in the
// same transaction (D50: no grace period); later attempts sign with it.
func (s *Service) RotateSecret(ctx context.Context, sub authz.Subject, sc Scope, id string, m Meta) (Created, error) {
	var out Created
	err := inTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, err := s.access(ctx, tx, sub, sc, managePermission(sc), true)
		if err != nil {
			return err
		}
		cur, err := load(ctx, tx, sc, id, "FOR NO KEY UPDATE")
		if err != nil {
			return err
		}
		version := cur.SecretVersion + 1
		sec, err := s.sealSecret(ctx, tx, cur.ID, version)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM webhooks.webhook_secrets WHERE webhook_id = $1 AND version < $2`, cur.ID, version); err != nil {
			return fmt.Errorf("webhooks: delete old secrets: %w", err)
		}
		if err := s.record(ctx, tx, sub, st, m, eventName(sc, "rotate-secret"), cur.ID, map[string]any{"secret_version": version}); err != nil {
			return err
		}
		w, err := load(ctx, tx, sc, cur.ID, "")
		if err != nil {
			return err
		}
		view, err := w.view()
		if err != nil {
			return err
		}
		out = Created{Webhook: view, Secret: DisplaySecret(sec)}
		return nil
	})
	return out, err
}

// deliveryBatch is how many deliveries Deliveries has in memory.
const deliveryBatch = 10

// Deliveries calls each with one page of the delivery log of one webhook (D27),
// newest first, and returns the cursor of the next page. A payload can be
// large, so it reads a few deliveries at a time. It holds no connection while
// each runs, which may wait for a slow client. A delivery that is deleted
// meanwhile is left out.
func (s *Service) Deliveries(ctx context.Context, sub authz.Subject, sc Scope, id string, pg Page, each func(Delivery) error) (next *string, err error) {
	if _, err := s.access(ctx, s.Pool, sub, sc, readPermission(sc), false); err != nil {
		return nil, err
	}
	if _, err := load(ctx, s.Pool, sc, id, ""); err != nil {
		return nil, err
	}
	limit, at, after, err := pg.parse()
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT created_at, id
		FROM webhooks.deliveries WHERE webhook_id = $1 AND ($2::timestamptz IS NULL OR (created_at, id) < ($2::timestamptz, $3::text))
		ORDER BY created_at DESC, id DESC LIMIT $4`, id, at, after, limit+1)
	if err != nil {
		return nil, fmt.Errorf("webhooks: deliveries: %w", err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[page.Keyset])
	if err != nil {
		return nil, fmt.Errorf("webhooks: deliveries: %w", err)
	}
	if len(all) > limit {
		all = all[:limit]
		next = encodeCursor(all[limit-1].At.UTC(), all[limit-1].ID)
	}
	for batch := range slices.Chunk(all, deliveryBatch) {
		var few []string
		for _, k := range batch {
			few = append(few, k.ID)
		}
		rows, err := s.Pool.Query(ctx, `SELECT id, event, state, status_code, attempts, secret_version, created_at, last_attempt_at, payload
			FROM webhooks.deliveries WHERE webhook_id = $1 AND id = ANY($2) ORDER BY created_at DESC, id DESC`, id, few)
		if err != nil {
			return nil, fmt.Errorf("webhooks: deliveries: %w", err)
		}
		list, err := pgx.CollectRows(rows, scanDelivery)
		if err != nil {
			return nil, fmt.Errorf("webhooks: deliveries: %w", err)
		}
		for _, d := range list {
			if err := each(d); err != nil {
				return nil, err
			}
		}
	}
	return next, nil
}

func scanDelivery(row pgx.CollectableRow) (Delivery, error) {
	var d Delivery
	var status, version *int32
	var attempts int32
	var payload []byte
	if err := row.Scan(&d.ID, &d.Event, &d.State, &status, &attempts, &version, &d.CreatedAt, &d.LastAttemptAt, &payload); err != nil {
		return d, err
	}
	d.Attempts = int64(attempts)
	if status != nil {
		v := int64(*status)
		d.StatusCode = &v
	}
	if version != nil {
		v := int64(*version)
		d.SecretVersion = &v
	}
	d.CreatedAt = d.CreatedAt.UTC()
	if d.LastAttemptAt != nil {
		t := d.LastAttemptAt.UTC()
		d.LastAttemptAt = &t
	}
	d.Payload = string(payload)
	return d, nil
}

// Test sends the halvo:webhook.test sample synchronously (D26): same rules
// as a delivery, no retries, five per webhook per minute; nothing is
// recorded (D59 not_recorded).
func (s *Service) Test(ctx context.Context, sub authz.Subject, sc Scope, id string) (TestResult, error) {
	if _, err := s.access(ctx, s.Pool, sub, sc, managePermission(sc), false); err != nil {
		return TestResult{}, err
	}
	if _, err := load(ctx, s.Pool, sc, id, ""); err != nil {
		return TestResult{}, err
	}
	limiter, err := ratelimit.New(s.Pool, s.Clock, "webhook_test", TestRate, time.Minute)
	if err != nil {
		return TestResult{}, err
	}
	ok, retry, err := limiter.Allow(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	if !ok {
		return TestResult{}, problem.RateLimited(retry)
	}
	if s.Deliverer == nil {
		return TestResult{}, errors.New("webhooks: no deliverer")
	}
	return s.Deliverer.TestSend(ctx, sc, id, sub.UserID)
}
