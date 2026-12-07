package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Subusers (SPEC-0005 D15–D19, D37, D52, § Behavior 4).
//
// # Lock order of subuser transactions (D37)
//
// Every write of Subusers runs inside the caller's transaction and takes
// its row locks in this order:
//
//  1. servers.servers FOR UPDATE (the caller takes it; Create, Update and
//     Delete take it again first, which is a no-op in the same
//     transaction, so the S-11 count is serialized either way);
//  2. auth.users: FOR KEY SHARE through FindOrCreateByEmail and the
//     foreign key of the membership insert, or the insert of a passwordless
//     account (Create only);
//  3. authz.subusers (the membership row, FOR UPDATE for update and delete);
//  4. authz.revocation_log_head through RevokeServer (update with a change,
//     delete, leave; RevokeServer bumps grant_generation on the server row
//     already held);
//  5. inserts only: the new account's setup token and account_setup mail
//     (Create of an unknown email, after its user row; auth.Service.
//     IssueAccountSetup locks that new row FOR UPDATE, which no other
//     transaction can see yet) and the activity event (SPEC-0008 D32).
//
// This fits the credential order of internal/panel/doc.go: the password
// change (and SetPassword) holds the user row FOR UPDATE and then waits only
// for the revocation head, never for a server row, so a subuser transaction
// that waits for a user row while holding a server row cannot be part of a
// cycle; a subuser transaction holding the head waits for nothing else
// (TestSubuserLockOrderVersusPasswordChange).

// Limits (D18, D52).
const (
	// MaxSubusers per server, counted under the server row lock (S-11).
	MaxSubusers = 50
	// MaxSubuserPermissions per membership (the contract's maxItems).
	MaxSubuserPermissions = 64

	// Create attempts: 10 per 15 min per server and 20 per 24 h per actor
	// (token buckets in platform.rate_buckets, never a global key, S-09).
	serverBudget       = 10
	serverBudgetWindow = 15 * time.Minute
	actorBudget        = 20
	actorBudgetWindow  = 24 * time.Hour

	maxKeysetPage = 10_000
)

// Hook points of the subuser lock-order tests.
const (
	// HookSubuserLocked: a subuser write holds the server row and is about
	// to touch user and membership rows.
	HookSubuserLocked = "subusers.locked"
	// HookSubuserWritten: a subuser write wrote its membership row (and
	// revoked, if it does), before it returns to the caller's transaction.
	HookSubuserWritten = "subusers.written"
)

// Errors (each maps to a catalog code; the returned errors are
// *problem.Error values that wrap them, with pointers where D16 names one).
var (
	ErrNotHeld       = errors.New("authz: permission not held")       // 403 forbidden
	ErrNotGrantable  = errors.New("authz: permission not grantable")  // 422 validation_failed
	ErrSelfEdit      = errors.New("authz: subuser edits itself")      // 403 forbidden
	ErrOwnerSubuser  = errors.New("authz: owner cannot be a subuser") // 422 validation_failed
	ErrSubuserLimit  = errors.New("authz: subuser limit reached")     // 409 subuser_limit_reached
	ErrSubuserExists = errors.New("authz: subuser exists")            // 409 conflict
	// ErrSubuserNotFound: no membership with that ID on the server (404).
	ErrSubuserNotFound = errors.New("authz: subuser not found")
	// ErrRateLimited: a create budget is spent (429 with Retry-After).
	ErrRateLimited = errors.New("authz: subuser create budget spent")
)

// ServerRevoker records a server-scoped revocation inside the caller's
// transaction (*Revoker).
type ServerRevoker interface {
	RevokeServer(ctx context.Context, tx pgx.Tx, serverID string) (seq, grantGeneration int64, err error)
}

// Accounts finds or creates the account of an invited email inside the
// caller's transaction (auth.Service.FindOrCreateByEmail, D17) and queues
// the account_setup mail of a newly created one (auth.Service.
// IssueAccountSetup, SPEC-0008 D17, D57).
type Accounts interface {
	FindOrCreateByEmail(ctx context.Context, tx pgx.Tx, email string) (userID string, created bool, err error)
	IssueAccountSetup(ctx context.Context, tx pgx.Tx, userID string, data map[string]any) error
}

// SubusersDeps are the collaborators of Subusers.
type SubusersDeps struct {
	// Pool holds the create budgets (platform.rate_buckets).
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Revoker  ServerRevoker
	Accounts Accounts
	// Recorder records server:subuser.create|update|delete in the write's
	// transaction (SPEC-0008 D6, parity E1); nil records nothing.
	Recorder activity.Recorder
}

// Subusers is the only writer of authz.subusers.
type Subusers struct {
	d            SubusersDeps
	serverBucket *ratelimit.Bucket
	actorBucket  *ratelimit.Bucket
	// Hooks are the pause points of the lock-order tests.
	Hooks hook.Hooks
}

// NewSubusers returns the subuser service.
func NewSubusers(d SubusersDeps) (*Subusers, error) {
	if d.Pool == nil || d.Clock == nil || d.Revoker == nil || d.Accounts == nil {
		return nil, errors.New("authz: missing subusers dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	sb, err := ratelimit.NewBucket(d.Pool, d.Clock, "subusers.create.server", serverBudget/serverBudgetWindow.Seconds(), serverBudget)
	if err != nil {
		return nil, err
	}
	ab, err := ratelimit.NewBucket(d.Pool, d.Clock, "subusers.create.actor", actorBudget/actorBudgetWindow.Seconds(), actorBudget)
	if err != nil {
		return nil, err
	}
	return &Subusers{d: d, serverBucket: sb, actorBucket: ab}, nil
}

// SubuserInput is one create request.
type SubuserInput struct {
	ServerID    string
	Email       string // as entered; normalized inside
	Permissions []string
}

// Subuser is one membership.
type Subuser struct {
	ID                   string // sub_…, server-local membership ID (D52)
	UserID               string // internal only, never in an HTTP response
	Email                string
	Permissions          []permissions.Permission
	CreatedAt, UpdatedAt time.Time
}

// Budget charges one create attempt for the actor and server (D52) before
// the transaction; it fails with ErrRateLimited (429) when a budget is
// spent. Both budgets are charged on every attempt; the attempt is refused
// when either is empty. Retry-After is the time one token takes to refill,
// an upper bound for the next allowed attempt.
func (s *Subusers) Budget(ctx context.Context, actor Subject, serverID string) error {
	if !actor.Authenticated() || !ids.Valid(ids.Server, serverID) {
		return errors.New("authz: budget needs an actor and a server")
	}
	okServer, err := s.serverBucket.Take(ctx, serverID)
	if err != nil {
		return err
	}
	okActor, err := s.actorBucket.Take(ctx, actor.UserID)
	if err != nil {
		return err
	}
	var retry time.Duration
	if !okActor {
		retry = actorBudgetWindow / actorBudget
	}
	if !okServer {
		retry = max(retry, serverBudgetWindow/serverBudget)
	}
	if retry > 0 {
		p := problem.Wrap(apierrors.RateLimited, ErrRateLimited)
		p.RetryAfter = retry
		return p
	}
	return nil
}

// Create runs D16–D18 inside tx; the caller has locked the server row FOR
// UPDATE (Create takes it again first, a no-op then). The actor must hold
// server.subusers.create and every requested key; the requested set must be
// grantable, without duplicates; at most MaxSubusers per server; the owner
// cannot be a subuser; an existing membership is 409. An unknown email gets
// a passwordless account (D17). Nothing is revoked (D19).
func (s *Subusers) Create(ctx context.Context, tx pgx.Tx, actor Subject, server Resource, in SubuserInput) (Subuser, error) {
	if in.ServerID != "" && in.ServerID != server.ServerID {
		return Subuser{}, errors.New("authz: subuser input names another server")
	}
	q := store.New(tx)
	srv, err := s.lockServer(ctx, q, server)
	if err != nil {
		return Subuser{}, err
	}
	held, err := s.actorHolds(ctx, tx, actor, server, permissions.ServerSubusersCreate)
	if err != nil {
		return Subuser{}, err
	}
	n, err := q.CountSubusers(ctx, server.ServerID)
	if err != nil {
		return Subuser{}, fmt.Errorf("authz: count subusers: %w", err)
	}
	if n >= MaxSubusers {
		return Subuser{}, problem.Wrap(apierrors.SubuserLimitReached, ErrSubuserLimit)
	}
	final, _, err := CheckGrant(held, nil, in.Permissions)
	if err != nil {
		return Subuser{}, err
	}
	s.Hooks.Run(ctx, HookSubuserLocked)
	userID, created, err := s.d.Accounts.FindOrCreateByEmail(ctx, tx, in.Email)
	if err != nil {
		return Subuser{}, err
	}
	if userID == server.OwnerID {
		return Subuser{}, fieldProblem(apierrors.ValidationFailed, ErrOwnerSubuser, "/email")
	}
	now := s.d.Clock.Now()
	row, err := q.InsertSubuser(ctx, store.InsertSubuserParams{
		ID: ids.New(ids.Subuser), ServerID: server.ServerID, UserID: userID, Permissions: keys(final), CreatedAt: now,
	})
	if db.IsNoRows(err) {
		return Subuser{}, problem.Wrap(apierrors.Conflict, ErrSubuserExists)
	}
	if err != nil {
		return Subuser{}, fmt.Errorf("authz: insert subuser: %w", err)
	}
	// SPEC-0008 D17, D57: a new account gets account_setup instead of
	// subuser_added (same wording except the setup link).
	var opts []activity.RecordOption
	if created {
		data := map[string]any{"server_name": srv.Name, "permission_count": len(final)}
		if err := s.d.Accounts.IssueAccountSetup(ctx, tx, userID, data); err != nil {
			return Subuser{}, err
		}
		opts = append(opts, activity.WithoutMail())
	}
	props, err := activity.ServerSubuserCreateProperties{PermissionCount: int64(len(final))}.Build()
	if err != nil {
		return Subuser{}, err
	}
	if err := s.record(ctx, tx, s.subuserEvent(ctx, activity.ServerSubuserCreate, actor, server, userID, row.ID, props), opts...); err != nil {
		return Subuser{}, err
	}
	invalidateServer(ctx, server.ServerID)
	s.Hooks.Run(ctx, HookSubuserWritten)
	return Subuser{
		ID: row.ID, UserID: userID, Email: normalizeEmail(in.Email), Permissions: final,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}

// Update runs D16 on the difference and D19: the actor must hold
// server.subusers.update and every added and every removed key, the final
// set must be grantable without duplicates, and a subuser cannot change its
// own membership. No change answers the current membership without a
// revocation; a change revokes in tx.
func (s *Subusers) Update(ctx context.Context, tx pgx.Tx, actor Subject, server Resource, subuserID string, perms []string) (Subuser, error) {
	q := store.New(tx)
	if _, err := s.lockServer(ctx, q, server); err != nil {
		return Subuser{}, err
	}
	row, err := lockMembership(ctx, q, server.ServerID, subuserID)
	if err != nil {
		return Subuser{}, err
	}
	if row.UserID == actor.UserID {
		return Subuser{}, problem.Wrap(apierrors.Forbidden, ErrSelfEdit)
	}
	held, err := s.actorHolds(ctx, tx, actor, server, permissions.ServerSubusersUpdate)
	if err != nil {
		return Subuser{}, err
	}
	final, changed, err := CheckGrant(held, row.Permissions, perms)
	if err != nil {
		return Subuser{}, err
	}
	out := Subuser{ID: row.ID, UserID: row.UserID, Email: row.Email, Permissions: final, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if !changed {
		return out, nil
	}
	s.Hooks.Run(ctx, HookSubuserLocked)
	if out.UpdatedAt, err = q.UpdateSubuserPermissions(ctx, store.UpdateSubuserPermissionsParams{
		Permissions: keys(final), Now: s.d.Clock.Now(), ID: row.ID, ServerID: server.ServerID,
	}); err != nil {
		return Subuser{}, fmt.Errorf("authz: update subuser: %w", err)
	}
	if _, _, err := s.d.Revoker.RevokeServer(ctx, tx, server.ServerID); err != nil {
		return Subuser{}, err
	}
	added, removed := diffCounts(row.Permissions, final)
	props, err := activity.ServerSubuserUpdateProperties{AddedCount: added, RemovedCount: removed}.Build()
	if err != nil {
		return Subuser{}, err
	}
	if err := s.record(ctx, tx, s.subuserEvent(ctx, activity.ServerSubuserUpdate, actor, server, row.UserID, row.ID, props)); err != nil {
		return Subuser{}, err
	}
	invalidateServer(ctx, server.ServerID)
	s.Hooks.Run(ctx, HookSubuserWritten)
	return out, nil
}

// Delete removes the membership and revokes in tx (D19). The actor needs
// server.subusers.delete unless it removes its own membership (leave, D16).
func (s *Subusers) Delete(ctx context.Context, tx pgx.Tx, actor Subject, server Resource, subuserID string) error {
	q := store.New(tx)
	if _, err := s.lockServer(ctx, q, server); err != nil {
		return err
	}
	row, err := lockMembership(ctx, q, server.ServerID, subuserID)
	if err != nil {
		return err
	}
	if row.UserID != actor.UserID {
		if _, err := s.actorHolds(ctx, tx, actor, server, permissions.ServerSubusersDelete); err != nil {
			return err
		}
	}
	s.Hooks.Run(ctx, HookSubuserLocked)
	if _, err := q.DeleteSubuser(ctx, store.DeleteSubuserParams{ID: row.ID, ServerID: server.ServerID}); err != nil {
		return fmt.Errorf("authz: delete subuser: %w", err)
	}
	if _, _, err := s.d.Revoker.RevokeServer(ctx, tx, server.ServerID); err != nil {
		return err
	}
	if err := s.record(ctx, tx, s.subuserEvent(ctx, activity.ServerSubuserDelete, actor, server, row.UserID, row.ID, map[string]any{})); err != nil {
		return err
	}
	invalidateServer(ctx, server.ServerID)
	s.Hooks.Run(ctx, HookSubuserWritten)
	return nil
}

// List returns the memberships of a server ordered by email (≤ 50). Stored
// keys that are no longer grantable are left out and logged (D15).
func (s *Subusers) List(ctx context.Context, dbtx DBTX, serverID string) ([]Subuser, error) {
	rows, err := store.New(dbtx).ListSubusers(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("authz: list subusers: %w", err)
	}
	out := make([]Subuser, 0, len(rows))
	for _, r := range rows {
		out = append(out, Subuser{
			ID: r.ID, UserID: r.UserID, Email: r.Email, Permissions: s.storedSet(ctx, serverID, r.Permissions),
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

// RemoveUser deletes a user's row on a server without the granting rule
// (owner change, D24); the caller revokes. No row is not an error.
func (s *Subusers) RemoveUser(ctx context.Context, tx pgx.Tx, serverID, userID string) error {
	if _, err := store.New(tx).DeleteSubuserOfUser(ctx, store.DeleteSubuserOfUserParams{ServerID: serverID, UserID: userID}); err != nil {
		return fmt.Errorf("authz: remove subuser: %w", err)
	}
	invalidateServer(ctx, serverID)
	return nil
}

// ServerIDsFor lists the servers a user is a subuser of (D22), keyset
// paginated by server ID (after "" for the first page).
func (s *Subusers) ServerIDsFor(ctx context.Context, dbtx DBTX, userID, after string, limit int) ([]string, error) {
	if limit < 1 || limit > maxKeysetPage {
		return nil, errors.New("authz: invalid page limit")
	}
	out, err := store.New(dbtx).SubuserServerIDs(ctx, store.SubuserServerIDsParams{UserID: userID, After: after, Max: int32(limit)})
	if err != nil {
		return nil, fmt.Errorf("authz: subuser servers: %w", err)
	}
	return out, nil
}

// MembershipID returns the caller's own membership on a server (D52), or "".
func (s *Subusers) MembershipID(ctx context.Context, dbtx DBTX, serverID, userID string) (string, error) {
	id, err := store.New(dbtx).SubuserMembershipID(ctx, store.SubuserMembershipIDParams{ServerID: serverID, UserID: userID})
	if db.IsNoRows(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("authz: membership: %w", err)
	}
	return id, nil
}

// MembershipIDs is MembershipID of userID on several servers in one
// statement (a list page, TASK-0228): server ID → membership ID, servers
// without a membership absent.
func (s *Subusers) MembershipIDs(ctx context.Context, dbtx DBTX, userID string, serverIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(serverIDs) == 0 {
		return out, nil
	}
	rows, err := store.New(dbtx).SubuserMembershipIDs(ctx, store.SubuserMembershipIDsParams{UserID: userID, ServerIds: serverIDs})
	if err != nil {
		return nil, fmt.Errorf("authz: memberships: %w", err)
	}
	for _, r := range rows {
		out[r.ServerID] = r.ID
	}
	return out, nil
}

// NodeUserIDs lists, keyset paginated by user ID, the users with a
// membership on a server of nodeID (D54); never memberships on other
// nodes' servers.
func (s *Subusers) NodeUserIDs(ctx context.Context, dbtx DBTX, nodeID, after string, limit int) ([]string, error) {
	if limit < 1 || limit > maxKeysetPage+1 {
		return nil, errors.New("authz: invalid page limit")
	}
	out, err := store.New(dbtx).NodeSubuserIDs(ctx, store.NodeSubuserIDsParams{NodeID: nodeID, After: after, Max: int32(limit)})
	if err != nil {
		return nil, fmt.Errorf("authz: node subusers: %w", err)
	}
	return out, nil
}

// lockServer takes the server row FOR UPDATE (first in the lock order) and
// checks that the resource still describes it.
func (s *Subusers) lockServer(ctx context.Context, q *store.Queries, server Resource) (store.LockSubuserServerRow, error) {
	if server.Scope != permissions.ServerScope || !ids.Valid(ids.Server, server.ServerID) {
		return store.LockSubuserServerRow{}, errors.New("authz: subuser operation needs a server resource")
	}
	row, err := q.LockSubuserServer(ctx, server.ServerID)
	if db.IsNoRows(err) {
		return store.LockSubuserServerRow{}, problem.New(apierrors.NotFound, "")
	}
	if err != nil {
		return store.LockSubuserServerRow{}, fmt.Errorf("authz: lock server: %w", err)
	}
	if row.OwnerID != server.OwnerID {
		// The caller read the owner before an owner change committed; fail
		// closed instead of deciding with a stale owner.
		return store.LockSubuserServerRow{}, problem.New(apierrors.Conflict, "The server changed concurrently; nothing was changed.")
	}
	return row, nil
}

// record appends a subuser event inside tx (SPEC-0008 D6, parity E1).
func (s *Subusers) record(ctx context.Context, tx pgx.Tx, ev activity.Event, opts ...activity.RecordOption) error {
	if s.d.Recorder == nil {
		return nil
	}
	if err := s.d.Recorder.Record(ctx, tx, ev, opts...); err != nil {
		return fmt.Errorf("authz: record %s: %w", ev.Name, err)
	}
	return nil
}

// subuserEvent is a server:subuser.* event: the server, the member's user
// and the membership as subjects; the actor marked as admin when a root
// admin acts on a server it does not own (D4, D56); the request's origin
// from ctx.
func (s *Subusers) subuserEvent(ctx context.Context, name activity.Name, actor Subject, server Resource, userID, membershipID string, props map[string]any) activity.Event {
	c := ClientFrom(ctx)
	return activity.Event{
		Name:  name,
		Actor: activity.Actor{Kind: activity.UserActor, ID: actor.UserID, IsAdmin: actor.RootAdmin && actor.UserID != server.OwnerID},
		Subjects: []activity.Subject{
			{Type: "server", ID: server.ServerID}, {Type: "user", ID: userID}, {Type: "subuser", ID: membershipID},
		},
		Properties: props,
		ServerID:   server.ServerID,
		IP:         c.IP,
		UserAgent:  eventUserAgent(c.UserAgent),
	}
}

// eventUserAgent is the stored form of a User-Agent: control characters
// other than HTAB dropped, at most activity.MaxUserAgentBytes of valid
// UTF-8 (SPEC-0008 D1, D59).
func eventUserAgent(ua string) string {
	ua = strings.ToValidUTF8(strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return -1
		}
		return r
	}, ua), "")
	for len(ua) > activity.MaxUserAgentBytes {
		_, size := utf8.DecodeLastRuneInString(ua)
		ua = ua[:len(ua)-size]
	}
	return ua
}

// diffCounts are the added and removed counts of a membership change: the
// grantable part of stored against the final set (server:subuser.update).
func diffCounts(stored []string, final []permissions.Permission) (added, removed int64) {
	before := map[permissions.Permission]bool{}
	for _, k := range stored {
		if p := permissions.Permission(k); subuserGrantable[p] {
			before[p] = true
		}
	}
	after := make(map[permissions.Permission]bool, len(final))
	for _, p := range final {
		after[p] = true
		if !before[p] {
			added++
		}
	}
	for p := range before {
		if !after[p] {
			removed++
		}
	}
	return added, removed
}

// actorHolds reads the actor's grant set inside tx (never from the cache,
// D20) and requires op.
func (s *Subusers) actorHolds(ctx context.Context, tx pgx.Tx, actor Subject, server Resource, op permissions.Permission) (map[permissions.Permission]bool, error) {
	set, err := grantsFor(ctx, tx, s.d.Logger, actor, server)
	if err != nil {
		return nil, err
	}
	held := make(map[permissions.Permission]bool, len(set))
	for _, p := range set {
		held[p] = true
	}
	if !held[op] {
		return nil, problem.Wrap(apierrors.Forbidden, ErrNotHeld)
	}
	return held, nil
}

func lockMembership(ctx context.Context, q *store.Queries, serverID, subuserID string) (store.LockSubuserRow, error) {
	if !ids.Valid(ids.Subuser, subuserID) {
		return store.LockSubuserRow{}, problem.Wrap(apierrors.NotFound, ErrSubuserNotFound)
	}
	row, err := q.LockSubuser(ctx, store.LockSubuserParams{ID: subuserID, ServerID: serverID})
	if db.IsNoRows(err) {
		return store.LockSubuserRow{}, problem.Wrap(apierrors.NotFound, ErrSubuserNotFound)
	}
	if err != nil {
		return store.LockSubuserRow{}, fmt.Errorf("authz: lock subuser: %w", err)
	}
	return row, nil
}

// storedSet is the grantable part of a stored set in catalog order, with
// ignored keys logged (D15); server.details.read is never part of it.
func (s *Subusers) storedSet(ctx context.Context, serverID string, stored []string) []permissions.Permission {
	set := subuserSet(ctx, s.d.Logger, serverID, stored)
	return slices.DeleteFunc(set, func(p permissions.Permission) bool { return p == permissions.ServerDetailsRead })
}

// CheckGrant is the granting rule of D16 for one change of a membership
// from stored to requested by an actor holding held (stored is nil for a
// create). It validates requested: at most MaxSubuserPermissions entries,
// every entry a catalog key (422 at /permissions/<i> for an unknown key),
// grantable to subusers (422 for admin.*, server.details.read and every
// other non-grantable key) and not a duplicate (422 at the repeated entry).
// Then the actor must hold every added key (403 at /permissions/<i>) and
// every removed key (403 at /permissions). Stored keys that are not
// grantable confer nothing (D15) and are dropped without counting as a
// removal. It returns the final set in catalog order and whether it
// differs from the grantable part of stored.
func CheckGrant(held map[permissions.Permission]bool, stored, requested []string) (final []permissions.Permission, changed bool, err error) {
	if len(requested) > MaxSubuserPermissions {
		return nil, false, fieldProblem(apierrors.ValidationFailed, ErrNotGrantable, "/permissions")
	}
	var invalid []string
	seen := make(map[permissions.Permission]bool, len(requested))
	for i, k := range requested {
		p := permissions.Permission(k)
		if _, known := permissions.Describe(p); !known || !subuserGrantable[p] || seen[p] {
			invalid = append(invalid, "/permissions/"+strconv.Itoa(i))
			continue
		}
		seen[p] = true
	}
	if len(invalid) > 0 {
		return nil, false, fieldProblem(apierrors.ValidationFailed, ErrNotGrantable, invalid...)
	}
	before := map[permissions.Permission]bool{}
	for _, k := range stored {
		if p := permissions.Permission(k); subuserGrantable[p] {
			before[p] = true
		}
	}
	var notHeld []string
	for i, k := range requested {
		p := permissions.Permission(k)
		if !before[p] && !held[p] {
			notHeld = append(notHeld, "/permissions/"+strconv.Itoa(i))
		}
	}
	removedNotHeld := false
	for p := range before {
		if !seen[p] {
			changed = true
			if !held[p] {
				removedNotHeld = true
			}
		}
	}
	if removedNotHeld {
		notHeld = append(notHeld, "/permissions")
	}
	if len(notHeld) > 0 {
		return nil, false, fieldProblem(apierrors.Forbidden, ErrNotHeld, notHeld...)
	}
	for p := range seen {
		if !before[p] {
			changed = true
		}
	}
	for _, p := range serverKeys {
		if seen[p] {
			final = append(final, p)
		}
	}
	if final == nil {
		final = []permissions.Permission{}
	}
	return final, changed, nil
}

// fieldProblem is a problem with code whose cause is sentinel and whose
// field pointers are the offending entries.
func fieldProblem(code apierrors.Code, sentinel error, pointers ...string) *problem.Error {
	p := problem.Wrap(code, sentinel)
	for _, ptr := range pointers {
		p.Fields = append(p.Fields, problem.Field(ptr, code))
	}
	return p
}

func keys(ps []permissions.Permission) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}

// normalizeEmail matches auth.NormalizeIdentifier (trim, lowercase).
func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// SetRecorder replaces the activity Recorder (set at startup; tests wire a
// fake).
func (s *Subusers) SetRecorder(r activity.Recorder) { s.d.Recorder = r }
