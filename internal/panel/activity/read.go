package activity

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// OwnerMarker is the D4 server projection of the server's owner.
const OwnerMarker = "owner"

// BoolSetting reads one bool setting (settings.Service.Bool).
type BoolSetting func(ctx context.Context, key gensettings.Key) (bool, error)

// Reader serves the three activity reads with the visibility rules of D4.
type Reader struct {
	Pool  *pgxpool.Pool
	Authz *authz.Authorizer
	// Setting reads activity.show_admin_on_servers.
	Setting BoolSetting
	// Avatars returns the address of the picture of every user that has one
	// and whom viewer may see, in the list of one server with its serverID
	// (avatars.Service, SPEC-0009 D102); nil shows none.
	Avatars func(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error)
}

// avatars returns the addresses of the pictures of the users who acted in rows
// and for whom shown is true.
func (rd *Reader) avatars(ctx context.Context, viewer authz.Subject, serverID string, rows []row, shown func(userID string) bool) (map[string]string, error) {
	if rd.Avatars == nil {
		return map[string]string{}, nil
	}
	actors := map[string]bool{}
	for _, r := range rows {
		if r.ActorKind == string(genactivity.UserActor) && r.ActorID != nil && shown(*r.ActorID) {
			actors[*r.ActorID] = true
		}
	}
	return rd.Avatars(ctx, viewer, serverID, keys(actors))
}

// Query is the paging and filter input shared by the reads.
type Query struct {
	Event  *string
	Cursor *string
	Limit  *int64
}

// AccountQuery adds the IP filter of the account activity (TASK-0540).
type AccountQuery struct {
	Query
	// IP is an exact IPv4 or IPv6 address; it needs admin.activity.ips.
	IP *string
}

// AdminQuery adds the admin filters.
type AdminQuery struct {
	Query
	Scope       *string
	ActorID     *string
	SubjectType *string
	SubjectID   *string
	ServerID    *string
	Since       *time.Time
	Until       *time.Time
}

type cursor struct {
	at time.Time
	id int64
}

const cursorVersion = "a1"

func encodeCursor(at time.Time, id int64) *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(cursorVersion + ":" + strconv.FormatInt(at.UnixMicro(), 10) + ":" + strconv.FormatInt(id, 10)))
	return &c
}

func decodeCursor(c string) (cursor, bool) {
	if c == "" || len(c) > page.MaxCursorBytes {
		return cursor{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(c)
	if err != nil {
		return cursor{}, false
	}
	parts := strings.Split(string(raw), ":")
	if len(parts) != 3 || parts[0] != cursorVersion {
		return cursor{}, false
	}
	micro, err1 := strconv.ParseInt(parts[1], 10, 64)
	id, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || id < 1 {
		return cursor{}, false
	}
	return cursor{at: time.UnixMicro(micro).UTC(), id: id}, true
}

type paging struct {
	before *cursor
	limit  int
}

func (q Query) parse(fields *[]problem.FieldError) paging {
	p := paging{limit: page.DefaultLimit}
	if q.Limit != nil {
		if *q.Limit < 1 || *q.Limit > page.MaxLimit {
			*fields = append(*fields, problem.Field("/limit", apierrors.ValidationFailed))
		} else {
			p.limit = int(*q.Limit)
		}
	}
	if q.Cursor != nil {
		c, ok := decodeCursor(*q.Cursor)
		if !ok {
			*fields = append(*fields, problem.Field("/cursor", apierrors.ValidationFailed))
		} else {
			p.before = &c
		}
	}
	if q.Event != nil {
		if d, ok := genactivity.Describe(genactivity.Name(*q.Event)); !ok || d.TestOnly {
			*fields = append(*fields, problem.Field("/event", apierrors.ValidationFailed))
		}
	}
	return p
}

func (p paging) bounds() (*time.Time, *int64) {
	if p.before == nil {
		return nil, nil
	}
	at, id := p.before.at, p.before.id
	return &at, &id
}

// row is the common shape of the three list queries.
type row struct {
	ID             int64
	OccurredAt     time.Time
	Event          string
	ActorKind      string
	ActorID        *string
	Ip             *netip.Addr
	BatchID        *string
	Properties     []byte
	ReportedByNode bool
	Subjects       []byte
}

type subject struct{ Type, ID string }

func (r row) subjects() ([]subject, error) {
	var pairs [][2]string
	if err := json.Unmarshal(r.Subjects, &pairs); err != nil {
		return nil, fmt.Errorf("activity: subjects: %w", err)
	}
	out := make([]subject, len(pairs))
	for i, p := range pairs {
		out[i] = subject{Type: p[0], ID: p[1]}
	}
	return out, nil
}

func (r row) properties() (openapi.ActivityProperties, error) {
	var p openapi.ActivityProperties
	dec := json.NewDecoder(bytes.NewReader(r.Properties))
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("activity: properties: %w", err)
	}
	return p, nil
}

// names resolves display names of users and servers.
type names struct {
	users, servers map[string]string
}

func (rd *Reader) names(ctx context.Context, q *store.Queries, rows []row) (names, error) {
	users, servers := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.ActorKind == string(genactivity.UserActor) && r.ActorID != nil {
			users[*r.ActorID] = true
		}
		subs, err := r.subjects()
		if err != nil {
			return names{}, err
		}
		for _, s := range subs {
			switch s.Type {
			case "user":
				users[s.ID] = true
			case "server":
				servers[s.ID] = true
			}
		}
	}
	n := names{users: map[string]string{}, servers: map[string]string{}}
	if len(users) > 0 {
		list, err := q.UserNames(ctx, keys(users))
		if err != nil {
			return names{}, fmt.Errorf("activity: user names: %w", err)
		}
		for _, u := range list {
			n.users[u.ID] = u.Username
		}
	}
	if len(servers) > 0 {
		list, err := q.ServerNames(ctx, keys(servers))
		if err != nil {
			return names{}, fmt.Errorf("activity: server names: %w", err)
		}
		for _, s := range list {
			n.servers[s.ID] = s.Name
		}
	}
	return n, nil
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func nameOf(m map[string]string, id string) *string {
	if v, ok := m[id]; ok {
		return &v
	}
	return nil
}

func ipString(ip *netip.Addr) *string {
	if ip == nil || !ip.IsValid() {
		return nil
	}
	s := ip.String()
	return &s
}

func (rd *Reader) seesIPs(ctx context.Context, sub authz.Subject) bool {
	return rd.Authz.Has(ctx, sub, permissions.AdminActivityIps, authz.Admin())
}

// checkIPFilter refuses the IP filter without admin.activity.ips (D4). The
// refusal depends on the grant alone, never on the address or on stored
// events: a filtered result, even an empty one, would confirm an address
// that the event itself hides.
func (rd *Reader) checkIPFilter(ctx context.Context, sub authz.Subject) error {
	err := rd.Authz.Check(ctx, sub, permissions.AdminActivityIps, authz.Admin())
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "")
	}
	return err
}

// maxIPChars is the longest text form of an address (an IPv4-mapped IPv6
// address written in full), the contract's maxLength.
const maxIPChars = 45

// parseIP reads an address in any notation as the form the events store:
// IPv4-mapped IPv6 is IPv4. A zone is local to a host and never stored.
func parseIP(s string) (netip.Addr, bool) {
	if len(s) > maxIPChars {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

func notFound() error { return problem.New(apierrors.NotFound, "") }

// checkServer is the D4 access check of server activity: a server the
// subject cannot see is not found (404 before 403, P-PERM-04), a suspended
// one is server_suspended for everyone but root, and server.activity.read
// is required.
func (rd *Reader) checkServer(ctx context.Context, q *store.Queries, sub authz.Subject, serverID string) (owner string, err error) {
	if !ids.Valid(ids.Server, serverID) {
		return "", notFound()
	}
	acc, err := q.ServerAccess(ctx, serverID)
	if db.IsNoRows(err) {
		return "", notFound()
	}
	if err != nil {
		return "", fmt.Errorf("activity: server: %w", err)
	}
	res := authz.ServerState(serverID, acc.OwnerID, acc.Suspended, acc.Deleting)
	if err := rd.Authz.Check(ctx, sub, permissions.ServerDetailsRead, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return "", notFound()
		}
		return "", err
	}
	if acc.Deleting {
		return "", notFound()
	}
	if acc.Suspended && !sub.RootAdmin {
		return "", problem.New(apierrors.ServerSuspended, "")
	}
	if err := rd.Authz.Check(ctx, sub, permissions.ServerActivityRead, res); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return "", problem.New(apierrors.Forbidden, "")
		}
		return "", err
	}
	return acc.OwnerID, nil
}

// showsAdmins reports whether server activity has the events of acting admins.
func (rd *Reader) showsAdmins(ctx context.Context) (bool, error) {
	if rd.Setting == nil {
		return false, nil
	}
	return rd.Setting(ctx, gensettings.ActivityShowAdminOnServers)
}

// Server lists the server:* events of one server (D4): IPs only for
// holders of admin.activity.ips, events of acting admins only with
// activity.show_admin_on_servers, and user identities as server-local
// membership IDs, the owner marker, or null with the name.
func (rd *Reader) Server(ctx context.Context, sub authz.Subject, serverID string, in Query) (openapi.ServerActivityList, error) {
	var fields []problem.FieldError
	pg := in.parse(&fields)
	q := store.New(rd.Pool)
	owner, err := rd.checkServer(ctx, q, sub, serverID)
	if err != nil {
		return openapi.ServerActivityList{}, err
	}
	if len(fields) > 0 {
		return openapi.ServerActivityList{}, problem.Validation(fields...)
	}
	showAdmin, err := rd.showsAdmins(ctx)
	if err != nil {
		return openapi.ServerActivityList{}, err
	}
	beforeAt, beforeID := pg.bounds()
	list, err := q.ListServerEvents(ctx, store.ListServerEventsParams{
		ServerID: serverID, ShowAdmin: showAdmin, Event: in.Event, BeforeAt: beforeAt, BeforeID: beforeID, Max: int64(pg.limit) + 1,
	})
	if err != nil {
		return openapi.ServerActivityList{}, fmt.Errorf("activity: server events: %w", err)
	}
	rows := make([]row, len(list))
	for i, r := range list {
		rows[i] = row(r)
	}
	rows, next := trim(rows, pg.limit)
	data, err := rd.serverEvents(ctx, q, sub, serverID, owner, rows)
	if err != nil {
		return openapi.ServerActivityList{}, err
	}
	return openapi.ServerActivityList{Data: data, NextCursor: next}, nil
}

// serverEvents is the D4 server projection of rows.
func (rd *Reader) serverEvents(ctx context.Context, q *store.Queries, sub authz.Subject, serverID, owner string, rows []row) ([]openapi.ServerActivityEvent, error) {
	n, err := rd.names(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	members := map[string]string{}
	if userIDs := keys(n.users); len(userIDs) > 0 {
		ms, err := q.ServerMemberships(ctx, store.ServerMembershipsParams{ServerID: serverID, UserIds: userIDs})
		if err != nil {
			return nil, fmt.Errorf("activity: memberships: %w", err)
		}
		for _, m := range ms {
			members[m.UserID] = m.ID
		}
	}
	identity := func(userID string) (*string, *string) {
		if userID == owner {
			o := OwnerMarker
			return &o, nameOf(n.users, userID)
		}
		if m, ok := members[userID]; ok {
			return &m, nameOf(n.users, userID)
		}
		return nil, nameOf(n.users, userID)
	}
	// The owner and current subusers only: of everybody else a server shows
	// just the name (D4).
	avatars, err := rd.avatars(ctx, sub, serverID, rows, func(userID string) bool { return userID == owner || members[userID] != "" })
	if err != nil {
		return nil, err
	}
	ips := rd.seesIPs(ctx, sub)
	out := make([]openapi.ServerActivityEvent, 0, len(rows))
	for _, r := range rows {
		props, err := r.properties()
		if err != nil {
			return nil, err
		}
		subs, err := r.subjects()
		if err != nil {
			return nil, err
		}
		ev := openapi.ServerActivityEvent{
			Id: r.ID, OccurredAt: r.OccurredAt.UTC(), Event: r.Event, BatchId: r.BatchID, Properties: props,
			ReportedByNode: r.ReportedByNode, Subjects: make([]openapi.ServerActivitySubject, 0, len(subs)),
			Actor: openapi.ServerActivityActor{Kind: openapi.ServerActivityActorKind(r.ActorKind)},
		}
		switch {
		case r.ActorKind == string(genactivity.UserActor) && r.ActorID != nil:
			ev.Actor.Id, ev.Actor.Name = identity(*r.ActorID)
			ev.Actor.AvatarUrl = nameOf(avatars, *r.ActorID)
		case r.ActorID != nil:
			ev.Actor.Id = r.ActorID
		}
		for _, s := range subs {
			ss := openapi.ServerActivitySubject{Type: openapi.ActivitySubjectType(s.Type)}
			switch s.Type {
			case "user":
				ss.Id, ss.Name = identity(s.ID)
			case "server":
				id := s.ID
				ss.Id, ss.Name = &id, nameOf(n.servers, s.ID)
			default:
				id := s.ID
				ss.Id = &id
			}
			ev.Subjects = append(ev.Subjects, ss)
		}
		if ips {
			ev.Ip = ipString(r.Ip)
		}
		out = append(out, ev)
	}
	return out, nil
}

func trim(rows []row, limit int) ([]row, *string) {
	if len(rows) <= limit {
		return rows, nil
	}
	rows = rows[:limit]
	last := rows[len(rows)-1]
	return rows, encodeCursor(last.OccurredAt, last.ID)
}

// globalList renders account and admin activity with global IDs (D4) for sub.
func (rd *Reader) globalList(ctx context.Context, sub authz.Subject, q *store.Queries, rows []row, limit int, showIP func(row) bool) (openapi.ActivityList, error) {
	rows, next := trim(rows, limit)
	data, err := rd.globalEvents(ctx, sub, q, rows, showIP)
	if err != nil {
		return openapi.ActivityList{}, err
	}
	return openapi.ActivityList{Data: data, NextCursor: next}, nil
}

func (rd *Reader) globalEvents(ctx context.Context, sub authz.Subject, q *store.Queries, rows []row, showIP func(row) bool) ([]openapi.ActivityEvent, error) {
	n, err := rd.names(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	avatars, err := rd.avatars(ctx, sub, "", rows, func(string) bool { return true })
	if err != nil {
		return nil, err
	}
	out := make([]openapi.ActivityEvent, 0, len(rows))
	for _, r := range rows {
		props, err := r.properties()
		if err != nil {
			return nil, err
		}
		subs, err := r.subjects()
		if err != nil {
			return nil, err
		}
		ev := openapi.ActivityEvent{
			Id: r.ID, OccurredAt: r.OccurredAt.UTC(), Event: r.Event, BatchId: r.BatchID, Properties: props,
			ReportedByNode: r.ReportedByNode, Subjects: make([]openapi.ActivitySubject, 0, len(subs)),
			Actor: openapi.ActivityActor{Kind: openapi.ActivityActorKind(r.ActorKind), Id: r.ActorID},
		}
		if r.ActorKind == string(genactivity.UserActor) && r.ActorID != nil {
			ev.Actor.Name = nameOf(n.users, *r.ActorID)
			ev.Actor.AvatarUrl = nameOf(avatars, *r.ActorID)
		}
		for _, s := range subs {
			as := openapi.ActivitySubject{Type: openapi.ActivitySubjectType(s.Type), Id: s.ID}
			switch s.Type {
			case "user":
				as.Name = nameOf(n.users, s.ID)
			case "server":
				as.Name = nameOf(n.servers, s.ID)
			}
			ev.Subjects = append(ev.Subjects, as)
		}
		if showIP(r) {
			ev.Ip = ipString(r.Ip)
		}
		out = append(out, ev)
	}
	return out, nil
}

// Account lists the events sub performed and the account events about sub
// (D4, D5): auth:login.failed is never shown to its subject, and admin:*
// audit events only to holders of admin.audit.read. The IP of an
// event sub performed is shown; other actors' IPs only to holders of
// admin.activity.ips, and only they may filter by IP.
func (rd *Reader) Account(ctx context.Context, sub authz.Subject, in AccountQuery) (openapi.ActivityList, error) {
	if !sub.Authenticated() {
		return openapi.ActivityList{}, problem.New(apierrors.Unauthorized, "")
	}
	if in.IP != nil {
		if err := rd.checkIPFilter(ctx, sub); err != nil {
			return openapi.ActivityList{}, err
		}
	}
	var fields []problem.FieldError
	pg := in.parse(&fields)
	var ip *netip.Addr
	if in.IP != nil {
		if a, ok := parseIP(*in.IP); ok {
			ip = &a
		} else {
			fields = append(fields, problem.Field("/ip", apierrors.ValidationFailed))
		}
	}
	if len(fields) > 0 {
		return openapi.ActivityList{}, problem.Validation(fields...)
	}
	q := store.New(rd.Pool)
	beforeAt, beforeID := pg.bounds()
	// Audit events only for holders of admin.audit.read (Terms, D4).
	includeAdmin := rd.Authz.Has(ctx, sub, permissions.AdminAuditRead, authz.Admin())
	list, err := q.ListAccountEvents(ctx, store.ListAccountEventsParams{
		UserID: sub.UserID, IncludeAdmin: includeAdmin, Event: in.Event, Ip: ip, BeforeAt: beforeAt, BeforeID: beforeID, Max: int64(pg.limit) + 1,
	})
	if err != nil {
		return openapi.ActivityList{}, fmt.Errorf("activity: account events: %w", err)
	}
	rows := make([]row, len(list))
	for i, r := range list {
		rows[i] = row(r)
	}
	return rd.globalList(ctx, sub, q, rows, pg.limit, rd.accountIPs(ctx, sub))
}

// accountIPs is the D4 rule for the IPs of the account activity: those of the
// events that sub performed, and of all with admin.activity.ips.
func (rd *Reader) accountIPs(ctx context.Context, sub authz.Subject) func(row) bool {
	ips := rd.seesIPs(ctx, sub)
	return func(r row) bool { return ips || performedBy(r, sub) }
}

func performedBy(r row, sub authz.Subject) bool {
	return r.ActorKind == string(genactivity.UserActor) && r.ActorID != nil && *r.ActorID == sub.UserID
}

// AccountExport returns at most maxEvents of sub's account activity, newest
// first, in exactly the projection of Account (the account export of
// TASK-0148 FT-P1: the export never shows more than the account activity
// does), and whether older events were cut. Only what retention left is
// stored, so the export follows activity.retention_days by itself.
func (rd *Reader) AccountExport(ctx context.Context, sub authz.Subject, maxEvents int) ([]openapi.ActivityEvent, bool, error) {
	if maxEvents < 1 {
		return nil, false, fmt.Errorf("activity: account export: bound %d", maxEvents)
	}
	limit := int64(page.MaxLimit)
	var (
		out    []openapi.ActivityEvent
		cursor *string
	)
	for {
		list, err := rd.Account(ctx, sub, AccountQuery{Query: Query{Cursor: cursor, Limit: &limit}})
		if err != nil {
			return nil, false, err
		}
		out = append(out, list.Data...)
		if len(out) >= maxEvents {
			return out[:maxEvents], len(out) > maxEvents || list.NextCursor != nil, nil
		}
		if list.NextCursor == nil {
			return out, false, nil
		}
		cursor = list.NextCursor
	}
}

// Admin lists every event with the admin filters (admin.audit.read); IPs
// only with admin.activity.ips.
func (rd *Reader) Admin(ctx context.Context, sub authz.Subject, in AdminQuery) (openapi.ActivityList, error) {
	if err := rd.Authz.Check(ctx, sub, permissions.AdminAuditRead, authz.Admin()); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return openapi.ActivityList{}, problem.New(apierrors.Forbidden, "")
		}
		return openapi.ActivityList{}, err
	}
	var fields []problem.FieldError
	pg := in.parse(&fields)
	if in.Scope != nil && *in.Scope != "server" && *in.Scope != "account" && *in.Scope != "admin" {
		fields = append(fields, problem.Field("/scope", apierrors.ValidationFailed))
	}
	if in.SubjectType != nil {
		if _, ok := genactivity.SubjectPrefix(*in.SubjectType); !ok {
			fields = append(fields, problem.Field("/subject_type", apierrors.ValidationFailed))
		}
	}
	for pointer, v := range map[string]*string{"/actor_id": in.ActorID, "/subject_id": in.SubjectID} {
		if v != nil && !validGlobalID(*v) {
			fields = append(fields, problem.Field(pointer, apierrors.ValidationFailed))
		}
	}
	if in.ServerID != nil && !ids.Valid(ids.Server, *in.ServerID) {
		fields = append(fields, problem.Field("/server_id", apierrors.ValidationFailed))
	}
	if in.Since != nil && in.Until != nil && !in.Since.Before(*in.Until) {
		fields = append(fields, problem.Field("/until", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return openapi.ActivityList{}, problem.Validation(fields...)
	}
	q := store.New(rd.Pool)
	beforeAt, beforeID := pg.bounds()
	list, err := q.ListAdminEvents(ctx, store.ListAdminEventsParams{
		Event: in.Event, Scope: in.Scope, ActorID: in.ActorID, ServerID: in.ServerID, Since: in.Since, Until: in.Until,
		SubjectType: in.SubjectType, SubjectID: in.SubjectID, BeforeAt: beforeAt, BeforeID: beforeID, Max: int64(pg.limit) + 1,
	})
	if err != nil {
		return openapi.ActivityList{}, fmt.Errorf("activity: admin events: %w", err)
	}
	rows := make([]row, len(list))
	for i, r := range list {
		rows[i] = row(r)
	}
	ips := rd.seesIPs(ctx, sub)
	return rd.globalList(ctx, sub, q, rows, pg.limit, func(row) bool { return ips })
}

// validGlobalID is ActivityGlobalID: any prefix of lowercase letters and a
// valid ID body.
func validGlobalID(s string) bool {
	prefix, _, ok := strings.Cut(s, "_")
	if !ok || prefix == "" || strings.ContainsFunc(prefix, func(r rune) bool { return r < 'a' || r > 'z' }) {
		return false
	}
	return ids.Valid(ids.Prefix(prefix), s)
}
